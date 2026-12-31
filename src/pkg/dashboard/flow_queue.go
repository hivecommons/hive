package dashboard

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// Whether the open work grows or shrinks, for the Flow panel
// (hivecommons/hive#28887): what comes in and what leaves per hour, and how
// many rows stand at each stage.
//
// Both sides are read from one thing, the set of open items on the board: an
// item that was not in it before came in (opened or reopened), one that is gone
// left (merged or closed). So they always add up to the change in the open
// count, on any forge. An item that comes and goes between two readings is not
// seen. The set is kept in the flow history's file, so a restart loses nothing.
// Nothing is filled in for the time before the first reading, or for a gap.

// flowQueueGapMax is the longest silence after which what came and went can
// still be dated. After a longer one the hour is not known.
const flowQueueGapMax = 3 * flowMovingSampleInterval

// flowQueueHourSlack is how much older than an hour the reading compared with
// may be for "in the last hour" to be true.
const flowQueueHourSlack = 2 * flowMovingSampleInterval

// flowStageNames are the stages of the bands, in the order the activity monitor
// has its columns.
var flowStageNames = []string{simpleStageOpen, simpleStageActionable, simpleStageClaimed, simpleStagePR, simpleStageCI, simpleStageReview, simpleStageMerge}

// flowOpenSet is the open items at the last reading, and what came and went
// since the last sample.
type flowOpenSet struct {
	At   time.Time `json:"at"`
	Open []string  `json:"open"` // sorted
	In   int       `json:"in"`
	Out  int       `json:"out"`
	// Unknown is set when In and Out do not cover the time since the last
	// sample: the first reading ever, or a gap.
	Unknown bool `json:"unknown,omitempty"`
}

// take returns what came and went since the last call; nil when not known.
func (q *flowOpenSet) take() (in, out *int) {
	if q == nil {
		return nil, nil
	}
	if !q.Unknown {
		cameIn, left := q.In, q.Out
		in, out = &cameIn, &left
	}
	q.In, q.Out, q.Unknown = 0, 0, false
	return in, out
}

// NoteOpen compares the open items with the last reading. Give it a complete
// board only: a repository that could not be read would look closed.
func (h *flowHistory) NoteOpen(keys []string, now time.Time) {
	keys = slices.Clone(keys)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	h.mu.Lock()
	defer h.mu.Unlock()
	last := h.queue
	if last == nil || now.Sub(last.At) > flowQueueGapMax || now.Before(last.At) {
		h.queue = &flowOpenSet{At: now.UTC(), Open: keys, Unknown: true}
		return
	}
	next := &flowOpenSet{At: now.UTC(), Open: keys, In: last.In, Out: last.Out, Unknown: last.Unknown}
	for _, k := range keys {
		if _, found := slices.BinarySearch(last.Open, k); !found {
			next.In++
		}
	}
	for _, k := range last.Open {
		if _, found := slices.BinarySearch(keys, k); !found {
			next.Out++
		}
	}
	h.queue = next
}

// flowOpenKeys names every item the open counts count.
func flowOpenKeys(items []StageTrackerItem) []string {
	keys := make([]string, 0, len(items))
	for _, it := range items {
		keys = append(keys, strings.ToLower(it.Repo)+"/"+it.Kind+"#"+strconv.Itoa(it.Number))
	}
	return keys
}

// flowStageCounts counts the activity monitor's rows by its own column.
func flowStageCounts(items []StageTrackerItem) map[string]int {
	counts := map[string]int{}
	for _, i := range stageTrackerRowIndices(items) {
		if row := items[i].Simple; row != nil && slices.Contains(flowStageNames, row.Stage) {
			counts[row.Stage]++
		}
	}
	return counts
}

// FlowQueue is flow.control.queue on /api/stage-tracker. A null is an hour the
// hive did not record, never a 0.
type FlowQueue struct {
	// Change is how many more items are open than an hour ago; absent when no
	// reading is that old, or the board now is not a complete, current one.
	Change *int `json:"change,omitempty"`
	// Arriving and Leaving are items per clock hour of Hours, newest last.
	Arriving []*int `json:"arriving"`
	Leaving  []*int `json:"leaving"`
	// Stages names the bands, Hours has their counts.
	Stages []string        `json:"stages"`
	Hours  []FlowQueueHour `json:"hours"`
}

// FlowQueueHour is the last reading in one clock hour.
type FlowQueueHour struct {
	At     time.Time `json:"at"`
	Counts []int     `json:"counts"` // null when nothing was recorded
}

// flowBoardOpen is the open count of a complete, current board, nil otherwise:
// what a partial scan lacks would read as items that left.
func flowBoardOpen(resp *StageTrackerResponse) *int {
	if resp.OpenCountsStaleReason != "" || !resp.freshness.restoredAt.IsZero() {
		return nil
	}
	open := resp.OpenIssues + resp.OpenPRs
	return &open
}

// flowQueue draws the samples, oldest first, up to now. open is
// flowBoardOpen: without one no change is said.
func flowQueue(samples []flowMovingSample, open *int, now time.Time) FlowQueue {
	q := FlowQueue{Arriving: make([]*int, hourlySeriesBuckets), Leaving: make([]*int, hourlySeriesBuckets), Stages: flowStageNames}
	// Clock hours, so an hour keeps its name while the page is open.
	first := now.UTC().Truncate(time.Hour).Add(-(hourlySeriesBuckets - 1) * time.Hour)
	for i := range hourlySeriesBuckets {
		q.Hours = append(q.Hours, FlowQueueHour{At: first.Add(time.Duration(i) * time.Hour)})
	}
	add := func(to []*int, hour int, n int) {
		if to[hour] == nil {
			to[hour] = new(int)
		}
		*to[hour] += n
	}
	for _, sample := range samples {
		age := now.Sub(sample.At)
		// The same clock hours for both charts, so they can be read together.
		hour := int(sample.At.Sub(first) / time.Hour)
		drawn := !sample.At.Before(first) && hour < hourlySeriesBuckets
		if drawn && sample.In != nil && sample.Out != nil {
			add(q.Arriving, hour, *sample.In)
			add(q.Leaving, hour, *sample.Out)
		}
		if drawn && sample.Stages != nil {
			counts := make([]int, len(flowStageNames))
			for i, name := range flowStageNames {
				counts[i] = sample.Stages[name]
			}
			q.Hours[hour].Counts = counts
		}
		// The newest reading at least an hour old.
		if sample.Open != nil && age >= time.Hour {
			q.Change = nil
			if open != nil && age <= time.Hour+flowQueueHourSlack {
				change := *open - *sample.Open
				q.Change = &change
			}
		}
	}
	return q
}
