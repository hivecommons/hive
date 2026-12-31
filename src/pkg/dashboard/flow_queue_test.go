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

func sum(series []*int) (total, hours int) {
	for _, v := range series {
		if v != nil {
			total, hours = total+*v, hours+1
		}
	}
	return total, hours
}

func openOf(n int) *int { return &n }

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

	q := flowQueue(h.MovingSince(at), openOf(88), queueNow)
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
	q := flowQueue(h.MovingSince(queueNow.Add(-24*time.Hour)), openOf(40), queueNow)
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

func TestFlowQueueChange(t *testing.T) {
	hourAgo, now := 185, 197
	for ago, want := range map[time.Duration]bool{59 * time.Minute: false, 60 * time.Minute: true, 90 * time.Minute: true, 91 * time.Minute: false} {
		q := flowQueue([]flowMovingSample{{At: queueNow.Add(-ago), Open: &hourAgo}}, openOf(now), queueNow)
		if (q.Change != nil) != want || want && *q.Change != 12 {
			t.Errorf("a reading %s old: change = %v, want one: %v", ago, q.Change, want)
		}
	}
	// A board that was not read now — a partial scan, or the snapshot of
	// before a restart — says nothing, however old the reading is.
	for _, open := range []*int{nil, openOf(90)} {
		if q := flowQueue([]flowMovingSample{{At: queueNow.Add(-time.Hour), Open: &hourAgo}}, open, queueNow); q.Change != nil {
			t.Errorf("change = %d from a board that was not read now", *q.Change)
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
	q := flowQueue([]flowMovingSample{{At: queueNow, Stages: got}}, openOf(4), queueNow)
	last := q.Hours[len(q.Hours)-1]
	if !last.At.Equal(queueNow.Truncate(time.Hour)) || len(last.Counts) != len(q.Stages) || last.Counts[4] != 2 {
		t.Errorf("this hour = %+v for %v", last, q.Stages)
	}
}

// An incomplete scan is not read: the Change under Open holds rather than
// difference a partial board against a complete reading, and the partial count
// is not kept as the reading the next hour is compared with either.
func TestFlowQueueIncompleteScanNotRead(t *testing.T) {
	s, _, now := flowPanelServer(t)
	status := minimalPayload()
	status.Governor.Mode = "busy"
	hourAgo := 185
	s.flowHistory().Sample(flowMovingSample{Moving: 5, Open: &hourAgo}, now.Add(-65*time.Minute))
	board := func(stale string) *StageTrackerResponse {
		resp := &StageTrackerResponse{OpenIssues: 122, OpenPRs: 75, Health: &askpolicy.Health{Moving: 5}}
		if stale != "" {
			resp.OpenIssues, resp.OpenPRs, resp.OpenCountsStaleReason = 5, 25, stale
		}
		return resp
	}
	// The scan fails: nothing is said now...
	out := s.stageTrackerFlow(board("The repository scan has not returned a complete, current list."), status, now)
	if q := out.Control.Queue; q.Change != nil {
		t.Errorf("change = %d while the scan was incomplete", *q.Change)
	}
	// ...and the partial count is not recorded as a reading.
	samples := s.flowHistory().MovingSince(now.Add(-time.Minute))
	if len(samples) != 1 || samples[0].Open != nil || samples[0].Person == nil {
		t.Errorf("samples = %+v, want the incomplete board to leave no open count", samples)
	}
	// The scan returns: the change is said again, from complete readings only.
	out = s.stageTrackerFlow(board(""), status, now.Add(flowMovingSampleInterval))
	if q := out.Control.Queue; q.Change == nil || *q.Change != 12 {
		t.Errorf("change = %v, want 12 more open than an hour ago", q.Change)
	}
}
