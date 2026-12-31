package dashboard

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/workflowmodel"
)

// The Flow card's stops and the track between its figures
// (hivecommons/hive#28911): the stops from the workflow's own columns, how
// long items spend at a stage, the ages of what stands there now, the slow
// step with its source, and what the dots do. The rules are here; the wiring
// into the payload is thin above them.

var stopsTestNow = time.Date(2026, 12, 31, 15, 0, 0, 0, time.UTC)

// stopsRow is one board row the stops read: a row the hive can move, at the
// given column. state "" means moving.
func stopsRow(number int, stage string, since, opened time.Time) StageTrackerItem {
	state := string(askpolicy.StateMoving)
	return StageTrackerItem{Kind: "issue", Repo: "acme/console", Number: number, Stage: 10, StageSince: timePtr(since), CreatedAt: timePtr(opened),
		Simple: &StageTrackerSimple{Stage: stage, Outcome: &StageTrackerOutcome{State: state}}}
}

// stopsHeldRow is a row Working leaves out, however long it has stood.
func stopsHeldRow(number int, stage string, since, opened time.Time) StageTrackerItem {
	it := stopsRow(number, stage, since, opened)
	it.Simple.Outcome.State = string(askpolicy.StateHeld)
	return it
}

// stopsStay is one ended stay on the record.
func stopsStay(key, stage string, minutes float64, ended time.Time) autobalance.FlowLine {
	return autobalance.FlowLine{At: ended, Kind: autobalance.FlowLineStay,
		FlowTags: autobalance.FlowTags{Repo: "acme/console"}, Key: key, Stage: stage, Since: ended.Add(-time.Duration(minutes * float64(time.Minute)))}
}

func stopsSettings() flowStopSettings {
	return flowStopSettings{SlowMin: 3, OldFactor: 6, OldMin: time.Hour}
}

func stopsFind(t *testing.T, stops []FlowStop, key string) FlowStop {
	t.Helper()
	for _, stop := range stops {
		if stop.Key == key {
			return stop
		}
	}
	t.Fatalf("no stop %q in %+v", key, stops)
	return FlowStop{}
}

