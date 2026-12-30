package retro

import (
	"bytes"
	"compress/gzip"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
)

func TestAdvisorDecisionStoreLaneEndToEnd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "knowledge-advisor-decisions.jsonl")
	w := NewAdvisorDecisionStore(path)
	w.Record(AdvisorDecisionRecord{Agent: "dev", Kick: "dev#1", Refs: []string{"o/r#1"}, Mode: "rank", Outcome: "held-out", Slug: "s1"})
	w.Record(AdvisorDecisionRecord{Agent: "dev", Kick: "dev#2", Refs: []string{"o/r#1"}, Mode: "rank", Outcome: "held-out"})
	w.Record(AdvisorDecisionRecord{Agent: "dev", Kick: "dev#3", Refs: []string{"o/r#2", "o/r#9"}, Mode: "rank", Outcome: "held-out"})
	w.Record(AdvisorDecisionRecord{Agent: "dev", Kick: "dev#4", Refs: []string{"O/R#2"}, Mode: "rank", Outcome: "delivered", Slug: "s2"})
	w.Record(AdvisorDecisionRecord{Agent: "", Kick: "dev#5", Refs: []string{"o/r#3"}, Mode: "rank", Outcome: "delivered"})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// A kill mid-write leaves a truncated final line; the reload skips it.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"ts":"x","agent":"dev","kick":"dev#6","refs":["o/r#3"`)
	_ = f.Close()

	store := NewAdvisorDecisionStore(path)
	t.Cleanup(func() { _ = store.Close() })

	source := newStore(t, "decisions-source")
	retroStore := newStore(t, "decisions-retro")
	for _, b := range []struct {
		issue, pr string
		fix       int
	}{{"o/r#1", "o/r#11", 4}, {"o/r#2", "o/r#12", 2}, {"o/r#3", "o/r#13", 1}} {
		bd, err := source.Create("work "+b.issue, beads.TypeTask, beads.PriorityMedium, "scanner", b.issue)
		if err != nil {
			t.Fatal(err)
		}
		fix := b.fix
		if err := source.Update(bd.ID, func(x *beads.Bead) {
			x.Status = beads.StatusClosed
			x.Metadata = map[string]interface{}{"pr_ref": b.pr, "pr_state": "merged", "fix_attempts": itoa(fix), "kicks_received": "2", "claimed_at": "2026-12-01T00:00:00Z"}
		}); err != nil {
			t.Fatal(err)
		}
	}
	lane := NewLane(map[string]*beads.Store{"scanner": source, Actor: retroStore}, retroStore, nil, nil, Config{ScanIntervalS: 1}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	lane.SetAdvisorDecisions(store)

	arms := map[string]string{}
	for _, b := range source.AllClosed() {
		r := Reconstruct(b, nil, nil)
		ApplyAdvisorDecisions(&r, store)
		arms[r.IssueRef] = r.AdvisorArm
	}
	if want := map[string]string{"o/r#1": "holdout", "o/r#2": "mixed", "o/r#3": "none"}; !reflect.DeepEqual(arms, want) {
		t.Fatalf("arms = %v, want %v", arms, want)
	}
	got := lane.AdvisorArmSummary()
	want := []ArmSummary{
		{Arm: "none", Beads: 1, MeanFixAttempts: 1, MeanCIFailureCount: 1, MeanKicksReceived: 2},
		{Arm: "holdout", Beads: 1, MeanFixAttempts: 4, MeanCIFailureCount: 4, MeanKicksReceived: 2},
		{Arm: "mixed", Beads: 1, MeanFixAttempts: 2, MeanCIFailureCount: 2, MeanKicksReceived: 2},
	}
	if len(got) != len(want) {
		t.Fatalf("summary = %+v, want %+v", got, want)
	}
	for i, a := range got {
		w := want[i]
		// The counters compare exactly; claim-to-close only loosely, since the
		// beads close microseconds after they are created.
		if a.Arm != w.Arm || a.Beads != w.Beads || a.MeanFixAttempts != w.MeanFixAttempts || a.MeanCIFailureCount != w.MeanCIFailureCount || a.MeanKicksReceived != w.MeanKicksReceived {
			t.Fatalf("summary[%d] = %+v, want %+v", i, a, w)
		}
		if a.ClaimToCloseSamples != w.Beads || a.MeanClaimToCloseHours <= 0 {
			t.Fatalf("summary[%d] claim-to-close = %+v, want a sample per bead and a positive mean", i, a)
		}
	}
}

