package hivenews

import (
	"fmt"
	"sort"
	"strings"
)

// SearchResult is one story that matched: enough to open the story in its
// edition (EditionDate + StoryID), plus the matched text for the results
// list.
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

// Search returns the stories of the given editions that match the query,
// newest edition first and in story order within an edition — the same
// input always gives the same results in the same order (#28899).
//
// The query is tokenised into lowercase alphanumeric runs (stopwords and
// single characters dropped, digit runs kept so "#28899" and "28899" both
// search). A story matches when every term appears somewhere in it:
// headline, summary, why-it-matters, or any item's title, repo, author or
// number. A query with no terms matches nothing. Editions must be passed
// newest first; SortEditionsNewest does that.
func Search(editions []*Edition, query string) []SearchResult {
	terms := searchTerms(query)
	if len(terms) == 0 {
		return nil
	}
	var out []SearchResult
	for _, e := range editions {
		if e == nil {
			continue
		}
		for i := range e.Stories {
			st := &e.Stories[i]
			if res, ok := searchStory(st, terms); ok {
				res.EditionDate = e.Date
				out = append(out, res)
			}
		}
	}
	return out
}

// SearchStore searches every archived edition of the store, newest first,
// with the same matching rules as Search. Unreadable editions are skipped
// rather than failing the whole search: one corrupt file must not blank
// the newspaper's memory.
func SearchStore(store *Store, query string) []SearchResult {
	if store == nil {
		return nil
	}
	var editions []*Edition
	for _, date := range store.List() {
		e, err := store.Load(date)
		if err != nil {
			continue
		}
		editions = append(editions, e)
	}
	return Search(editions, query)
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
	texts = append(texts, st.Headline, st.Summary, st.WhyItMatters)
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
		it.Title, it.Repo, it.Author,
		fmt.Sprintf("#%d", it.Number), fmt.Sprintf("%d", it.Number),
	}, " ")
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
		if len(word) >= 2 && !storyStopwords[word] {
			seen[word] = true
			out = append(out, word)
		}
	}
	return out
}

// SortEditionsNewest orders editions by date, newest first, in place.
func SortEditionsNewest(editions []*Edition) {
	sort.SliceStable(editions, func(i, j int) bool {
		return editions[i].Date > editions[j].Date
	})
}
