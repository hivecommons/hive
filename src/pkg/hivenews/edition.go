// Package hivenews is Hive News (#28901): a daily newspaper of what
// happened across the projects the hive looks after. One edition is
// published per completed UTC day, stored as hive-news/YYYY/MM/DD.json on
// the data volume, and never changed after it is published; a later
// correction is a new story in a later edition.
//
// This package owns the edition model, the immutable store, the plain
// edition builder (slice 1: stories grouped by the words in their titles)
// and search over every archived edition (#28899). It deliberately knows
// nothing about the dashboard or any code host: the dashboard converts
// what it already holds (the merged ledger) into Item values, so no
// GitHub-only call is added anywhere (hard rule 1 of #28901).
package hivenews

import "time"

// SchemaVersion is the edition file format version. Editions written by
// older versions (missing fields) still load: encoding/json leaves absent
// fields at their zero value.
const SchemaVersion = 1

// Edition is one day's newspaper. The JSON file under hive-news/YYYY/MM/DD
// is the published artifact; once written it is never rewritten.
type Edition struct {
	Version int `json:"version"`
	// Date is the UTC day this edition covers, YYYY-MM-DD. The window is
	// [WindowStart, WindowEnd) in UTC.
	Date        string    `json:"date"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	// GeneratedAt is when the edition was built; GeneratedFrom is the
	// number of input items it was generated from. Every rendered page
	// says "Generated from N items at <time>" (#28901 rule 6).
	GeneratedAt   time.Time `json:"generated_at"`
	GeneratedFrom int       `json:"generated_from"`
	// OnDemand marks an edition built for a window a reader picked rather
	// than the daily paper. On-demand editions are never archived.
	OnDemand bool `json:"on_demand,omitempty"`
	// Sources records every repository the edition drew on and which of
	// them are private (#28901 rule 3, the same publicRepos() test the
	// "report this row" form uses). Customer records and meetings are not
	// a source at all.
	Sources []Source `json:"sources"`
	// Stories holds every story of the edition, in render order. Each
	// input item is in exactly one story.
	Stories []Story `json:"stories"`
	// Sections place stories on the page: one per theme ("New things you
	// can do", …) and one per repository, including repositories where
	// nothing happened. A story may appear in a theme section and its
	// repository's section; it is still one story.
	Sections []Section `json:"sections"`
}

// Source is one repository an edition drew on.
type Source struct {
	// Repo is owner/name.
	Repo string `json:"repo"`
	// Private is true when the repository is not in the hive's public repo
	// set, so its text must never leave the hive.
	Private bool `json:"private,omitempty"`
}

// Story is one grouped piece of news. Plain-text only: the summary cites
// the repo and number of every item it covers and counts, and nothing
// else counts as a fact (#28901).
type Story struct {
	// ID is the story's stable anchor inside its edition (story-1,
	// story-2, … in render order) so a search result can link straight to
	// the story in its edition.
	ID string `json:"id"`
	// Headline is the first item's title (single-item story) or names the
	// shared topic word of the group.
	Headline string `json:"headline"`
	// Summary is two or three plain sentences naming the items and counts.
	Summary string `json:"summary"`
	// WhyItMatters says what the kind of work is for. The plain builder
	// writes one fixed line per kind and claims nothing about results
	// (#28901: it works out no comparisons, so it makes none); the
	// model-written slice (#28898) may write a richer one.
	WhyItMatters string `json:"why_it_matters,omitempty"`
	// Items are the pull requests (and issues) the story covers, sorted by
	// repo then number.
	Items []Item `json:"items"`
}

// Item is one pull request or issue a story cites. URL is whatever the
// hive's own records carried (the merged ledger's webhook snapshots set
// it); it is empty rather than hand-built when no code host path is
// known, because Hive News adds no GitHub-only links (#28901 rule 1).
type Item struct {
	// Repo is owner/name; Number the item's number.
	Repo string `json:"repo"`
	// Kind is one of the ItemKind constants.
	Kind   string `json:"kind"`
	Number int    `json:"number"`
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
	// At is when the item merged (KindItemMerged) or was opened.
	At time.Time `json:"at"`
	// Author is the author's login and AuthorKind one of the AuthorKind
	// constants ("" unknown).
	Author     string `json:"author,omitempty"`
	AuthorKind string `json:"author_kind,omitempty"`
	// Issue is the issue the item was nested under, 0 when none.
	Issue int `json:"issue,omitempty"`
}

// ItemKind values.
const (
	// KindMerged is a pull request that reached merged.
	KindMerged = "merged"
	// KindOpenPR is a pull request still open.
	KindOpenPR = "open_pr"
	// KindIssue is an issue opened in the window.
	KindIssue = "issue"
)

// AuthorKind values, matching the merged ledger's author kinds.
const (
	AuthorAgent = "agent"
	AuthorBot   = "bot"
	AuthorHuman = "human"
)

// Section is one part of the page: a theme or a repository.
type Section struct {
	// ID anchors the section in the rendered page.
	ID string `json:"id"`
	// Kind is SectionTheme or SectionRepository.
	Kind string `json:"kind"`
	// Title is the section heading as read on the page.
	Title string `json:"title"`
	// StoryIDs references Edition.Stories by ID, in render order.
	StoryIDs []string `json:"story_ids"`
}

// Section kinds.
const (
	SectionTheme      = "theme"
	SectionRepository = "repository"
)

// Story returns the story with the given ID, or nil.
func (e *Edition) Story(id string) *Story {
	if e == nil {
		return nil
	}
	for i := range e.Stories {
		if e.Stories[i].ID == id {
			return &e.Stories[i]
		}
	}
	return nil
}

// StoryIDs returns the story IDs of every section of the given kind, in
// render order, deduplicated.
func (e *Edition) StoryIDs(kind string) []string {
	if e == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, sec := range e.Sections {
		if sec.Kind != kind {
			continue
		}
		for _, id := range sec.StoryIDs {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}