// The stops carry what was measured: the count from the board, the median
// and the usual from the record, the ages read on the hour, and an old item
// flagged by itself. A held row older than all others counts nowhere.
func TestFlowStopsCountTimesAgesAndOld(t *testing.T) {
	now := stopsTestNow
	resp := &StageTrackerResponse{Items: []StageTrackerItem{
		stopsRow(10, simpleStageCI, now.Add(-30*time.Minute), now.Add(-5*time.Hour)),
		stopsRow(11, simpleStageCI, now.Add(-20*time.Minute), now.Add(-4*time.Hour)),
		stopsRow(12, simpleStageCI, now.Add(-10*time.Minute), now.Add(-2*time.Hour)),
		stopsRow(13, simpleStageCI, now.Add(-190*time.Minute), now.Add(-8*time.Hour)),
		stopsRow(20, simpleStageReview, now.Add(-15*time.Minute), now.Add(-3*time.Hour)),
		stopsRow(21, simpleStageReview, now.Add(-10*time.Minute), now.Add(-1*time.Hour)),
		stopsHeldRow(30, simpleStageCI, now.Add(-10*24*time.Hour), now.Add(-40*24*time.Hour)),
	}}
	rows := flowStopRows(resp)
	if len(rows) != 6 {
		t.Fatalf("rows = %d, want 6: the held row is not one the stops read", len(rows))
	}
	lines := []autobalance.FlowLine{
		stopsStay("acme/console/issue#1", simpleStageCI, 40, now.Add(-time.Hour)),
		stopsStay("acme/console/issue#2", simpleStageCI, 40, now.Add(-2*time.Hour)),
		stopsStay("acme/console/issue#3", simpleStageCI, 40, now.Add(-3*time.Hour)),
		stopsStay("acme/console/issue#4", simpleStageCI, 19, now.Add(-48*time.Hour)),
		stopsStay("acme/console/issue#5", simpleStageCI, 19, now.Add(-49*time.Hour)),
		stopsStay("acme/console/issue#6", simpleStageCI, 19, now.Add(-50*time.Hour)),
		// Review has too few stays for a median.
		stopsStay("acme/console/issue#7", simpleStageReview, 15, now.Add(-time.Hour)),
		stopsStay("acme/console/issue#8", simpleStageReview, 15, now.Add(-2*time.Hour)),
	}
	stops := flowStops(flowMonitorStops, rows, flowReadStays(lines), nil, stopsSettings(), now)
	ci := stopsFind(t, stops, "ci")
	if ci.Count != 4 {
		t.Errorf("ci count = %d, want 4", ci.Count)
	}
	if ci.MedianMinutes == nil || *ci.MedianMinutes != 40 {
		t.Errorf("ci median = %v, want 40", ci.MedianMinutes)
	}
	// The stand still going that has already outstood the median counts with
	// the time it has stood so far, so a stage where nothing gets out does
	// not look fast.
	if ci.MedianStays != 4 {
		t.Errorf("ci median stays = %d, want 4", ci.MedianStays)
	}
	if ci.UsualMinutes == nil || *ci.UsualMinutes != 29.5 {
		t.Errorf("ci usual = %v, want 29.5 (median of 19,19,19,40,40,40)", ci.UsualMinutes)
	}
	// The oldest row has stood 190 minutes: past six times the usual (177)
	// and past the hour, so it is an old item, flagged by itself.
	if ci.Old != 1 {
		t.Errorf("ci old = %d, want 1", ci.Old)
	}
	if ci.OldestInStageMinutes != 190 {
		t.Errorf("ci oldest in stage = %v, want 190", ci.OldestInStageMinutes)
	}
	if ci.MedianInStageMinutes != 25 { // median of 30, 20, 10, 190
		t.Errorf("ci median in stage = %v, want 25", ci.MedianInStageMinutes)
	}
	if ci.OldestSinceOpenMinutes != 480 {
		t.Errorf("ci oldest since open = %v, want 480", ci.OldestSinceOpenMinutes)
	}
	review := stopsFind(t, stops, "review")
	if review.MedianMinutes != nil || review.UsualMinutes != nil || review.Old != 0 {
		t.Errorf("review = %+v, want no time and no old item under 3 stays", review)
	}
	if review.Count != 2 {
		t.Errorf("review count = %d, want 2", review.Count)
	}
	// Every comparison carries its source.
	for _, stop := range stops {
		if stop.Count > 0 && stop.Source == "" {
			t.Errorf("%s has no source", stop.Key)
		}
	}
	if !strings.Contains(ci.Source, "stays that ended in the last 24 hours") || !strings.Contains(ci.Source, "usual 30 minutes") || !strings.Contains(ci.Source, "flow record") {
		t.Errorf("ci source = %q, want the measure, the sample size and the record", ci.Source)
	}
}

// An item "Not moving" already reports is not said twice: its ref is left
// out of every age and of the old items.
func TestFlowStopsLeaveOutNotMovingRefs(t *testing.T) {
	now := stopsTestNow
	resp := &StageTrackerResponse{Items: []StageTrackerItem{
		stopsRow(10, simpleStageCI, now.Add(-30*time.Minute), now.Add(-5*time.Hour)),
		stopsRow(11, simpleStageCI, now.Add(-20*time.Minute), now.Add(-4*time.Hour)),
		stopsRow(12, simpleStageCI, now.Add(-500*time.Minute), now.Add(-9*time.Hour)),
	}}
	rows := flowStopRows(resp)
	lines := []autobalance.FlowLine{
		stopsStay("acme/console/issue#1", simpleStageCI, 40, now.Add(-time.Hour)),
		stopsStay("acme/console/issue#2", simpleStageCI, 40, now.Add(-2*time.Hour)),
		stopsStay("acme/console/issue#3", simpleStageCI, 40, now.Add(-3*time.Hour)),
		stopsStay("acme/console/issue#4", simpleStageCI, 19, now.Add(-48*time.Hour)),
		stopsStay("acme/console/issue#5", simpleStageCI, 19, now.Add(-49*time.Hour)),
		stopsStay("acme/console/issue#6", simpleStageCI, 19, now.Add(-50*time.Hour)),
	}
	reported := map[string]bool{"acme/console#12": true}
	stops := flowStops(flowMonitorStops, rows, flowReadStays(lines), reported, stopsSettings(), now)
	ci := stopsFind(t, stops, "ci")
	if ci.Old != 0 || ci.OldestInStageMinutes != 30 {
		t.Errorf("ci = %+v, want the reported row left out of the ages and the old items", ci)
	}
	if ci.Count != 3 {
		t.Errorf("ci count = %d, want 3: the count keeps every row, the ages do not", ci.Count)
	}
}

