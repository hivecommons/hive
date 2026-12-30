package hivenews

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Facts is everything one edition is built from, already gathered from the
// hive's own records. Build adds nothing: it groups, counts and words.
type Facts struct {
	// Date is the UTC day the edition covers (YYYY-MM-DD); WindowStart and
	// WindowEnd are its boundaries ([midnight, next midnight) UTC).
	Date        string
	WindowStart time.Time
	WindowEnd   time.Time
	// GeneratedAt stamps the "Generated from N items at <time>" line.
	GeneratedAt time.Time
	// Merged is the pull requests merged inside the window; Open is the
	// activity monitor's current list (empty for a late edition, which the
	// merge record alone cannot speak to).
	Merged []MergedEntry
	Open   []OpenItem
	// Repos is every repository the hive manages; IsPublic is the same
	// public/private test the "report this row" form uses (#28805). Nil
	// IsPublic reads as private, so an unknown repo never leaks as public.
	Repos    []Repo
	IsPublic func(repo string) bool
	// Live marks today's front page (not yet published); Late marks an
	// edition published after its day, from the merge record only.
	Live bool
	Late bool
}

// storyGroup is the working shape of one story before it is worded.
type storyGroup struct {
	repo         string
	kind         string
	items        []ItemRef
	merged       int
	open         int
	issuesOpened int
}

// weight is how the builder ranks stories for the lead and the highlights:
// finished work first, then new reports, then work in progress.
func (g *storyGroup) weight() int {
	return g.merged*3 + g.issuesOpened*2 + g.open
}

func (g *storyGroup) key() string {
	return strings.ToLower(g.repo) + "\x00" + g.kind
}

// Build turns the facts into one edition. The stories are the plain
// grouped version: every sentence is assembled from the group's counts and
// repository names alone, so the edition can never assert a fact outside
// the items it cites. On a quiet day the edition still names every managed
// repository with a quiet marker.
func Build(f Facts) Edition {
	var groups []*storyGroup
	byKey := map[string]*storyGroup{}
	group := func(repo, kind string) *storyGroup {
		g := &storyGroup{repo: repo, kind: kind}
		k := g.key()
		if existing, ok := byKey[k]; ok {
			return existing
		}
		byKey[k] = g
		groups = append(groups, g)
		return g
	}

	for _, m := range f.Merged {
		if m.Repo == "" || m.Number <= 0 {
			continue
		}
		g := group(m.Repo, Classify(true, m.Title, nil))
		g.items = append(g.items, ItemRef{Repo: m.Repo, Number: m.Number, Kind: "pr", Title: m.Title, URL: m.URL, State: "merged"})
		g.merged++
	}
	for _, it := range f.Open {
		if it.Repo == "" || it.Number <= 0 {
			continue
		}
		isPR := it.Kind != "issue"
		// Only issues opened inside the window are a collected fact; an
		// issue opened before it, or one whose opening time the record
		// does not know, is not part of this edition's stories (its
		// repository still counts it as open work in its coverage). The
		// group is created only for items that join one, so a filtered
		// issue leaves no empty story behind.
		if !isPR && (it.CreatedAt.IsZero() || it.CreatedAt.Before(f.WindowStart)) {
			continue
		}
		g := group(it.Repo, Classify(isPR, it.Title, it.Labels))
		if isPR {
			g.items = append(g.items, ItemRef{Repo: it.Repo, Number: it.Number, Kind: "pr", Title: it.Title, URL: it.URL, State: "open"})
			g.open++
			continue
		}
		g.items = append(g.items, ItemRef{Repo: it.Repo, Number: it.Number, Kind: "issue", Title: it.Title, URL: it.URL, State: "open"})
		g.issuesOpened++
	}

	ed := Edition{
		Version:     EditionVersion,
		Date:        f.Date,
		GeneratedAt: f.GeneratedAt,
		WindowStart: f.WindowStart,
		WindowEnd:   f.WindowEnd,
		Live:        f.Live,
		Late:        f.Late,
		Sections:    []Section{},
		Repos:       []RepoCoverage{},
		Stories:     []Story{},
	}

	// Order the stories deterministically: theme section order first, then
	// weight (biggest first), then repository name.
	kindRank := func(kind string) int {
		for i, k := range KindOrder {
			if k == kind {
				return i
			}
		}
		return len(KindOrder)
	}
	sort.SliceStable(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if kindRank(a.kind) != kindRank(b.kind) {
			return kindRank(a.kind) < kindRank(b.kind)
		}
		if a.weight() != b.weight() {
			return a.weight() > b.weight()
		}
		return strings.ToLower(a.repo) < strings.ToLower(b.repo)
	})

	// Word and number the stories.
	storyIndex := map[string]int{} // group key -> index in ed.Stories
	for _, g := range groups {
		id := fmt.Sprintf("s%d", len(ed.Stories)+1)
		storyIndex[g.key()] = len(ed.Stories)
		ed.Stories = append(ed.Stories, wordStory(id, g))
	}

	// Theme sections: one per kind that has stories, in KindOrder.
	for _, kind := range KindOrder {
		var ids []string
		for _, g := range groups {
			if g.kind == kind {
				ids = append(ids, ed.Stories[storyIndex[g.key()]].ID)
			}
		}
		if len(ids) == 0 {
			continue
		}
		ed.Sections = append(ed.Sections, Section{Slug: kind, Title: KindTitles[kind], Stories: ids})
	}

	// Per-repository sections. Every managed repository is named, also the
	// ones where nothing happened; a repository that appears in the facts
	// without being managed is named too, marked private when the public
	// test does not know it.
	coverage := map[string]*RepoCoverage{}
	for _, r := range f.Repos {
		if r.Name == "" {
			continue
		}
		coverage[strings.ToLower(r.Name)] = &RepoCoverage{Repo: r.Name, Private: r.Private, Managed: true}
	}
	for _, g := range groups {
		c := coverage[strings.ToLower(g.repo)]
		if c == nil {
			priv := true // private stays private when nothing vouches public
			if f.IsPublic != nil && f.IsPublic(g.repo) {
				priv = false
			}
			c = &RepoCoverage{Repo: g.repo, Private: priv}
			coverage[strings.ToLower(g.repo)] = c
		}
		c.Merged += g.merged
		c.OpenPRs += g.open
		c.IssuesOpened += g.issuesOpened
		c.Stories = append(c.Stories, ed.Stories[storyIndex[g.key()]].ID)
	}
	for _, it := range f.Open {
		c := coverage[strings.ToLower(it.Repo)]
		if c != nil && it.Kind == "issue" {
			c.OpenIssues++
		}
	}
	names := make([]string, 0, len(coverage))
	for name := range coverage {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		c := coverage[name]
		c.Quiet = len(c.Stories) == 0
		ed.Repos = append(ed.Repos, *c)
	}

	for _, s := range ed.Stories {
		ed.GeneratedFrom += len(s.Items)
	}

	// The lead is the biggest story of the period. The highlights are the
	// next few, at most one per repository, so one busy repository cannot
	// fill the page; a hive with few active repositories simply shows fewer.
	if len(ed.Stories) > 0 {
		ed.Lead = ed.Stories[0].ID
		chosen := map[string]bool{ed.Lead: true}
		seenRepo := map[string]bool{strings.ToLower(ed.Stories[0].Repo): true}
		for _, s := range ed.Stories {
			if len(ed.Highlights) >= 4 {
				break
			}
			if chosen[s.ID] || seenRepo[strings.ToLower(s.Repo)] {
				continue
			}
			chosen[s.ID] = true
			seenRepo[strings.ToLower(s.Repo)] = true
			ed.Highlights = append(ed.Highlights, s.ID)
		}
	}
	return ed
}

