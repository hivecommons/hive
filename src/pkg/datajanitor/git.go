package datajanitor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// BranchState classifies a local branch for the worktree rule.
type BranchState int

const (
	// BranchActive is a branch that still exists upstream and is not merged,
	// or one the janitor cannot classify. Its worktree is kept.
	BranchActive BranchState = iota
	// BranchMerged is reachable from the remote default branch.
	BranchMerged
	// BranchGone tracked an upstream that has since been deleted, which is
	// what a merged-and-deleted or closed PR branch looks like after a fetch
	// with --prune.
	BranchGone
)

// Worktree is one entry of `git worktree list --porcelain`.
type Worktree struct {
	Path     string
	Branch   string // short name, empty when detached
	Bare     bool
	Detached bool
	Locked   bool
	Prunable bool
}

// Git is the subset of git the worktree rule needs. ExecGit is the real one;
// tests use a fake.
type Git interface {
	Worktrees(ctx context.Context, repo string) ([]Worktree, error)
	BranchState(ctx context.Context, repo, branch string) (BranchState, error)
	Dirty(ctx context.Context, worktree string) (bool, error)
	Prune(ctx context.Context, repo string) error
}

// gitCommandTimeout bounds every git call the janitor makes, so a wedged
// CephFS read cannot stall the whole run.
const gitCommandTimeout = 2 * time.Minute

// ExecGit runs the git binary. It never fetches: the branch state it reports
// is as fresh as the last fetch an agent did.
type ExecGit struct{}

func (ExecGit) run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitCommandTimeout)
	defer cancel()
	// Clones are owned by per-agent UIDs; without safe.directory git refuses
	// to read them from the hive process.
	full := append([]string{"-c", "safe.directory=*", "-C", dir}, args...)
	return exec.CommandContext(ctx, "git", full...).Output()
}

// Worktrees lists the worktrees of repo, main checkout first.
func (g ExecGit) Worktrees(ctx context.Context, repo string) ([]Worktree, error) {
	out, err := g.run(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return ParseWorktreePorcelain(out), nil
}

// ParseWorktreePorcelain parses `git worktree list --porcelain` output.
func ParseWorktreePorcelain(out []byte) []Worktree {
	var wts []Worktree
	var cur *Worktree
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Text()
		key, val, _ := strings.Cut(line, " ")
		switch key {
		case "worktree":
			wts = append(wts, Worktree{Path: val})
			cur = &wts[len(wts)-1]
		case "branch":
			if cur != nil {
				cur.Branch = strings.TrimPrefix(val, "refs/heads/")
			}
		case "bare":
			if cur != nil {
				cur.Bare = true
			}
		case "detached":
			if cur != nil {
				cur.Detached = true
			}
		case "locked":
			if cur != nil {
				cur.Locked = true
			}
		case "prunable":
			if cur != nil {
				cur.Prunable = true
			}
		}
	}
	return wts
}

// BranchState reports whether branch is gone upstream or merged into the
// remote default branch. Anything it cannot decide is BranchActive.
func (g ExecGit) BranchState(ctx context.Context, repo, branch string) (BranchState, error) {
	ref := "refs/heads/" + branch
	out, err := g.run(ctx, repo, "for-each-ref", "--format=%(upstream)\t%(upstream:track)", ref)
	if err != nil {
		return BranchActive, err
	}
	upstream, track, _ := strings.Cut(strings.TrimSpace(string(out)), "\t")
	if upstream != "" && strings.Contains(track, "[gone]") {
		return BranchGone, nil
	}
	_, err = g.run(ctx, repo, "merge-base", "--is-ancestor", ref, "refs/remotes/origin/HEAD")
	if err == nil {
		return BranchMerged, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return BranchActive, nil // not an ancestor, or no origin/HEAD
	}
	return BranchActive, err
}

// Dirty reports whether the worktree has uncommitted work: modified tracked
// files or new untracked files. Ignored files (build output) do not count.
func (g ExecGit) Dirty(ctx context.Context, worktree string) (bool, error) {
	out, err := g.run(ctx, worktree, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return true, err
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}

// Prune drops worktree metadata for checkouts whose directory is gone.
func (g ExecGit) Prune(ctx context.Context, repo string) error {
	_, err := g.run(ctx, repo, "worktree", "prune")
	return err
}

// UnpushedChecker is implemented by a Git that can tell whether a clone holds
// work that exists nowhere else. The idle-clone rule needs it and is skipped
// without it.
type UnpushedChecker interface {
	// Unpushed reports local commits on no remote branch, or stashes.
	Unpushed(ctx context.Context, repo string) (bool, error)
}

// Unpushed reports commits reachable from a local branch but from no remote
// ref, and any stash entry. Errors read as "has unpushed work".
func (g ExecGit) Unpushed(ctx context.Context, repo string) (bool, error) {
	out, err := g.run(ctx, repo, "log", "--branches", "--not", "--remotes", "--oneline", "-n", "1")
	if err != nil {
		return true, err
	}
	if len(bytes.TrimSpace(out)) > 0 {
		return true, nil
	}
	out, err = g.run(ctx, repo, "stash", "list")
	if err != nil {
		return true, err
	}
	return len(bytes.TrimSpace(out)) > 0, nil
}
