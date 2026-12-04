package agent

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/sandbox"
)

// TestNoteTimeoutRecordsPhaseAndLastAction covers both phases and the two
// error shapes: a plain timeout, and one joined onto an earlier run error.
func TestNoteTimeoutRecordsPhaseAndLastAction(t *testing.T) {
	res := SandboxKickResult{}
	err := res.noteTimeout(SandboxKickSpec{Timeout: 45 * time.Minute, SetupConfigured: true}, sandbox.Result{Stdout: "step one\nstep two\n"}, false, nil)
	if !res.TimedOut || res.TimeoutPhase != "setting up then running agent" || res.LastAction != "step two" {
		t.Fatalf("result = %+v", res)
	}
	if err == nil || !strings.Contains(err.Error(), "timed out after 45m0s") || !strings.Contains(err.Error(), "step two") {
		t.Fatalf("error = %v", err)
	}

	joined := SandboxKickResult{}
	err = joined.noteTimeout(SandboxKickSpec{Timeout: 2 * time.Minute}, sandbox.Result{Stderr: "boom\n"}, true, errors.New("earlier failure"))
	if joined.TimeoutPhase != "running agent" || joined.LastAction != "boom" {
		t.Fatalf("joined result = %+v", joined)
	}
	if err == nil || !strings.Contains(err.Error(), "earlier failure") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("joined error = %v", err)
	}
}

// TestBuildSandboxRunTimeoutRecord pins what a timed-out run must record for
// an operator: the repo, the phase, the last activity, and an actionable hint
// that names the config leaf and its bounds.
func TestBuildSandboxRunTimeoutRecord(t *testing.T) {
	started := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	ended := started.Add(45 * time.Minute)
	res := SandboxKickResult{
		TimedOut:     true,
		TimeoutPhase: "running agent",
		LastAction:   "go mod tidy (python 3.15)",
	}
	run := buildSandboxRun("job", "deps", "org/repo", 2700, started, ended, res, errors.New("sandbox kick timed out"))

	if !run.TimedOut || run.Repo != "org/repo" || run.TimeoutPhase != "running agent" || run.LastAction != "go mod tidy (python 3.15)" {
		t.Fatalf("timeout record = %+v", run)
	}
	for _, want := range []string{"45m0s", "running agent", "agents.deps.sandbox.timeout_s", "2700", "21600"} {
		if !strings.Contains(run.TimeoutHint, want) {
			t.Errorf("hint %q missing %q", run.TimeoutHint, want)
		}
	}
	if len([]rune(run.TimeoutHint)) > sandboxTimeoutHintMax {
		t.Errorf("hint is not bounded: %d runes", len([]rune(run.TimeoutHint)))
	}
}

// TestLastSandboxAction covers the transcript clue: the last non-empty line,
// trimmed, bounded, stdout first and stderr as the fallback.
func TestLastSandboxAction(t *testing.T) {
	if got := lastSandboxAction("one\n  two  \n\n", "ignored"); got != "two" {
		t.Errorf("last action = %q, want two", got)
	}
	if got := lastSandboxAction("", "boom\n"); got != "boom" {
		t.Errorf("stderr fallback = %q, want boom", got)
	}
	if got := lastSandboxAction("", ""); got != "" {
		t.Errorf("empty transcript = %q, want empty", got)
	}
	long := strings.Repeat("x", sandboxLastActionMax*2)
	if got := lastSandboxAction(long, ""); len([]rune(got)) != sandboxLastActionMax {
		t.Errorf("long action not truncated to %d: %d", sandboxLastActionMax, len([]rune(got)))
	}
}

// TestRecentSandboxTimeouts covers the postmortem query: only this agent's
// timed-out runs, scoped to the repo when one is named, inside the window,
// newest first, with duplicates collapsed.
func TestRecentSandboxTimeouts(t *testing.T) {
	workDir := t.TempDir()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	entry := func(agent, repo string, started time.Time, timedOut bool) SandboxRunHistoryEntry {
		return SandboxRunHistoryEntry{Agent: agent, Run: crux.SandboxRun{
			Repo: repo, StartedAt: started, EndedAt: started.Add(45 * time.Minute), TimedOut: timedOut,
		}}
	}
	for _, e := range []SandboxRunHistoryEntry{
		entry("deps", "org/repo", now.Add(-3*time.Hour), true),
		entry("deps", "org/repo", now.Add(-2*time.Hour), true),
		entry("deps", "org/repo", now.Add(-2*time.Hour), true), // duplicate line
		entry("deps", "org/other", now.Add(-1*time.Hour), true),
		entry("deps", "org/repo", now.Add(-30*time.Minute), false),
		entry("scanner", "org/repo", now.Add(-1*time.Hour), true),
		entry("deps", "org/repo", now.Add(-48*time.Hour), true),
	} {
		if err := persistSandboxRun(workDir, e); err != nil {
			t.Fatalf("persist: %v", err)
		}
	}

	got := crux.RecentSandboxTimeouts(workDir, "deps", "org/repo", now, crux.SandboxTimeoutPostmortemWindow, crux.SandboxTimeoutPostmortemMax)
	if len(got) != 2 {
		t.Fatalf("records = %d, want 2 (repo-scoped, timed out, in window, deduped): %+v", len(got), got)
	}
	if !got[0].StartedAt.After(got[1].StartedAt) {
		t.Errorf("records are not newest first: %+v", got)
	}
	if all := crux.RecentSandboxTimeouts(workDir, "deps", "", now, crux.SandboxTimeoutPostmortemWindow, 10); len(all) != 3 {
		t.Errorf("all-repo records = %d, want 3", len(all))
	}
	if none := crux.RecentSandboxTimeouts(workDir, "nobody", "", now, crux.SandboxTimeoutPostmortemWindow, 10); len(none) != 0 {
		t.Errorf("unknown agent = %+v, want none", none)
	}
}
