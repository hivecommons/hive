package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// usersession_pluk_test.go covers the user-session pluk attach: the
// pipe-pane publisher a jam session's hive-side reader depends on. The log
// must exist, be owned by the session uid and the reader group, and be the
// target of the append the pipe-pane shell runs as the session uid — or the
// publisher silently writes nowhere (the #4285 failure mode, in the
// per-session-isolation setting).

// attachCall is the pipe-pane call of a successful attach, or nil.
func attachCall(t *testing.T, f *fakeTmux) fakeTmuxCall {
	t.Helper()
	for _, c := range f.calls {
		if len(c.args) > 0 && c.args[0] == "pipe-pane" {
			return c
		}
	}
	t.Fatalf("no pipe-pane call was made")
	return fakeTmuxCall{}
}

// freshSessionPlukLog removes the test session's pluk log before and after
// the test. plukRunDir is one package-wide dir (TestMain), so the log an
// earlier attach test left would otherwise be found by the next one — and a
// test that plants a symlink at the path fails with "file exists".
func freshSessionPlukLog(t *testing.T) string {
	t.Helper()
	logFile := UserSessionPlukLogPath(testSessionID)
	remove := func() {
		if err := os.Remove(logFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("removing %s: %v", logFile, err)
		}
	}
	remove()
	t.Cleanup(remove)
	return logFile
}

func TestAttachPlukPipesThePaneIntoTheSessionLog(t *testing.T) {
	freshSessionPlukLog(t)
	f := &fakeTmux{}
	r := newTestSessionRuntime(t, f, nil)

	path, err := r.AttachPluk(testSessionID, "copilot")
	if err != nil {
		t.Fatalf("AttachPluk: %v", err)
	}
	if path != UserSessionPlukLogPath(testSessionID) {
		t.Fatalf("AttachPluk returned %s, want %s", path, UserSessionPlukLogPath(testSessionID))
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the session log was not created: %v", err)
	}

	c := attachCall(t, f)
	if c.user != testSessionSpecUser {
		t.Fatalf("pipe-pane ran as %s, want the session identity %s", c.user, testSessionSpecUser)
	}
	if c.socket != UserSessionTmuxName(testSessionID) {
		t.Fatalf("pipe-pane ran against socket %s, want %s", c.socket, UserSessionTmuxName(testSessionID))
	}
	// pipe-pane -t <session> -o <command>, nothing else.
	if len(c.args) != 5 || c.args[1] != "-t" || c.args[2] != UserSessionTmuxName(testSessionID) || c.args[3] != "-o" {
		t.Fatalf("unexpected pipe-pane arguments: %v", c.args)
	}
	cmd := c.args[len(c.args)-1]
	for _, want := range []string{" watch ", "--include-raw", "--cli=" + shellQuote("copilot"), ">> " + shellQuote(path)} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("pipe-pane command %q is missing %q", cmd, want)
		}
	}
}

// TestAttachPlukHandsTheLogToTheSessionUid: the pipe-pane shell runs as the
// session uid with the sessions-only group, so it can only append to a log it
// owns. Without the root hand-over the redirect fails and the log stays empty
// forever, with no error anywhere.
func TestAttachPlukHandsTheLogToTheSessionUid(t *testing.T) {
	freshSessionPlukLog(t)
	f := &fakeTmux{}
	r, p := newTestSessionRuntimeWithPriv(t, f, nil)

	if _, err := r.AttachPluk(testSessionID, "claude"); err != nil {
		t.Fatalf("AttachPluk: %v", err)
	}
	var handed []fakePrivCall
	for _, c := range p.calls {
		if len(c.argv) >= 7 && c.argv[0] == "sh" && c.argv[2] == userSessionPlukLogScript {
			handed = append(handed, c)
		}
	}
	if len(handed) != 1 {
		t.Fatalf("got %d log hand-over calls, want 1: %+v", len(handed), p.calls)
	}
	c := handed[0]
	if c.user != userSessionRootSpec {
		t.Fatalf("the hand-over ran as %s, want root", c.user)
	}
	if got := c.argv[4]; got != UserSessionPlukLogPath(testSessionID) {
		t.Fatalf("the hand-over named %s, want %s", got, UserSessionPlukLogPath(testSessionID))
	}
	if got := c.argv[5]; got != strconv.Itoa(testSessionUID) {
		t.Fatalf("the hand-over named uid %s, want %d", got, testSessionUID)
	}
	if got := c.argv[6]; got != strconv.Itoa(testReaderGID) {
		t.Fatalf("the hand-over named gid %s, want %d", got, testReaderGID)
	}
}

// TestAttachPlukReplacesASymlinkAtTheLog: the shared logs dir is writable by
// every agent uid, so a planted symlink at the session's log path must be
// replaced — never followed, never chowned through — and the attach then
// writes the fresh regular file.
func TestAttachPlukReplacesASymlinkAtTheLog(t *testing.T) {
	logFile := freshSessionPlukLog(t)
	f := &fakeTmux{}
	r, _ := newTestSessionRuntimeWithPriv(t, f, nil)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("planted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(logFile), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, logFile); err != nil {
		t.Fatal(err)
	}

	if _, err := r.AttachPluk(testSessionID, "claude"); err != nil {
		t.Fatalf("AttachPluk through a planted symlink: %v", err)
	}
	fi, err := os.Lstat(logFile)
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the session log is not a regular file after the attach: %v (%v)", fi, err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "planted" {
		t.Fatalf("the symlink's target was written through: %q (%v)", got, err)
	}
	attachCall(t, f)
}

// TestAttachPlukWithoutPluk: pluk missing from PATH is an error the caller
// can report, not a silent capture-less session.
func TestAttachPlukWithoutPluk(t *testing.T) {
	f := &fakeTmux{}
	r := newTestSessionRuntime(t, f, nil)
	r.lookPath = func(name string) (string, error) { return "", errors.New("not found") }

	if _, err := r.AttachPluk(testSessionID, "claude"); err == nil || !strings.Contains(err.Error(), "pluk") {
		t.Fatalf("AttachPluk without pluk returned %v, want an error naming pluk", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("tmux was called although pluk is missing: %+v", f.calls)
	}
}

// TestAttachPlukRefusesAnInvalidID: the id reaches a tmux socket name and a
// log path; a malformed one must fail before anything is touched.
func TestAttachPlukRefusesAnInvalidID(t *testing.T) {
	f := &fakeTmux{}
	r := newTestSessionRuntime(t, f, nil)
	if _, err := r.AttachPluk("../escape", "claude"); err == nil {
		t.Fatalf("AttachPluk accepted an invalid session id")
	}
	if len(f.calls) != 0 {
		t.Fatalf("tmux was called for an invalid id: %+v", f.calls)
	}
}
