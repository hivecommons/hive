// Package hivenews builds and keeps the hive's daily newspaper
// (hivecommons/hive#28901): one edition per 24 hour period that groups what
// was merged, what is still open and what was reported into stories a person
// can read in a minute.
//
// Build is deterministic: it calls no model and no code host, and every
// number and title in an edition comes from the items it was given. The
// package knows nothing about where those items come from, so any forge the
// hive supports feeds it the same way.
package hivenews

import (
	"time"
)

// SchemaVersion is the version written into every stored edition.
const SchemaVersion = 1

// DateLayout is the form of an edition's date.
const DateLayout = "2006-01-02"

// Item states.
const (
	// StateMerged is a pull request merged inside the window.
	StateMerged = "merged"
	// StateOpen is a pull request that is open and was active in the window.
	StateOpen = "open"
	// StateReported is an issue opened inside the window that is still open.
	StateReported = "reported"
)

// Item is one issue or pull request, as the caller's records describe it.
type Item struct {
	Repo   string    `json:"repo"`
	Number int       `json:"number"`
	Title  string    `json:"title"`
	URL    string    `json:"url,omitempty"`
	State  string    `json:"state"`
	At     time.Time `json:"at"`
	// Labels help to tell the kind of work and group it. Issues are the
	// issues in the item's repository it is linked to; a reported issue is
	// also linked to itself. Folders are the top folders a pull request
	// changed (TopFolders), empty when the forge could not list its files.
	// None of them is stored, so an edition's shape does not change.
	Labels  []string `json:"-"`
	Issues  []int    `json:"-"`
	Folders []string `json:"-"`
}

// Repo is one repository the hive manages.
type Repo struct {
	Name string
	// Private is true unless the repository is known to be public.
	Private bool
}

// Input is everything an edition is made from.
type Input struct {
	// Date is the edition's date (DateLayout), the day it is published.
	Date string
	// Start and End bound the window: Start is in it, End is not.
	Start, End time.Time
	// Now is when the edition is generated.
	Now time.Time
	// Repos are the repositories the hive manages, quiet ones included. A
	// repository that only appears on an item is added as private.
	Repos []Repo
	Items []Item
	// Late marks an edition published after its day, for a period the hive
	// was not running. What was open then was not recorded, so the page says
	// it is missing instead of showing none.
	Late bool
	// OnDemand marks an edition made for a window a reader picked. It is
	// shown to that reader and never stored.
	OnDemand bool
}

// Counts are the figures an edition, a story or a repository states.
type Counts struct {
	Merged   int `json:"merged"`
	Open     int `json:"open"`
	Reported int `json:"reported"`
}

func (c *Counts) add(state string) {
	switch state {
	case StateMerged:
		c.Merged++
	case StateOpen:
		c.Open++
	case StateReported:
		c.Reported++
	}
}

// Total is how many items the counts cover.
func (c Counts) Total() int { return c.Merged + c.Open + c.Reported }

// Story is one group of items with words around it.
type Story struct {
	ID       string `json:"id"`
	Theme    string `json:"theme"`
	Headline string `json:"headline"`
	Summary  string `json:"summary"`
	Why      string `json:"why"`
	// Repos are the repositories the items are from. Private is true when
	// they are private: a story never mixes private and public ones.
	Repos   []string `json:"repos"`
	Private bool     `json:"private,omitempty"`
	Counts  Counts   `json:"counts"`
	Items   []Item   `json:"items"`
	// Photo is a real picture from the work, copied with the edition. When
	// it is nil, or cannot be shown, the drawn picture stands.
	Photo *Photo `json:"photo,omitempty"`
	// Comparison is the measurement behind a story that says something got
	// better or worse. The plain builder makes no comparison and leaves it nil.
	Comparison *Comparison `json:"comparison,omitempty"`
	// WrittenBy is "model" when the story's words were written by the hive's
	// model; empty for the plain words Build makes.
	WrittenBy string `json:"written_by,omitempty"`

	// weight ranks stories; rest marks a "more of the same" story, which
	// cannot open the page: it only makes sense after the ones before it.
	weight float64
	rest   bool
}

// ThemeSection lists the stories of one kind of work.
type ThemeSection struct {
	Theme   string   `json:"theme"`
	Title   string   `json:"title"`
	Stories []string `json:"stories"`
}

// RepoSection is one repository, with the stories it appears in.
type RepoSection struct {
	Repo    string   `json:"repo"`
	Private bool     `json:"private,omitempty"`
	Counts  Counts   `json:"counts"`
	Stories []string `json:"stories"`
}

// Edition is one published newspaper. It is not changed after it is stored.
type Edition struct {
	Version     int       `json:"version"`
	Date        string    `json:"date"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	GeneratedAt time.Time `json:"generated_at"`
	// GeneratedFrom is how many items the edition was made from.
	GeneratedFrom int    `json:"generated_from"`
	Late          bool   `json:"late,omitempty"`
	OnDemand      bool   `json:"on_demand,omitempty"`
	Headline      string `json:"headline"`
	Overview      string `json:"overview"`
	Counts        Counts `json:"counts"`
	// Lead and Highlights are story ids: the front page.
	Lead       string         `json:"lead,omitempty"`
	Highlights []string       `json:"highlights"`
	Themes     []ThemeSection `json:"themes"`
	// Repos records every repository the edition drew on and whether it is
	// private. HasPrivate is true when any story holds private text, so
	// nothing that shares an edition has to work it out again.
	Repos      []RepoSection `json:"repos"`
	HasPrivate bool          `json:"has_private"`
	Stories    []Story       `json:"stories"`
	// Art is drawn when the edition is served (Illustrate). It is never stored.
	Art *Art `json:"art,omitempty"`
}

// Summary is an edition's line in the archive.
type Summary struct {
	Date     string `json:"date"`
	Headline string `json:"headline"`
	Counts   Counts `json:"counts"`
	Late     bool   `json:"late,omitempty"`
}

// Summary folds the edition into the one line the archive lists it under.
func (e Edition) Summary() Summary {
	return Summary{Date: e.Date, Headline: e.Headline, Counts: e.Counts, Late: e.Late}
}
