package dashboard

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"
)

func chainedTestLog(t *testing.T, path string) *AuditLog {
	t.Helper()
	a := &AuditLog{writer: &lumberjack.Logger{Filename: path}}
	t.Cleanup(func() { _ = a.writer.Close() })
	return a
}

func readAuditRows(t *testing.T, path string) []AuditEntry {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []AuditEntry
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var e AuditEntry
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatalf("row %q: %v", line, err)
		}
		out = append(out, e)
	}
	return out
}

func TestAuditLogWritesVerifiableChain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	a := chainedTestLog(t, path)
	a.Log("alice", "config_governor_save", "level=4", "")
	a.LogRecord("system", "agent_write_refused", "repo=o/r, number=7", "coder", "o/r", 7)
	a.Log("bob", "agent_restart", "", "coder")

	rows := readAuditRows(t, path)
	if len(rows) != 3 {
		t.Fatalf("want 3 rows, got %d", len(rows))
	}
	if rows[0].Seq != 1 || rows[0].PrevHash != "" {
		t.Fatalf("first row should start the chain: %+v", rows[0])
	}
	for i := 1; i < len(rows); i++ {
		if rows[i].Seq != int64(i+1) || rows[i].PrevHash != rows[i-1].RowHash {
			t.Fatalf("row %d does not link to row %d: %+v", i+1, i, rows[i])
		}
	}

	report, err := VerifyAuditLog(path)
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK() || report.Chained != 3 {
		t.Fatalf("fresh chain did not verify: %+v", report)
	}
	if head := a.ChainHead(); head != report.Head || head.Hash != rows[2].RowHash {
		t.Fatalf("in-memory head %+v disagrees with file head %+v", head, report.Head)
	}
	// The ring carries the same chain fields as the file.
	if got := a.Recent(1)[0]; got.RowHash != rows[2].RowHash {
		t.Fatalf("ring row_hash %q, file %q", got.RowHash, rows[2].RowHash)
	}
}

func TestAuditLogChainDetectsEditedRow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	a := chainedTestLog(t, path)
	a.Log("alice", "config_governor_save", "level=4", "")
	a.Log("alice", "config_governor_save", "level=5", "")
	_ = a.writer.Close()

	data, _ := os.ReadFile(path)
	tampered := bytes.Replace(data, []byte("level=4"), []byte("level=1"), 1)
	if err := os.WriteFile(path, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := VerifyAuditLog(path)
	if err != nil {
		t.Fatal(err)
	}
	if report.OK() || !strings.Contains(report.Problems[0].Reason, "row_hash mismatch") {
		t.Fatalf("edited row not detected: %+v", report)
	}
}

func TestAuditLogChainResumesAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	first := chainedTestLog(t, path)
	first.Log("alice", "a", "", "")
	first.Log("alice", "b", "", "")
	head := first.ChainHead()
	_ = first.writer.Close()

	second := chainedTestLog(t, path)
	second.startChain(path)
	if got := second.ChainHead(); got != head {
		t.Fatalf("restart loaded head %+v, want %+v", got, head)
	}
	second.Log("alice", "c", "", "")

	rows := readAuditRows(t, path)
	if len(rows) != 3 {
		t.Fatalf("restart must not write a genesis row onto an existing chain; rows: %+v", rows)
	}
	if rows[2].Seq != 3 || rows[2].PrevHash != head.Hash {
		t.Fatalf("row after restart does not continue the chain: %+v", rows[2])
	}
	if report, _ := VerifyAuditLog(path); !report.OK() {
		t.Fatalf("chain across a restart did not verify: %v", report.Problems)
	}
}

func TestAuditLogChainGenesisAfterLegacyRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	legacy := `{"ts":"2026-01-01T00:00:00Z","user":"alice","action":"config_governor_save","detail":"level=4"}` + "\n"
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	a := chainedTestLog(t, path)
	a.startChain(path)
	a.Log("alice", "config_governor_save", "level=5", "")

	rows := readAuditRows(t, path)
	if len(rows) != 3 || rows[1].Action != AuditActionChainGenesis || rows[1].Seq != 1 || rows[1].PrevHash != "" {
		t.Fatalf("want legacy row, genesis row, chained row; got %+v", rows)
	}
	report, err := VerifyAuditLog(path)
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK() || report.Legacy != 1 || report.Chained != 2 || report.Head.Seq != 2 {
		t.Fatalf("unexpected report: %+v", report)
	}
}

