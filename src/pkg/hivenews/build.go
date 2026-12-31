package hivenews

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	// minTopicItems is how many items must share a word before it names a
	// story of its own.
	minTopicItems = 3
	// maxTopics bounds the named stories one repository gets per theme.
	maxTopics = 4
	// minRolloutRepos is how many repositories must have the same change
	// before it is told as one story.
	minRolloutRepos = 3
	// maxHighlights and maxHighlightsPerRepo keep one busy repository from
	// filling the front page.
	maxHighlights        = 6
	maxHighlightsPerRepo = 2
	// openWeight is what an unfinished item counts towards the front page,
	// next to 1 for a finished one, and restWeight what a "more of the same"
	// story counts next to one with a named subject.
	openWeight = 0.25
	restWeight = 0.3
	// rolloutWeight is for a change many projects got.
	rolloutWeight = 2
	// pairWeight prefers a pair of words over a single one as a subject.
	pairWeight = 1.5
	// shownTitles is how many titles a summary quotes.
	shownTitles = 2
)

type buildItem struct {
	Item
	theme   string
	private bool
	// issues, labels and folders are what the item is grouped by
	// (signals.go); the Item's own copies are cleared so nothing new is
	// stored.
	issues  []int
	labels  []term
	folders []term
}

// Build makes an edition. The same input always gives the same edition.
func Build(in Input) Edition {
	e := Edition{
		Version: SchemaVersion, Date: in.Date, Start: in.Start.UTC(), End: in.End.UTC(), GeneratedAt: in.Now.UTC(), Late: in.Late, OnDemand: in.OnDemand,
		Highlights: []string{}, Themes: []ThemeSection{}, Repos: []RepoSection{}, Stories: []Story{},
	}
	repos, private := repoList(in)
	items := prepare(in.Items, private)
	e.GeneratedFrom = len(items)
	perRepo := map[string]*Counts{}
	for _, it := range items {
		key := strings.ToLower(it.Repo)
		if perRepo[key] == nil {
			perRepo[key] = &Counts{}
		}
		perRepo[key].add(it.State)
		e.Counts.add(it.State)
	}
	names := shortNames(repos)
	e.Stories = stories(items, names)
	for _, t := range themes {
		var ids []string
		for _, s := range e.Stories {
			if s.Theme == t.theme {
				ids = append(ids, s.ID)
			}
		}
		if len(ids) > 0 {
			e.Themes = append(e.Themes, ThemeSection{Theme: t.theme, Title: t.title, Stories: ids})
		}
	}
	for _, r := range repos {
		sec := RepoSection{Repo: r.Name, Private: r.Private, Stories: []string{}}
		if c := perRepo[strings.ToLower(r.Name)]; c != nil {
			sec.Counts = *c
			e.HasPrivate = e.HasPrivate || r.Private
		}
		for _, s := range e.Stories {
			if slices.ContainsFunc(s.Repos, func(n string) bool { return strings.EqualFold(n, r.Name) }) {
				sec.Stories = append(sec.Stories, s.ID)
			}
		}
		e.Repos = append(e.Repos, sec)
	}
	slices.SortStableFunc(e.Repos, func(a, b RepoSection) int {
		return cmp.Or(b.Counts.Merged-a.Counts.Merged, b.Counts.Total()-a.Counts.Total(), strings.Compare(a.Repo, b.Repo))
	})
	e.frontPage()
	e.Headline, e.Overview = overview(e)
	return e
}

// repoList is every managed repository plus any that only an item names,
// and the private test for each. An unknown repository counts as private.
func repoList(in Input) ([]Repo, map[string]bool) {
	var out []Repo
	private := map[string]bool{}
	add := func(r Repo) {
		key := strings.ToLower(strings.TrimSpace(r.Name))
		if _, dup := private[key]; key == "" || dup {
			return
		}
		private[key] = r.Private
		out = append(out, r)
	}
	for _, r := range in.Repos {
		add(r)
	}
	for _, it := range in.Items {
		add(Repo{Name: strings.TrimSpace(it.Repo), Private: true})
	}
	return out, private
}

