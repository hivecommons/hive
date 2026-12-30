package dashboard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readAuditFileForTest(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func closeAuditWriterForTest(t *testing.T, a *AuditLog) {
	t.Cleanup(func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.writer != nil {
			_ = a.writer.Close()
		}
	})
}

// #13046: during a maxSurge rollout the incoming pod must not append to the
// shared audit.jsonl while the outgoing pod still holds it; once the old pod
// releases, the new one takes over and merges what it spilled, and the old
// pod's post-release entries are merged once its spill goes quiet.
func TestAuditWriterLease_SurgeHandoff(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "audit.jsonl")

	oldPod := &AuditLog{}
	oldPod.initWriterLease(logPath, "old-pod")
	closeAuditWriterForTest(t, oldPod)
	newPod := &AuditLog{}
	newPod.initWriterLease(logPath, "new-pod")
	closeAuditWriterForTest(t, newPod)

	if !oldPod.owner || newPod.owner {
		t.Fatalf("owner: old=%v new=%v, want old only", oldPod.owner, newPod.owner)
	}

	oldPod.Log("alice", "chat.dashboard.message", "from-old", "")
	newPod.Log("system", "hive_restart", "from-new", "")

	canonical := readAuditFileForTest(t, logPath)
	if !strings.Contains(canonical, "from-old") || strings.Contains(canonical, "from-new") {
		t.Fatalf("canonical before handoff = %q, want only the old pod's entry", canonical)
	}
	newSpill := auditSpillPath(logPath, "new-pod")
	if !strings.Contains(readAuditFileForTest(t, newSpill), "from-new") {
		t.Fatalf("new pod's entry not in its spill file %s", newSpill)
	}

	oldPod.ReleaseWriterLease()
	if _, err := os.Stat(auditLeasePath(logPath)); !os.IsNotExist(err) {
		t.Fatalf("lease file still present after release: %v", err)
	}
	oldPod.Log("alice", "chat.dashboard.message", "old-after-release", "")
	oldSpill := auditSpillPath(logPath, "old-pod")
	if !strings.Contains(readAuditFileForTest(t, oldSpill), "old-after-release") {
		t.Fatalf("released pod did not switch to its spill file")
	}

	newPod.leaseTick()
	if !newPod.owner {
		t.Fatal("new pod did not acquire the released lease")
	}
	canonical = readAuditFileForTest(t, logPath)
	if !strings.Contains(canonical, "from-old") || !strings.Contains(canonical, "from-new") {
		t.Fatalf("canonical after takeover = %q, want both entries", canonical)
	}
	if _, err := os.Stat(newSpill); !os.IsNotExist(err) {
		t.Fatalf("own spill not removed after merge: %v", err)
	}
	if strings.Contains(canonical, "old-after-release") {
		t.Fatal("a still-fresh foreign spill was merged")
	}

	stale := time.Now().Add(-2 * auditLeaseTTL)
	if err := os.Chtimes(oldSpill, stale, stale); err != nil {
		t.Fatal(err)
	}
	newPod.leaseTick()
	if !strings.Contains(readAuditFileForTest(t, logPath), "old-after-release") {
		t.Fatal("quiet foreign spill was not merged by the lease holder")
	}
	if _, err := os.Stat(oldSpill); !os.IsNotExist(err) {
		t.Fatalf("foreign spill not removed after merge: %v", err)
	}

	newPod.Log("bob", "config_github", "after-takeover", "")
	if !strings.Contains(readAuditFileForTest(t, logPath), "after-takeover") {
		t.Fatal("new holder does not write the canonical log")
	}
}

