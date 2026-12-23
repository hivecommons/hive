package tokens

import (
	"os"
	"testing"

	"github.com/hivecommons/hive/internal/testutil"
)

// hivecommons/hive#24860: this package's tests run scripts or tmux
// (TestRunCCUsage_Bounds execs /bin/sh stand-ins for the ccusage binary,
// including a runaway stdout loop), which can kill the session of the agent
// pane running them.
func init() { testutil.GuardAgentPane() }

// TestMain finishes the guard's work: os.Exit skips defers, so the private
// TMUX_TMPDIR the init above created is removed — and the run probed for
// touches of the caller's tmux server — only because TestMain names it
// here after m.Run() (hivecommons/hive#24949).
func TestMain(m *testing.M) {
	os.Exit(testutil.FinishTmuxProbe(m.Run()))
}