// prepare cleans and classifies the items and drops repeats: an item is
// told once, as merged when it is listed as both open and merged.
func prepare(in []Item, private map[string]bool) []buildItem {
	rank := map[string]int{StateMerged: 0, StateOpen: 1, StateReported: 2}
	sorted := slices.Clone(in)
	slices.SortStableFunc(sorted, func(a, b Item) int {
		return cmp.Or(rank[a.State]-rank[b.State], strings.Compare(strings.ToLower(a.Repo), strings.ToLower(b.Repo)), b.At.Compare(a.At), a.Number-b.Number)
	})
	seen := map[string]bool{}
	var out []buildItem
	for _, it := range sorted {
		it.Repo = strings.TrimSpace(it.Repo)
		// The key carries the item's kind, not its state: a pull request
		// listed as both open and merged is still one item, while a forge
		// that numbers issues and pull requests apart (GitLab's iids) keeps
		// both when they share a number.
		kind := "pr"
		if it.State == StateReported {
			kind = "issue"
		}
		key := kind + "#" + strings.ToLower(it.Repo) + "#" + strconv.Itoa(it.Number)
		if _, known := rank[it.State]; !known || it.Repo == "" || it.Number <= 0 || seen[key] {
			continue
		}
		seen[key] = true
		b := buildItem{theme: classify(it.Title, it.Labels), private: private[strings.ToLower(it.Repo)],
			issues: linkedIssues(it), labels: groupLabels(it.Labels), folders: groupFolders(it.Folders)}
		if it.Title = clean(it.Title); it.Title == "" {
			it.Title = "Change #" + strconv.Itoa(it.Number)
		}
		it.At, it.Labels, it.Issues, it.Folders = it.At.UTC(), nil, nil, nil
		b.Item = it
		out = append(out, b)
	}
	return out
}

// shortNames is how each repository is written in a sentence: its own name,
// or owner/name when two owners use the same one.
func shortNames(repos []Repo) map[string]string {
	count := map[string]int{}
	short := func(n string) string { return n[strings.LastIndex(n, "/")+1:] }
	for _, r := range repos {
		count[strings.ToLower(short(r.Name))]++
	}
	out := map[string]string{}
	for _, r := range repos {
		n := short(r.Name)
		if count[strings.ToLower(n)] > 1 {
			n = r.Name
		}
		out[strings.ToLower(r.Name)] = n
	}
	return out
}

// stories groups the items. Every item is in exactly one story: first the
// items linked to the same issue, then a change many projects got, then per
// repository and kind of work a shared label, a shared folder and the words
// of the titles.
func stories(items []buildItem, names map[string]string) []Story {
	var out []Story
	items, linked := takeLinked(items)
	for _, g := range linked {
		repo := names[strings.ToLower(g.items[0].Repo)]
		about := " for issue #" + strconv.Itoa(g.issue)
		if g.title != "" {
			about = " about “" + g.title + "”"
		}
		out = append(out, repoStory(g.items, repo, "issue-"+strconv.Itoa(g.issue), about, false))
	}
	items, rollouts := takeRollouts(items)
	for _, group := range rollouts {
		out = append(out, rolloutStory(group))
	}
	type key struct{ repo, theme string }
	groups := map[key][]buildItem{}
	var order []key
	for _, it := range items {
		k := key{strings.ToLower(it.Repo), it.theme}
		if groups[k] == nil {
			order = append(order, k)
		}
		groups[k] = append(groups[k], it)
	}
	for _, k := range order {
		rest, topics := takeTopics(groups[k], names[k.repo])
		for _, t := range topics {
			out = append(out, repoStory(t.items, names[k.repo], t.id, t.about, false))
		}
		if len(rest) > 0 {
			out = append(out, repoStory(rest, names[k.repo], "", "", len(topics) > 0))
		}
	}
	slices.SortStableFunc(out, func(a, b Story) int {
		return cmp.Or(cmp.Compare(b.weight, a.weight), strings.Compare(a.ID, b.ID))
	})
	ids := map[string]int{}
	for i := range out {
		ids[out[i].ID]++
		if n := ids[out[i].ID]; n > 1 {
			out[i].ID += "-" + strconv.Itoa(n)
		}
	}
	return out
}

