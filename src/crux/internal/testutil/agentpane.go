// Ring-internal copy of internal/testutil/agentpane.go (hivecommons/hive#24860).

package testutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// AllowAgentPaneTestsEnv lets a human or CI run a guarded test binary from a
// shell that carries an agent or relay marker.
const AllowAgentPaneTestsEnv = "HIVE_ALLOW_LOCAL_GO_TEST"

// agentPaneMarkers are exported into every agent pane and relay task shell.
var agentPaneMarkers = []string{"HIVE_AGENT_SESSION", "HIVE_AGENT_ID", "HIVE_AGENT"}

// AgentPaneRefusal returns the refusal message when getenv shows an agent or
// relay pane and the escape hatch is unset; "" means the run may proceed.
func AgentPaneRefusal(getenv func(string) string) string {
	if getenv(AllowAgentPaneTestsEnv) == "1" {
		return ""
	}
	marker := ""
	for _, name := range agentPaneMarkers {
		if getenv(name) != "" {
			marker = name
			break
		}
	}
	if marker == "" && getenv("HIVE_CONTRIBUTOR_MODE") == "true" {
		marker = "HIVE_CONTRIBUTOR_MODE"
	}
	if marker == "" {
		return ""
	}
	return fmt.Sprintf("hive's test suite must not run inside a relay pane: CI runs it (see CLAUDE.md, \"Never run this repository's test suite from inside an agent pane\"). "+
		"Detected %s. Commit, push and read `gh pr checks`. Humans can set %s=1 to override (hivecommons/hive#24860).", marker, AllowAgentPaneTestsEnv)
}

// RefuseInAgentPane exits the test binary at once, before any test runs, when
// it was started from an agent or relay pane. Call it first in TestMain.
func RefuseInAgentPane() {
	if msg := AgentPaneRefusal(os.Getenv); msg != "" {
		fmt.Fprintln(os.Stderr, msg)
		os.Exit(2)
	}
}

var (
	privateTmuxDir   string
	callerTmuxTmpDir string
	callerSocketLive bool
)

// callerSocketPath is where the caller's default server socket lives under
// tmpDir ("" is the system default, /tmp).
func callerSocketPath(tmpDir string) string {
	if tmpDir == "" {
		tmpDir = os.TempDir()
	}
	return filepath.Join(tmpDir, fmt.Sprintf("tmux-%d", os.Getuid()), "default")
}

func socketExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// IsolateTmux points any real tmux call this test binary makes at a private
// server: TMUX and TMUX_PANE are dropped so nothing attaches to the caller's,
// and TMUX_TMPDIR moves the default socket into a fresh directory. It also
// records whether the caller's server socket exists so VerifyTmuxIsolation
// can prove none were touched.
func IsolateTmux() {
	callerTmuxTmpDir = os.Getenv("TMUX_TMPDIR")
	callerSocketLive = socketExists(callerSocketPath(callerTmuxTmpDir))
	os.Unsetenv("TMUX")
	os.Unsetenv("TMUX_PANE")
	dir, err := os.MkdirTemp("", "ht-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot create a private TMUX_TMPDIR:", err)
		os.Exit(2)
	}
	privateTmuxDir = dir
	os.Setenv("TMUX_TMPDIR", dir)
}

// VerifyTmuxIsolation is the probe: it errors when the tmux server this
// process would use is not the private one IsolateTmux set up, or when the
// caller's server socket existed before the run and is gone after it.
func VerifyTmuxIsolation() error {
	if privateTmuxDir == "" {
		return errors.New("IsolateTmux was never called")
	}
	if got := os.Getenv("TMUX_TMPDIR"); got != privateTmuxDir {
		return fmt.Errorf("TMUX_TMPDIR is %q, not the private %q: tmux calls would reach the caller's server", got, privateTmuxDir)
	}
	if os.Getenv("TMUX") != "" || os.Getenv("TMUX_PANE") != "" {
		return errors.New("TMUX or TMUX_PANE is set again: tmux calls would attach to the caller's server")
	}
	if privateTmuxDir == callerTmuxTmpDir {
		return errors.New("the private tmux dir equals the caller's TMUX_TMPDIR")
	}
	if callerSocketLive && !socketExists(callerSocketPath(callerTmuxTmpDir)) {
		return errors.New("the caller's tmux server socket vanished during the test run: its server was killed (hivecommons/hive#24860)")
	}
	return nil
}

// FinishTmuxProbe is for TestMain: pass m.Run()'s code and it returns the code
// to exit with, 3 when VerifyTmuxIsolation fails, and removes the private dir.
func FinishTmuxProbe(code int) int {
	err := VerifyTmuxIsolation()
	if privateTmuxDir != "" {
		_ = os.RemoveAll(privateTmuxDir)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "tmux isolation probe failed:", err)
		return 3
	}
	return code
}

// GuardAgentPane is the one call a test binary that can reach tmux or agent
// sessions makes from a package-level init in a _test.go file (it runs before
// any TestMain): refuse inside an agent pane, otherwise isolate tmux. Pair it
// with FinishTmuxProbe from the same package's TestMain, after m.Run()
// (hivecommons/hive#24949).
func GuardAgentPane() {
	RefuseInAgentPane()
	IsolateTmux()
}
