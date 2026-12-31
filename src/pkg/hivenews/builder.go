package hivenews

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// BuildOptions describes one edition to build. The builder is
// deterministic: the same options always give the same stories in the same
// order, because items are sorted before grouping and grouping is a
// first-match walk over that order.
type BuildOptions struct {
	// Date is the UTC day the edition covers, YYYY-MM-DD. The window is
	// [that day's midnight UTC, the next day's midnight UTC).
	Date string
	// GeneratedAt stamps the edition; usually time of the build call.
	GeneratedAt time.Time
	// OnDemand marks a reader-picked window edition (not archived by the
	// daily publisher; the dashboard's on-demand route sets it).
	OnDemand bool
	// Items are the merged pull requests (and, later, open PRs and
	// issues) in the window, in any order.
	Items []Item
	// Repos lists every repository the hive manages (owner/name), so each
	// one is named in its own section even when nothing happened in it
	// (#28901 "Sections"). Repos named only by Items are included even
	// when absent here.
	Repos []string
	// IsPublic reports whether a repo's identity may leave the hive (the
	// dashboard passes its publicRepos() test). Nil means no repository is
	// known to be public, the safe default.
	IsPublic func(repo string) bool
}

// theme is one theme section: the classification of a story by the kind of
// work its items' titles name. The repo's own PR title conventions carry
// the kind (✨ feature, 🐛 fix, 🔒 security, 📖 docs, everything else is
// upkeep), so no model call and no new forge fact is needed. why is the
// plain builder's "Why it matters" line: what that kind of work is for
// (#28901). It states the kind of work only — no number, no item, no
// result — because nothing else counts as a fact.
type theme struct {
	id    string
	title string
	why   string
	match func(title string) bool
}

// themes is the fixed order the page shows theme sections in.
var themes = []theme{
	{"theme-new", "New things you can do", "Work like this gives people something new they can do.", func(t string) bool { return strings.HasPrefix(t, "✨") }},
	{"theme-fixed", "Problems fixed", "Work like this makes things behave the way they should again.", func(t string) bool { return strings.HasPrefix(t, "🐛") }},
	{"theme-safer", "Safer", "Work like this keeps people's work safe from mistakes and attacks.", func(t string) bool { return strings.HasPrefix(t, "🔒") }},
	{"theme-docs", "Guides and docs", "Work like this helps people understand and use the project.", func(t string) bool { return strings.HasPrefix(t, "📖") }},
	{"theme-upkeep", "Upkeep", "Work like this keeps the project easy to change as it grows.", func(t string) bool { return true }},
}

// storyStopwords are title words too common to group on: pronouns, hive
// verbs and the PR-title verbs that appear in nearly every title.
var storyStopwords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true,
	"into": true, "that": true, "this": true, "when": true, "not": true,
	"add": true, "adds": true, "added": true, "fix": true, "fixes": true,
	"fixed": true, "make": true, "makes": true, "remove": true,
	"removes": true, "update": true, "updates": true, "updated": true,
	"support": true, "use": true, "uses": true, "using": true,
	"hive": true, "repo": true, "repository": true,
	"pull": true, "request": true, "requests": true,
}

// significantWords returns the lowercase words of a title that grouping
// may share, in first-appearance order: length ≥ 4, alphanumeric only, not
// a stopword. "Fix the docker build" yields ["docker", "build"].
func significantWords(title string) []string {
	var out []string
	seen := map[string]bool{}
	for _, word := range strings.FieldsFunc(strings.ToLower(title), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}) {
		if len(word) < 4 || storyStopwords[word] || seen[word] {
			continue
		}
		seen[word] = true
		out = append(out, word)
	}
	return out
}