// takeRollouts pulls out the changes that several repositories got with the
// same title. Private and public repositories are never put together.
func takeRollouts(items []buildItem) (rest []buildItem, rollouts [][]buildItem) {
	type key struct {
		theme, title string
		private      bool
	}
	keyOf := func(it buildItem) key { return key{it.theme, strings.ToLower(it.Title), it.private} }
	groups := map[key][]buildItem{}
	repos := map[key]map[string]bool{}
	for _, it := range items {
		if it.theme == ThemeRelease {
			continue
		}
		k := keyOf(it)
		groups[k] = append(groups[k], it)
		if repos[k] == nil {
			repos[k] = map[string]bool{}
		}
		repos[k][strings.ToLower(it.Repo)] = true
	}
	taken := map[key]bool{}
	for _, it := range items {
		k := keyOf(it)
		if it.theme == ThemeRelease || len(repos[k]) < minRolloutRepos {
			rest = append(rest, it)
			continue
		}
		if !taken[k] {
			taken[k] = true
			rollouts = append(rollouts, groups[k])
		}
	}
	return rest, rollouts
}

type topic struct {
	// id tells the story apart in its id; about is how its headline names
	// the subject.
	id, about string
	items     []buildItem
}

// signal is one way items can share a subject.
type signal struct {
	// min is how many items must share a key; pairs prefers a pair of
	// words over one.
	min   int
	pairs bool
	keys  func(buildItem) []term
	topic func(shown string) topic
}

// takeTopics pulls out the groups of items that share a subject: a label,
// then a folder, then the words of their titles. An item a stronger signal
// took is not looked at again, so two signals that disagree never split or
// repeat an item.
func takeTopics(items []buildItem, repo string) (rest []buildItem, topics []topic) {
	rest = items
	if items[0].theme == ThemeRelease {
		return rest, nil
	}
	skip := map[string]bool{strings.ToLower(repo): true}
	signals := []signal{
		{min: minSignalItems, keys: func(it buildItem) []term { return it.labels },
			topic: func(shown string) topic { return topic{id: "label-" + shown, about: " labelled “" + shown + "”"} }},
		{min: minSignalItems, keys: func(it buildItem) []term { return it.folders },
			topic: func(shown string) topic { return topic{id: "folder-" + shown, about: " in " + shown + "/"} }},
		{min: minTopicItems, pairs: true, keys: func(it buildItem) []term { return terms(it.Title, skip) },
			topic: func(shown string) topic { return topic{id: shown, about: " about “" + shown + "”"} }},
	}
	for _, sig := range signals {
		for len(topics) < maxTopics && len(rest) >= sig.min {
			t, left, ok := takeTopic(rest, sig)
			if !ok {
				break
			}
			topics, rest = append(topics, t), left
		}
	}
	return rest, topics
}

// takeTopic finds the subject most of the items share by one signal, the one
// with the most finished work and then the first by name, and splits the
// items into that topic and the rest.
func takeTopic(items []buildItem, sig signal) (t topic, left []buildItem, ok bool) {
	count, weight, shown := map[string]int{}, map[string]float64{}, map[string]string{}
	has := make([]map[string]bool, len(items))
	for i, it := range items {
		has[i] = map[string]bool{}
		for _, t := range sig.keys(it) {
			if has[i][t.key] {
				continue
			}
			count[t.key]++
			if it.State == StateMerged {
				weight[t.key]++
			} else {
				weight[t.key] += openWeight
			}
			has[i][t.key] = true
			if cur := shown[t.key]; cur == "" || len(t.shown) > len(cur) || len(t.shown) == len(cur) && t.shown < cur {
				shown[t.key] = t.shown
			}
		}
	}
	best, score := "", 0.0
	for k, n := range count {
		if n < sig.min {
			continue
		}
		s := weight[k]
		if sig.pairs && strings.Contains(k, " ") {
			s *= pairWeight
		}
		if s > score || s == score && k < best {
			best, score = k, s
		}
	}
	if best == "" {
		return topic{}, items, false
	}
	t = sig.topic(shown[best])
	for i, it := range items {
		if has[i][best] {
			t.items = append(t.items, it)
		} else {
			left = append(left, it)
		}
	}
	return t, left, true
}

