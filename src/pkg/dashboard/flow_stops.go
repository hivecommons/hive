package dashboard

import (
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// The Flow card's stops and the track between its figures
// (hivecommons/hive#28911). The stops are the columns work goes through once
// Working opens: the monitor's for the whole hive, a workflow's own when the
// card is narrowed to one. How long items spend at a stage comes from the
// long record's stay lines (autobalance.FlowRecorder), the ages of what
// stands there now from the board itself, and a job's wait for a runner from
// the CI measurement of the one repository it covers. Nothing is made up: a
// stage the record has no stay for has no time, and the ages are read on a
// clock truncated to the hour, so an answer does not change each minute only
// because time passes.

const (
	// flowStopMinStays is how many ended stays a stage needs before its
	// median is said (the issue's 3).
	flowStopMinStays = 3
	// flowStayDay is how far back the slow-step median reads.
	flowStayDay = 24 * time.Hour
	// flowStayUsual is how far back the usual time reads.
	flowStayUsual = 30 * 24 * time.Hour
	// flowStayBaseEvery is how often the older-than-a-day part of the stay
	// record is re-read: it only feeds the usual.
	flowStayBaseEvery = time.Hour
	// The seconds a dot takes for the way, at a minute and at an hour in
	// the stage ahead. Drawing sizes only (hivecommons/hive#28911).
	flowTrackSpeedMin, flowTrackSpeedMax  = 3.0, 9.0
	flowTrackSpeedLow, flowTrackSpeedHigh = 1.0, 60.0
	// flowTrackStuckMax is the most stopped dots a step shows.
	flowTrackStuckMax = 3
)

// The monitor's stops, in the order work goes through them. The keys are the
// panel's own (flow-panel.js), kept working.
var flowMonitorStops = []flowStopSet{
	{key: "ready", label: "Ready for a worker", stages: []string{simpleStageActionable}},
	{key: "working", label: "Being worked on", stages: []string{simpleStageClaimed, simpleStagePR}},
	{key: "ci", label: "CI", stages: []string{simpleStageCI}},
	{key: "review", label: "Review", stages: []string{simpleStageReview}},
	{key: "merging", label: "Merging", stages: []string{simpleStageMerge}},
}

// The stop keys the card's sentence can name as the limit.
const (
	flowStopCI      = "ci"
	flowStopReview  = "review"
	flowStopMerging = "merging"
)

// flowStopSet is one stop of the track: the board columns it pools. The
// monitor's set for the whole hive; a workflow's own columns when the card is
// narrowed to one workflow (hivecommons/hive#28911): every column but the
// last, so a workflow with a column for a release candidate gets a stop for
// it and none is written into the card.
type flowStopSet struct {
	key, label string
	// stages are the board columns pooled into the stop.
	stages []string
	// numbers are the stage numbers of a workflow's own column; empty for
	// the monitor's stops, which pool by column name.
	numbers []int
}

// workflowStopSets are a compiled profile's columns as stops: every column
// but the last, in the profile's order. nil when the profile has none to
// show.
func workflowStopSets(p *workflowmodel.Profile) []flowStopSet {
	if p == nil || len(p.Columns) < 2 {
		return nil
	}
	out := make([]flowStopSet, 0, len(p.Columns)-1)
	for _, c := range p.Columns[:len(p.Columns)-1] {
		// A column carries no numbers of its own: they are the stage
		// numbers of its states (stageTrackerWorkflowBlock reads them the
		// same way).
		set := flowStopSet{key: c.ID, label: c.Label, numbers: []int{}}
		for _, id := range c.States {
			if st := p.States[id]; st != nil && st.Lifecycle.Number > 0 {
				set.numbers = append(set.numbers, st.Lifecycle.Number)
				if name := simpleStageFor(st.Lifecycle.Number, false); !slices.Contains(set.stages, name) {
					set.stages = append(set.stages, name)
				}
			}
		}
		sort.Ints(set.numbers)
		out = append(out, set)
	}
	return out
}

// FlowStop is one stop of the track: a column work goes through, with what
// was measured about it. Every number is optional; what was not measured is
// left out and the panel says so, never guessing.
type FlowStop struct {
	// Key is the stop's own id; Label is its words on the card.
	Key   string `json:"key"`
	Label string `json:"label"`
	// Count is how many rows the hive can move stand there now.
	Count int `json:"count"`
	// MedianMinutes is the median time items spent in the stage, over the
	// stays that ended in the last 24 hours; nil under flowStopMinStays.
	MedianMinutes *float64 `json:"median_minutes,omitempty"`
	MedianStays   int      `json:"median_stays,omitempty"`
	// UsualMinutes is the median over the last 30 days, the clock an old
	// item is read against; nil under flowStopMinStays.
	UsualMinutes *float64 `json:"usual_minutes,omitempty"`
	UsualStays   int      `json:"usual_stays,omitempty"`
	// Old is how many items have stood in the stage for more than the
	// configured multiple of the usual and at least the configured least
	// time; 0 without a usual. Rows "Not moving" already reports are not
	// counted twice.
	Old int `json:"old,omitempty"`
	// OldestInStageMinutes is how long the oldest item now there has stood
	// in the stage, MedianInStageMinutes the median of them; 0 with none.
	OldestInStageMinutes float64 `json:"oldest_in_stage_minutes,omitempty"`
	MedianInStageMinutes float64 `json:"median_in_stage_minutes,omitempty"`
	// OldestSinceOpenMinutes / MedianSinceOpenMinutes are the same for the
	// time since the items were opened.
	OldestSinceOpenMinutes float64 `json:"oldest_since_open_minutes,omitempty"`
	MedianSinceOpenMinutes float64 `json:"median_since_open_minutes,omitempty"`
	// Source says where every number above is from, as the card's rule for
	// comparisons wants (hivecommons/hive#28911).
	Source string `json:"source,omitempty"`
}

// FlowSlowStep is the stop the card names as the slow one, with its source.
// nil when no stop holds enough items to be named.
type FlowSlowStep struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Count int    `json:"count"`
	// MedianMinutes is nil when the rule fell back to the count: no stage
	// had enough ended stays, so the slow one is the one holding the most.
	MedianMinutes *float64 `json:"median_minutes,omitempty"`
	MedianStays   int      `json:"median_stays,omitempty"`
	// WaitMinutes is the median wait of a job for a runner, from the CI
	// measurement of the one repository it covers; said beside the checks,
	// as what it is. nil without one.
	WaitMinutes *float64 `json:"wait_minutes,omitempty"`
	Source      string   `json:"source,omitempty"`
}

