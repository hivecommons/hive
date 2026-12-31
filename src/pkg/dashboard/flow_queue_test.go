package dashboard

import (
	"fmt"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// Whether the open work grows or shrinks (hivecommons/hive#28887).

var queueNow = time.Date(2026, 12, 30, 20, 40, 0, 0, time.UTC)

func queueKeys(from, to int) []string {
	var keys []string
	for i := from; i < to; i++ {
		keys = append(keys, fmt.Sprintf("acme/console/pr#%03d", i))
	}
	return keys
}

func queueSample(h *flowHistory, keys []string, stages map[string]int, at time.Time) {
	open := len(keys)
	h.NoteOpen(keys, at)
	h.Sample(flowMovingSample{Open: &open, Stages: stages}, at)
}

func intOf(n int) *int { return &n }

func sum(series []*int) (total, hours int) {
	for _, v := range series {
		if v != nil {
			total, hours = total+*v, hours+1
		}
	}
	return total, hours
}

// What came in minus what left is the change in the open count, also across a
// restart, and the first reading claims nothing about the time before it.
func TestFlowQueueAddsUpAcrossARestart(t *testing.T) {
	path := flowTestPath(t)
	stages := map[string]int{simpleStageCI: 1}
	at := queueNow.Add(-90 * time.Minute)
	h := newFlowHistory(path)
	queueSample(h, queueKeys(0, 100), stages, at)
	if s := h.MovingSince(at); len(s) != 1 || s[0].In != nil || s[0].Out != nil {
		t.Fatalf("first reading = %+v, want no numbers for what came before", s)
	}
	queueSample(h, queueKeys(10, 115), stages, at.Add(15*time.Minute)) // 15 in, 10 out
	h.NoteOpen(queueKeys(10, 118), at.Add(20*time.Minute))             // 3 in, kept until the next sample
	h.RecordOpened([]flowOpenedIssue{flowIssue(1, at)}, at.Add(20*time.Minute))
	h = newFlowHistory(path)                                           // a restart
	queueSample(h, queueKeys(30, 118), stages, at.Add(35*time.Minute)) // 20 out

	q := flowQueue(h.MovingSince(at), intOf(88), queueNow)
	in, _ := sum(q.Arriving)
	out, _ := sum(q.Leaving)
	if in != 18 || out != 30 || 100+in-out != 88 {
		t.Fatalf("in %d, out %d; want 18 and 30, which take 100 to 88", in, out)
	}
}

func TestFlowQueueLeavesGapsAsGaps(t *testing.T) {
	h := newFlowHistory("")
	stages := map[string]int{simpleStageCI: 1}
	queueSample(h, queueKeys(0, 10), stages, queueNow.Add(-5*time.Hour))
	queueSample(h, queueKeys(0, 40), stages, queueNow.Add(-10*time.Minute)) // five silent hours
	q := flowQueue(h.MovingSince(queueNow.Add(-24*time.Hour)), intOf(40), queueNow)
	if _, hours := sum(q.Arriving); hours != 0 {
		t.Errorf("30 items are dated although nobody watched for five hours: %d hours", hours)
	}
	recorded := 0
	for _, hour := range q.Hours {
		if hour.Counts != nil {
			recorded++
		}
	}
	if len(q.Hours) != 24 || recorded != 2 {
		t.Errorf("%d of %d hours recorded, want 2 of 24", recorded, len(q.Hours))
	}
	if q.Change != nil {
		t.Errorf("change = %d from a reading five hours old", *q.Change)
	}
	// An incomplete board has no stages, and what came and went waits.
	h.Sample(flowMovingSample{Moving: 1}, queueNow.Add(10*time.Minute))
	if s := h.MovingSince(queueNow); len(s) != 1 || s[0].In != nil {
		t.Errorf("a sample of an incomplete board = %+v", s)
	}
}

// A complete board with nothing staged still records its hour: an empty stage
// count is a reading, not a gap, also across a restart.
func TestFlowQueueKeepsAnEmptyStageCountAcrossARestart(t *testing.T) {
	path := flowTestPath(t)
	h := newFlowHistory(path)
	queueSample(h, nil, map[string]int{}, queueNow.Add(-10*time.Minute))
	h = newFlowHistory(path) // a restart
	q := flowQueue(h.MovingSince(queueNow.Add(-time.Hour)), intOf(0), queueNow)
	last := q.Hours[len(q.Hours)-1]
	if last.Counts == nil {
		t.Fatalf("this hour = %+v, want one with nothing staged recorded", last)
	}
	for _, n := range last.Counts {
		if n != 0 {
			t.Errorf("count %d in an hour nothing was staged in", n)
		}
	}
}

func TestFlowQueueChange(t *testing.T) {
	open := 185
	for ago, want := range map[time.Duration]bool{59 * time.Minute: false, 60 * time.Minute: true, 90 * time.Minute: true, 91 * time.Minute: false} {
		q := flowQueue([]flowMovingSample{{At: queueNow.Add(-ago), Open: &open}}, intOf(197), queueNow)
		if (q.Change != nil) != want || want && *q.Change != 12 {
			t.Errorf("a reading %s old: change = %v, want one: %v", ago, q.Change, want)
		}
	}
}

// The bands count the monitor's rows by the monitor's columns.
func TestFlowStageCounts(t *testing.T) {
	items := []StageTrackerItem{flowRow(1, simpleStageCI, "moving"), flowRow(2, simpleStageCI, "stuck"), flowRow(3, simpleStageReview, "asks"), {Kind: "pr", Repo: "acme/console", Number: 4}}
	got := flowStageCounts(items)
	if got[simpleStageCI] != 2 || got[simpleStageReview] != 1 || len(got) != 2 {
		t.Fatalf("counts = %v", got)
	}
	if len(flowOpenKeys(items)) != 4 {
		t.Error("the open set must hold every item the open count counts")
	}
	q := flowQueue([]flowMovingSample{{At: queueNow, Stages: got}}, intOf(4), queueNow)
	last := q.Hours[len(q.Hours)-1]
	if !last.At.Equal(queueNow.Truncate(time.Hour)) || len(last.Counts) != len(q.Stages) || last.Counts[4] != 2 {
		t.Errorf("this hour = %+v for %v", last, q.Stages)
	}
}

// A partial scan, or the board of before a restart, is not compared and not
// kept as the reading a later one is compared with.
func TestFlowQueueReadsOnlyACompleteBoard(t *testing.T) {
	hourAgo := []flowMovingSample{{At: queueNow.Add(-time.Hour), Open: intOf(185)}}
	if q := flowQueue(hourAgo, nil, queueNow); q.Change != nil {
		t.Errorf("change = %d without a board", *q.Change)
	}
	resp := &StageTrackerResponse{OpenIssues: 122, OpenPRs: 75}
	if got := flowBoardOpen(resp); got == nil || *got != 197 {
		t.Errorf("open = %v, want 197", got)
	}
	resp.freshness.restoredAt = queueNow
	if got := flowBoardOpen(resp); got != nil {
		t.Errorf("open = %d from the board of before a restart", *got)
	}

	s, _, now := flowPanelServer(t)
	status := minimalPayload()
	partial := &StageTrackerResponse{OpenIssues: 5, OpenPRs: 25, OpenCountsStaleReason: "scan failed", Health: &askpolicy.Health{Moving: 5}}
	s.stageTrackerFlow(partial, status, now)
	if samples := s.flowHistory().MovingSince(now.Add(-time.Minute)); len(samples) != 1 || samples[0].Open != nil || samples[0].Stages != nil {
		t.Errorf("samples = %+v, want one without an open count", samples)
	}
}

// What came in is in the same clock hour as the stages of that reading.
func TestFlowQueueChartsShareTheirHours(t *testing.T) {
	at := queueNow.Truncate(time.Hour).Add(-10 * time.Minute) // the hour before, less than an hour ago
	q := flowQueue([]flowMovingSample{{At: at, In: intOf(3), Out: intOf(1), Stages: map[string]int{simpleStageCI: 1}}}, nil, queueNow)
	n := len(q.Hours) - 2
	if q.Hours[n].Counts == nil || q.Arriving[n] == nil || *q.Arriving[n] != 3 || q.Arriving[n+1] != nil {
		t.Errorf("arriving %v, hours %+v: want both in the hour before this one", q.Arriving, q.Hours[n:])
	}
}
