package testutil

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestAgentPaneCleanupRatchet fails when a package wires the agent-pane guard
// into its test binary (the package-level init that calls GuardAgentPane,
// hivecommons/hive#24860) but never calls FinishTmuxProbe from a TestMain
// after m.Run. IsolateTmux creates a fresh ht-* directory per guarded binary
// and os.Exit skips defers, so an unfinished guard means every run of that
// binary leaks a directory on the runner and skips the isolation probe
// (hivecommons/hive#24949) — and nothing else fails, which is exactly the
// shape of bug this repository writes ratchets for. Covers both modules: the
// crux ring's internal copy of the guard carries the same contract.
//
// If this test fails for a new package: finish the guard from the package's
// TestMain — `os.Exit(testutil.FinishTmuxProbe(m.Run()))` — adding a TestMain
// to the agentpane_guard_test.go file when the package has none. See any
// sibling guard file for the shape.
func TestAgentPaneCleanupRatchet(t *testing.T) {
	srcRoot := filepath.Join("..", "..")

	// The needles are assembled, not written literally, so this ratchet does
	// not count its own source as a guarded or a finished package.
	guardNeedle := "testutil" + ".GuardAgentPane()"
	finishNeedle := "testutil" + ".FinishTmuxProbe("

	var guarded []string
	finished := map[string]bool{}
	err := filepath.WalkDir(srcRoot, ratchetWalk(srcRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		dir := filepath.Dir(path)
		if strings.Contains(string(body), guardNeedle) {
			guarded = append(guarded, dir)
		}
		if strings.Contains(string(body), finishNeedle) {
			finished[dir] = true
		}
		return nil
	}))
	if err != nil {
		t.Fatalf("walking %s: %v", srcRoot, err)
	}

	sort.Strings(guarded)
	var unfinished []string
	for _, dir := range guarded {
		if !finished[dir] {
			unfinished = append(unfinished, dir)
		}
	}
	if len(unfinished) > 0 {
		t.Errorf("%d guarded package(s) never finish the agent-pane guard; each leaks an ht-* tmux temp dir per run and skips the isolation probe (hivecommons/hive#24949). Finish it from TestMain with os.Exit(testutil.FinishTmuxProbe(m.Run())):\n\t%s",
			len(unfinished), strings.Join(unfinished, "\n\t"))
	}
}