// FlowTrackStep is the motion of the dots on one step of the track between
// the figures (hivecommons/hive#28911). The dots themselves are the panel's
// (one for each 5 items an hour through the step); this says what they do.
type FlowTrackStep struct {
	// SpeedSeconds is how long a dot takes for the way, between 3 and 9:
	// slower the longer the median of the stage ahead. nil when that is not
	// known: the dots stand still, evenly spaced.
	SpeedSeconds *float64 `json:"speed_seconds,omitempty"`
	// Bunch is set when more came into the stage ahead than left it over
	// the last hour: the dots sit closer to the end of the step.
	Bunch bool `json:"bunch,omitempty"`
	// Stuck is how many old items stand at the stage ahead, up to 3: one dot
	// for each has stopped at the stop, and the hover gives the number.
	Stuck int `json:"stuck,omitempty"`
}

// flowStopRow is one row of the board as the stops read it: only a row the
// hive can move, at a column a stop pools.
type flowStopRow struct {
	key    string
	stage  string    // the board column
	number int       // the stage number, for a workflow's own stops
	since  time.Time // when it entered the column; zero when not known
	opened time.Time // when the item was opened; zero when not known
	ref    string    // repo#number, to leave out what "Not moving" reports
}

// flowRowStop is the stop a row counts under: one of the monitor's stop keys,
// or "" when the row is counted elsewhere — a person's turn, stuck, its facts
// being read again, waiting outside, held or done. flowStages and the stops
// share this one classification, so their counts cannot disagree.
func flowRowStop(row *StageTrackerSimple, yourTurn bool, state askpolicy.State) string {
	switch {
	case yourTurn:
		return ""
	case row.Checking:
		return ""
	case state == askpolicy.StateStuck:
		return ""
	case askpolicy.Row{Outcome: askpolicy.Outcome{State: state}}.Group() == askpolicy.GroupWaitingOutside:
		return ""
	case state == askpolicy.StateHeld || state == askpolicy.StateDone:
		return ""
	case row.Stage == simpleStageActionable:
		return "ready"
	case row.Stage == simpleStageClaimed || row.Stage == simpleStagePR:
		return "working"
	case row.Stage == simpleStageCI:
		return flowStopCI
	case row.Stage == simpleStageReview:
		return flowStopReview
	case row.Stage == simpleStageMerge:
		return flowStopMerging
	}
	return ""
}

