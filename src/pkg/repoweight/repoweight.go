// Package repoweight decides how much new work each repository gets
// (hivecommons/hive#28991).
//
// Compute is the ONE owner of that decision. The producers' focus, the
// repositories named in their prompt, the autoscaler's shared limit and the
// Flow panel all read its answer; none of them works out its own.
//
// The weight comes from one estimate: how many hours a new item would wait in
// the repository. The package reads no clock, no forge and no config, so every
// rule is testable on plain numbers.
package repoweight

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// The states of an answer and of one repository in it.
const (
	StateOff      = "off"
	StateLearning = "learning"
	StateOn       = "on"

	RepoMeasured    = "measured"
	RepoNotMeasured = "not_measured"
	RepoPaused      = "paused"
)

const (
	fullWeight     = 1.0
	minutesPerHour = 60.0
	// minAgedChanges is how many open changes make their median age worth
	// using: one old change says nothing about the repository.
	minAgedChanges = 5
	shareDecimals  = 3
	weightDecimals = 2
)

// Settings are governor.producer_repo_weighting, resolved.
type Settings struct {
	Enabled bool `json:"-"` // the answer's state says it
	// FreeHours is the wait up to which a repository has full weight, and
	// HeldHours the wait from which it is held back at HeldWeight.
	FreeHours  float64 `json:"free_hours"`
	HeldHours  float64 `json:"held_hours"`
	HeldWeight float64 `json:"held_weight"`
	// MinInFlight is the number of items below which a repository always has
	// room: a quiet one merges little because it has little to merge.
	MinInFlight int `json:"min_in_flight"`
}

// Stage is a duration somebody else learned, with what it rests on.
type Stage struct {
	Minutes float64
	Samples int
	Window  time.Duration
	Record  string
	AsOf    string
}

// Input is what is known about one repository.
type Input struct {
	Repo   string
	Paused bool
	// Unread means the board has no trustworthy count for the repository.
	Unread bool
	// OpenIssues is every open issue; InFlight the issues and changes the
	// hive may work on.
	OpenIssues, InFlight int
	// WorkableIssues are the issues in InFlight.
	WorkableIssues int
	Merged         int
	// ChangesOpenedAt is when each change in flight was opened.
	ChangesOpenedAt []time.Time
	// Checks and Review are nil when nobody measured them.
	Checks, Review *Stage
	// IssuesOpened is what was really opened, by anybody, in the last hour.
	IssuesOpened int
}

// Board is what the whole answer rests on.
type Board struct {
	Now          time.Time
	AsOf         string // when the board was read
	MergeWindow  time.Duration
	OpenedWindow time.Duration
	Repos        []Input
}

// FigureKeyMergesPerHour names the merge-rate figure in an Answer's inputs.
// The dashboard's Flow history reads the key back to keep one weighting
// reading per clock hour, so the literal must not drift between the packages.
const FigureKeyMergesPerHour = "merges_per_hour"

// Figure is one input as the API states it: the value, and its source.
type Figure struct {
	Key string `json:"key"`
	// Value is absent for a moment, which has At instead: an age would change
	// the answer every minute.
	Value         *float64 `json:"value,omitempty"`
	At            string   `json:"at,omitempty"`
	Unit          string   `json:"unit,omitempty"`
	Measure       string   `json:"measure"`
	WindowMinutes int      `json:"window_minutes,omitempty"`
	Samples       *int     `json:"samples,omitempty"`
	Record        string   `json:"record"`
	AsOf          string   `json:"as_of,omitempty"`
}

// Repo is one repository's weight and the reason for it.
type Repo struct {
	Repo  string `json:"repo"`
	State string `json:"state"`
	// Weight and Share are absent while the whole answer is still learning.
	Weight            *float64 `json:"weight,omitempty"`
	Share             *float64 `json:"share,omitempty"`
	HeldBack          bool     `json:"held_back"`
	Reason            string   `json:"reason"`
	IssuesOpened      int      `json:"issues_opened"`
	IssuesOpenedShare *float64 `json:"issues_opened_share,omitempty"`
	OpenIssues        int      `json:"open_issues"`
	// WorkableIssues leaves out what is held, blocked, parked or covered by
	// a change. The autoscaler throttles on these.
	WorkableIssues int      `json:"workable_issues"`
	Inputs         []Figure `json:"inputs"`
	weight         float64
}

// Comparison summarizes the saved hourly readings used to judge whether
// weighting is keeping the repositories with room moving.
type Comparison struct {
	From                  string  `json:"from"`
	Until                 string  `json:"until"`
	Hours                 int     `json:"hours"`
	Complete              bool    `json:"complete"`
	HeldBackMergesPerHour float64 `json:"held_back_merges_per_hour"`
	OtherMergesPerHour    float64 `json:"other_merges_per_hour"`
}

