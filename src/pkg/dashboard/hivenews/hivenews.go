// Package hivenews builds and keeps Hive News, the dashboard's daily
// newspaper of what happened across the projects the hive looks after
// (hivecommons/hive#28901, slice 1).
//
// An edition covers one 24 hour period — the UTC calendar day named in its
// path — and is built only from the hive's own records: the merge ledger on
// the data volume (what was merged, any code host) and the activity
// monitor's list (what is still open). It makes no code-host call of its
// own, so it works the same on every forge the hive supports.
//
// Slice 1 ships the plain edition builder: stories are grouped lists with
// counts, written from templates that may not add facts. A story cites the
// repository and number of every item it covers and says how many were
// merged and how many are still open; nothing else counts as a fact. Later
// slices (#28898) may let the hive's model write the words, with this plain
// version as the fallback when no model is available.
//
// Published editions are immutable: the store writes each day's file once
// (hive-news/YYYY/MM/DD.json under the hive's data volume) and never
// overwrites it. A later correction is a new story in a later edition.
package hivenews

import (
	"strings"
	"time"
)

// Kinds of work a story can group. The slugs are stable identifiers in the
// edition JSON and the store; the titles are the section headings a reader
// sees. Order is the section order on the page.
const (
	KindFeature  = "feature"
	KindFix      = "fix"
	KindSecurity = "security"
	KindDocs     = "docs"
	KindUpkeep   = "upkeep"
)

// KindOrder is the display order of the theme sections.
var KindOrder = []string{KindFeature, KindFix, KindSecurity, KindDocs, KindUpkeep}

// KindTitles are the plain section headings, one per kind.
var KindTitles = map[string]string{
	KindFeature:  "New things you can do",
	KindFix:      "Problems fixed",
	KindSecurity: "Safer",
	KindDocs:     "Guides and docs",
	KindUpkeep:   "Upkeep",
}

// noun is one countable name with a singular and a plural form.
type noun struct {
	singular string
	plural   string
}

func (n noun) choose(count int) string {
	if count == 1 {
		return n.singular
	}
	return n.plural
}

// kindNouns names a group of items of one kind in a headline
// ("3 fixes merged in owner/repo").
var kindNouns = map[string]noun{
	KindFeature:  {singular: "new feature", plural: "new features"},
	KindFix:      {singular: "fix", plural: "fixes"},
	KindSecurity: {singular: "security fix", plural: "security fixes"},
	KindDocs:     {singular: "documentation change", plural: "documentation changes"},
	KindUpkeep:   {singular: "upkeep change", plural: "upkeep changes"},
}

// kindReportNouns names a group of newly reported issues of one kind
// ("3 new problems reported in owner/repo").
var kindReportNouns = map[string]noun{
	KindFeature:  {singular: "feature request", plural: "feature requests"},
	KindFix:      {singular: "problem", plural: "problems"},
	KindSecurity: {singular: "security report", plural: "security reports"},
	KindDocs:     {singular: "documentation request", plural: "documentation requests"},
	KindUpkeep:   {singular: "upkeep report", plural: "upkeep reports"},
}

// kindWhyDone / kindWhyOpen are the "why it matters" lines. They say what
// this kind of work does for the project, in general terms only: they name
// no item, number or result, so a plain story never asserts a fact outside
// its group.
var kindWhyDone = map[string]string{
	KindFeature:  "People who use this project can now do something they could not do before.",
	KindFix:      "Problems like these are closed for everyone who uses this project.",
	KindSecurity: "This project is harder to break or misuse after this work.",
	KindDocs:     "This project is easier to understand and use after this work.",
	KindUpkeep:   "Work like this keeps the project healthy as it grows.",
}

var kindWhyOpen = map[string]string{
	KindFeature:  "When this work merges, people who use this project will be able to do something new.",
	KindFix:      "When this work merges, problems like these will be closed for everyone.",
	KindSecurity: "When this work merges, this project will be harder to break or misuse.",
	KindDocs:     "When this work merges, this project will be easier to understand and use.",
	KindUpkeep:   "Work like this keeps the project healthy as it grows.",
}

// titleKindEmoji maps the leading PR-title emoji this repository family
// uses (the PR title convention: ✨ feature, 🐛 fix, 🔒 security, 📖 docs,
// 🌱 chore) onto a kind of work.
var titleKindEmoji = map[string]string{
	"✨": KindFeature,
	"🐛": KindFix,
	"🔒": KindSecurity,
	"📖": KindDocs,
	"🌱": KindUpkeep,
}

// labelKindWords maps label words onto a kind of work. Checked after the
// title emoji, on the labels the record carries.
var labelKindWords = map[string]string{
	"feature":       KindFeature,
	"enhancement":   KindFeature,
	"bug":           KindFix,
	"fix":           KindFix,
	"security":      KindSecurity,
	"vulnerability": KindSecurity,
	"cve":           KindSecurity,
	"documentation": KindDocs,
	"docs":          KindDocs,
	"chore":         KindUpkeep,
	"dependencies":  KindUpkeep,
	"dependency":    KindUpkeep,
}