func TestAuditLogChainDetectsRowDroppedAcrossRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	a := chainedTestLog(t, path)
	for _, action := range []string{"a", "b", "c", "d"} {
		a.Log("alice", action, "", "")
	}
	_ = a.writer.Close()
	data, _ := os.ReadFile(path)
	lines := bytes.SplitAfter(bytes.TrimSpace(data), []byte("\n"))
	// Simulate a rotation: the oldest two rows in a backup, the rest current.
	backup := filepath.Join(dir, "audit-2026-01-01T00-00-00.000.jsonl")
	if err := os.WriteFile(backup, bytes.Join(lines[:2], nil), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(bytes.Join(lines[2:], nil), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if report, _ := VerifyAuditLog(path); !report.OK() || report.Chained != 4 {
		t.Fatalf("chain split across a rotation did not verify: %+v", report)
	}
	// Now drop the last row of the backup.
	if err := os.WriteFile(backup, lines[0], 0o600); err != nil {
		t.Fatal(err)
	}
	report, _ := VerifyAuditLog(path)
	if report.OK() {
		t.Fatal("row removed from a rotated backup went undetected")
	}
}

func TestVerifyAuditLogMissing(t *testing.T) {
	if _, err := VerifyAuditLog(filepath.Join(t.TempDir(), "audit.jsonl")); err != ErrNoAuditLog {
		t.Fatalf("want ErrNoAuditLog, got %v", err)
	}
}

func TestAuditLogWithoutDiskIsUnchained(t *testing.T) {
	a := &AuditLog{}
	a.Log("alice", "a", "", "")
	if got := a.Recent(1)[0]; got.Seq != 0 || got.RowHash != "" {
		t.Fatalf("ring-only log should not chain: %+v", got)
	}
	if !a.ChainHead().IsZero() {
		t.Fatalf("ring-only log has a chain head: %+v", a.ChainHead())
	}
}

// #24087: during a hosted-spoke maxSurge rollout, the outgoing pod holds the
// writer lease while the incoming pod spills. The spilling pod must not chain
// its spill rows or report a stale chain head; when it acquires the lease it
// must reload the chain head from disk and seal every merged spill row onto
// the canonical chain so seq numbers stay strictly increasing and unique.
func TestAuditLogChainSurvivesRolloutHandoff(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "audit.jsonl")

	oldPod := &AuditLog{}
	oldPod.initWriterLease(logPath, "old-pod")
	closeAuditWriterForTest(t, oldPod)
	oldPod.startChain(logPath)

	oldPod.Log("alice", "relay_connected", "lane=1", "")
	oldPod.Log("alice", "relay_connected", "lane=2", "")

	newPod := &AuditLog{}
	newPod.initWriterLease(logPath, "new-pod")
	closeAuditWriterForTest(t, newPod)
	newPod.startChain(logPath)

	if !oldPod.owner || newPod.owner {
		t.Fatalf("owner: old=%v new=%v, want old only", oldPod.owner, newPod.owner)
	}
	if head := newPod.ChainHead(); !head.IsZero() {
		t.Fatalf("spilling pod must report zero chain head, got %+v", head)
	}

	// Both pods write concurrently during the surge overlap.
	oldPod.Log("alice", "relay_task_assigned", "task=1", "")
	newPod.Log("system", "relay_connected", "new-pod-1", "")
	oldPod.Log("alice", "relay_task_assigned", "task=2", "")
	newPod.Log("system", "relay_connected", "new-pod-2", "")

	// Spill rows must carry no chain fields before merge.
	newSpill := auditSpillPath(logPath, "new-pod")
	spillRows := readAuditRows(t, newSpill)
	if len(spillRows) != 2 {
		t.Fatalf("want 2 spilled rows, got %d", len(spillRows))
	}
	for i, r := range spillRows {
		if r.Seq != 0 || r.PrevHash != "" || r.RowHash != "" {
			t.Fatalf("spill row %d must be unchained, got %+v", i, r)
		}
	}

	// Verification during the overlap ignores unmerged spill files.
	if report, err := VerifyAuditLog(logPath); err != nil || !report.OK() {
		t.Fatalf("VerifyAuditLog during surge overlap failed: err=%v report=%+v", err, report)
	}

	// Hand over the lease: old pod releases (and logs once more while draining),
	// new pod acquires and merges its own spill.
	oldPod.ReleaseWriterLease()
	if head := oldPod.ChainHead(); !head.IsZero() {
		t.Fatalf("released pod must report zero chain head, got %+v", head)
	}
	oldPod.Log("system", "governor_sweep", "post-release", "")

	newPod.leaseTick()
	if !newPod.owner {
		t.Fatal("new pod did not acquire the released lease")
	}
	newPod.Log("bob", "relay_connected", "after-handoff", "")

	// Age the drained old pod's spill so the new holder folds it in too.
	oldSpill := auditSpillPath(logPath, "old-pod")
	stale := time.Now().Add(-2 * auditLeaseTTL)
	if err := os.Chtimes(oldSpill, stale, stale); err != nil {
		t.Fatal(err)
	}
	newPod.leaseTick()

	report, err := VerifyAuditLog(logPath)
	if err != nil {
		t.Fatalf("VerifyAuditLog after handoff: %v", err)
	}
	if !report.OK() {
		t.Fatalf("chain broke across rollout handoff: %+v", report.Problems)
	}

	rows := readAuditRows(t, logPath)
	// 1 genesis + 2 old pre-surge + 2 old overlap + 2 new spilled + 1 new post-handoff + 1 old post-release.
	if len(rows) != 9 {
		t.Fatalf("want 9 canonical rows, got %d: %+v", len(rows), rows)
	}
	seenSeq := make(map[int64]bool, len(rows))
	for i, r := range rows {
		wantSeq := int64(i + 1)
		if r.Seq != wantSeq {
			t.Fatalf("row %d: seq=%d, want %d (row=%+v)", i, r.Seq, wantSeq, r)
		}
		if seenSeq[r.Seq] {
			t.Fatalf("duplicate seq %d", r.Seq)
		}
		seenSeq[r.Seq] = true
		if r.RowHash == "" {
			t.Fatalf("row %d missing row_hash: %+v", i, r)
		}
		if i > 0 && r.PrevHash != rows[i-1].RowHash {
			t.Fatalf("row %d prev_hash=%q, want %q", i, r.PrevHash, rows[i-1].RowHash)
		}
	}
	if report.Chained != len(rows) {
		t.Fatalf("report.Chained=%d, want %d", report.Chained, len(rows))
	}
	if head := newPod.ChainHead(); head != report.Head {
		t.Fatalf("new pod head %+v disagrees with verified file head %+v", head, report.Head)
	}
}