// wordStory writes one plain grouped story. Every sentence is built from
// the counts and the repository name; nothing outside the group's own
// items is named, which is the fact rule the issue sets for slice 1.
func wordStory(id string, g *storyGroup) Story {
	s := Story{
		ID:           id,
		Repo:         g.repo,
		Kind:         g.kind,
		Items:        g.items,
		Merged:       g.merged,
		Open:         g.open,
		IssuesOpened: g.issuesOpened,
	}
	nouns := kindNouns[g.kind]
	if nouns.singular == "" {
		nouns = kindNouns[KindUpkeep]
	}
	switch {
	case g.merged > 0:
		s.Headline = fmt.Sprintf("%d %s merged in %s", g.merged, nouns.choose(g.merged), g.repo)
	case g.open > 0:
		s.Headline = fmt.Sprintf("%d %s in progress in %s", g.open, nouns.choose(g.open), g.repo)
	default:
		report := kindReportNouns[g.kind]
		if report.singular == "" {
			report = kindReportNouns[KindUpkeep]
		}
		s.Headline = fmt.Sprintf("%d new %s reported in %s", g.issuesOpened, report.choose(g.issuesOpened), g.repo)
	}

	var sentences []string
	switch {
	case g.merged > 0 && g.open > 0:
		sentences = append(sentences, fmt.Sprintf("%s %s merged and %s %s still open.",
			capitalizeFirst(countN(g.merged, "pull request")), were(g.merged),
			countN(g.open, "pull request"), are(g.open)))
	case g.merged > 0:
		sentences = append(sentences, fmt.Sprintf("%s %s merged.", capitalizeFirst(countN(g.merged, "pull request")), were(g.merged)))
	case g.open > 0:
		sentences = append(sentences, fmt.Sprintf("%s %s still open.", capitalizeFirst(countN(g.open, "pull request")), are(g.open)))
	}
	if g.issuesOpened > 0 {
		sentences = append(sentences, fmt.Sprintf("%s opened in the period.", capitalizeFirst(countN(g.issuesOpened, "new issue"))))
	}
	// A group exists only once an item joined it, so one of the counts
	// above is always non-zero and the summary always has a sentence.
	s.Summary = strings.Join(sentences, " ")

	why := kindWhyOpen[g.kind]
	if g.merged > 0 {
		why = kindWhyDone[g.kind]
	}
	if why == "" {
		why = kindWhyOpen[KindUpkeep]
	}
	s.WhyItMatters = why
	return s
}

// countN renders "3 pull requests" / "1 pull request" for regular nouns.
func countN(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", noun)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func were(n int) string {
	if n == 1 {
		return "was"
	}
	return "were"
}

func are(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
