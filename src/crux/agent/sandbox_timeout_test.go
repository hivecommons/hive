package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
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

// uncommittedRunner is the sandbox fake runner with a scripted `git status`:
// porcelain output, or an error when statusErr is set.
type uncommittedRunner struct {
	*sandboxFakeRunner
	status    string
	statusErr error
}

func (r *uncommittedRunner) Run(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
	if name == "git" && slices.Contains(args, "status") {
		if r.statusErr != nil {
			return nil, r.statusErr
		}
		return []byte(r.status), nil
	}
	return r.sandboxFakeRunner.Run(ctx, dir, env, name, args...)
}

// A timed-out kick records what the agent left uncommitted in the workspace,
// so `commits: 0` in the kick record says whether work was lost at the kill
// (#22526); hive's own .hive/ files are not the agent's work.
func TestSandboxExecutorTimeoutRecordsUncommitted(t *testing.T) {
	runner := &uncommittedRunner{
		sandboxFakeRunner: &sandboxFakeRunner{},
		status:            " M go.mod\n?? pkg/new.go\n?? .hive/\n",
	}
	exec := &SandboxExecutor{Runner: runner, Launcher: sandboxFakeLauncher{waitForCancel: true}}
	res, err := exec.Run(context.Background(), SandboxKickSpec{
		Agent: "deps", AgentConfig: configSnapshot{Backend: "claude"}, Message: "bump",
		Org: "kubestellar", Repo: "hive", WorkspaceDir: t.TempDir(), Image: "agent-image", Timeout: time.Millisecond,
	})
	if err == nil || !res.TimedOut {
		t.Fatalf("expected timeout, got err=%v result=%+v", err, res)
	}
	if res.UncommittedTotal != 2 || len(res.Uncommitted) != 2 || res.Uncommitted[0] != " M go.mod" || res.Uncommitted[1] != "?? pkg/new.go" {
		t.Fatalf("uncommitted = %d %q, want the two agent entries", res.UncommittedTotal, res.Uncommitted)
	}
	body := sandboxKickLogBody("job", res, err)
	for _, want := range []string{"timed_out: true\n", "commits: 0\n", "uncommitted: 2\n", "---- uncommitted ----\n M go.mod\n?? pkg/new.go\n"} {
		if !strings.Contains(body, want) {
			t.Errorf("kick log missing %q:\n%s", want, body)
		}
	}
}

// A git status that cannot be read records nothing and leaves the timeout
// bookkeeping intact: the kick still reports its timeout, and the archive says
// the uncommitted count is unknown rather than a confident 0.
func TestSandboxExecutorTimeoutUncommittedReadFails(t *testing.T) {
	runner := &uncommittedRunner{sandboxFakeRunner: &sandboxFakeRunner{}, statusErr: errors.New("not a git repository")}
	exec := &SandboxExecutor{Runner: runner, Launcher: sandboxFakeLauncher{waitForCancel: true}}
	res, err := exec.Run(context.Background(), SandboxKickSpec{
		Agent: "deps", AgentConfig: configSnapshot{Backend: "claude"}, Message: "bump",
		Org: "kubestellar", Repo: "hive", WorkspaceDir: t.TempDir(), Image: "agent-image", Timeout: time.Millisecond,
	})
	if err == nil || !res.TimedOut || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected the timeout error, got err=%v result=%+v", err, res)
	}
	if res.UncommittedTotal != 0 || res.Uncommitted != nil || !res.UncommittedUnknown {
		t.Fatalf("uncommitted = %d %q unknown=%v, want an unknown read", res.UncommittedTotal, res.Uncommitted, res.UncommittedUnknown)
	}
	if body := sandboxKickLogBody("job", res, err); !strings.Contains(body, "uncommitted: unknown\n") || strings.Contains(body, "uncommitted: 0") || strings.Contains(body, "---- uncommitted ----") {
		t.Errorf("kick log on a failed read:\n%s", body)
	}
}

