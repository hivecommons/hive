package sessionbackend

import (
	"os"
	"testing"

	"github.com/hivecommons/hive/crux/internal/testutil"
)

// hivecommons/hive#24860: these tests drive real tmux servers (each backend
// on its own socket, but through the ambient TMUX_TMPDIR) and abCrash
// SIGKILLs a spawned child test binary, which can kill the session of the
// agent pane running them. This file is hive-side only — it is not part of
// the six files vendored verbatim from crux main, which carries no guard of
// its own here.
func init() { testutil.GuardAgentPane() }

// TestMain finishes the agent-pane guard the init above armed: probe that
// nothing reached the caller's tmux server, and remove the private
// TMUX_TMPDIR the guard created, instead of leaking it
// (hivecommons/hive#24949).
func TestMain(m *testing.M) {
	os.Exit(testutil.FinishTmuxProbe(m.Run()))
}