// A stop where nothing stands now — an empty board, or one every row of
// which another stop holds — has no oldest item and no median age, and must
// not take the card down reading them (hivecommons/hive#29082).
func TestFlowStopsEmptyAgesDoNotPanic(t *testing.T) {
	now := stopsTestNow
	rows := flowStopRows(&StageTrackerResponse{Items: []StageTrackerItem{
		stopsRow(10, simpleStageCI, now.Add(-30*time.Minute), now.Add(-5*time.Hour)),
	}})
	for name, board := range map[string][]flowStopRow{
		"empty board":   nil,
		"another stage": rows, // nothing at review, merging, ...
	} {
		stops := flowStops(flowMonitorStops, board, flowReadStays(nil), nil, stopsSettings(), now)
		review := stopsFind(t, stops, "review")
		if review.Count != 0 || review.OldestInStageMinutes != 0 || review.MedianInStageMinutes != 0 ||
			review.OldestSinceOpenMinutes != 0 || review.MedianSinceOpenMinutes != 0 {
			t.Errorf("%s: review = %+v, want no ages with nothing standing there", name, review)
		}
	}
}

// The old-item rule at its edges: past six times the usual and past an hour,
// either one alone is not enough, and without a usual there is no flag.
func TestFlowStopsOldItemEdges(t *testing.T) {
	now := stopsTestNow
	lines := []autobalance.FlowLine{
		stopsStay("k1", simpleStageCI, 10, now.Add(-time.Hour)),
		stopsStay("k2", simpleStageCI, 10, now.Add(-2*time.Hour)),
		stopsStay("k3", simpleStageCI, 10, now.Add(-3*time.Hour)),
	}
	read := flowReadStays(lines)
	row := func(since time.Time) []flowStopRow {
		return []flowStopRow{{key: "acme/console/issue#9", stage: simpleStageCI, since: since, opened: since, ref: "acme/console#9"}}
	}
	for _, c := range []struct {
		stood time.Duration
		old   int
	}{
		{59 * time.Minute, 0},  // past six times the usual, under the hour
		{60 * time.Minute, 0},  // at the hour, not past six times the usual
		{61 * time.Minute, 1},  // past both
		{600 * time.Minute, 1}, // far past
	} {
		stops := flowStops(flowMonitorStops, row(now.Add(-c.stood)), read, nil, stopsSettings(), now)
		if got := stopsFind(t, stops, "ci").Old; got != c.old {
			t.Errorf("stood %v: old = %d, want %d", c.stood, got, c.old)
		}
	}
	// Without a usual there is no flag, however long the stand.
	noUsual := flowStops(flowMonitorStops, row(now.Add(-72*time.Hour)), flowReadStays(nil), nil, stopsSettings(), now)
	if got := stopsFind(t, noUsual, "ci").Old; got != 0 {
		t.Errorf("no usual on the record: old = %d, want 0", got)
	}
}

// The slow step: of the stops that hold at least 3 items, the one with the
// longest median; with no median, the one holding the most; fewer than 3
// items everywhere, none.
func TestFlowSlowStepRules(t *testing.T) {
	cfg := stopsSettings()
	med := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		name  string
		stops []FlowStop
		key   string
	}{
		{"longest median of the busy stages", []FlowStop{
			{Key: "ci", Count: 5, MedianMinutes: med(40)},
			{Key: "review", Count: 10, MedianMinutes: med(25)},
			{Key: "merging", Count: 4},
		}, "ci"},
		{"first on a tie", []FlowStop{
			{Key: "ci", Count: 5, MedianMinutes: med(25)},
			{Key: "review", Count: 10, MedianMinutes: med(25)},
		}, "ci"},
		{"a stage with a median but under 3 items is not the slow one", []FlowStop{
			{Key: "ci", Count: 2, MedianMinutes: med(999)},
			{Key: "review", Count: 10},
		}, "review"},
		{"no median anywhere: the one holding the most", []FlowStop{
			{Key: "ci", Count: 5},
			{Key: "review", Count: 10},
		}, "review"},
		{"fewer than 3 items everywhere: none", []FlowStop{
			{Key: "ci", Count: 2, MedianMinutes: med(40)},
			{Key: "review", Count: 2},
		}, ""},
	} {
		got := flowSlowStep(c.stops, cfg, nil)
		if c.key == "" {
			if got != nil {
				t.Errorf("%s: slow step = %+v, want none", c.name, got)
			}
			continue
		}
		if got == nil || got.Key != c.key {
			t.Errorf("%s: slow step = %+v, want %s", c.name, got, c.key)
		}
	}
	// The sentence's source says the measure and the record.
	busy := []FlowStop{{Key: "ci", Count: 32, MedianMinutes: med(40), MedianStays: 57}}
	got := flowSlowStep(busy, cfg, nil)
	if !strings.Contains(got.Source, "median of 57 stays that ended in the last 24 hours") {
		t.Errorf("source = %q, want the measure, the sample size and the record", got.Source)
	}
}