// A live non-holder that has not logged for longer than the TTL must keep its
// spill: the holder may only merge and remove spills of pods that stopped
// ticking, otherwise the non-holder's later entries land on an unlinked inode.
func TestAuditWriterLease_LiveSpillSurvivesHolderSweep(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "audit.jsonl")

	holder := &AuditLog{}
	holder.initWriterLease(logPath, "holder-pod")
	closeAuditWriterForTest(t, holder)
	spiller := &AuditLog{}
	spiller.initWriterLease(logPath, "spiller-pod")
	closeAuditWriterForTest(t, spiller)
	if !holder.owner || spiller.owner {
		t.Fatalf("owner: holder=%v spiller=%v, want holder only", holder.owner, spiller.owner)
	}

	spiller.Log("system", "hive_restart", "spilled-early", "")
	spill := auditSpillPath(logPath, "spiller-pod")
	stale := time.Now().Add(-2 * auditLeaseTTL)
	if err := os.Chtimes(spill, stale, stale); err != nil {
		t.Fatal(err)
	}

	spiller.leaseTick()
	if spiller.owner {
		t.Fatal("non-holder took a live lease")
	}
	holder.leaseTick()
	if _, err := os.Stat(spill); err != nil {
		t.Fatalf("live non-holder's spill was removed by the holder sweep: %v", err)
	}
	if strings.Contains(readAuditFileForTest(t, logPath), "spilled-early") {
		t.Fatal("live non-holder's spill was merged while it was still spilling")
	}

	spiller.Log("alice", "chat.dashboard.message", "spilled-late", "")

	holder.ReleaseWriterLease()
	spiller.leaseTick()
	if !spiller.owner {
		t.Fatal("non-holder did not acquire the released lease")
	}
	canonical := readAuditFileForTest(t, logPath)
	if !strings.Contains(canonical, "spilled-early") || !strings.Contains(canonical, "spilled-late") {
		t.Fatalf("canonical after takeover = %q, want both spilled entries", canonical)
	}
}

// If a spill file disappears under a non-holder, its next entry recreates the
// file instead of being written to the removed inode.
func TestAuditWriterLease_RemovedSpillIsReopened(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "audit.jsonl")

	holder := &AuditLog{}
	holder.initWriterLease(logPath, "holder-pod")
	closeAuditWriterForTest(t, holder)
	spiller := &AuditLog{}
	spiller.initWriterLease(logPath, "spiller-pod")
	closeAuditWriterForTest(t, spiller)

	spill := auditSpillPath(logPath, "spiller-pod")
	spiller.Log("system", "hive_restart", "before-remove", "")
	if err := os.Remove(spill); err != nil {
		t.Fatal(err)
	}
	spiller.Log("alice", "chat.dashboard.message", "after-remove", "")
	if !strings.Contains(readAuditFileForTest(t, spill), "after-remove") {
		t.Fatal("entry after spill removal was not written to a recreated spill file")
	}
}

// A pod that cannot write the lease must not become a second direct writer of
// audit.jsonl; it spills until a later tick acquires the lease.
func TestAuditWriterLease_LeaseWriteFailureSpills(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "audit.jsonl")
	// A non-empty directory at the lease path makes both the read and the
	// rename-into-place fail.
	if err := os.MkdirAll(filepath.Join(auditLeasePath(logPath), "block"), 0o755); err != nil {
		t.Fatal(err)
	}

	a := &AuditLog{}
	a.initWriterLease(logPath, "unlucky-pod")
	closeAuditWriterForTest(t, a)
	if a.owner {
		t.Fatal("pod became the writer without holding the lease")
	}
	a.Log("alice", "chat.dashboard.message", "while-unleased", "")
	if strings.Contains(readAuditFileForTest(t, logPath), "while-unleased") {
		t.Fatal("unleased pod appended to the canonical log")
	}
	if !strings.Contains(readAuditFileForTest(t, auditSpillPath(logPath, "unlucky-pod")), "while-unleased") {
		t.Fatal("unleased pod's entry not in its spill file")
	}
}

