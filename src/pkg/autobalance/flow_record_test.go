package autobalance

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

var recordStart = time.Date(2026, 12, 31, 9, 10, 0, 0, time.UTC)

func recordItem(key, stage string, working bool) FlowItem {
	return FlowItem{Key: key, Stage: stage, Working: working, Tags: FlowTags{Repo: "acme/console", Workflow: "default", Author: FlowAuthorHive}}
}

func recordKinds(lines []FlowLine, kind string) []FlowLine {
	var out []FlowLine
	for _, l := range lines {
		if l.Kind == kind {
			out = append(out, l)
		}
	}
	return out
}

func TestFlowRecordStays(t *testing.T) {
	dir := t.TempDir()
	at := func(minutes int) time.Time { return recordStart.Add(time.Duration(minutes) * time.Minute) }
	f := OpenFlowRecorder(dir)
	f.Observe([]FlowItem{recordItem("a", "CI", true)}, at(0))
	f.Observe([]FlowItem{recordItem("a", "CI", true), recordItem("b", "CI", true)}, at(10))
	// b is on hold for 10 of its 30 minutes in CI, and the hive restarts.
	f.Observe([]FlowItem{recordItem("a", "Review", true), recordItem("b", "CI", false)}, at(20))
	f = OpenFlowRecorder(dir)
	f.Observe([]FlowItem{recordItem("a", "Review", true), recordItem("b", "CI", true)}, at(30))
	f.Observe([]FlowItem{recordItem("b", "Review", true)}, at(40))

	lines := f.Lines(recordStart)
	stays := recordKinds(lines, FlowLineStay)
	if len(stays) != 2 {
		t.Fatalf("stays = %+v, want a's Review and b's CI, not a's CI whose start was not seen", stays)
	}
	if s := stays[1]; s.Key != "a" || s.Stage != "Review" || s.At.Sub(s.Since) != 20*time.Minute || s.IdleSeconds != 0 {
		t.Errorf("a = %+v", s)
	}
	if s := stays[0]; s.Key != "b" || s.Stage != "CI" || s.At.Sub(s.Since) != 30*time.Minute || s.IdleSeconds != 600 || s.Repo != "acme/console" || s.Author != FlowAuthorHive {
		t.Errorf("b = %+v", s)
	}
	if in, out := recordKinds(lines, FlowLineIn), recordKinds(lines, FlowLineOut); len(in) != 1 || in[0].Key != "b" || len(out) != 1 || out[0].Key != "a" {
		t.Errorf("in %+v, out %+v", in, out)
	}
}

// After a long silence nobody knows when anything happened.
func TestFlowRecordGap(t *testing.T) {
	f := OpenFlowRecorder(t.TempDir())
	f.Observe([]FlowItem{recordItem("a", "CI", true)}, recordStart)
	f.Observe([]FlowItem{recordItem("a", "CI", true), recordItem("b", "CI", true)}, recordStart.Add(5*time.Minute))
	later := recordStart.Add(5*time.Minute + flowRecordGapMax + time.Second)
	f.Observe([]FlowItem{recordItem("b", "Review", true), recordItem("c", "CI", true)}, later)
	f.Observe([]FlowItem{recordItem("c", "CI", true)}, later.Add(10*time.Minute))
	lines := f.Lines(recordStart)
	if stays := recordKinds(lines, FlowLineStay); len(stays) != 0 {
		t.Errorf("stays = %+v, want none: no start was seen", stays)
	}
	if in, out := recordKinds(lines, FlowLineIn), recordKinds(lines, FlowLineOut); len(in) != 1 || len(out) != 1 || out[0].Key != "b" {
		t.Errorf("in %+v, out %+v, want b in before the gap and b out after it", in, out)
	}
}

func TestFlowRecordAgesAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	f := OpenFlowRecorder(dir)
	a := recordItem("a", "Claimed", true)
	a.Opened = recordStart.Add(-time.Hour)
	held := recordItem("old", "Claimed", false)
	held.Opened = recordStart.Add(-100 * time.Hour)
	f.Observe([]FlowItem{held}, recordStart)
	f.Observe([]FlowItem{held, a}, recordStart.Add(5*time.Minute))
	a.Working = false
	f.Observe([]FlowItem{held, a}, recordStart.Add(15*time.Minute))
	a.Working = true
	a.Stage = "PR in progress"
	f.Observe([]FlowItem{held, a}, recordStart.Add(25*time.Minute))
	// The first reading of the next hour sees the two parts of the same stop.
	f = OpenFlowRecorder(dir)
	unknown := recordItem("unknown", a.Stage, true)
	f.Observe([]FlowItem{held, a, unknown}, recordStart.Add(50*time.Minute))
	reads := recordKinds(OpenFlowRecorder(dir).Lines(recordStart), FlowLineRead)
	if len(reads) != 3 || reads[0].Ages != nil || reads[2].Ages != nil {
		t.Fatalf("readings: %+v", reads)
	}
	r := reads[1]
	if r.Count != 2 || r.Ages == nil || len(r.Ages.Opened) != 1 || r.Ages.Opened[0] != 110*60 {
		t.Fatalf("opening ages: %+v", r.Ages)
	}
	if len(r.Ages.Standing) != 2 || r.Ages.Standing[0].Seconds != 25*60 || r.Ages.Standing[0].Previous == nil || r.Ages.Standing[0].Previous.Seconds != 10*60 {
		t.Fatalf("standing ages: %+v", r.Ages.Standing)
	}
	// The same samples read from disk and pending after a failed save count once.
	f.pending = append(f.pending, r)
	if got := recordKinds(f.Lines(recordStart), FlowLineRead); len(got) != 3 {
		t.Errorf("repeated reading: %+v", got)
	}
}

// One reading for each clock hour, a count for each combination that occurs.
func TestFlowRecordReadings(t *testing.T) {
	f := OpenFlowRecorder(t.TempDir())
	person := recordItem("c", "CI", true)
	person.Tags.EndUser, person.Tags.Author = true, FlowAuthorContributor
	board := []FlowItem{recordItem("a", "CI", true), recordItem("b", "CI", true), person, recordItem("d", "", false)}
	f.Observe(board, recordStart)
	f.Observe(board, recordStart.Add(40*time.Minute))
	f.Observe(nil, recordStart.Add(55*time.Minute))
	reads := recordKinds(f.Lines(recordStart), FlowLineRead)
	total := 0
	for _, l := range reads[:len(reads)-1] {
		total += l.Count
	}
	if len(reads) != 4 || total != 4 {
		t.Fatalf("reads = %+v, want 3 combinations of 4 items at 09, and an empty board at 10", reads)
	}
	if last := reads[3]; last.Count != 0 || last.At.Hour() != 10 {
		t.Errorf("the empty board = %+v, want a line that says it was read", last)
	}
}

func TestFlowRecordFiles(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, recordStart.Add(-FlowRecordRetention-48*time.Hour).Format(flowRecordDay)+flowRecordExt)
	kept := filepath.Join(dir, recordStart.Add(-FlowRecordRetention+time.Hour).Format(flowRecordDay)+flowRecordExt)
	for _, name := range []string{old, kept} {
		if err := os.WriteFile(name, []byte("not json\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := OpenFlowRecorder(dir)
	f.Observe([]FlowItem{recordItem("a", "CI", true)}, recordStart)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("a day past the retention is still there")
	}
	if _, err := os.Stat(kept); err != nil {
		t.Error("a day inside the retention is gone")
	}
	// A crash between the two writes repeats a line; it counts once.
	day := filepath.Join(dir, recordStart.Format(flowRecordDay)+flowRecordExt)
	data, err := os.ReadFile(day)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(day, append(append(data, data...), "{broken\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if lines := f.Lines(time.Time{}); len(lines) != 1 {
		t.Errorf("lines = %+v, want the one reading once", lines)
	}
}

// No volume, no record, and no harm.
func TestFlowRecordWithoutADirectory(t *testing.T) {
	f := OpenFlowRecorder("")
	f.Observe([]FlowItem{recordItem("a", "CI", true)}, recordStart)
	var none *FlowRecorder
	none.Observe(nil, recordStart)
	if f.Lines(time.Time{}) != nil || none.Lines(time.Time{}) != nil {
		t.Error("lines without a directory")
	}
}