// flowStopRows are the board's rows as the stops read them: only rows the
// hive can move, each with the column it stands in and its times.
func flowStopRows(resp *StageTrackerResponse) []flowStopRow {
	yourTurn := stageTrackerYourTurnRows(resp.Items)
	var out []flowStopRow
	for _, i := range stageTrackerRowIndices(resp.Items) {
		it := resp.Items[i]
		row := it.Simple
		if row == nil {
			continue
		}
		state := askpolicy.StateMoving
		if row.Outcome != nil {
			state = askpolicy.State(row.Outcome.State)
		}
		if flowRowStop(row, yourTurn[i], state) == "" {
			continue
		}
		ref := it.Repo + "#" + strconv.Itoa(it.Number)
		// The record's own key for the item, as the stay lines write it.
		key := strings.ToLower(it.Repo) + "/" + it.Kind + "#" + strconv.Itoa(it.Number)
		r := flowStopRow{key: key, stage: row.Stage, number: it.Stage, ref: ref}
		if it.StageSince != nil {
			r.since = *it.StageSince
		}
		if it.CreatedAt != nil {
			r.opened = *it.CreatedAt
		}
		out = append(out, r)
	}
	return out
}

// flowAgeClock is the clock the ages are read on: truncated to the hour, so
// an answer does not change each minute only because time passes
// (hivecommons/hive#28911).
func flowAgeClock(now time.Time) time.Time { return now.Truncate(time.Hour) }

// flowEndedStay is one stay that ended: how long it was and when.
type flowEndedStay struct {
	minutes float64
	at      time.Time
}

// flowStayRead is what the record's stay lines say, per board column.
type flowStayRead struct {
	// ended are the stays that ended at each column.
	ended map[string][]flowEndedStay
	// began are the times stands began at each column.
	began map[string][]time.Time
	// intoWork / outOfWork are the times items came into and left work: a
	// stand began at a working column right after one that was not (or the
	// item came onto the board), and the other way round.
	intoWork, outOfWork []time.Time
	// workedBefore names the items with an ended stay at a working column,
	// so a stand still going is not read as coming into work twice.
	workedBefore map[string]bool
}

// flowWorkingStages are the board columns the hive can move work through:
// everything the monitor's stops pool but the last one.
func flowWorkingStages() map[string]bool {
	out := map[string]bool{}
	for _, set := range flowMonitorStops[:len(flowMonitorStops)-1] {
		for _, s := range set.stages {
			out[s] = true
		}
	}
	return out
}

// flowReadStays walks stay, in and out lines into what the stops ask. The
// lines are oldest first, as FlowRecorder.Lines gives them; a line a crash
// noted twice counts once, and a stay whose start was not seen has no line,
// so nothing is filled in for the time before.
func flowReadStays(lines []autobalance.FlowLine) flowStayRead {
	type event struct {
		at     time.Time
		stage  string // "" for an item leaving the board
		since  time.Time
		isOut  bool
		isStay bool
	}
	byKey := map[string][]event{}
	for _, l := range lines {
		switch l.Kind {
		case autobalance.FlowLineStay:
			byKey[l.Key] = append(byKey[l.Key], event{at: l.At, stage: l.Stage, since: l.Since, isStay: true})
		case autobalance.FlowLineOut:
			byKey[l.Key] = append(byKey[l.Key], event{at: l.At, isOut: true})
		}
	}
	working := flowWorkingStages()
	out := flowStayRead{ended: map[string][]flowEndedStay{}, began: map[string][]time.Time{}, workedBefore: map[string]bool{}}
	for key, events := range byKey {
		sort.SliceStable(events, func(i, j int) bool { return events[i].at.Before(events[j].at) })
		prev, known := "", false
		for _, e := range events {
			switch {
			case e.isStay:
				if minutes := e.at.Sub(e.since).Minutes(); minutes >= 0 {
					out.ended[e.stage] = append(out.ended[e.stage], flowEndedStay{minutes: minutes, at: e.at})
				}
				if known {
					// The next stand began where this one ended.
					out.began[e.stage] = append(out.began[e.stage], e.at)
					if working[e.stage] && !working[prev] {
						out.intoWork = append(out.intoWork, e.at)
					}
					if !working[e.stage] && working[prev] {
						out.outOfWork = append(out.outOfWork, e.at)
					}
				} else {
					// The first stand of the item on the record: it began
					// when the item came onto the board.
					out.began[e.stage] = append(out.began[e.stage], e.since)
					if working[e.stage] {
						out.intoWork = append(out.intoWork, e.since)
					}
				}
				if working[e.stage] {
					out.workedBefore[key] = true
				}
				prev, known = e.stage, true
			case e.isOut:
				if known && working[prev] {
					out.outOfWork = append(out.outOfWork, e.at)
				}
				prev, known = "", false
			}
		}
	}
	return out
}