// A job's wait for a runner is said beside the checks when the CI
// measurement of the one repository it covers has one, and only then: off,
// without samples or stale, nothing is said.
func TestFlowBuzzsawWait(t *testing.T) {
	now := stopsTestNow
	doc := json.RawMessage(`{"repo":"acme/buzzsaw","queue_seconds":{"p50":720,"n":57}}`)
	t.Setenv("HIVE_BUZZSAW_URL", "")
	if got := flowReadBuzzsawWait(nil, now, now); got.ok {
		t.Error("no document: ok")
	}
	if got := flowReadBuzzsawWait(doc, now.Add(-2*time.Hour), now); got.ok {
		t.Error("stale answer: ok")
	}
	if got := flowReadBuzzsawWait(json.RawMessage(`{"repo":"acme/buzzsaw","queue_seconds":{"n":0}}`), now, now); got.ok {
		t.Error("no samples: ok")
	}
	got := flowReadBuzzsawWait(doc, now.Add(-5*time.Minute), now)
	if !got.ok || got.minutes != 12 || got.repo != "acme/buzzsaw" {
		t.Errorf("wait = %+v, want 12 minutes for acme/buzzsaw", got)
	}
	// The wait rides the slow step when the checks are it.
	med := 40.0
	slow := flowSlowStep([]FlowStop{{Key: "ci", Count: 32, MedianMinutes: &med, MedianStays: 57}}, stopsSettings(), &got)
	if slow.WaitMinutes == nil || *slow.WaitMinutes != 12 || !strings.Contains(slow.Source, "for a runner") {
		t.Errorf("slow step = %+v, want the job wait beside the checks", slow)
	}
}

// The stops of a card narrowed to one workflow are that workflow's own
// columns, every column but the last, so a workflow with a column for a
// release candidate gets a stop for it; the whole hive's are the monitor's.
func TestWorkflowStopSets(t *testing.T) {
	b, err := os.ReadFile("../workflowmodel/testdata/models/techdocs.json")
	if err != nil {
		t.Fatal(err)
	}
	var m workflowmodel.Model
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	p, _, err := workflowmodel.Compile(&m)
	if err != nil {
		t.Fatal(err)
	}
	sets := workflowStopSets(p)
	if len(sets) != 4 || sets[0].key != "requested" || sets[3].key != "publishing" {
		t.Fatalf("sets = %+v, want every column of the techdocs model but the last", sets)
	}
	// A row is placed by its stage number, so two columns that share a board
	// column do not both count it.
	writing := sets[2]
	if len(writing.numbers) == 0 {
		t.Fatal("the writing column carries no stage numbers")
	}
	rows := []flowStopRow{
		{key: "a", number: writing.numbers[0], stage: simpleStageFor(writing.numbers[0], false), ref: "a"},
		{key: "b", number: writing.numbers[len(writing.numbers)-1], stage: simpleStageFor(writing.numbers[len(writing.numbers)-1], false), ref: "b"},
	}
	stops := flowStops(sets, rows, flowStayRead{}, nil, stopsSettings(), stopsTestNow)
	if got := stopsFind(t, stops, "writing").Count; got != 2 {
		t.Errorf("writing count = %d, want 2", got)
	}
	for _, key := range []string{"requested", "analysis", "publishing"} {
		if got := stopsFind(t, stops, key).Count; got != 0 {
			t.Errorf("%s count = %d, want 0", key, got)
		}
	}
	// The monitor's stops are the whole hive's, whatever is bound.
	if len(flowMonitorStops) != 5 || flowMonitorStops[0].key != "ready" || flowMonitorStops[4].key != "merging" {
		t.Fatalf("monitor stops = %+v", flowMonitorStops)
	}
}

