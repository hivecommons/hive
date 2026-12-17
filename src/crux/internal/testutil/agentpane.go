// Ring-internal copy of internal/testutil/agentpane.go (hivecommons/hive#24860).

package testutil

import (
	"fmt"
	"os"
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

// IsolateTmux points any real tmux call this test binary makes at a private
// server: TMUX and TMUX_PANE are dropped so nothing attaches to the caller's,
// and TMUX_TMPDIR moves the default socket into a fresh directory.
func IsolateTmux() {
	os.Unsetenv("TMUX")
	os.Unsetenv("TMUX_PANE")
	dir, err := os.MkdirTemp("", "ht-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot create a private TMUX_TMPDIR:", err)
		os.Exit(2)
	}
	os.Setenv("TMUX_TMPDIR", dir)
}

// GuardAgentPane is the one call a test binary that can reach tmux or agent
// sessions makes from a package-level init in a _test.go file (it runs before
// any TestMain): refuse inside an agent pane, otherwise isolate tmux.
func GuardAgentPane() {
	RefuseInAgentPane()
	IsolateTmux()
}