// flowMedian is the median of the values; ok is false when there are none.
func flowMedian(values []float64) (float64, bool) {
	if len(values) == 0 {
		return 0, false
	}
	sorted := append([]float64(nil), values...)
	slices.Sort(sorted)
	half := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[half], true
	}
	return (sorted[half-1] + sorted[half]) / 2, true
}

// flowRound1 keeps one decimal of a measured minute, the most the card says.
func flowRound1(v float64) float64 { return math.Round(v*10) / 10 }

// flowStopHolds reports whether the row stands at this stop: by its stage
// number for a workflow's own column, which two columns can share a board
// column with, by the board column for the monitor's.
func flowStopHolds(set flowStopSet, r flowStopRow) bool {
	if len(set.numbers) > 0 {
		return slices.Contains(set.numbers, r.number)
	}
	return slices.Contains(set.stages, r.stage)
}

// flowStopStays pools the stays that ended at any of the stop's columns,
// since the given time.
func flowStopStays(read flowStayRead, set flowStopSet, since time.Time) []flowEndedStay {
	var out []flowEndedStay
	for _, stage := range set.stages {
		for _, stay := range read.ended[stage] {
			if !stay.at.Before(since) {
				out = append(out, stay)
			}
		}
	}
	return out
}

// flowStopMedian is the stop's median time: over the stays that ended in the
// last day, with the stands still going that have already stood longer than
// that median counted with the time they have stood so far, so a stage where
// nothing gets out does not look fast (hivecommons/hive#28911).
func flowStopMedian(read flowStayRead, set flowStopSet, rows []flowStopRow, day time.Time, clock time.Time) (*float64, int) {
	var pool []float64
	for _, stay := range flowStopStays(read, set, day) {
		pool = append(pool, stay.minutes)
	}
	// The stands still going at this stop, with the time they have stood.
	var going []float64
	for _, r := range rows {
		if r.since.IsZero() || !flowStopHolds(set, r) {
			continue
		}
		if stood := clock.Sub(r.since).Minutes(); stood > 0 {
			going = append(going, stood)
		}
	}
	median, ok := flowMedian(pool)
	if !ok {
		// Nothing ended: the stage's time is only what stands there now.
		if median, ok := flowMedian(going); ok && len(going) >= flowStopMinStays {
			v := flowRound1(median)
			return &v, len(going)
		}
		return nil, 0
	}
	for _, stood := range going {
		if stood > median {
			pool = append(pool, stood)
		}
	}
	median, _ = flowMedian(pool)
	v := flowRound1(median)
	return &v, len(pool)
}

// flowStopAges are the ages of what stands at a stop now: in the stage, and
// since the items were opened. Rows "Not moving" reports are left out of
// every age, so the oldest item is never a deliberate hold
// (hivecommons/hive#28911).
type flowStopAges struct {
	inStage, sinceOpen []float64
}

func flowStopAgesOf(rows []flowStopRow, set flowStopSet, clock time.Time, reported map[string]bool) flowStopAges {
	var out flowStopAges
	for _, r := range rows {
		if reported[r.ref] || !flowStopHolds(set, r) {
			continue
		}
		if !r.since.IsZero() {
			if stood := clock.Sub(r.since).Minutes(); stood > 0 {
				out.inStage = append(out.inStage, stood)
			}
		}
		if !r.opened.IsZero() {
			if age := clock.Sub(r.opened).Minutes(); age > 0 {
				out.sinceOpen = append(out.sinceOpen, age)
			}
		}
	}
	return out
}

// flowOldest is the oldest of the ages, 0 with none. slices.Max panics on an
// empty list, and a stop where nothing stands now must read as no oldest
// item, not take the board down (hivecommons/hive#29082).
func flowOldest(ages []float64) float64 {
	if len(ages) == 0 {
		return 0
	}
	return slices.Max(ages)
}

