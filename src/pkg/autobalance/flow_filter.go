package autobalance

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// The Flow card narrowed to a repository, a workflow, for whom the work is and
// who wrote it (hivecommons/hive#28911). What is on the board now is known at
// once. What goes back in time is known from when the long record began, and an
// hour it does not cover is nil, never 0 and never the number without the
// filter.

// The values of FlowFilter.For.
const (
	FlowForEndUser  = "end-user"
	FlowForInternal = "internal"
)

// flowViewHours is how far back the small charts reach.
const flowViewHours = 24

// FlowFilter is what the card is narrowed to. An empty field is "All".
type FlowFilter struct {
	Repo     string `json:"repo,omitempty"`
	Workflow string `json:"workflow,omitempty"`
	For      string `json:"for,omitempty"`
	Author   string `json:"author,omitempty"`
}

// Valid reports whether For and Author have a value that exists. The caller
// knows the repositories and the workflows.
func (f FlowFilter) Valid() bool {
	return slices.Contains([]string{"", FlowForEndUser, FlowForInternal}, f.For) &&
		slices.Contains([]string{"", FlowAuthorHive, FlowAuthorContributor}, f.Author)
}

// Match reports whether an item with these tags is shown.
func (f FlowFilter) Match(t FlowTags) bool {
	return (f.Repo == "" || strings.EqualFold(f.Repo, t.Repo)) &&
		(f.Workflow == "" || f.Workflow == t.Workflow) &&
		(f.For == "" || t.EndUser == (f.For == FlowForEndUser)) &&
		(f.Author == "" || f.Author == t.Author)
}

// repoOnly: every event names its repository, so nothing else is needed.
func (f FlowFilter) repoOnly() bool { return f.Workflow == "" && f.For == "" && f.Author == "" }

// FlowEvent is an issue that was opened or a change that was merged.
type FlowEvent struct {
	Key  string // as FlowItem.Key
	Repo string
	At   time.Time
}

// FlowViewHour is one clock hour of the stage chart; Counts is nil when the
// record has no reading in it.
type FlowViewHour struct {
	At     time.Time `json:"at"`
	Counts []int     `json:"counts"`
}

// FlowView is the card's numbers for one filter. A nil number is not known.
type FlowView struct {
	Open     int
	Working  int
	Produced *int // in the last hour
	Merged   *int
	// Untold is how many events of the last hour have no tags on record, so
	// they are in none of the filtered numbers.
	Untold int
	// Change is how many more items are open than an hour ago.
	Change *int
	// Stages has a count for each of the names given, Moving how many of them
	// the hive can move now.
	Stages, Moving []int
	// The rest is by clock hour, newest last.
	ProducedSeries, MergedSeries, OpenSeries, WorkingSeries []*int
	Arriving, Leaving                                       []*int
	Hours                                                   []FlowViewHour
	// Began is when the record's first line was written, zero without one.
	Began time.Time
}