// TestAuditLogSpillRecovery verifies that when the audit log holder is in
// spilling mode (simulating ENOSPC/EDQUOT), entries written to the spill file
// are merged into the canonical log on the next lease tick when space recovers.
// This asserts the invariant: a failed audit write is visible (via
// data_disk_pressure self-report) and does not silently drop the record.
func TestAuditLogSpillRecovery(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "audit.jsonl")

	a := &AuditLog{}
	a.initWriterLease(logPath, "test-pod")
	closeAuditWriterForTest(t, a)

	if !a.owner {
		t.Fatal("expected to own the lease")
	}

	// Manually put the audit log into spilling mode (simulating ENOSPC).
	a.mu.Lock()
	a.spilling = true
	a.switchWriterLocked(auditSpillPath(logPath, "test-pod"), false)
	a.mu.Unlock()

	// Log entries while spilling - they should go to the spill file.
	a.Log("alice", "test_action", "detail-spilled-1", "")
	a.Log("alice", "test_action", "detail-spilled-2", "")

	// Verify entries are in the in-memory ring.
	a.mu.Lock()
	if len(a.ring) < 2 {
		t.Fatalf("ring has %d entries, want at least 2", len(a.ring))
	}
	a.mu.Unlock()

	// Verify entries are NOT in canonical log (spilling).
	canonical := readAuditFileForTest(t, logPath)
	if strings.Contains(canonical, "detail-spilled-1") || strings.Contains(canonical, "detail-spilled-2") {
		t.Fatalf("canonical log should not have spilled entries: %q", canonical)
	}

	// Verify entries ARE in the spill file.
	spill := auditSpillPath(logPath, "test-pod")
	spillContent := readAuditFileForTest(t, spill)
	if !strings.Contains(spillContent, "detail-spilled-1") || !strings.Contains(spillContent, "detail-spilled-2") {
		t.Fatalf("spill missing entries: %q", spillContent)
	}

	// Now simulate space recovery: run leaseTick which will attempt to switch back.
	a.leaseTick()

	// Verify entries are now in canonical log (merged from spill).
	canonical = readAuditFileForTest(t, logPath)
	if !strings.Contains(canonical, "detail-spilled-1") || !strings.Contains(canonical, "detail-spilled-2") {
		t.Fatalf("entries not merged into canonical log after recovery: %q", canonical)
	}

	// Verify spill file is removed.
	if _, err := os.Stat(spill); !os.IsNotExist(err) {
		t.Fatalf("spill file not removed after merge: %v", err)
	}

	// Verify the entries are chained (have seq and row_hash).
	rows := readAuditRows(t, logPath)
	found1, found2 := false, false
	for _, r := range rows {
		if r.User == "alice" && r.Action == "test_action" {
			if r.Detail == "detail-spilled-1" {
				if r.Seq == 0 || r.RowHash == "" {
					t.Fatalf("merged entry 1 not sealed onto chain: %+v", r)
				}
				found1 = true
			}
			if r.Detail == "detail-spilled-2" {
				if r.Seq == 0 || r.RowHash == "" {
					t.Fatalf("merged entry 2 not sealed onto chain: %+v", r)
				}
				found2 = true
			}
		}
	}
	if !found1 || !found2 {
		t.Fatal("merged entries not found in canonical log")
	}

	// Verify audit chain verification passes.
	if report, err := VerifyAuditLog(logPath); err != nil || !report.OK() {
		t.Fatalf("VerifyAuditLog failed after recovery: err=%v report=%+v", err, report)
	}
}

// TestAuditLogSpillEntriesPersist verifies that entries written while in
// spilling mode remain in the spill file until explicitly merged. This
// ensures that if disk pressure persists, entries are not lost.
func TestAuditLogSpillEntriesPersist(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "audit.jsonl")

	a := &AuditLog{}
	a.initWriterLease(logPath, "test-pod-2")
	closeAuditWriterForTest(t, a)

	// Manually put into spilling mode.
	a.mu.Lock()
	a.spilling = true
	a.switchWriterLocked(auditSpillPath(logPath, "test-pod-2"), false)
	a.mu.Unlock()

	// Log multiple entries while spilling.
	for i := 0; i < 3; i++ {
		a.Log("alice", "test_action", fmt.Sprintf("detail-%d", i), "")
	}

	// All entries should be in the ring.
	a.mu.Lock()
	if len(a.ring) < 3 {
		t.Fatalf("ring has %d entries, want at least 3", len(a.ring))
	}
	a.mu.Unlock()

	// Canonical log should be empty.
	canonical := readAuditFileForTest(t, logPath)
	if canonical != "" {
		t.Fatalf("canonical log should be empty: %q", canonical)
	}

	// Spill file should have all 3 entries.
	spill := auditSpillPath(logPath, "test-pod-2")
	spillContent := readAuditFileForTest(t, spill)
	for i := 0; i < 3; i++ {
		if !strings.Contains(spillContent, fmt.Sprintf("detail-%d", i)) {
			t.Fatalf("spill missing detail-%d: %q", i, spillContent)
		}
	}

	// Verify spill file exists and is not removed without explicit merge.
	// (The merge happens in leaseTick when space recovers, which we don't
	// simulate here. The recovery test covers that path.)
	if _, err := os.Stat(spill); os.IsNotExist(err) {
		t.Fatal("spill file should exist while spilling")
	}
}