// flowStops builds the stops of one card: what was measured about each, with
// the source of every number. rows are the card's rows (the whole board, or
// the part of it a filter narrows to), read the stay record narrowed the same
// way, reported the refs "Not moving" already reports.
func flowStops(sets []flowStopSet, rows []flowStopRow, read flowStayRead, reported map[string]bool, cfg flowStopSettings, now time.Time) []FlowStop {
	clock := flowAgeClock(now)
	day := now.Add(-flowStayDay)
	out := make([]FlowStop, 0, len(sets))
	for _, set := range sets {
		stop := FlowStop{Key: set.key, Label: set.label}
		for _, r := range rows {
			if flowStopHolds(set, r) {
				stop.Count++
			}
		}
		if median, stays := flowStopMedian(read, set, rows, day, clock); median != nil {
			stop.MedianMinutes, stop.MedianStays = median, stays
		}
		if usual, stays := flowMedianMinutes(flowStopStays(read, set, now.Add(-flowStayUsual))); usual != nil {
			stop.UsualMinutes, stop.UsualStays = usual, stays
		}
		ages := flowStopAgesOf(rows, set, clock, reported)
		if median, ok := flowMedian(ages.inStage); ok {
			stop.MedianInStageMinutes = flowRound1(median)
		}
		if oldest := flowOldest(ages.inStage); oldest > 0 {
			stop.OldestInStageMinutes = flowRound1(oldest)
		}
		if median, ok := flowMedian(ages.sinceOpen); ok {
			stop.MedianSinceOpenMinutes = flowRound1(median)
		}
		if oldest := flowOldest(ages.sinceOpen); oldest > 0 {
			stop.OldestSinceOpenMinutes = flowRound1(oldest)
		}
		// An old item: past the configured multiple of the usual and the
		// configured least time. Without a usual there is no flag.
		if stop.UsualMinutes != nil {
			least := float64(cfg.OldMin.Minutes())
			for _, stood := range ages.inStage {
				if stood >= least && stood > *stop.UsualMinutes*float64(cfg.OldFactor) {
					stop.Old++
				}
			}
		}
		stop.Source = flowStopSource(stop, clock)
		out = append(out, stop)
	}
	return out
}

// flowMedianMinutes is the median of the stays' lengths, said from
// flowStopMinStays of them on.
func flowMedianMinutes(stays []flowEndedStay) (*float64, int) {
	if len(stays) < flowStopMinStays {
		return nil, 0
	}
	values := make([]float64, len(stays))
	for i, s := range stays {
		values[i] = s.minutes
	}
	median, _ := flowMedian(values)
	v := flowRound1(median)
	return &v, len(stays)
}

// flowStopSource says where the stop's numbers are from: the measure, the
// time it covers, the sample size, the record and the clock the ages were
// read on (hivecommons/hive#28911).
func flowStopSource(stop FlowStop, clock time.Time) string {
	var parts []string
	if stop.MedianMinutes != nil {
		parts = append(parts, flowCountWords(stop.MedianStays, "stay", "stays")+" that ended in the last 24 hours, median "+flowMinutesWords(*stop.MedianMinutes))
	}
	if stop.UsualMinutes != nil {
		parts = append(parts, "usual "+flowMinutesWords(*stop.UsualMinutes)+" is the median of "+flowCountWords(stop.UsualStays, "stay", "stays")+" in the last 30 days")
	}
	if len(parts) > 0 {
		at := clock.UTC().Format("15:04")
		parts = append(parts, "from the hive's flow record. Ages read at "+at+" UTC, from the board")
		return "Time there: " + strings.Join(parts, "; ") + "."
	}
	return "Counted from the board now; no stay at this stage is on the record yet, so no time is said."
}

