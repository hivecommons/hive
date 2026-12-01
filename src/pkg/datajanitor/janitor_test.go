package datajanitor

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func mk(t *testing.T, path string, size int, age time.Duration, now time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	mt := now.Add(-age)
	if err := os.Chtimes(path, mt, mt); err != nil {
		t.Fatal(err)
	}
	// age the parent dirs inside the tree too so newest() sees them as old
	for d := filepath.Dir(path); len(d) > 1; d = filepath.Dir(d) {
		if filepath.Base(d) == "data" {
			break
		}
		_ = os.Chtimes(d, mt, mt)
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

const day = 24 * time.Hour

func fixture(t *testing.T) (string, time.Time) {
	root := filepath.Join(t.TempDir(), "data")
	now := time.Now()
	mk(t, filepath.Join(root, "a1/worktrees/old-pr/f"), 100, 30*day, now)
	mk(t, filepath.Join(root, "a1/worktrees/new-pr/f"), 100, day, now)
	mk(t, filepath.Join(root, "a1/worktrees/live-pr/f"), 100, 30*day, now)
	mk(t, filepath.Join(root, "a1/.cache/go-build/x"), 50, 30*day, now)
	mk(t, filepath.Join(root, "a1/logs/old.log"), 10, 30*day, now)
	mk(t, filepath.Join(root, "a1/beads/issues.db"), 10, 90*day, now)
	mk(t, filepath.Join(root, "a1/.claude/creds.json"), 10, 90*day, now)
	mk(t, filepath.Join(root, "gone/anything"), 77, 30*day, now)
	mk(t, filepath.Join(root, "gone-new/anything"), 77, day, now)
	return root, now
}

func cfgFor(root string) Config {
	return Config{
		Root:        root,
		AgentExists: func(n string) bool { return n == "a1" },
		Referenced:  func(p string) bool { return filepath.Base(p) == "live-pr" },
	}
}

func TestRunSelection(t *testing.T) {
	root, now := fixture(t)
	res, err := Run(cfgFor(root), now, quiet)
	if err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"a1/worktrees/old-pr", "a1/.cache", "a1/logs", "gone"} {
		if exists(filepath.Join(root, gone)) {
			t.Errorf("%s should be removed", gone)
		}
	}
	for _, kept := range []string{"a1/worktrees/new-pr/f", "a1/worktrees/live-pr/f", "a1/beads/issues.db", "a1/.claude/creds.json", "gone-new/anything"} {
		if !exists(filepath.Join(root, kept)) {
			t.Errorf("%s must be kept", kept)
		}
	}
	if res.Removed != 4 || res.BytesFreed != 100+50+10+77 {
		t.Errorf("unexpected result %+v", res)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	root, now := fixture(t)
	before := Measure(root)
	c := cfgFor(root)
	c.DryRun = true
	res, _ := Run(c, now, quiet)
	if res.Candidates != 4 || res.Removed != 0 || res.BytesFreed != 237 {
		t.Errorf("dry-run result %+v", res)
	}
	if after := Measure(root); after != before {
		t.Errorf("dry-run changed tree: %+v -> %+v", before, after)
	}
}

func TestSymlinkNotFollowed(t *testing.T) {
	root, now := fixture(t)
	target := t.TempDir()
	mk(t, filepath.Join(target, "keep"), 5, 90*day, now)
	if err := os.Symlink(target, filepath.Join(root, "a1/tmp")); err != nil {
		t.Fatal(err)
	}
	_, _ = Run(cfgFor(root), now, quiet)
	if !exists(filepath.Join(target, "keep")) {
		t.Fatal("symlink target was deleted")
	}
}

func TestGuardThreshold(t *testing.T) {
	if _, over := Guard(79, 100, 80); over {
		t.Error("79% should not trip an 80% guard")
	}
	if pct, over := Guard(80, 100, 80); !over || pct != 80 {
		t.Errorf("80%% must trip: %v %v", pct, over)
	}
	if _, over := Guard(99, 0, 80); over {
		t.Error("unknown capacity disables the guard")
	}
	if _, over := Guard(80, 100, 0); !over {
		t.Error("percent 0 falls back to the default threshold")
	}
}

func TestTickGuardRunsImmediatelyAndRecordsStatus(t *testing.T) {
	root, now := fixture(t)
	c := cfgFor(root)
	c.PVCBytes = 300 // fixture holds ~494 bytes: over guard
	res, over, err := Tick(c, now, quiet)
	if err != nil || !over || res.Removed == 0 {
		t.Fatalf("guard tick: res=%+v over=%v err=%v", res, over, err)
	}
	st := CurrentStatus()
	if !st.GuardTripped || st.BytesFreed < 237 || st.DataFiles == 0 {
		t.Errorf("status not recorded: %+v", st)
	}
}

func TestMissingRootIsQuiet(t *testing.T) {
	if _, err := Run(Config{Root: filepath.Join(t.TempDir(), "nope")}, time.Now(), quiet); err != nil {
		t.Fatal(err)
	}
}