// During the first upgrade from a release that stamped chain fields onto spill
// rows, mergeSpillsLocked must re-seal those rows onto the canonical chain
// rather than copying their colliding seq/prev_hash/row_hash verbatim.
func TestAuditLogChainUpgradeResealsPreChainedSpill(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "audit.jsonl")

	holder := &AuditLog{}
	holder.initWriterLease(logPath, "new-pod")
	closeAuditWriterForTest(t, holder)
	holder.startChain(logPath)
	holder.Log("alice", "relay_connected", "canonical-1", "")

	// Simulate an older-version pod's quiet spill file with colliding seq=1.
	legacySpill := auditSpillPath(logPath, "old-version-pod")
	preChained := `{"ts":"2026-12-15T11:13:34Z","user":"system","action":"relay_connected","detail":"from-old-version","seq":1,"prev_hash":"deadbeef","row_hash":"cafebabe"}` + "\n"
	if err := os.WriteFile(legacySpill, []byte(preChained), 0o644); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-2 * auditLeaseTTL)
	if err := os.Chtimes(legacySpill, stale, stale); err != nil {
		t.Fatal(err)
	}

	holder.leaseTick()

	report, err := VerifyAuditLog(logPath)
	if err != nil {
		t.Fatalf("VerifyAuditLog: %v", err)
	}
	if !report.OK() || report.Chained != 3 {
		t.Fatalf("re-sealed spill did not verify: %+v", report)
	}
	rows := readAuditRows(t, logPath)
	if rows[2].Detail != "from-old-version" || rows[2].Seq != 3 || rows[2].PrevHash != rows[1].RowHash {
		t.Fatalf("merged row was not re-sealed onto canonical chain: %+v", rows[2])
	}
}
