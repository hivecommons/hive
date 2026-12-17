// Ring-internal copy of internal/testutil/agentpane_test.go (hivecommons/hive#24860).

package testutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentPaneRefusal(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, marker := range []string{"HIVE_AGENT_SESSION", "HIVE_AGENT_ID", "HIVE_AGENT"} {
		msg := AgentPaneRefusal(env(map[string]string{marker: "contributor"}))
		if !strings.Contains(msg, "must not run inside a relay pane") || !strings.Contains(msg, "CLAUDE.md") || !strings.Contains(msg, marker) {
			t.Errorf("%s: refusal = %q", marker, msg)
		}
	}
	if AgentPaneRefusal(env(map[string]string{"HIVE_CONTRIBUTOR_MODE": "true"})) == "" {
		t.Error("contributor mode must be refused")
	}
	if msg := AgentPaneRefusal(env(nil)); msg != "" {
		t.Errorf("plain shell refused: %q", msg)
	}
	if msg := AgentPaneRefusal(env(map[string]string{"HIVE_AGENT_SESSION": "contributor", AllowAgentPaneTestsEnv: "1"})); msg != "" {
		t.Errorf("escape hatch ignored: %q", msg)
	}
}

func TestGuardAgentPaneIsolatesTmuxOutsideAPane(t *testing.T) {
	for _, name := range []string{"HIVE_AGENT_SESSION", "HIVE_AGENT_ID", "HIVE_AGENT", "HIVE_CONTRIBUTOR_MODE", AllowAgentPaneTestsEnv, "TMUX_TMPDIR"} {
		t.Setenv(name, "")
	}
	t.Setenv("TMUX", "/tmp/tmux-1000/default,1,0")
	t.Setenv("TMUX_PANE", "%1")
	GuardAgentPane()
	dir := os.Getenv("TMUX_TMPDIR")
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if dir == "" {
		t.Fatal("TMUX_TMPDIR not set to a private directory")
	}
	if os.Getenv("TMUX") != "" || os.Getenv("TMUX_PANE") != "" {
		t.Fatal("TMUX/TMUX_PANE still point at the caller's server")
	}
}

func TestVerifyTmuxIsolationCatchesTheCallersServer(t *testing.T) {
	savedDir, savedCaller, savedLive := privateTmuxDir, callerTmuxTmpDir, callerSocketLive
	t.Cleanup(func() { privateTmuxDir, callerTmuxTmpDir, callerSocketLive = savedDir, savedCaller, savedLive })
	callerDir := t.TempDir()
	socket := callerSocketPath(callerDir)
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", callerDir)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	IsolateTmux()
	private := privateTmuxDir
	t.Cleanup(func() { _ = os.RemoveAll(private) })
	if !callerSocketLive {
		t.Fatal("the caller's live socket was not recorded")
	}

	if err := VerifyTmuxIsolation(); err != nil {
		t.Fatalf("isolated run flagged: %v", err)
	}

	t.Setenv("TMUX_TMPDIR", callerDir)
	if err := VerifyTmuxIsolation(); err == nil || !strings.Contains(err.Error(), "caller's server") {
		t.Errorf("TMUX_TMPDIR pointing at the caller was not caught: %v", err)
	}
	t.Setenv("TMUX_TMPDIR", private)

	t.Setenv("TMUX", "/tmp/tmux-1000/default,1,0")
	if err := VerifyTmuxIsolation(); err == nil || !strings.Contains(err.Error(), "TMUX") {
		t.Errorf("restored TMUX was not caught: %v", err)
	}
	t.Setenv("TMUX", "")

	privateTmuxDir = callerDir
	if err := VerifyTmuxIsolation(); err == nil {
		t.Error("a private dir equal to the caller's was not caught")
	}
	privateTmuxDir = ""
	if err := VerifyTmuxIsolation(); err == nil || !strings.Contains(err.Error(), "never called") {
		t.Errorf("a missing IsolateTmux was not caught: %v", err)
	}
	privateTmuxDir = private

	if got := FinishTmuxProbe(0); got != 0 {
		t.Errorf("clean probe returned %d", got)
	}
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	if err := VerifyTmuxIsolation(); err == nil || !strings.Contains(err.Error(), "socket vanished") {
		t.Errorf("a killed caller server was not caught: %v", err)
	}
	if got := FinishTmuxProbe(0); got != 3 {
		t.Errorf("failing probe returned %d", got)
	}
}
