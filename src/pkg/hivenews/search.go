package hivenews

import (
	"fmt"
	"sort"
	"strings"
)

// SearchResult is one story that matched: enough to open the story in its
// edition (EditionDate + StoryID), plus the matched text for the results
// list (#28899).
type SearchResult struct {
	// EditionDate is the YYYY-MM-DD of the edition the story lives in.
	EditionDate string `json:"edition_date"`
	// StoryID anchors the story inside its edition.
	StoryID string `json:"story_id"`
	// Headline is the story's headline.
	Headline string `json:"headline"`
	// Snippet is the story's summary, the line the reader scans.
	Snippet string `json:"snippet"`
	// MatchedNames lists the story's item refs (repo#number) whose own
	// text matched a term, so the reader sees why the story hit. When only
	// the story's summary matched, it names the first item.
	MatchedNames []string `json:"matched_names,omitempty"`
}

// SearchFilter narrows search results to one project and/or one theme
// (#28978). An empty field narrows nothing. The filter is applied to each
// story before the query is, so the same query with the same filter always
// gives the same results.
type SearchFilter struct {
	// Project is a repository name such as "acme/hive"; a story is kept when
	// it is from that repository.
	Project string
	// Theme is a theme key such as "fix"; a story is kept when it has it.
	Theme string
}

func (f SearchFilter) matches(st *Story) bool {
	if f.Theme != "" && st.Theme != f.Theme {
		return false
	}
	if f.Project == "" {
		return true
	}
	for _, r := range st.Repos {
		if r == f.Project {
			return true
		}
	}
	for _, it := range st.Items {
		if it.Repo == f.Project {
			return true
		}
	}
	return false
}

// SearchChoice is one value a reader can narrow by.
type SearchChoice struct {
	// Value is what is passed back as the parameter.
	Value string `json:"value"`
	// Title is the words the reader sees.
	Title string `json:"title"`
}

// SearchChoices are the projects and themes that occur in the given
// editions, so only values that can match something are offered (#28978).
// Projects are sorted by name; themes follow the order the page shows them.
type SearchChoices struct {
	Projects []SearchChoice `json:"projects"`
	Themes   []SearchChoice `json:"themes"`
}

// ChoicesOf lists the projects and themes of the editions' stories.
func ChoicesOf(editions []Edition) SearchChoices {
	repos := map[string]bool{}
	seen := map[string]bool{}
	for i := range editions {
		for j := range editions[i].Stories {
			st := &editions[i].Stories[j]
			seen[st.Theme] = true
			for _, r := range st.Repos {
				repos[r] = true
			}
			for _, it := range st.Items {
				repos[it.Repo] = true
			}
		}
	}
	out := SearchChoices{Projects: []SearchChoice{}, Themes: []SearchChoice{}}
	for r := range repos {
		if r != "" {
			out.Projects = append(out.Projects, SearchChoice{Value: r, Title: r})
		}
	}
	sort.Slice(out.Projects, func(a, b int) bool { return out.Projects[a].Value < out.Projects[b].Value })
	for _, t := range themes {
		if seen[t.theme] {
			out.Themes = append(out.Themes, SearchChoice{Value: t.theme, Title: t.title})
		}
	}
	return out
}

// StoreChoices is ChoicesOf over every readable edition of the store.
func StoreChoices(store *Store) SearchChoices {
	if store == nil {
		return ChoicesOf(nil)
	}
	archive, err := store.Archive()
	if err != nil {
		return ChoicesOf(nil)
	}
	var all []Edition
	for _, line := range archive {
		if e, err := store.Get(line.Date); err == nil {
			all = append(all, e)
		}
	}
	return ChoicesOf(all)
}

// Search returns the stories of the given editions that match the query,
// newest edition first and in story order within an edition — the same
// input always gives the same results in the same order (#28899).
//
// The query is tokenised into lowercase alphanumeric runs (stopwords and
// single characters dropped, digit runs kept so "#28899" and "28899" both
// search). A story matches when every term appears somewhere in it:
// headline, summary, why-it-matters, or any item's title, repo or number.
// A query with no terms matches nothing. Editions must be passed newest
// first; SearchStore does that.
func Search(editions []Edition, query string, filter ...SearchFilter) []SearchResult {
	terms := searchTerms(query)
	if len(terms) == 0 {
		return nil
	}
	var f SearchFilter
	if len(filter) > 0 {
		f = filter[0]
	}
	var out []SearchResult
	for i := range editions {
		e := &editions[i]
		for j := range e.Stories {
			st := &e.Stories[j]
			if !f.matches(st) {
				continue
			}
			if res, ok := searchStory(st, terms); ok {
				res.EditionDate = e.Date
				out = append(out, res)
			}
		}
	}
	return out
}