func storyOf(items []buildItem) (Story, themeWords) {
	w := themeOf(items[0].theme)
	s := Story{Theme: w.theme, Private: items[0].private, Items: make([]Item, 0, len(items))}
	for _, it := range items {
		s.Items = append(s.Items, it.Item)
		s.Counts.add(it.State)
		if !slices.Contains(s.Repos, it.Repo) {
			s.Repos = append(s.Repos, it.Repo)
		}
	}
	s.weight = w.weight * (float64(s.Counts.Merged) + openWeight*float64(s.Counts.Open+s.Counts.Reported))
	return s, w
}

func rolloutStory(items []buildItem) Story {
	s, w := storyOf(items)
	s.weight *= rolloutWeight
	s.ID = slug("many-" + w.theme + "-" + items[0].Title)
	have := map[string]bool{}
	for _, it := range items {
		if it.State == StateMerged {
			have[it.Repo] = true
		}
	}
	switch len(have) {
	case 0:
		s.Headline = fmt.Sprintf("%s: this is on its way to %d projects", items[0].Title, len(s.Repos))
	case len(s.Repos):
		s.Headline = fmt.Sprintf("%s: %d projects now have this", items[0].Title, len(s.Repos))
	default:
		s.Headline = fmt.Sprintf("%s: %d of %d projects now have this", items[0].Title, len(have), len(s.Repos))
	}
	s.Summary = fmt.Sprintf("%d projects get the same change. %s", len(s.Repos), progress(s.Counts, true))
	s.Why = why(w, s.Counts, "these projects")
	return s
}

// repoStory tells a group of one repository's items. id tells it apart from
// the repository's other stories of its kind; about names its subject in the
// headline ("" for none).
func repoStory(items []buildItem, repo, id, about string, more bool) Story {
	s, w := storyOf(items)
	s.ID = slug(repo + "-" + w.theme + "-" + id)
	n := s.Counts.Merged
	extra := ""
	if more {
		extra = "other "
		s.weight *= restWeight
		s.rest = true
	}
	switch {
	case len(items) == 1:
		s.Headline = repo + ": " + items[0].Title
	case n > 0:
		s.Headline = fmt.Sprintf("%s: %d %s%s%s", repo, n, extra, plural(n, w.one, w.many), about)
	case s.Counts.Open > 0:
		s.Headline = fmt.Sprintf("%s: %d %s%s on the way%s", repo, s.Counts.Open, extra, plural(s.Counts.Open, "change", "changes"), about)
	default:
		s.Headline = fmt.Sprintf("%s: %d %snew %s%s", repo, s.Counts.Reported, extra, plural(s.Counts.Reported, "report", "reports"), about)
	}
	s.Summary = progress(s.Counts, false)
	if len(items) > 1 {
		s.Summary += " " + quote(items)
	}
	s.Why = why(w, s.Counts, repo)
	return s
}

// progress says how far the work is, with its counts.
func progress(c Counts, rollout bool) string {
	var parts []string
	if c.Merged > 0 {
		if c.Total() == 1 {
			return "This change is finished and is now part of the project."
		}
		s := fmt.Sprintf("%d %s finished", c.Merged, plural(c.Merged, "change was", "changes were"))
		if rollout && c.Merged == c.Total() {
			s = "All of them are finished"
		}
		parts = append(parts, s)
	}
	if c.Open > 0 {
		if c.Total() == 1 {
			return "This change is written and is waiting to be checked and added to the project."
		}
		parts = append(parts, fmt.Sprintf("%d %s still being worked on", c.Open, plural(c.Open, "is", "are")))
	}
	if c.Reported > 0 {
		if c.Total() == 1 {
			return "Someone reported this and it is not solved yet."
		}
		parts = append(parts, fmt.Sprintf("%d %s reported and not solved yet", c.Reported, plural(c.Reported, "was", "were")))
	}
	return joinWords(parts) + "."
}