// TestAdvisorDecisionStoreLoadsRotatedBackups covers the restart path fixed in
// hivecommons/hive#28619: the decisions that already rotated out of the active
// file live only in the gzipped lumberjack backups, and a reopened store must
// still find them, oldest first, up to the in-memory cap.
func TestAdvisorDecisionStoreLoadsRotatedBackups(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "knowledge-advisor-decisions.jsonl")

	// Two rotated backups, named as lumberjack names them. Only the gzipped
	// shape occurs in production (Compress: true), but the plain one covers
	// the window before the async compression runs.
	writeBackup := func(name string, records ...string) {
		t.Helper()
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		for _, rec := range records {
			_, _ = zw.Write([]byte(rec + "\n"))
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writePlain := func(name string, records ...string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Join(records, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeBackup("knowledge-advisor-decisions-2026-12-10T10-00-00.000.jsonl.gz",
		`{"ts":"2026-12-10T10:00:00Z","agent":"dev","kick":"dev#1","refs":["o/r#1"],"mode":"rank","arm":"holdout","outcome":"held-out"}`)
	// A backup caught in lumberjack's async-compression window exists both
	// plain and gzipped; the plain copy is the complete one, so the store
	// must read it once, not twice.
	writeBackup("knowledge-advisor-decisions-2026-12-15T10-00-00.000.jsonl.gz",
		`{"ts":"2026-12-15T10:00:00Z","agent":"dev","kick":"dev#6","refs":["o/r#3"],"mode":"rank","arm":"holdout","outcome":"held-out"}`)
	writePlain("knowledge-advisor-decisions-2026-12-15T10-00-00.000.jsonl",
		`{"ts":"2026-12-15T10:00:00Z","agent":"dev","kick":"dev#6","refs":["o/r#3"],"mode":"rank","arm":"holdout","outcome":"held-out"}`)
	writePlain("knowledge-advisor-decisions-2026-12-20T10-00-00.000.jsonl",
		`{"ts":"2026-12-20T10:00:00Z","agent":"dev","kick":"dev#2","refs":["o/r#2"],"mode":"rank","arm":"deliver","outcome":"delivered"}`,
		`not json at all`)
	// A name matching the backup glob whose rotation stamp does not parse is
	// not a backup and is left alone.
	writePlain("knowledge-advisor-decisions-notes.jsonl", `{"ts":"2026-12-21T10:00:00Z","agent":"dev","kick":"dev#9","refs":["o/r#9"],"mode":"rank","arm":"deliver","outcome":"delivered"}`)
	// The active file carries the newest decisions, plus a truncated tail.
	if err := os.WriteFile(path, []byte(
		`{"ts":"2026-12-30T10:00:00Z","agent":"dev","kick":"dev#3","refs":["o/r#1"],"mode":"rank","arm":"holdout","outcome":"held-out"}`+"\n"+
			`{"ts":"2026-12-30T11:00:00Z","agent":"dev","kick":"dev#4","refs":["o/r#2"],"mode":"rank","arm":"deliver","outcome":"delivered"}`+"\n"+
			`{"ts":"x","agent":"dev","kick":"dev#5","refs":["o/r#2"`), 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewAdvisorDecisionStore(path)
	t.Cleanup(func() { _ = store.Close() })
	if got := store.AdvisorDecisions("o/r#1"); len(got) != 2 {
		t.Fatalf("o/r#1 decisions = %+v, want the rotated and the active one", got)
	}
	if got := store.AdvisorDecisions("o/r#2"); len(got) != 2 {
		t.Fatalf("o/r#2 decisions = %+v, want the plain-backup and the active one", got)
	}
	if got := store.AdvisorDecisions("o/r#3"); len(got) != 1 {
		t.Fatalf("o/r#3 decisions = %+v, want the backup counted once although it exists plain and gzipped", got)
	}
	if got := store.AdvisorDecisions("o/r#9"); got != nil {
		t.Fatalf("o/r#9 decisions = %+v, want none: a name without a rotation stamp is not a backup", got)
	}
	sum := store.Summarize(time.Time{})
	if sum.Total != 5 || sum.FirstDecision != "2026-12-10T10:00:00Z" || sum.LastDecision != "2026-12-30T11:00:00Z" {
		t.Fatalf("summary = %+v, want 5 decisions spanning the backups and the active file", sum)
	}
}

// TestAdvisorDecisionStoreRingCapSpansBackups covers the in-memory limit: the
// ring keeps its cap of newest records however many the backups hold, so the
// oldest rotate out of memory exactly as they do while running.
func TestAdvisorDecisionStoreRingCapSpansBackups(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "decisions.jsonl")
	record := func(ref string) string {
		return `{"ts":"2026-12-01T00:00:00Z","agent":"dev","kick":"k","refs":["` + ref + `"],"mode":"rank","arm":"holdout","outcome":"held-out"}`
	}
	var backup strings.Builder
	// The oldest cap-worth of records, plus 100 more that must drop out.
	for i := 0; i < 100; i++ {
		backup.WriteString(record("o/r#0") + "\n")
	}
	for i := 0; i < advisorDecisionsRingCap; i++ {
		backup.WriteString(record("o/r#1") + "\n")
	}
	// Named as lumberjack names backups, <stem>-<stamp><ext>: the stamp sits
	// between the stem and the extension, not after the extension.
	if err := os.WriteFile(filepath.Join(dir, "decisions-2026-12-01T00-00-00.000.jsonl"), []byte(backup.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	var active strings.Builder
	for i := 0; i < 50; i++ {
		active.WriteString(record("o/r#2") + "\n")
	}
	if err := os.WriteFile(path, []byte(active.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewAdvisorDecisionStore(path)
	t.Cleanup(func() { _ = store.Close() })
	sum := store.Summarize(time.Time{})
	if sum.Total != advisorDecisionsRingCap {
		t.Fatalf("total = %d, want the ring cap %d", sum.Total, advisorDecisionsRingCap)
	}
	if got := store.AdvisorDecisions("o/r#0"); got != nil {
		t.Fatalf("oldest backup decisions = %d, want 0: the ring keeps only its cap of newest records", len(got))
	}
	if got := len(store.AdvisorDecisions("o/r#1")); got != advisorDecisionsRingCap-50 {
		t.Fatalf("newer backup decisions = %d, want %d", got, advisorDecisionsRingCap-50)
	}
	if got := len(store.AdvisorDecisions("o/r#2")); got != 50 {
		t.Fatalf("active-file decisions = %d, want all 50", got)
	}
}

func TestAdvisorDecisionStoreRecordFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "decisions.jsonl")
	s := NewAdvisorDecisionStore(path)
	s.Record(AdvisorDecisionRecord{Agent: "dev", Kick: "dev#1", Refs: []string{"hive#7"}, Mode: "shadow", Outcome: "delivered", Slug: "a"})
	s.Record(AdvisorDecisionRecord{Agent: "dev", Kick: "dev#2", Refs: []string{"o/r#8"}, Mode: "rank", Outcome: "null"})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %d, want 2:\n%s", len(lines), data)
	}
	for _, want := range []string{`"arm":"shadow"`, `"arm":"deliver"`, `"ts":"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("store missing %s:\n%s", want, data)
		}
	}
	// An owner-less ref ("repo#N") still joins to the bead's qualified ref.
	if got := s.AdvisorDecisions("hivecommons/hive#7"); len(got) != 1 || got[0].Mode != "shadow" {
		t.Errorf("short ref decisions = %+v", got)
	}
	if got := s.AdvisorDecisions(""); got != nil {
		t.Errorf("empty ref decisions = %+v", got)
	}
	var nilStore *AdvisorDecisionStore
	nilStore.Record(AdvisorDecisionRecord{Agent: "dev", Kick: "dev#1"})
	if nilStore.AdvisorDecisions("o/r#8") != nil {
		t.Error("nil store returned decisions")
	}
}