// SearchStore searches every archived edition of the store, newest first,
// with the same matching rules as Search. An edition that cannot be read
// is skipped rather than failing the whole search: one damaged file must
// not blank the newspaper's memory.
func SearchStore(store *Store, query string, filter ...SearchFilter) []SearchResult {
	if store == nil {
		return nil
	}
	archive, err := store.Archive()
	if err != nil {
		return nil
	}
	var out []SearchResult
	for _, line := range archive {
		e, err := store.Get(line.Date)
		if err != nil {
			continue
		}
		out = append(out, Search([]Edition{e}, query, filter...)...)
	}
	return out
}

// searchStory reports whether every term matches the story somewhere, and
// the result row for it when so.
func searchStory(st *Story, terms []string) (SearchResult, bool) {
	res := SearchResult{StoryID: st.ID, Headline: st.Headline, Snippet: st.Summary}
	anyTerm := func(text string) bool {
		lower := strings.ToLower(text)
		for _, t := range terms {
			if strings.Contains(lower, t) {
				return true
			}
		}
		return false
	}
	allTerms := func(text string) bool {
		lower := strings.ToLower(text)
		for _, t := range terms {
			if !strings.Contains(lower, t) {
				return false
			}
		}
		return true
	}

	// The story matches when every term appears somewhere in it: its own
	// text (headline, summary, why-it-matters) or any item's. The pools are
	// joined before the check, so one term may sit in the summary and
	// another in an item's title.
	texts := make([]string, 0, len(st.Items)+3)
	texts = append(texts, st.Headline, st.Summary, st.Why)
	for _, it := range st.Items {
		texts = append(texts, itemSearchText(it))
	}
	if !allTerms(strings.Join(texts, "\n")) {
		return SearchResult{}, false
	}

	for _, it := range st.Items {
		if anyTerm(itemSearchText(it)) {
			res.MatchedNames = append(res.MatchedNames, fmt.Sprintf("%s#%d", it.Repo, it.Number))
		}
	}
	if len(res.MatchedNames) == 0 && len(st.Items) > 0 {
		// Only the story's own words matched; still name an item so the
		// row shows what the story is about.
		it := st.Items[0]
		res.MatchedNames = []string{fmt.Sprintf("%s#%d", it.Repo, it.Number)}
	}
	return res, true
}

// itemSearchText is the text of an item search matches on. The number is
// listed twice so both "42" and "#42" hit.
func itemSearchText(it Item) string {
	return strings.Join([]string{
		it.Title, it.Repo,
		fmt.Sprintf("#%d", it.Number), fmt.Sprintf("%d", it.Number),
	}, " ")
}

// searchStopwords are query words too common to search on: pronouns and
// the verbs that appear in nearly every title. They mirror the words the
// builder groups on, so a query names a topic the way a title does.
var searchStopwords = map[string]bool{
	"the": true, "and": true, "for": true, "with": true, "from": true,
	"into": true, "that": true, "this": true, "when": true, "not": true,
	"add": true, "adds": true, "added": true, "fix": true, "fixes": true,
	"fixed": true, "make": true, "makes": true, "remove": true,
	"removes": true, "update": true, "updates": true, "updated": true,
	"support": true, "use": true, "uses": true, "using": true,
	"hive": true, "repo": true, "repository": true,
	"pull": true, "request": true, "requests": true,
}

// searchTerms tokenises a query the way search matches: lowercase
// alphanumeric runs, stopwords and single characters dropped, digit runs
// of any length kept (min 2 for words, so "ci" searches but "a" does not).
func searchTerms(query string) []string {
	var out []string
	seen := map[string]bool{}
	for _, word := range strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	}) {
		if seen[word] {
			continue
		}
		if word[0] >= '0' && word[0] <= '9' {
			if len(word) >= 1 {
				seen[word] = true
				out = append(out, word)
			}
			continue
		}
		if len(word) >= 2 && !searchStopwords[word] {
			seen[word] = true
			out = append(out, word)
		}
	}
	return out
}
