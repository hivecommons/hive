package dashboard

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#25157: the consolidator counters are counted once per
// event at write time, persist, and survive a restart.

func loadedConsolidatorLog(t *testing.T, countersPath, auditPath string) *AuditLog {
	t.Helper()
	a := &AuditLog{}
	a.loadConsolidatorCounters(countersPath, auditPath)
	// Write any debounced counts before t.TempDir is removed; a timer that
	// fires later then finds nothing pending.
	t.Cleanup(a.flushConsolidatorCounters)
	return a
}

func countRingAction(a *AuditLog, action string) int {
	n := 0
	for _, e := range a.Recent(auditRingCap) {
		if e.Action == action {
			n++
		}
	}
	return n
}

func TestConsolidatorCounters_EachMechanismCountedOncePerEvent(t *testing.T) {
	dir := t.TempDir()
	countersPath := filepath.Join(dir, "consolidator-counters.json")
	a := loadedConsolidatorLog(t, countersPath, filepath.Join(dir, "audit.jsonl"))

	grouped := "repo=o/r, number=100, decision=grouped, children=o/r#101 o/r#102, event_key=bundle-grouped:o/r#100:aa, reason=\"x\""
	skipped := "repo=o/r, number=200, decision=root_blocked, children=o/r#201 o/r#202, event_key=bundle-root_blocked:o/r#200:bb, reason=\"y\""
	carried := "repo=o/r, number=11, carrier=20, via=body-line, event_key=stack-carried:o/r#11@20, agent=consolidator"
	released := "repo=o/r, number=11, carrier=20, event_key=stack-released:o/r#11@20, agent=consolidator"
	fold := "repo=o/r, number=415, folded_title=\"t\", reason=subject, agent=scanner"

	for i := 0; i < 3; i++ { // every kick re-decides; only the first counts
		a.LogRecord("consolidator", ghpkg.AuditActionConsolidatorBundleGrouped, grouped, "consolidator", "", 0)
		a.LogRecord("consolidator", ghpkg.AuditActionConsolidatorBundleSkipped, skipped, "consolidator", "", 0)
		a.LogRecord("system", ghpkg.AuditActionConsolidatorStackCarried, carried, "consolidator", "o/r", 11)
	}
	a.LogRecord("system", ghpkg.AuditActionConsolidatorStackReleased, released, "consolidator", "o/r", 11)
	// Folds carry no event_key: each one is its own event.
	a.LogRecord("system", ghpkg.AuditActionAgentIssueFolded, fold, "scanner", "o/r", 415)
	a.LogRecord("system", ghpkg.AuditActionAgentIssueFolded, fold, "scanner", "o/r", 415)
	// Unrelated rows count nothing.
	a.LogRecord("system", ghpkg.AuditActionAgentIssueCreated, "repo=o/r, number=9, event_key=bundle-grouped:o/r#100:aa", "scanner", "o/r", 9)

	got := a.ConsolidatorStatus()
	want := ConsolidatorStatus{BundlesGrouped: 1, BundlesSkipped: 1, StackCarried: 1, StackReleased: 1, IssuesFolded: 2, Durable: true}
	got.Since = ""
	if got != want {
		t.Fatalf("counters = %+v, want %+v", got, want)
	}
	for action, n := range map[string]int{
		ghpkg.AuditActionConsolidatorBundleGrouped: 1,
		ghpkg.AuditActionConsolidatorBundleSkipped: 1,
		ghpkg.AuditActionConsolidatorStackCarried:  1,
		ghpkg.AuditActionAgentIssueFolded:          2,
		ghpkg.AuditActionAgentIssueCreated:         1,
	} {
		if c := countRingAction(a, action); c != n {
			t.Errorf("%s rows in the audit ring = %d, want %d", action, c, n)
		}
	}

	// Shutdown writes the debounced counts (ReleaseWriterLease does this in
	// production).
	a.ReleaseWriterLease()

	// A restart reloads the counters and the counted keys: the first pass
	// re-deciding the same bundle and re-recognizing the same carry neither
	// counts nor writes.
	b := loadedConsolidatorLog(t, countersPath, filepath.Join(dir, "audit.jsonl"))
	b.LogRecord("consolidator", ghpkg.AuditActionConsolidatorBundleGrouped, grouped, "consolidator", "", 0)
	b.LogRecord("system", ghpkg.AuditActionConsolidatorStackCarried, carried, "consolidator", "o/r", 11)
	b.LogRecord("system", ghpkg.AuditActionAgentIssueFolded, fold, "scanner", "o/r", 415)
	after := b.ConsolidatorStatus()
	if after.BundlesGrouped != 1 || after.StackCarried != 1 || after.IssuesFolded != 3 {
		t.Fatalf("after restart counters = %+v, want grouped 1, carried 1, folded 3", after)
	}
	if countRingAction(b, ghpkg.AuditActionConsolidatorBundleGrouped) != 0 || countRingAction(b, ghpkg.AuditActionConsolidatorStackCarried) != 0 {
		t.Fatal("a counted event_key was written again after the restart")
	}
}