// Answer is GET /api/producers/repo-weights.
type Answer struct {
	State               string `json:"state"`
	Message             string `json:"message"`
	AsOf                string `json:"as_of,omitempty"`
	OpenedWindowMinutes int    `json:"opened_window_minutes"`
	IssuesOpened        int    `json:"issues_opened"`
	// Settings are the ones in force.
	Settings Settings `json:"settings"`
	Repos    []Repo   `json:"repos"`
	// Comparison is based on one saved reading per clock hour. It is complete
	// after a contiguous day is on record.
	Comparison *Comparison `json:"comparison,omitempty"`
}

// Applies reports whether producers follow the weights.
func (a Answer) Applies() bool { return a.State == StateOn }

// Compute weighs every repository.
func Compute(b Board, s Settings) Answer {
	a := Answer{Settings: s, AsOf: b.AsOf, OpenedWindowMinutes: int(b.OpenedWindow.Minutes()), Repos: make([]Repo, 0, len(b.Repos))}
	merged, total := 0, 0.0
	for _, in := range b.Repos {
		merged += in.Merged
		a.IssuesOpened += in.IssuesOpened
	}
	// A hive that merged nothing at all has no rate to weigh by: every
	// repository would look stuck.
	learned := merged > 0
	for _, in := range b.Repos {
		r := weigh(in, b, s)
		total += r.weight
		a.Repos = append(a.Repos, r)
	}
	for i := range a.Repos {
		r := &a.Repos[i]
		if a.IssuesOpened > 0 {
			r.IssuesOpenedShare = ptr(round(float64(r.IssuesOpened)/float64(a.IssuesOpened), shareDecimals))
		}
		if !learned {
			r.HeldBack = false
			if r.State == RepoMeasured {
				r.State = RepoNotMeasured
			}
			if r.State != RepoPaused {
				r.Reason = "Nothing to weigh by yet."
			}
			continue
		}
		r.Weight = ptr(round(r.weight, weightDecimals))
		r.Share = ptr(0.0)
		if total > 0 {
			r.Share = ptr(round(r.weight/total, shareDecimals))
		}
	}
	sort.SliceStable(a.Repos, func(i, j int) bool { return learned && a.Repos[i].weight > a.Repos[j].weight })
	switch {
	case !s.Enabled:
		a.State, a.Message = StateOff, "Weighting is off. Producers visit every repository in turn."
	case !learned:
		a.State, a.Message = StateLearning, "Nothing was merged in the time looked at, so there is nothing to weigh by yet. Producers visit every repository in turn."
	default:
		a.State, a.Message = StateOn, "Producers favour the repositories with room."
	}
	return a
}

// weigh applies the rule to one repository.
func weigh(in Input, b Board, s Settings) Repo {
	r := Repo{Repo: in.Repo, State: RepoMeasured, OpenIssues: in.OpenIssues, WorkableIssues: in.WorkableIssues, IssuesOpened: in.IssuesOpened, Inputs: figures(in, b), weight: fullWeight}
	items := count(in.InFlight, "item", "items") + " in flight"
	switch {
	case in.Paused:
		r.State, r.weight, r.Reason = RepoPaused, 0, "Paused in its own settings."
		return r
	case in.Unread:
		r.State, r.Reason, r.Inputs = RepoNotMeasured, "Not read yet, so it gets an equal part.", []Figure{}
		return r
	case in.InFlight < s.MinInFlight:
		r.Reason = "Has room: " + items + "."
		return r
	case in.Merged == 0:
		r.weight, r.HeldBack = s.HeldWeight, true
		r.Reason = fmt.Sprintf("Held back: %s and nothing merged in the last %s.", items, count(int(b.MergeWindow.Hours()), "hour", "hours"))
		return r
	}
	rate := float64(in.Merged) / b.MergeWindow.Hours()
	wait := float64(in.InFlight) / rate
	why := fmt.Sprintf("%s, about %s of work at %s merged an hour", items, hours(wait), number(rate))
	for _, st := range []struct {
		stage *Stage
		say   string
	}{{in.Checks, "checks take"}, {in.Review, "review takes"}} {
		if st.stage != nil {
			wait += st.stage.Minutes / minutesPerHour
			why += fmt.Sprintf("; %s %s minutes", st.say, number(math.Round(st.stage.Minutes)))
		}
	}
	// Whole hours, so the answer does not change with every minute.
	if at, ok := medianOpened(in.ChangesOpenedAt); ok {
		if age := math.Floor(b.Now.Sub(at).Hours()); age > wait {
			wait = age
			why += "; half of the open changes are older than " + hours(age)
		}
	}
	switch {
	case wait >= s.HeldHours:
		r.weight, r.HeldBack, r.Reason = s.HeldWeight, true, "Held back: "+why+"."
	case wait > s.FreeHours:
		left := (s.HeldHours - wait) / (s.HeldHours - s.FreeHours)
		r.weight = s.HeldWeight + (fullWeight-s.HeldWeight)*left
		r.Reason = "Gets less: " + why + "."
	default:
		r.Reason = "Has room: " + why + "."
	}
	return r
}