// Classify sorts one item into a kind of work from what the record alone
// carries: the title's leading emoji, then the labels' words, then the
// item's own kind (a pull request with no marker is routine upkeep; a
// reported issue is a problem until its labels say otherwise). Slice 3
// (#28897) strengthens this with linked-issue and changed-folder signals.
func Classify(isPR bool, title string, labels []string) string {
	for emoji, kind := range titleKindEmoji {
		if strings.HasPrefix(strings.TrimSpace(title), emoji) {
			return kind
		}
	}
	for _, label := range labels {
		kind, ok := labelKindWords[strings.ToLower(strings.TrimSpace(label))]
		if ok {
			return kind
		}
	}
	if isPR {
		return KindUpkeep
	}
	return KindFix
}

// MergedEntry is one merged pull request inside the window, as the merge
// record on the data volume knows it (merged_ledger.go).
type MergedEntry struct {
	Repo     string
	Number   int
	Title    string
	URL      string
	MergedAt time.Time
}

// OpenItem is one open pull request or issue, as the activity monitor's
// list knows it (/api/stage-tracker). CreatedAt is zero when unknown.
type OpenItem struct {
	Repo      string
	Number    int
	Kind      string // "pr" or "issue"
	Title     string
	URL       string
	Labels    []string
	CreatedAt time.Time
}

// Repo is one repository the hive manages.
type Repo struct {
	Name    string
	Private bool
}

// Sources is how the dashboard hands the hive's own records to this
// package: function fields, so the wiring in the dashboard package stays a
// handful of closures and adds nothing to the Server type. Every function
// must be safe to call from any goroutine.
type Sources struct {
	// MergedSince lists the pull requests merged inside [since, now],
	// newest first, from the merge record.
	MergedSince func(since, now time.Time) []MergedEntry
	// OpenItems lists every open pull request and issue the activity
	// monitor tracks. ok is false while the monitor has no list.
	OpenItems func() (items []OpenItem, ok bool)
	// Repos lists every repository the hive manages.
	Repos func() []Repo
	// IsPublic reports whether a repository is public, using the same test
	// as the "report this row" form (publicRepos(), hivecommons/hive#28805).
	IsPublic func(repo string) bool
	// Now is the clock; tests pin it.
	Now func() time.Time
}

// ItemRef is the citation a story carries for every item it covers: the
// repository and the number, plus what the record knew. State is "merged"
// or "open".
type ItemRef struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Kind   string `json:"kind"` // "pr" or "issue"
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
	State  string `json:"state"`
}

// Story is one group of work turned into a newspaper story. Merged, Open
// and IssuesOpened are the counts every story must cite; Items links every
// issue and pull request the story covers.
type Story struct {
	ID           string    `json:"id"`
	Repo         string    `json:"repo"`
	Kind         string    `json:"kind"`
	Headline     string    `json:"headline"`
	Summary      string    `json:"summary"`
	WhyItMatters string    `json:"why_it_matters"`
	Items        []ItemRef `json:"items"`
	Merged       int       `json:"merged"`
	Open         int       `json:"open"`
	IssuesOpened int       `json:"issues_opened"`
}

// Section is one theme section of the front page: a kind of work and the
// stories grouped under it, biggest first.
type Section struct {
	Slug    string   `json:"slug"`
	Title   string   `json:"title"`
	Stories []string `json:"stories"`
}

// RepoCoverage is the per-repository section: what happened in one
// repository during the window, and which stories cover it. Every managed
// repository is named, also the ones where nothing happened (Quiet).
type RepoCoverage struct {
	Repo         string   `json:"repo"`
	Private      bool     `json:"private"`
	Managed      bool     `json:"managed"`
	Merged       int      `json:"merged"`
	OpenPRs      int      `json:"open_prs"`
	OpenIssues   int      `json:"open_issues"`
	IssuesOpened int      `json:"issues_opened"`
	Stories      []string `json:"stories,omitempty"`
	Quiet        bool     `json:"quiet,omitempty"`
}

// Edition is one day's newspaper. Live is today's front page, built on
// request and not yet in the archive; Late marks an edition published after
// its day from the merge record alone, so it leaves out "still being worked
// on" (nobody recorded that at the time). GeneratedFrom is the item count
// behind the "Generated from N items at <time>" line.
type Edition struct {
	Version       int            `json:"version"`
	Date          string         `json:"date"` // YYYY-MM-DD, the UTC day covered
	GeneratedAt   time.Time      `json:"generated_at"`
	WindowStart   time.Time      `json:"window_start"`
	WindowEnd     time.Time      `json:"window_end"`
	GeneratedFrom int            `json:"generated_from"`
	Live          bool           `json:"live,omitempty"`
	Late          bool           `json:"late,omitempty"`
	Lead          string         `json:"lead,omitempty"`
	Highlights    []string       `json:"highlights,omitempty"`
	Sections      []Section      `json:"sections"`
	Repos         []RepoCoverage `json:"repos"`
	Stories       []Story        `json:"stories"`
}

// EditionVersion is the on-disk format version.
const EditionVersion = 1