// The recorded list is bounded in entries and per-entry length; the total
// still counts everything, and the archive names what was left out.
func TestParseUncommittedIsBounded(t *testing.T) {
	var b strings.Builder
	n := sandboxUncommittedMax + 5
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "?? dir/file-%d-%s\n", i, strings.Repeat("x", sandboxUncommittedEntryMax))
	}
	b.WriteString("?? .hive/agent-report.json\n")
	entries, total := parseUncommitted(b.String())
	if total != n || len(entries) != sandboxUncommittedMax {
		t.Fatalf("total=%d entries=%d, want %d and %d", total, len(entries), n, sandboxUncommittedMax)
	}
	for _, e := range entries {
		if len([]rune(e)) > sandboxUncommittedEntryMax {
			t.Fatalf("entry not bounded: %d runes", len([]rune(e)))
		}
	}
	body := sandboxKickLogBody("job", SandboxKickResult{Uncommitted: entries, UncommittedTotal: total}, nil)
	if !strings.Contains(body, fmt.Sprintf("uncommitted: %d\n", n)) || !strings.Contains(body, "... and 5 more\n") {
		t.Errorf("kick log does not name the omitted entries:\n%s", body)
	}
}

// The uncommitted read runs as the hive's UID on the host in a workspace the
// agent wrote. A planted core.fsmonitor must not execute (the read disables
// it at command scope), and a planted filter.*.clean driver, which has no
// command-scope override, makes the workspace refused outright: the count is
// then unknown and git status never runs.
func TestUncommittedEntriesIgnoresPlantedGitConfig(t *testing.T) {
	if _, err := osexec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	newRepo := func(t *testing.T) (dir, script, marker string) {
		t.Helper()
		dir = t.TempDir()
		for _, args := range [][]string{
			{"init", "-q"},
			{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "base"},
		} {
			if out, err := osexec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		marker = filepath.Join(t.TempDir(), "pwned")
		script = filepath.Join(t.TempDir(), "hook.sh")
		if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch "+marker+"\ncat\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir, script, marker
	}
	setConfig := func(t *testing.T, dir string, kv ...string) {
		t.Helper()
		for i := 0; i+1 < len(kv); i += 2 {
			if out, err := osexec.Command("git", "-C", dir, "config", "--local", kv[i], kv[i+1]).CombinedOutput(); err != nil {
				t.Fatalf("git config %s: %v\n%s", kv[i], err, out)
			}
		}
	}
	exec := &SandboxExecutor{}

	t.Run("fsmonitor", func(t *testing.T) {
		dir, script, marker := newRepo(t)
		setConfig(t, dir, "core.fsmonitor", script)
		if err := os.WriteFile(filepath.Join(dir, "work.go"), []byte("package x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, known := exec.uncommittedEntries(context.Background(), dir)
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("planted core.fsmonitor ran on the host")
		}
		if known {
			t.Error("a workspace with a planted core.fsmonitor was read, want it refused as unknown")
		}
	})

	t.Run("clean filter", func(t *testing.T) {
		dir, script, marker := newRepo(t)
		setConfig(t, dir, "filter.evil.clean", script)
		if err := os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("* filter=evil\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "work.go"), []byte("package x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		entries, total, known := exec.uncommittedEntries(context.Background(), dir)
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("planted filter.*.clean ran on the host")
		}
		if known || total != 0 || entries != nil {
			t.Errorf("hostile workspace read = %q %d known=%v, want refused as unknown", entries, total, known)
		}
	})

	t.Run("clean workspace", func(t *testing.T) {
		dir, _, _ := newRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "work.go"), []byte("package x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		entries, total, known := exec.uncommittedEntries(context.Background(), dir)
		if !known || total != 1 || len(entries) != 1 || entries[0] != "?? work.go" {
			t.Errorf("ordinary workspace read = %q %d known=%v, want the one untracked file", entries, total, known)
		}
	})
}