const (
	recordBoard  = "the hive's board"
	recordMerges = "the hive's merge record"
)

// figures states every known input with its source. An unknown one is left out.
func figures(in Input, b Board) []Figure {
	window := int(b.MergeWindow.Minutes())
	out := []Figure{
		{Key: "in_flight", Value: ptr(float64(in.InFlight)), Unit: "items", Measure: "open issues and changes the hive may work on", Record: recordBoard, AsOf: b.AsOf},
		{Key: FigureKeyMergesPerHour, Value: ptr(round(float64(in.Merged)/b.MergeWindow.Hours(), weightDecimals)), Unit: "per hour", Measure: "changes merged", WindowMinutes: window, Samples: ptr(in.Merged), Record: recordMerges, AsOf: b.AsOf},
	}
	for _, st := range []struct {
		key, measure string
		stage        *Stage
	}{
		{"checks_minutes", "median time a merged change spent in checks", in.Checks},
		{"review_minutes", "median wait for a review plus median time in review", in.Review},
	} {
		if st.stage != nil {
			out = append(out, Figure{Key: st.key, Value: ptr(st.stage.Minutes), Unit: "minutes", Measure: st.measure,
				WindowMinutes: int(st.stage.Window.Minutes()), Samples: ptr(st.stage.Samples), Record: st.stage.Record, AsOf: st.stage.AsOf})
		}
	}
	if at, ok := medianOpened(in.ChangesOpenedAt); ok {
		out = append(out, Figure{Key: "changes_opened_at", At: at.UTC().Format(time.RFC3339), Measure: "median time the open changes were opened",
			Samples: ptr(len(in.ChangesOpenedAt)), Record: recordBoard, AsOf: b.AsOf})
	}
	return out
}

// medianOpened is when the middle one of the open changes was opened.
func medianOpened(at []time.Time) (time.Time, bool) {
	if len(at) < minAgedChanges {
		return time.Time{}, false
	}
	sorted := append([]time.Time(nil), at...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Before(sorted[j]) })
	return sorted[len(sorted)/2], true
}

// Turn is what one producer turn is told: where to work, and which
// repositories its prompt names.
type Turn struct {
	// FocusOrder holds one repository per pass of the turn, drawn by weight.
	// The same one may come up twice.
	FocusOrder []string `json:"focus_order"`
	// Repos are the repositories the prompt names.
	Repos []string `json:"repos"`
}

// TurnFor draws a turn among the worker's own repositories, or nil when the
// weights do not apply and the worker rotates by itself. A repository the hive
// does not know keeps full weight. seed makes the draw repeatable. fullList is
// for a role that must see every repository: only its focus moves.
func (a Answer) TurnFor(worker []string, seed string, passes int, fullList bool) *Turn {
	if !a.Applies() || len(worker) == 0 || passes < 1 {
		return nil
	}
	known := make(map[string]Repo, len(a.Repos))
	for _, r := range a.Repos {
		known[strings.ToLower(r.Repo)] = r
	}
	weights := make([]float64, len(worker))
	total := 0.0
	t := &Turn{}
	for i, name := range worker {
		weights[i] = fullWeight
		r, ok := known[strings.ToLower(name)]
		if ok {
			weights[i] = r.weight
		}
		total += weights[i]
		if fullList || !ok || (!r.HeldBack && r.State != RepoPaused) {
			t.Repos = append(t.Repos, name)
		}
	}
	if total <= 0 {
		return nil
	}
	if len(t.Repos) == 0 {
		// Every repository is held back: there is none to favour.
		t.Repos = append([]string(nil), worker...)
	}
	for pass := range passes {
		at := draw(fmt.Sprintf("%s|%d", seed, pass)) * total
		pick := ""
		for i, w := range weights {
			if w <= 0 {
				continue
			}
			pick = worker[i]
			if at < w {
				break
			}
			at -= w
		}
		t.FocusOrder = append(t.FocusOrder, pick)
	}
	return t
}

// draw maps a seed evenly onto [0, 1).
func draw(seed string) float64 {
	sum := sha256.Sum256([]byte(seed))
	const mantissaBits = 53
	return float64(binary.BigEndian.Uint64(sum[:8])>>(64-mantissaBits)) / (1 << mantissaBits)
}

func ptr[T any](v T) *T { return &v }

func round(v float64, decimals int) float64 {
	p := math.Pow10(decimals)
	return math.Round(v*p) / p
}

func number(v float64) string {
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0")
}

func hours(v float64) string {
	if h := int(math.Round(v)); h >= 1 {
		return count(h, "hour", "hours")
	}
	return "less than an hour"
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