// flowCountWords is a count with its noun.
func flowCountWords(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// flowMinutesWords is a measured time in words: "40 minutes", "2 hours".
func flowMinutesWords(minutes float64) string {
	switch {
	case minutes < 1:
		return "less than a minute"
	case minutes < 60:
		return flowCountWords(int(minutes+.5), "minute", "minutes")
	case minutes < 2880:
		return flowCountWords(int(minutes/60+.5), "hour", "hours")
	default:
		return flowCountWords(int(minutes/1440+.5), "day", "days")
	}
}

// flowStopSettings are the card's own rules, from the configuration.
type flowStopSettings struct {
	// SlowMin is how many items a stage must hold before it can be the
	// slow one (dashboard.stage_tracker.flow_slow_min_items).
	SlowMin int
	// OldFactor is how many times the usual an item must have stood before
	// it is an old one (flow_old_factor).
	OldFactor int
	// OldMin is the least time over the usual before an item is an old one
	// (flow_old_min_m).
	OldMin time.Duration
}

// flowSlowStep picks the slow stop (hivecommons/hive#28911): of the stops
// that hold at least SlowMin items, the one with the longest median over the
// stays that ended in the last day; with no median anywhere, the one holding
// the most; fewer than SlowMin items everywhere, none.
func flowSlowStep(stops []FlowStop, cfg flowStopSettings, wait *flowBuzzsawWait) *FlowSlowStep {
	slow := -1
	for i, stop := range stops {
		if stop.Count < cfg.SlowMin {
			continue
		}
		if stop.MedianMinutes != nil && (slow < 0 || stops[slow].MedianMinutes == nil || *stop.MedianMinutes > *stops[slow].MedianMinutes) {
			slow = i
		}
	}
	if slow < 0 {
		for i, stop := range stops {
			if stop.Count >= cfg.SlowMin && (slow < 0 || stop.Count > stops[slow].Count) {
				slow = i
			}
		}
	}
	if slow < 0 {
		return nil
	}
	stop := stops[slow]
	out := &FlowSlowStep{Key: stop.Key, Label: stop.Label, Count: stop.Count, MedianMinutes: stop.MedianMinutes, MedianStays: stop.MedianStays}
	if wait != nil && wait.ok && stop.Key == flowStopCI {
		v := flowRound1(wait.minutes)
		out.WaitMinutes = &v
	}
	if stop.MedianMinutes != nil {
		out.Source = stop.Label + " is the slow step: " + flowCountWords(stop.Count, "item", "items") + ", " + flowMinutesWords(*stop.MedianMinutes) + " each, median of " + flowCountWords(stop.MedianStays, "stay", "stays") + " that ended in the last 24 hours, from the hive's flow record."
	} else {
		out.Source = stop.Label + " holds the most: " + flowCountWords(stop.Count, "item", "items") + ", from the board now. No stage has enough ended stays on the record to say a time."
	}
	if out.WaitMinutes != nil {
		out.Source += " A job waits about " + flowMinutesWords(*out.WaitMinutes) + " for a runner, median, from the CI measurement of " + wait.repo + ", read " + wait.at.UTC().Format("15:04") + " UTC."
	}
	return out
}

// flowTrackSteps is what the dots on the track's three steps do
// (hivecommons/hive#28911): Producing to Open, Open to Working, Working to
// Merging. How fast they go is the median time in the stage ahead — slower
// for longer, between 3 and 9 seconds for the way — and a step whose stage
// ahead is not measured stands still.
func flowTrackSteps(stops []FlowStop, sets []flowStopSet, read flowStayRead, rows []flowStopRow, queue FlowQueue, now time.Time) []FlowTrackStep {
	clock := flowAgeClock(now)
	hour := now.Add(-time.Hour)
	last := min(len(stops), len(sets)) - 1 // the stop before the last figure, Merging
	if last < 0 {
		return []FlowTrackStep{{}, {}, {}}
	}
	// The middle step's stage ahead is Working: every stop but the last.
	var workingStages []string
	for _, set := range sets[:max(last, 0)] {
		workingStages = append(workingStages, set.stages...)
	}
	var workingMedian []float64
	for _, stay := range flowStopStays(read, flowStopSet{stages: workingStages}, now.Add(-flowStayDay)) {
		workingMedian = append(workingMedian, stay.minutes)
	}
	// The stands still going count too, with the time they have stood.
	for _, r := range rows {
		if slices.Contains(workingStages, r.stage) && !r.since.IsZero() {
			if stood := clock.Sub(r.since).Minutes(); stood > 0 {
				workingMedian = append(workingMedian, stood)
			}
		}
	}
	speed := func(minutes float64, ok bool) *float64 {
		if !ok {
			return nil
		}
		v := flowTrackSpeedSeconds(minutes)
		return &v
	}
	workingSpeed := speed(flowMedian(workingMedian))
	var mergeSpeed *float64
	if last >= 0 && stops[last].MedianMinutes != nil {
		v := flowTrackSpeedSeconds(*stops[last].MedianMinutes)
		mergeSpeed = &v
	}
	countSince := func(times []time.Time) int {
		n := 0
		for _, at := range times {
			if at.After(hour) {
				n++
			}
		}
		return n
	}
	rateSince := func(stages []string) (began, ended int) {
		for _, stage := range stages {
			for _, at := range read.began[stage] {
				if at.After(hour) {
					began++
				}
			}
			for _, stay := range read.ended[stage] {
				if stay.at.After(hour) {
					ended++
				}
			}
		}
		return began, ended
	}
	mergeStages := []string{simpleStageMerge}
	if last >= 0 && len(sets) > last {
		mergeStages = sets[last].stages
	}
	mergeBegan, mergeEnded := rateSince(mergeStages)
	// The stands still going count as came in: one that began in the last
	// hour and has not ended is on the board, not on the record. firstOnly
	// keeps internal moves out of "came into work".
	beganGoing := func(stages []string, firstOnly bool) int {
		n := 0
		for _, r := range rows {
			if r.since.IsZero() || !r.since.After(hour) || !slices.Contains(stages, r.stage) {
				continue
			}
			if firstOnly && read.workedBefore[r.key] {
				continue
			}
			n++
		}
		return n
	}
	intoWork := countSince(read.intoWork) + beganGoing(workingStages, true)
	// The queue's newest recorded hour says whether more came onto the board
	// than left it.
	openBunch := false
	if a, l := latestQueueRate(queue); a != nil && l != nil {
		openBunch = *a > *l
	}
	return []FlowTrackStep{
		// Producing to Open: the time through Open is not measured, so the
		// dots stand still; they bunch when the open set grows.
		{SpeedSeconds: nil, Bunch: openBunch},
		// Open to Working.
		{SpeedSeconds: workingSpeed, Bunch: intoWork > countSince(read.outOfWork), Stuck: stuckAtStops(stops[:max(last, 0)])},
		// Working to Merging.
		{SpeedSeconds: mergeSpeed, Bunch: mergeBegan+beganGoing(mergeStages, false) > mergeEnded, Stuck: stuckAtStops(stops[min(last, len(stops)-1):])},
	}
}

// stuckAtStops is the old items a step's stopped dots show, up to 3.
func stuckAtStops(stops []FlowStop) int {
	n := 0
	for _, stop := range stops {
		n += stop.Old
	}
	return min(n, flowTrackStuckMax)
}

// flowTrackSpeedSeconds maps a median time in the stage ahead onto the
// seconds a dot takes for the way: a minute is the quickest, an hour the
// slowest, between the two on a log scale. A drawing size only.
func flowTrackSpeedSeconds(medianMinutes float64) float64 {
	if medianMinutes <= flowTrackSpeedLow {
		return flowTrackSpeedMin
	}
	if medianMinutes >= flowTrackSpeedHigh {
		return flowTrackSpeedMax
	}
	t := math.Log(medianMinutes/flowTrackSpeedLow) / math.Log(flowTrackSpeedHigh/flowTrackSpeedLow)
	return flowRoundHalf(flowTrackSpeedMin + (flowTrackSpeedMax-flowTrackSpeedMin)*t)
}

func flowRoundHalf(v float64) float64 { return math.Round(v*2) / 2 }

// latestQueueRate is the queue's newest recorded hour: what came in and what
// left. nil when no hour is recorded.
func latestQueueRate(queue FlowQueue) (arriving, leaving *int) {
	for i := len(queue.Arriving) - 1; i >= 0; i-- {
		if queue.Arriving[i] != nil && queue.Leaving[i] != nil {
			return queue.Arriving[i], queue.Leaving[i]
		}
	}
	return nil, nil
}

// flowBuzzsawWait is the CI measurement's median wait of a job for a runner,
// the one repository it covers, and when it was read.
type flowBuzzsawWait struct {
	minutes float64
	repo    string
	at      time.Time
	ok      bool
}

// flowReadBuzzsawWait takes the job wait out of the CI panel's last document
// (hivecommons/hive#28911). It starts no call of its own: the panel's own
// refresh keeps the copy, and an answer older than twice the refresh
// interval reads as not there, because a stale wait says nothing about now.
func flowReadBuzzsawWait(doc json.RawMessage, readAt time.Time, now time.Time) flowBuzzsawWait {
	out := flowBuzzsawWait{at: readAt}
	if len(doc) == 0 || readAt.IsZero() {
		return out
	}
	cfg, _ := loadBuzzsawConfig()
	if now.After(readAt.Add(2 * cfg.Refresh)) {
		return out
	}
	var p struct {
		Repo         string `json:"repo"`
		QueueSeconds *struct {
			P50 float64 `json:"p50"`
			N   int     `json:"n"`
		} `json:"queue_seconds"`
	}
	if json.Unmarshal(doc, &p) != nil || p.QueueSeconds == nil || p.QueueSeconds.N <= 0 || p.Repo == "" {
		return out
	}
	out.minutes, out.repo, out.ok = p.QueueSeconds.P50/60, p.Repo, true
	return out
}

// flowStageTimes is what the sentence's limit stages were measured at, for
// the readings (autobalance.FlowReadings.StageTimes).
func flowStageTimes(stops []FlowStop, wait *flowBuzzsawWait) map[string]autobalance.FlowStageTime {
	out := map[string]autobalance.FlowStageTime{}
	for _, key := range []string{flowStopCI, flowStopReview, flowStopMerging} {
		for _, stop := range stops {
			if stop.Key != key {
				continue
			}
			t := autobalance.FlowStageTime{MedianMinutes: stop.MedianMinutes, Stays: stop.MedianStays}
			if wait != nil && wait.ok && key == flowStopCI {
				v := flowRound1(wait.minutes)
				t.WaitMinutes = &v
			}
			out[key] = t
		}
	}
	return out
}

// flowStayRecord reads the long record's stay lines (hivecommons/hive#28911):
// the last day fresh on every call, the month before it at most once an hour,
// because it only feeds the usual time. The two parts do not overlap.
func (s *Server) flowStayRecord(now time.Time) []autobalance.FlowLine {
	// flowHistory also opens s.flow.record beside the history (flow_history.go).
	s.flowHistory()
	day := now.Add(-flowStayDay)
	fresh := s.flow.record.Lines(day)
	f := &s.flow
	f.staysMu.Lock()
	if f.staysAt.IsZero() || now.Sub(f.staysAt) >= flowStayBaseEvery {
		lines := s.flow.record.Lines(now.Add(-flowStayUsual))
		f.staysBase, f.staysAt = lines, now
	}
	base, at := f.staysBase, f.staysAt
	f.staysMu.Unlock()
	if at.IsZero() {
		return fresh
	}
	out := make([]autobalance.FlowLine, 0, len(base)+len(fresh))
	for _, line := range base {
		if line.At.Before(day) {
			out = append(out, line)
		}
	}
	return append(out, fresh...)
}

// flowStopsBoard builds the whole hive's stops, slow step, track and sentence
// times (hivecommons/hive#28911) from the board this payload was built from.
// reported are the refs "Not moving" already reports, so an old item is not
// said twice.
func (s *Server) flowStopsBoard(resp *StageTrackerResponse, queue FlowQueue, reported map[string][]string, now time.Time) ([]FlowStop, *FlowSlowStep, []FlowTrackStep, *int, map[string]autobalance.FlowStageTime) {
	cfg := flowStopSettings{SlowMin: 3, OldFactor: 6, OldMin: time.Hour}
	if s.deps != nil && s.deps.Config != nil {
		c := s.deps.Config
		cfg = flowStopSettings{SlowMin: c.StageTrackerFlowSlowMinItems(), OldFactor: c.StageTrackerFlowOldFactor(), OldMin: c.StageTrackerFlowOldMin()}
	}
	rows := flowStopRows(resp)
	skip := map[string]bool{}
	for _, refs := range reported {
		for _, ref := range refs {
			skip[ref] = true
		}
	}
	lines := s.flowStayRecord(now)
	read := flowReadStays(lines)
	stops := flowStops(flowMonitorStops, rows, read, skip, cfg, now)
	doc, at := s.buzzsaw.last()
	wait := flowReadBuzzsawWait(doc, at, now)
	slow := flowSlowStep(stops, cfg, &wait)
	track := flowTrackSteps(stops, flowMonitorStops, read, rows, queue, now)
	// How many items came into work in the last hour: the stands that began
	// at a working column after one that was not, and the ones still going
	// of items that had not worked before.
	hour := now.Add(-time.Hour)
	n := 0
	for _, at := range read.intoWork {
		if at.After(hour) {
			n++
		}
	}
	working := flowWorkingStagesSlice()
	for _, r := range rows {
		if !r.since.IsZero() && r.since.After(hour) && !read.workedBefore[r.key] && slices.Contains(working, r.stage) {
			n++
		}
	}
	return stops, slow, track, &n, flowStageTimes(stops, &wait)
}

// flowWorkingStagesSlice lists the board columns the hive can move work
// through, in the monitor's order.
func flowWorkingStagesSlice() []string {
	var out []string
	for _, set := range flowMonitorStops[:len(flowMonitorStops)-1] {
		out = append(out, set.stages...)
	}
	return out
}