// The track: a step whose stage ahead was measured moves its dots, slower
// for longer; one that was not stands still. Dots bunch when more came into
// the stage ahead than left it, and stop at the stop for old items, up to 3.
func TestFlowTrackSteps(t *testing.T) {
	now := stopsTestNow
	read := flowReadStays([]autobalance.FlowLine{
		stopsStay("k1", simpleStageCI, 40, now.Add(-30*time.Minute)),
	})
	rows := []flowStopRow{{key: "k2", stage: simpleStageMerge, since: now.Add(-30 * time.Minute), ref: "k2"}}
	stops := []FlowStop{{Key: "ready"}, {Key: "working"}, {Key: "ci"}, {Key: "review"}, {Key: "merging", Old: 5}}
	steps := flowTrackSteps(stops, flowMonitorStops, read, rows, FlowQueue{}, now)
	if len(steps) != 3 {
		t.Fatalf("steps = %d, want 3", len(steps))
	}
	if steps[0].SpeedSeconds != nil {
		t.Error("the time through Open is not measured: its dots stand still")
	}
	if steps[1].SpeedSeconds == nil {
		t.Error("the working stages were measured: the middle step\u2019s dots move")
	}
	if s := steps[1].SpeedSeconds; s != nil && (*s < 3 || *s > 9) {
		t.Errorf("speed = %v, want between 3 and 9 seconds", *s)
	}
	if steps[2].Stuck != 3 {
		t.Errorf("stuck = %d, want 3, one dot for each old item up to 3", steps[2].Stuck)
	}
	// A stand began at merging in the last hour and none ended: more came
	// into the stage ahead than left it, so the dots bunch.
	if !steps[2].Bunch {
		t.Error("more came into merging than left: the last step\u2019s dots bunch")
	}
	// No history: every step stands still and nothing bunches.
	quietStops := []FlowStop{{Key: "ready"}, {Key: "working"}, {Key: "ci"}, {Key: "review"}, {Key: "merging"}}
	quiet := flowTrackSteps(quietStops, flowMonitorStops, flowStayRead{}, nil, FlowQueue{}, now)
	for i, step := range quiet {
		if step.SpeedSeconds != nil || step.Bunch || step.Stuck != 0 {
			t.Errorf("quiet step %d = %+v, want still, unbunched, no stopped dots", i, step)
		}
	}
	// The speed mapping: a minute is the quickest, an hour the slowest.
	if got := flowTrackSpeedSeconds(0.5); got != 3 {
		t.Errorf("speed at half a minute = %v, want 3", got)
	}
	if got := flowTrackSpeedSeconds(90); got != 9 {
		t.Errorf("speed at an hour and a half = %v, want 9", got)
	}
	if got := flowTrackSpeedSeconds(10); got <= 3 || got >= 9 {
		t.Errorf("speed at ten minutes = %v, want between the two", got)
	}
}

// Two answers a minute apart are the same: the ages are read on a clock
// truncated to the hour, so an answer does not change because time passes.
func TestFlowStopsTwoAnswersAMinuteApart(t *testing.T) {
	now := stopsTestNow
	resp := &StageTrackerResponse{Items: []StageTrackerItem{
		stopsRow(10, simpleStageCI, now.Add(-30*time.Minute), now.Add(-5*time.Hour)),
		stopsRow(11, simpleStageCI, now.Add(-20*time.Minute), now.Add(-4*time.Hour)),
		stopsRow(12, simpleStageCI, now.Add(-190*time.Minute), now.Add(-8*time.Hour)),
	}}
	lines := []autobalance.FlowLine{
		stopsStay("acme/console/issue#1", simpleStageCI, 40, now.Add(-time.Hour)),
		stopsStay("acme/console/issue#2", simpleStageCI, 40, now.Add(-2*time.Hour)),
		stopsStay("acme/console/issue#3", simpleStageCI, 40, now.Add(-3*time.Hour)),
	}
	read := flowReadStays(lines)
	rows := flowStopRows(resp)
	first, _ := json.Marshal(flowStops(flowMonitorStops, rows, read, nil, stopsSettings(), now))
	second, _ := json.Marshal(flowStops(flowMonitorStops, rows, read, nil, stopsSettings(), now.Add(time.Minute)))
	if string(first) != string(second) {
		t.Errorf("a minute apart the answers differ:\n%s\n%s", first, second)
	}
}