// With no counters file yet, the counters are seeded once from the audit
// files, so a hive upgraded onto this keeps the folds it already audited.
func TestConsolidatorCounters_SeededFromAuditOnFirstBoot(t *testing.T) {
	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit.jsonl")
	lines := []string{
		`{"ts":"2026-12-01T00:00:00Z","user":"system","action":"agent_issue_folded","detail":"repo=o/r, number=1"}`,
		`{"ts":"2026-12-02T00:00:00Z","user":"system","action":"consolidator_stack_carried","detail":"repo=o/r, number=2, event_key=stack-carried:o/r#2@3"}`,
		`{"ts":"2026-12-03T00:00:00Z","user":"system","action":"agent_pr_created","detail":"repo=o/r, number=4"}`,
	}
	if err := os.WriteFile(auditPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	countersPath := filepath.Join(dir, "consolidator-counters.json")
	a := loadedConsolidatorLog(t, countersPath, auditPath)
	got := a.ConsolidatorStatus()
	if got.IssuesFolded != 1 || got.StackCarried != 1 || got.BundlesGrouped != 0 || got.Since != "2026-12-01T00:00:00Z" {
		t.Fatalf("seeded counters = %+v, want 1 fold and 1 carry since 2026-12-01", got)
	}
	if _, err := os.Stat(countersPath); err != nil {
		t.Fatalf("seeded counters not persisted: %v", err)
	}
	// The seeded key is remembered: the same carry is not counted again.
	a.LogRecord("system", ghpkg.AuditActionConsolidatorStackCarried, "repo=o/r, number=2, event_key=stack-carried:o/r#2@3", "consolidator", "o/r", 2)
	if a.ConsolidatorStatus().StackCarried != 1 {
		t.Fatal("seeded event_key counted a second time")
	}
}

// Without a counters file the block says it is not durable.
func TestConsolidatorStatus_NotDurableWithoutPath(t *testing.T) {
	a := &AuditLog{}
	a.Log("system", ghpkg.AuditActionAgentIssueFolded, "repo=o/r, number=1", "scanner")
	got := a.ConsolidatorStatus()
	if got.Durable || got.IssuesFolded != 1 {
		t.Fatalf("status = %+v, want 1 fold, durable=false", got)
	}
	if (&Server{}).consolidatorStatus() != nil {
		t.Fatal("a server without an audit log must omit the block")
	}
}

func TestConsolidatorCounters_SeenKeysBounded(t *testing.T) {
	var c ConsolidatorCounters
	for i := 0; i < consolidatorSeenCap+5; i++ {
		c.add(AuditEntry{
			Timestamp: "2026-12-01T00:00:00Z",
			Action:    ghpkg.AuditActionConsolidatorStackCarried,
			Detail:    "event_key=k" + strconv.Itoa(i),
		})
	}
	if len(c.Seen) != consolidatorSeenCap {
		t.Fatalf("seen keys = %d, want capped at %d", len(c.Seen), consolidatorSeenCap)
	}
	if c.StackCarried != int64(consolidatorSeenCap+5) {
		t.Fatalf("carried = %d, want every distinct key counted", c.StackCarried)
	}
}

// hivecommons/hive#25181 review: a counters file that exists but does not
// parse is not first boot. Re-seeding from the rotating audit window and
// overwriting it would silently lose the lifetime totals, so it is left in
// place and the counters run process-local, reported as not durable.
func TestConsolidatorCounters_CorruptFileKeptAndNotDurable(t *testing.T) {
	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit.jsonl")
	line := `{"ts":"2026-12-01T00:00:00Z","user":"system","action":"agent_issue_folded","detail":"repo=o/r, number=1"}`
	if err := os.WriteFile(auditPath, []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	countersPath := filepath.Join(dir, "consolidator-counters.json")
	corrupt := []byte(`{"issues_folded": 9000, "bundles_gr`)
	if err := os.WriteFile(countersPath, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	a := loadedConsolidatorLog(t, countersPath, auditPath)
	got := a.ConsolidatorStatus()
	if got.Durable {
		t.Fatalf("status = %+v, want durable=false for an unparsable counters file", got)
	}
	if got.IssuesFolded != 1 {
		t.Fatalf("issues folded = %d, want 1 from the retained audit window", got.IssuesFolded)
	}
	a.Log("system", ghpkg.AuditActionAgentIssueFolded, "repo=o/r, number=2", "scanner")
	a.flushConsolidatorCounters()
	a.ReleaseWriterLease()
	data, err := os.ReadFile(countersPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(corrupt) {
		t.Fatalf("corrupt counters file was overwritten with %q", data)
	}
}

// hivecommons/hive#25181 review: a counted event schedules one coalesced
// write instead of rewriting the file under the audit mutex every time.
func TestConsolidatorCounters_PersistIsDebounced(t *testing.T) {
	dir := t.TempDir()
	countersPath := filepath.Join(dir, "consolidator-counters.json")
	a := loadedConsolidatorLog(t, countersPath, filepath.Join(dir, "audit.jsonl"))
	before, err := os.ReadFile(countersPath)
	if err != nil {
		t.Fatalf("first boot did not persist the seeded counters: %v", err)
	}
	for i := 0; i < 5; i++ {
		a.Log("system", ghpkg.AuditActionAgentIssueFolded, "repo=o/r, number="+strconv.Itoa(i), "scanner")
	}
	a.mu.Lock()
	pending := a.consolidatorFlushPending
	a.mu.Unlock()
	if !pending {
		t.Fatal("counted events did not schedule a flush")
	}
	if now, _ := os.ReadFile(countersPath); string(now) != string(before) {
		// The timer can only have fired if the test stalled for the whole
		// delay; the counts must then be complete.
		if !strings.Contains(string(now), `"issues_folded":5`) {
			t.Fatalf("counters file rewritten mid-burst: %s", now)
		}
	}
	a.flushConsolidatorCounters()
	b := loadedConsolidatorLog(t, countersPath, filepath.Join(dir, "audit.jsonl"))
	if got := b.ConsolidatorStatus(); got.IssuesFolded != 5 || !got.Durable {
		t.Fatalf("after flush and reload = %+v, want 5 folds, durable", got)
	}
}

// The shutdown write waits for an in-flight debounced flush, so that flush's
// older snapshot can never be renamed over the newer shutdown counts.
func TestConsolidatorCounters_ShutdownWriteWaitsForInFlightFlush(t *testing.T) {
	dir := t.TempDir()
	countersPath := filepath.Join(dir, "consolidator-counters.json")
	a := loadedConsolidatorLog(t, countersPath, filepath.Join(dir, "audit.jsonl"))
	a.Log("system", ghpkg.AuditActionAgentIssueFolded, "repo=o/r, number=1", "scanner")

	// Stand in for a flush that has taken its snapshot and is still writing.
	a.consolidatorWriteMu.Lock()
	done := make(chan struct{})
	go func() {
		a.ReleaseWriterLease()
		close(done)
	}()
	select {
	case <-done:
		a.consolidatorWriteMu.Unlock()
		t.Fatal("shutdown persisted the counters while a flush was still writing")
	case <-time.After(100 * time.Millisecond):
	}
	a.consolidatorWriteMu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not finish once the flush released consolidatorWriteMu")
	}
	b := loadedConsolidatorLog(t, countersPath, filepath.Join(dir, "audit.jsonl"))
	if got := b.ConsolidatorStatus(); got.IssuesFolded != 1 {
		t.Fatalf("after shutdown write and reload = %+v, want 1 fold", got)
	}
}
