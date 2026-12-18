package github

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// TestMain points the process-wide stage store (stagelabels.Shared) at a
// temporary file before any test builds it. Several tests drive the store
// the claim-ledger backfill and the stage fact sink use, and a sweep run on
// it saves it; the save must never reach a deployed hive's state path, so a
// temp dir that cannot be made fails the run instead of falling back.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "github-stage-store-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "github TestMain:", err)
		os.Exit(1)
	}
	stagelabels.StatePath = filepath.Join(dir, stagelabels.StateFile)

	code := m.Run()
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, "github TestMain cleanup:", err)
		code = 1
	}
	// Finish the agent-pane guard: probe the run and remove its private
	// TMUX_TMPDIR (hivecommons/hive#24949).
	os.Exit(testutil.FinishTmuxProbe(code))
}