func why(w themeWords, c Counts, who string) string {
	s := strings.ReplaceAll(w.why, "%s", who)
	if c.Merged == 0 {
		return "This is not finished yet. " + s
	}
	return s
}

// quote names the first titles of a group, finished ones first.
func quote(items []buildItem) string {
	var titles []string
	for _, it := range items {
		if len(titles) < shownTitles && !slices.Contains(titles, "“"+it.Title+"”") {
			titles = append(titles, "“"+it.Title+"”")
		}
	}
	verb := "Among them: "
	if len(titles) == len(items) {
		verb = "They are "
	}
	return verb + joinWords(titles) + "."
}

func (e *Edition) frontPage() {
	if len(e.Stories) == 0 {
		return
	}
	fit := slices.DeleteFunc(slices.Clone(e.Stories), func(s Story) bool { return s.rest || s.Theme == ThemeRelease })
	if len(fit) == 0 {
		// A day of nothing but releases and rest has no story worth
		// opening the page with; the sections below still list them.
		return
	}
	e.Lead = fit[0].ID
	used := map[string]int{}
	for _, r := range fit[0].Repos {
		used[r]++
	}
	for _, s := range fit[1:] {
		if len(e.Highlights) == maxHighlights {
			return
		}
		if len(s.Repos) == 1 && used[s.Repos[0]] >= maxHighlightsPerRepo {
			continue
		}
		for _, r := range s.Repos {
			used[r]++
		}
		e.Highlights = append(e.Highlights, s.ID)
	}
}

// overview is the edition's headline and the sentences under it.
func overview(e Edition) (headline, text string) {
	busy := 0
	for _, r := range e.Repos {
		if r.Counts.Merged > 0 {
			busy++
		}
	}
	c := e.Counts
	if c.Merged == 0 {
		headline = "A quiet day: nothing was finished"
		if e.OnDemand {
			headline = "A quiet time: nothing was finished"
		}
	} else {
		headline = fmt.Sprintf("%d %s finished in %d %s", c.Merged, plural(c.Merged, "change", "changes"), busy, plural(busy, "project", "projects"))
	}
	byTheme := map[string]int{}
	for _, s := range e.Stories {
		byTheme[s.Theme] += s.Counts.Merged
	}
	var parts []string
	first := 0 // the count the sentence opens with
	for _, t := range themes {
		if n := byTheme[t.theme]; n > 0 && t.theme != ThemeOther {
			if len(parts) == 0 {
				first = n
			}
			parts = append(parts, fmt.Sprintf("%d %s", n, plural(n, t.one, t.many)))
		}
	}
	var out []string
	if len(parts) > 0 {
		out = append(out, "There "+plural(first, "was ", "were ")+joinWords(parts)+".")
	}
	switch {
	case e.Late && e.OnDemand:
		out = append(out, "This time ended a while ago. What was still open then was not recorded.")
	case e.Late:
		out = append(out, "This page was made after its own day. What was still open that day was not recorded.")
	case c.Open+c.Reported > 0:
		out = append(out, fmt.Sprintf("%d more %s being worked on, and %d new %s reported.",
			c.Open, plural(c.Open, "change is", "changes are"), c.Reported, plural(c.Reported, "issue was", "issues were")))
	}
	return headline, strings.Join(out, " ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func joinWords(parts []string) string {
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// maxSlug bounds a story id.
const maxSlug = 80

// slug is a stable id that is safe in a page address.
func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
		} else {
			dash = true
		}
		if b.Len() >= maxSlug {
			break
		}
	}
	return b.String()
}
