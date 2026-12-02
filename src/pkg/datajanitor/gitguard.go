package datajanitor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// HasUnsavedGitWork reports whether path is a git worktree or clone holding
// work that exists nowhere else: uncommitted changes, untracked files, stash
// entries, or commits not on any remote. Paths without a .git entry return
// false. Any git failure returns true so the janitor errs toward keeping.
func HasUnsavedGitWork(path string) bool {
	if _, err := os.Lstat(filepath.Join(path, ".git")); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	git := func(args ...string) (string, error) {
		// The repo is agent-writable: ignore system config and neutralise
		// core.fsmonitor so repo-local config cannot run a command.
		full := append([]string{"-C", path, "-c", "core.fsmonitor=false"}, args...)
		cmd := exec.CommandContext(ctx, "git", full...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	if out, err := git("status", "--porcelain", "--untracked-files=all"); err != nil || out != "" {
		return true
	}
	if out, err := git("stash", "list"); err != nil || out != "" {
		return true
	}
	// Commits reachable from a local ref but from no remote-tracking ref.
	out, err := git("rev-list", "--branches", "--not", "--remotes", "-n", "1")
	return err != nil || out != ""
}