// Build turns one day's items into an edition. Stories group items that
// share a significant title word (slice 1's plain grouping; stronger
// signals are #28897). Every item lands in exactly one story.
func Build(opts BuildOptions) (*Edition, error) {
	y, m, d, ok := splitDate(opts.Date)
	if !ok {
		return nil, fmt.Errorf("hive news: edition date %q is not YYYY-MM-DD", opts.Date)
	}
	start := time.Date(atoi(y), time.Month(atoi(m)), atoi(d), 0, 0, 0, 0, time.UTC)

	items := make([]Item, len(opts.Items))
	copy(items, opts.Items)
	sort.Slice(items, func(i, j int) bool {
		if items[i].Repo != items[j].Repo {
			return items[i].Repo < items[j].Repo
		}
		return items[i].Number < items[j].Number
	})

	// Grouping: walk the sorted items; each joins the first story whose
	// title words it shares, else starts a new story. First-match over a
	// sorted input is deterministic.
	type group struct {
		words map[string]bool
		items []Item
	}
	var groups []*group
	for _, it := range items {
		joined := false
		for _, g := range groups {
			for _, w := range significantWords(it.Title) {
				if g.words[w] {
					g.items = append(g.items, it)
					joined = true
					break
				}
			}
			if joined {
				break
			}
		}
		if joined {
			continue
		}
		g := &group{words: map[string]bool{}}
		for _, w := range significantWords(it.Title) {
			g.words[w] = true
		}
		g.items = append(g.items, it)
		groups = append(groups, g)
	}

	// The repos the edition names: every managed repo plus every repo an
	// item names, deduplicated and sorted.
	repoSet := map[string]bool{}
	for _, r := range opts.Repos {
		if r = strings.TrimSpace(r); r != "" {
			repoSet[r] = true
		}
	}
	for _, it := range items {
		if it.Repo != "" {
			repoSet[it.Repo] = true
		}
	}
	repos := make([]string, 0, len(repoSet))
	for r := range repoSet {
		repos = append(repos, r)
	}
	sort.Strings(repos)

	isPublic := opts.IsPublic
	if isPublic == nil {
		isPublic = func(string) bool { return false }
	}
	sources := make([]Source, 0, len(repos))
	for _, r := range repos {
		sources = append(sources, Source{Repo: r, Private: !isPublic(r)})
	}

	e := &Edition{
		Version:       SchemaVersion,
		Date:          opts.Date,
		WindowStart:   start,
		WindowEnd:     start.Add(24 * time.Hour),
		GeneratedAt:   opts.GeneratedAt,
		GeneratedFrom: len(items),
		OnDemand:      opts.OnDemand,
		Sources:       sources,
	}

	// Stories, in group order (which is sorted-item order).
	for i, g := range groups {
		st := Story{ID: fmt.Sprintf("story-%d", i+1), Items: g.items}
		first := g.items[0]
		st.Headline = first.Title
		if st.Headline == "" {
			st.Headline = fmt.Sprintf("%s#%d", first.Repo, first.Number)
		}
		if len(g.items) > 1 {
			st.Headline = fmt.Sprintf("%s and %d more", st.Headline, len(g.items)-1)
		}
		st.Summary = plainSummary(g.items)
		e.Stories = append(e.Stories, st)
	}

	// Theme sections in fixed order, then one section per repository.
	// Each story lands in the first theme its first item's title matches,
	// so upkeep (the catch-all) carries only what no earlier theme caught.
	// The same match gives the story its "Why it matters" line, so the line
	// always names the section the story sits in.
	themeStoryIDs := make([][]string, len(themes))
	for i := range e.Stories {
		for ti := range themes {
			if themes[ti].match(e.Stories[i].Items[0].Title) {
				themeStoryIDs[ti] = append(themeStoryIDs[ti], e.Stories[i].ID)
				e.Stories[i].WhyItMatters = themes[ti].why
				break
			}
		}
	}
	for ti := range themes {
		if len(themeStoryIDs[ti]) == 0 {
			continue
		}
		e.Sections = append(e.Sections, Section{
			ID: themes[ti].id, Kind: SectionTheme, Title: themes[ti].title,
			StoryIDs: themeStoryIDs[ti],
		})
	}
	for _, r := range repos {
		sec := Section{ID: "repo-" + sectionSlug(r), Kind: SectionRepository, Title: r}
		for i := range e.Stories {
			if e.Stories[i].Items[0].Repo == r {
				sec.StoryIDs = append(sec.StoryIDs, e.Stories[i].ID)
			}
		}
		// Named even when nothing happened in it.
		e.Sections = append(e.Sections, sec)
	}
	return e, nil
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// sectionSlug makes a repo name safe for an HTML anchor.
func sectionSlug(repo string) string {
	s := strings.ToLower(repo)
	var b strings.Builder
	for _, c := range s {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// plainSummary writes the story's facts in plain words: what happened, how
// many, and the repo#number of every item. Nothing else counts as a fact
// (#28901); sentences a 20-year-old cannot follow are out.
func plainSummary(items []Item) string {
	merged, open, issues := 0, 0, 0
	for _, it := range items {
		switch it.Kind {
		case KindMerged:
			merged++
		case KindOpenPR:
			open++
		case KindIssue:
			issues++
		}
	}
	var parts []string
	if merged > 0 {
		parts = append(parts, plural(merged, "pull request", "pull requests")+" merged")
	}
	if open > 0 {
		parts = append(parts, plural(open, "pull request", "pull requests")+" still open")
	}
	if issues > 0 {
		parts = append(parts, plural(issues, "issue", "issues")+" opened")
	}
	refs := make([]string, 0, len(items))
	for _, it := range items {
		if it.Repo != "" {
			refs = append(refs, fmt.Sprintf("%s#%d", it.Repo, it.Number))
		}
	}
	summary := strings.Join(parts, ", ") + ": " + strings.Join(refs, ", ")
	// Who did the work, in the three kinds the merged ledger records.
	agents, humans, bots := 0, 0, 0
	for _, it := range items {
		switch it.AuthorKind {
		case AuthorAgent:
			agents++
		case AuthorHuman:
			humans++
		case AuthorBot:
			bots++
		}
	}
	var who []string
	if agents > 0 {
		who = append(who, plural(agents, "was", "were")+" written by an AI worker")
	}
	if humans > 0 {
		who = append(who, plural(humans, "was", "were")+" opened by a person")
	}
	if bots > 0 {
		who = append(who, plural(bots, "was", "were")+" opened by another bot")
	}
	if len(who) > 0 {
		summary += ". Of these, " + strings.Join(who, ", ") + "."
	}
	return summary
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}
