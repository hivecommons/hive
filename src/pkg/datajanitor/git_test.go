package datajanitor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// gitT runs git in dir and fails the test on error.
func gitT(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// TestExecGitAgainstRealRepo drives ExecGit against a real clone with a
// merged branch, a branch whose upstream was deleted, and a live branch.
func TestExecGitAgainstRealRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.invalid")

	origin := filepath.Join(tmp, "origin.git")
	clone := filepath.Join(tmp, "clone")
	gitT(t, tmp, "init", "-q", "--bare", origin)
	gitT(t, tmp, "init", "-q", "-b", "main", clone)
	write(t, filepath.Join(clone, "a.txt"), "a")
	gitT(t, clone, "add", "a.txt")
	gitT(t, clone, "commit", "-q", "-m", "a")
	gitT(t, clone, "remote", "add", "origin", origin)
	gitT(t, clone, "push", "-q", "-u", "origin", "main")
	gitT(t, clone, "remote", "set-head", "origin", "main")

	// merged: no commits beyond main.
	gitT(t, clone, "branch", "merged")
	// gone: pushed, then deleted upstream and pruned.
	gitT(t, clone, "checkout", "-q", "-b", "gone")
	write(t, filepath.Join(clone, "g.txt"), "g")
	gitT(t, clone, "add", "g.txt")
	gitT(t, clone, "commit", "-q", "-m", "g")
	gitT(t, clone, "push", "-q", "-u", "origin", "gone")
	gitT(t, clone, "push", "-q", "origin", "--delete", "gone")
	gitT(t, clone, "fetch", "-q", "--prune")
	// active: pushed and still upstream, not merged.
	gitT(t, clone, "checkout", "-q", "-b", "active")
	write(t, filepath.Join(clone, "b.txt"), "b")
	gitT(t, clone, "add", "b.txt")
	gitT(t, clone, "commit", "-q", "-m", "b")
	gitT(t, clone, "push", "-q", "-u", "origin", "active")
	gitT(t, clone, "checkout", "-q", "main")

	g := ExecGit{}
	ctx := context.Background()
	for branch, want := range map[string]BranchState{"merged": BranchMerged, "gone": BranchGone, "active": BranchActive} {
		got, err := g.BranchState(ctx, clone, branch)
		if err != nil || got != want {
			t.Errorf("BranchState(%s) = %v, %v; want %v", branch, got, err, want)
		}
	}

	wt := filepath.Join(tmp, "wt")
	gitT(t, clone, "worktree", "add", "-q", wt, "gone")
	wts, err := g.Worktrees(ctx, clone)
	if err != nil || len(wts) != 2 || wts[1].Branch != "gone" {
		t.Fatalf("Worktrees = %+v, %v", wts, err)
	}
	if dirty, err := g.Dirty(ctx, wt); err != nil || dirty {
		t.Fatalf("clean worktree reported dirty=%v err=%v", dirty, err)
	}
	// A new file that was never added is uncommitted work too.
	write(t, filepath.Join(wt, "new.txt"), "draft")
	if dirty, err := g.Dirty(ctx, wt); err != nil || !dirty {
		t.Fatalf("worktree with an untracked file reported dirty=%v err=%v", dirty, err)
	}
	if err := os.Remove(filepath.Join(wt, "new.txt")); err != nil {
		t.Fatal(err)
	}
	// Ignored build output is not.
	write(t, filepath.Join(wt, ".gitignore"), "out/\n")
	gitT(t, wt, "add", ".gitignore")
	gitT(t, wt, "commit", "-q", "-m", "ignore")
	write(t, filepath.Join(wt, "out", "bin"), "x")
	if dirty, err := g.Dirty(ctx, wt); err != nil || dirty {
		t.Fatalf("ignored output reported dirty=%v err=%v", dirty, err)
	}
	write(t, filepath.Join(wt, "g.txt"), "changed")
	if dirty, err := g.Dirty(ctx, wt); err != nil || !dirty {
		t.Fatalf("modified worktree reported dirty=%v err=%v", dirty, err)
	}

	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	if err := g.Prune(ctx, clone); err != nil {
		t.Fatal(err)
	}
	if wts, _ := g.Worktrees(ctx, clone); len(wts) != 1 {
		t.Fatalf("prune left %+v", wts)
	}
}