// ViewFlow counts the board and the record for one filter. lines are oldest
// first, as FlowRecorder.Lines gives them.
func ViewFlow(f FlowFilter, items []FlowItem, lines []FlowLine, opened, merged []FlowEvent, stages []string, now time.Time) FlowView {
	now = now.UTC()
	first := now.Truncate(time.Hour).Add(-(flowViewHours - 1) * time.Hour)
	hourOf := func(at time.Time) int {
		if at.Before(first) || at.After(now.Add(time.Minute)) {
			return -1
		}
		return min(int(at.Sub(first)/time.Hour), flowViewHours-1)
	}
	series := func() []*int { return make([]*int, flowViewHours) }
	v := FlowView{Stages: make([]int, len(stages)), Moving: make([]int, len(stages)), ProducedSeries: series(), MergedSeries: series(), OpenSeries: series(), WorkingSeries: series(), Arriving: series(), Leaving: series()}
	for i := range flowViewHours {
		v.Hours = append(v.Hours, FlowViewHour{At: first.Add(time.Duration(i) * time.Hour)})
	}
	if len(lines) > 0 {
		v.Began = lines[0].At
	}

	tags := map[string]FlowTags{}
	in, out := flowMoves(lines)
	for _, line := range lines {
		if line.Key != "" && line.Kind != FlowLineOpened {
			tags[line.Key] = line.FlowTags
		}
		// A reading makes its hour known, for every filter.
		if h := hourOf(line.At); line.Kind == FlowLineRead && h >= 0 {
			if v.OpenSeries[h] == nil {
				v.OpenSeries[h], v.WorkingSeries[h], v.Arriving[h], v.Leaving[h] = new(int), new(int), new(int), new(int)
				v.Hours[h].Counts = make([]int, len(stages))
			}
			if !f.Match(line.FlowTags) || line.Count == 0 {
				continue
			}
			*v.OpenSeries[h] += line.Count
			if line.Working {
				*v.WorkingSeries[h] += line.Count
			}
			if n := slices.Index(stages, line.Stage); n >= 0 {
				v.Hours[h].Counts[n] += line.Count
			}
		}
	}
	for _, it := range items {
		tags[it.Key] = it.Tags
		if !f.Match(it.Tags) {
			continue
		}
		v.Open++
		if it.Working {
			v.Working++
		}
		if n := slices.Index(stages, it.Stage); n >= 0 {
			v.Stages[n]++
			if it.Working {
				v.Moving[n]++
			}
		}
	}

	hourAgo := now.Add(-time.Hour)
	covered := !v.Began.IsZero() && !v.Began.After(hourAgo)
	change := 0
	for _, side := range []struct {
		lines  []FlowLine
		series []*int
		sign   int
	}{{in, v.Arriving, 1}, {out, v.Leaving, -1}} {
		for _, line := range side.lines {
			if !f.Match(line.FlowTags) {
				continue
			}
			if h := hourOf(line.At); h >= 0 && side.series[h] != nil {
				*side.series[h]++
			}
			if line.At.After(hourAgo) {
				change += side.sign
			}
		}
	}
	// Two readings in a row, or something in between may have gone unseen.
	if covered && v.OpenSeries[flowViewHours-1] != nil && v.OpenSeries[flowViewHours-2] != nil {
		v.Change = &change
	}

	count := func(events []FlowEvent, series []*int) *int {
		last := 0
		for h := range series {
			// The event's own record goes back further than the tags do.
			if f.repoOnly() || !v.Began.IsZero() && !v.Began.After(v.Hours[h].At) {
				series[h] = new(int)
			}
		}
		for _, e := range events {
			t, told := tags[e.Key]
			if f.repoOnly() {
				t, told = FlowTags{Repo: e.Repo}, true
			}
			recent := e.At.After(hourAgo) && !e.At.After(now.Add(time.Minute))
			if !told {
				if recent && (f.Repo == "" || strings.EqualFold(f.Repo, e.Repo)) {
					v.Untold++
				}
				continue
			}
			if !f.Match(t) {
				continue
			}
			if recent {
				last++
			}
			if h := hourOf(e.At); h >= 0 && series[h] != nil {
				*series[h]++
			}
		}
		if !f.repoOnly() && !covered {
			return nil
		}
		return &last
	}
	v.Produced, v.Merged = count(opened, v.ProducedSeries), count(merged, v.MergedSeries)
	return v
}

// flowMoves are the arrivals and departures, each once: a crash between the
// record's two writes can note one again with a later time, and an item cannot
// come twice without leaving.
func flowMoves(lines []FlowLine) (in, out []FlowLine) {
	last := map[string]string{}
	for _, line := range lines {
		if line.Kind != FlowLineIn && line.Kind != FlowLineOut || last[line.Key] == line.Kind {
			continue
		}
		last[line.Key] = line.Kind
		if line.Kind == FlowLineIn {
			in = append(in, line)
		} else {
			out = append(out, line)
		}
	}
	return in, out
}

// FlowSayFiltered is what the sentence of a narrowed card is about.
const FlowSayFiltered = "filtered"

// SayFlowView is the sentence of a narrowed card: the stage that holds the most
// of what the hive can move. The targets are for the whole hive, so it says
// nothing about too much or too little.
func SayFlowView(v FlowView, stages []string) FlowSentence {
	most, counts := -1, make([]string, 0, len(stages))
	for i, name := range stages {
		n := v.Moving[i]
		if n == 0 {
			continue
		}
		counts = append(counts, fmt.Sprintf("%s %d", name, n))
		if most < 0 || n > v.Moving[most] {
			most = i
		}
	}
	out := FlowSentence{About: FlowSayFiltered, Line: "Nothing is in work here now.", Source: "No row here is one the hive can move now, from the activity monitor."}
	if most >= 0 {
		out.Line = fmt.Sprintf("%s holds the most: %d of %s in work.", stages[most], v.Moving[most], flowCount(v.Working, "item", "items"))
		out.Source = "Rows the hive can move now, from the activity monitor: " + strings.Join(counts, ", ") + "."
	}
	out.Source += " Targets and advice are for the whole hive, so they are not shown here."
	return out
}
