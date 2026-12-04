package crux

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRecentSandboxTimeouts covers the postmortem query: only this agent's
// timed-out runs, scoped to the repo when one is named, inside the window,
// newest first, deduped and capped.
func TestRecentSandboxTimeouts(t *testing.T) {
	workDir := t.TempDir()
	dir := SandboxRunsDir(workDir)
	if err := os.MkdirAll(dir, 0o770); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	type entry struct {
		Agent string     `json:"agent"`
		Run   SandboxRun `json:"run"`
	}
	lines := []entry{
		{"deps", SandboxRun{Repo: "org/repo", StartedAt: now.Add(-3 * time.Hour), EndedAt: now.Add(-3*time.Hour + 45*time.Minute), TimedOut: true}},
		{"deps", SandboxRun{Repo: "org/repo", StartedAt: now.Add(-2 * time.Hour), EndedAt: now.Add(-2*time.Hour + 45*time.Minute), TimedOut: true}},
		{"deps", SandboxRun{Repo: "org/repo", StartedAt: now.Add(-2 * time.Hour), EndedAt: now.Add(-2*time.Hour + 45*time.Minute), TimedOut: true}}, // duplicate line
		{"deps", SandboxRun{Repo: "org/other", StartedAt: now.Add(-1 * time.Hour), EndedAt: now.Add(-1*time.Hour + 45*time.Minute), TimedOut: true}},
		{"deps", SandboxRun{Repo: "org/repo", StartedAt: now.Add(-30 * time.Minute), EndedAt: now.Add(-29 * time.Minute), TimedOut: false}},
		{"scanner", SandboxRun{Repo: "org/repo", StartedAt: now.Add(-1 * time.Hour), EndedAt: now.Add(-59 * time.Minute), TimedOut: true}},
		{"deps", SandboxRun{Repo: "org/repo", StartedAt: now.Add(-48 * time.Hour), EndedAt: now.Add(-47 * time.Hour), TimedOut: true}},
	}
	path := SandboxRunHistoryPath(workDir)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o660)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	for _, e := range lines {
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if _, err := f.Write(append(raw, '\n')); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	// A torn final line must be skipped, not fail the read.
	if _, err := f.WriteString("{not json\n"); err != nil {
		t.Fatalf("write torn: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	got := RecentSandboxTimeouts(workDir, "deps", "org/repo", now, SandboxTimeoutPostmortemWindow, SandboxTimeoutPostmortemMax)
	if len(got) != 2 {
		t.Fatalf("records = %d, want 2 (repo-scoped, timed out, in window, deduped): %+v", len(got), got)
	}
	if !got[0].StartedAt.After(got[1].StartedAt) {
		t.Errorf("records are not newest first: %+v", got)
	}
	if all := RecentSandboxTimeouts(workDir, "deps", "", now, SandboxTimeoutPostmortemWindow, 10); len(all) != 3 {
		t.Errorf("all-repo records = %d, want 3", len(all))
	}
	if capped := RecentSandboxTimeouts(workDir, "deps", "", now, SandboxTimeoutPostmortemWindow, 1); len(capped) != 1 {
		t.Errorf("limit not honored: %d", len(capped))
	}
	if none := RecentSandboxTimeouts(workDir, "nobody", "", now, SandboxTimeoutPostmortemWindow, 10); len(none) != 0 {
		t.Errorf("unknown agent = %+v, want none", none)
	}
	if disabled := RecentSandboxTimeouts(workDir, "deps", "", now, 0, 10); disabled != nil {
		t.Errorf("zero window = %+v, want nil", disabled)
	}
	if noFile := RecentSandboxTimeouts(filepath.Join(workDir, "missing"), "deps", "", now, time.Hour, 10); noFile != nil {
		t.Errorf("missing history = %+v, want nil", noFile)
	}
}
