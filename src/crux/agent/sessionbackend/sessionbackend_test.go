package sessionbackend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/agent/tmux"
	"github.com/hivecommons/hive/crux/internal/testutil"
)

func TestSelectDefaultsToTmux(t *testing.T) {
	t.Setenv(EnvVar, "")
	b, err := Select()
	if err != nil || b.Kind() != KindTmux {
		t.Fatalf("Select() = %v, %v; want tmux", b, err)
	}
	if _, err := New("bogus"); err == nil {
		t.Fatal("New(bogus) succeeded, want error")
	}
}

func TestEncodePasteGating(t *testing.T) {
	if got := encodePaste("hi", false); got != "hi" {
		t.Fatalf("unbracketed paste = %q, want plain (markers leak literally)", got)
	}
	got := encodePaste("a\x1b[201~b", true)
	if got != "\x1b[200~ab\x1b[201~" {
		t.Fatalf("bracketed paste = %q, want markers with embedded end stripped", got)
	}
}

// conformance is the contract both backends must pass (crux#209):
// spawn/capture/send/wait-idle/kill, incl. alt-screen output, answered
// terminal queries, joined wrapped lines and retained scrollback.
func conformance(t *testing.T, b Backend) {
	t.Helper()
	s, err := b.Spawn(SpawnOptions{ID: "conformance", Dir: t.TempDir(), Argv: []string{"sh", "-c",
		"printf 'hello-backend\\n'; read line; printf 'got:%s\\n' \"$line\"; sleep 30"}})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer s.Kill()
	if s.ID() != "conformance" {
		t.Fatalf("ID = %q, want the caller's", s.ID())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.WaitIdle(ctx, 300*time.Millisecond); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}
	out, err := s.Capture()
	if err != nil || !strings.Contains(out, "hello-backend") {
		t.Fatalf("Capture = %q, %v; want hello-backend", out, err)
	}
	if err := s.Send("ping"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if err := s.SendKeys("Enter"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	if err := s.WaitIdle(ctx, 300*time.Millisecond); err != nil {
		t.Fatalf("WaitIdle after send: %v", err)
	}
	out, _ = s.Capture()
	if !strings.Contains(out, "got:ping") {
		t.Fatalf("Capture after send = %q; want got:ping (paste markers must not leak)", out)
	}
	if err := s.Kill(); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	conformAltScreenBracketedPaste(t, b)
	conformAnswersQueries(t, b)
	conformWrapsJoined(t, b)
	conformScrollbackRetained(t, b)
	conformExitRetained(t, b)
	conformScrubbedEnv(t, b)
}

// spawnIdle spawns argv and waits for its first quiet period.
func spawnIdle(t *testing.T, b Backend, opts SpawnOptions) Session {
	t.Helper()
	s, err := b.Spawn(opts)
	if err != nil {
		t.Fatalf("Spawn %s: %v", opts.ID, err)
	}
	t.Cleanup(func() { _ = s.Kill() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.WaitIdle(ctx, 300*time.Millisecond); err != nil {
		t.Fatalf("WaitIdle %s: %v", opts.ID, err)
	}
	return s
}

// An app on the alternate screen that enabled DECSET 2004 (as agent TUIs
// do): Capture shows the alt screen, and Send arrives bracketed. ESC is
// mapped to '!' so the received markers are visible in the capture.
func conformAltScreenBracketedPaste(t *testing.T, b Backend) {
	t.Helper()
	s := spawnIdle(t, b, SpawnOptions{ID: "conformance-alt", Argv: []string{"sh", "-c",
		"printf '\\033[?1049h\\033[?2004halt-screen-up\\n'; IFS= read -r line; " +
			"printf 'got:%s\\n' \"$line\" | tr '\\033' '!'; sleep 30"}})
	out, err := s.Capture()
	if err != nil || !strings.Contains(out, "alt-screen-up") {
		t.Fatalf("alt-screen Capture = %q, %v; want alt-screen-up", out, err)
	}
	if err := s.Send("ping"); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if err := s.SendKeys("Enter"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.WaitIdle(ctx, 300*time.Millisecond); err != nil {
		t.Fatalf("WaitIdle after send: %v", err)
	}
	out, _ = s.Capture()
	if !strings.Contains(out, "got:![200~ping![201~") {
		t.Fatalf("Capture after bracketed send = %q; want got:![200~ping![201~", out)
	}
}

// An app that asks the terminal for its cursor position (DSR 6) and waits
// for the reply, as agent TUIs do at startup. Without a reply the app
// stalls or exits, so the backend must answer. ESC is shown as '!' so the
// reply is visible in the capture.
func conformAnswersQueries(t *testing.T, b Backend) {
	t.Helper()
	s := spawnIdle(t, b, SpawnOptions{ID: "conformance-dsr", Argv: []string{"sh", "-c",
		"stty raw -echo min 0 time 20; printf '\\033[6n'; r=$(dd bs=32 count=1 2>/dev/null | tr '\\033' '!'); " +
			"stty sane; printf 'reply=[%s]\\n' \"$r\"; exec sleep 60"}})
	if out := abWaitFor(t, s, "reply=["); !strings.Contains(out, "reply=[!") {
		t.Fatalf("cursor-position query went unanswered: %q", out)
	}
}

// A line wider than the terminal must come back as one logical line, the
// text tmux's capture-pane -J returns, or captures of wide TUI output are
// split mid-word.
func conformWrapsJoined(t *testing.T, b Backend) {
	t.Helper()
	wide := strings.Repeat("w", 300)
	s := spawnIdle(t, b, SpawnOptions{ID: "conformance-wrap", Argv: []string{"sh", "-c",
		"echo " + wide + "; echo end; exec sleep 60"}})
	if out := abWaitFor(t, s, "end"); !strings.Contains(out, wide) {
		t.Fatalf("wrapped line split across rows; capture lacks the 300-char run:\n%.200q", out)
	}
}

// Output that scrolled off the visible screen must stay in the capture
// (tmux -S): the first of 2000 rows is only reachable through retained
// history. The rows are ~50 chars so the default libghostty scrollback
// byte cap (10 KB) would drop them.
func conformScrollbackRetained(t *testing.T, b Backend) {
	t.Helper()
	s := spawnIdle(t, b, SpawnOptions{ID: "conformance-scroll", Argv: []string{"sh", "-c",
		fmt.Sprintf("echo top-marker; i=0; while [ $i -lt 2000 ]; do i=$((i+1)); "+
			"echo \"row-$i %s\"; done; echo end-marker; exec sleep 60",
			strings.Repeat("x", 40))}})
	out := abWaitFor(t, s, "end-marker")
	if !strings.Contains(out, "top-marker") || !strings.Contains(out, "row-1 ") {
		t.Fatalf("scrollback lost: capture has top-marker=%v row-1=%v",
			strings.Contains(out, "top-marker"), strings.Contains(out, "row-1 "))
	}
}

// A command that exits at once stays capturable: the session must not
// vanish before its retention is in place.
func conformExitRetained(t *testing.T, b Backend) {
	t.Helper()
	s := spawnIdle(t, b, SpawnOptions{ID: "conformance-exit", Argv: []string{"sh", "-c", "printf 'fast-exit-out\\n'"}})
	deadline := time.Now().Add(5 * time.Second)
	for !s.Exited() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	out, err := s.Capture()
	if err != nil || !strings.Contains(out, "fast-exit-out") {
		t.Fatalf("Capture after exit = %q, %v; want fast-exit-out retained", out, err)
	}
}

// The session sees the allowlisted base env plus the caller's pairs,
// never the supervisor's other variables.
func conformScrubbedEnv(t *testing.T, b Backend) {
	t.Helper()
	t.Setenv("CRUX_SB_SECRET", "leaked")
	s := spawnIdle(t, b, SpawnOptions{ID: "conformance-env", Env: []string{"CRUX_SB_EXTRA=passed"},
		Argv: []string{"sh", "-c", "printf 'secret=[%s] extra=[%s]\\n' \"$CRUX_SB_SECRET\" \"$CRUX_SB_EXTRA\"; sleep 30"}})
	out, _ := s.Capture()
	if !strings.Contains(out, "secret=[] extra=[passed]") {
		t.Fatalf("session env capture = %q; want secret=[] extra=[passed]", out)
	}
}

func TestTmuxConformance(t *testing.T) {
	conformance(t, NewTmux())
}

// tmux reaps a pane's process and closes its PTY without reading the rest,
// so output still queued at exit was lost (hivecommons/hive#27382). Stopping
// the server while the command writes and exits leaves output queued in
// the PTY.
func TestTmuxFinalOutputSurvivesSlowServer(t *testing.T) {
	// Under load the wrapper can time out waiting for the terminal reply
	// before tmux drains the PTY. Retry that outcome with a fresh server.
	const attempts = 3
	for attempt := 1; attempt <= attempts; attempt++ {
		out := captureAfterSlowServerExit(t, attempt)
		if strings.Contains(out, "final-out") {
			return
		}
		t.Logf("attempt %d/%d lost final output; capture ends %q",
			attempt, attempts, out[max(0, len(out)-200):])
	}
	t.Fatal("final output lost in every attempt")
}

func captureAfterSlowServerExit(t *testing.T, attempt int) string {
	t.Helper()
	b := NewTmux()
	b.socket += fmt.Sprintf("-slow-%d", attempt)
	dir := t.TempDir()
	start, done := filepath.Join(dir, "start"), filepath.Join(dir, "done")
	s, err := b.Spawn(SpawnOptions{ID: "slow-server", Env: []string{"START=" + start, "DONE=" + done},
		Argv: []string{"sh", "-c", "while [ ! -e \"$START\" ]; do sleep 0.01; done; " +
			"i=0; while [ $i -lt 200 ]; do i=$((i+1)); echo \"row-$i " + strings.Repeat("x", 40) + "\"; done; " +
			"echo final-out; echo $$ > \"$DONE\"; exit 3"}})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer s.Kill()
	out, err := b.cmd("display-message", "-p", "#{pid}").Output()
	if err != nil {
		t.Fatalf("tmux server pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid <= 1 {
		t.Fatalf("tmux server pid = %q, %v", out, err)
	}
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatalf("stop tmux server: %v", err)
	}
	resume := func() { _ = syscall.Kill(pid, syscall.SIGCONT) }
	defer resume()
	if err := os.WriteFile(start, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmdPid := testutil.EventuallyValue(t, 10*time.Second, func() (string, bool) {
		data, _ := os.ReadFile(done)
		return strings.TrimSpace(string(data)), strings.HasSuffix(string(data), "\n")
	}, "the command never finished writing")
	// A command nobody has reaped yet is a zombie: it has exited too.
	testutil.Eventually(t, 10*time.Second, func() bool {
		stat, _ := exec.Command("ps", "-o", "stat=", "-p", cmdPid).Output()
		state := strings.TrimSpace(string(stat))
		return state == "" || strings.HasPrefix(state, "Z")
	}, "the command (pid %s) never exited", cmdPid)
	resume()
	testutil.Eventually(t, 10*time.Second, s.Exited, "session never exited")
	// tmux can report the pane dead just before it records the status, and
	// it can also lose the pane process's SIGCHLD entirely when that process
	// exits right after the stopped server is continued: the pane is dead,
	// its status is never recorded, and no later signal arrives to run the
	// reaper again (seen with tmux 3.3a on Linux). The pane process is a
	// zombie by now - the pane only reports dead once its PTY hit EOF - so
	// deliver one SIGCHLD ourselves, exactly what any later child exit
	// would do, and the wait below cannot hang on a reap tmux missed.
	_ = syscall.Kill(pid, syscall.SIGCHLD)
	status := testutil.EventuallyValue(t, 5*time.Second, func() (string, bool) {
		out, _ := b.cmd("list-panes", "-t", s.ID(), "-F", "#{pane_dead_status}").Output()
		status := strings.TrimSpace(string(out))
		return status, status != ""
	}, "tmux never recorded the pane's exit status")
	if status != "3" {
		t.Fatalf("pane exit status = %q, want the command's 3", status)
	}
	captured, err := s.Capture()
	if err != nil {
		t.Fatalf("Capture after exit: %v", err)
	}
	return captured
}

// A new-session that reaches a server exiting after its last session was
// killed fails with "server exited unexpectedly"; Spawn must try again. The
// stand-in tmux fails that way once and is the real one afterwards.
func TestTmuxSpawnRetriesExitingServer(t *testing.T) {
	realTmux, err := tmux.LookPath()
	if err != nil {
		t.Fatalf("tmux not on PATH: %v", err)
	}
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\nif mkdir '%s/failed' 2>/dev/null; then\n"+
		"\techo 'server exited unexpectedly' >&2\n\texit 1\nfi\nexec '%s' \"$@\"\n", dir, realTmux)
	if err := os.WriteFile(filepath.Join(dir, tmux.Program()), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	s, err := NewTmux().Spawn(SpawnOptions{ID: "exiting-server", Argv: []string{"sleep", "30"}})
	if err != nil {
		t.Fatalf("Spawn on an exiting server: %v, want a retry", err)
	}
	defer s.Kill()
	if _, err := os.Stat(filepath.Join(dir, "failed")); err != nil {
		t.Fatalf("the stand-in tmux never ran: %v", err)
	}
	if s.Exited() {
		t.Fatal("session is not running after the retry")
	}
}

// Spawn gives up on a server that never stops exiting, after a bounded
// number of attempts, and reports what tmux said.
func TestTmuxSpawnStopsRetryingExitingServer(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := fmt.Sprintf("#!/bin/sh\necho x >> '%s'\necho 'server exited unexpectedly' >&2\nexit 1\n", calls)
	if err := os.WriteFile(filepath.Join(dir, tmux.Program()), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	s, err := NewTmux().Spawn(SpawnOptions{ID: "always-exiting", Argv: []string{"true"}})
	if err == nil {
		_ = s.Kill()
		t.Fatal("Spawn succeeded on a server that always exits")
	}
	if !strings.Contains(err.Error(), "server exited unexpectedly") {
		t.Fatalf("Spawn error = %v, want tmux's own message", err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "x"); got != newSessionAttempts {
		t.Fatalf("new-session ran %d times, want %d", got, newSessionAttempts)
	}
}

func TestLibghosttySelection(t *testing.T) {
	b, err := New("libghostty")
	if err != nil {
		// Default build: opt-in backend must refuse cleanly, not panic.
		if !strings.Contains(err.Error(), "libghostty") {
			t.Fatalf("New(libghostty) error = %v", err)
		}
		t.Skipf("libghostty not built in: %v", err)
	}
	conformance(t, b)
}

// defaults rejects an empty argv before any backend is consulted, and a
// backend Spawn surfaces the same refusal.
func TestSpawnArgvRequired(t *testing.T) {
	if err := (&SpawnOptions{}).defaults(); err == nil {
		t.Fatal("defaults accepted an empty argv, want an error")
	}
	if _, err := NewTmux().Spawn(SpawnOptions{}); err == nil {
		t.Fatal("Spawn({}) succeeded, want argv required")
	}
}

// A missing tmux binary is a Spawn error, not a panic.
func TestTmuxSpawnWithoutTmuxOnPath(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := NewTmux().Spawn(SpawnOptions{Argv: []string{"sh"}}); err == nil {
		t.Fatal("Spawn without tmux on PATH succeeded, want an error")
	}
}

// new-session's own failure (here an impossible size) propagates instead
// of returning a session that was never created.
func TestTmuxSpawnNewSessionFailurePropagates(t *testing.T) {
	if _, err := NewTmux().Spawn(SpawnOptions{ID: "bad-size", Argv: []string{"sleep", "30"}, Cols: -1}); err == nil {
		t.Fatal("Spawn with an impossible size succeeded, want a new-session error")
	}
}

// A session the tmux server no longer holds: reads and pastes must error,
// never return a silent success.
func TestTmuxSessionDeadTargetErrors(t *testing.T) {
	s := &tmuxSession{backend: NewTmux(), id: "crux-sb-no-such-session"}
	if _, err := s.Capture(); err == nil {
		t.Fatal("Capture of a dead session succeeded, want an error")
	}
	if err := s.Send("x"); err == nil {
		t.Fatal("Send to a dead session succeeded, want an error")
	}
}

// WaitIdle on an already-cancelled context returns at once with the
// context's error rather than waiting out the idle window.
func TestTmuxWaitIdleCancelledContext(t *testing.T) {
	s, err := NewTmux().Spawn(SpawnOptions{ID: "waitidle-ctx", Argv: []string{"sleep", "30"}})
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	defer s.Kill()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.WaitIdle(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitIdle on a cancelled context = %v, want context.Canceled", err)
	}
}

// Send reports a failure to stage its paste buffer.
func TestTmuxSendWithoutWritableTempDir(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	s := &tmuxSession{backend: NewTmux(), id: "unused"}
	if err := s.Send("x"); err == nil {
		t.Fatal("Send without a writable TMPDIR succeeded, want an error")
	}
}
