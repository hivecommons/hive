package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/crux/sandbox"
)

// prepareWorkspace clones the target repo and checks out the work branch off
// the base ref. When spec.BaseRef is empty it is RESOLVED from the clone's own
// refs/remotes/origin/HEAD and written back into spec, so the caller opens its
// PR against the same ref it branched from (kubestellar/hive#4928). If that
// resolution fails, prepareWorkspace fails the kick rather than silently
// falling back to "main" — a wrong base is worse than a failed kick, and the
// error surfaces through res.Error into the kick result the operator sees.
func (e *SandboxExecutor) prepareWorkspace(ctx context.Context, spec *SandboxKickSpec) (string, string, error) {
	if strings.TrimSpace(spec.Org) == "" || strings.TrimSpace(spec.Repo) == "" {
		return "", "", errors.New("sandbox workspace prep requires org and repo")
	}
	if strings.TrimSpace(spec.WorkspaceDir) == "" {
		return "", "", errors.New("sandbox workspace root is required")
	}
	if err := os.MkdirAll(spec.WorkspaceDir, 0o770); err != nil {
		return "", "", err
	}
	if strings.TrimSpace(spec.Stage) != "" {
		if spec.reviewOnly() {
			return "", "", errors.New("sandbox workspace prep: a run-stage kick cannot carry review PR targets")
		}
		if spec.TargetPR > 0 {
			return "", "", errors.New("sandbox workspace prep: a run-stage kick cannot push to an existing PR")
		}
		return e.prepareRunStageWorkspace(ctx, spec)
	}
	workspace := sandbox.WorkspaceDir(spec.WorkspaceDir, spec.Agent, e.now().UnixNano())
	repoURL, err := sandboxRepoURL(*spec)
	if err != nil {
		return "", "", err
	}
	authArgs, cleanupAuth, err := e.cloneAuthArgs(ctx, spec.ForgeBaseURL, spec.Org+"/"+spec.Repo, spec.WorkspaceDir)
	if err != nil {
		return "", "", err
	}
	defer cleanupAuth()
	cloneArgs := append(append([]string{}, authArgs...), "clone", "--no-checkout", repoURL, workspace)
	if out, err := e.runner().Run(ctx, "", pushbroker.PushEnv(os.Environ()), "git", cloneArgs...); err != nil {
		return "", "", fmt.Errorf("git clone: %w: %s", err, strings.TrimSpace(string(out)))
	}
	// The sparse patterns (opt-in per repo, hivecommons/hive#22197) are
	// applied while the clone still has no working tree, so the first
	// checkout below (a work branch or a target PR head) writes only the
	// paths they keep and the ignore paths never reach the disk the agent
	// sees. A review kick keeps the full tree (hivecommons/hive#22388): a
	// changed file under an ignored path is still part of the PR and must
	// be reviewed (#22244), so it has to be on disk.
	if len(spec.SparseCheckout) > 0 && !spec.reviewOnly() {
		if err := e.applySparseCheckout(ctx, workspace, spec.SparseCheckout); err != nil {
			return "", "", err
		}
	}
	if strings.TrimSpace(spec.BaseRef) == "" {
		ref, err := e.resolveBaseRef(ctx, workspace)
		if err != nil {
			return "", "", fmt.Errorf("sandbox workspace prep: could not resolve %s/%s's default branch and no explicit base ref was given (refusing to guess %q): %w", spec.Org, spec.Repo, FallbackSandboxBaseRef, err)
		}
		spec.BaseRef = ref
	}
	fetchArgs := append(append([]string{}, authArgs...), "fetch", "origin", spec.BaseRef)
	if out, err := e.runner().Run(ctx, workspace, pushbroker.PushEnv(os.Environ()), "git", fetchArgs...); err != nil {
		return "", "", fmt.Errorf("git fetch %s: %w: %s", spec.BaseRef, err, strings.TrimSpace(string(out)))
	}
	if spec.reviewOnly() {
		// A review kick checks out the PR head instead of a work branch
		// (hivecommons/hive#18513). The returned base is that head, so the
		// commits counted after the run are the reviewer's own.
		head, err := e.prepareReviewCheckout(ctx, spec, workspace, authArgs)
		if err != nil {
			return "", "", err
		}
		return workspace, head, nil
	}
	if spec.TargetPR > 0 {
		// A fix kick on an existing PR works on that PR's head branch
		// (hivecommons/hive#18574); the returned base is its head, so the
		// commits counted after the run are the kick's own.
		head, err := e.prepareTargetPRCheckout(ctx, spec, workspace, authArgs)
		if err != nil {
			return "", "", err
		}
		return workspace, head, nil
	}
	if out, err := e.runner().Run(ctx, workspace, pushbroker.PushEnv(os.Environ()), "git", "checkout", "-B", spec.Branch, "FETCH_HEAD"); err != nil {
		return "", "", fmt.Errorf("git checkout: %w: %s", err, strings.TrimSpace(string(out)))
	}
	base, err := e.runner().Run(ctx, workspace, pushbroker.PushEnv(os.Environ()), "git", "rev-parse", "HEAD")
	if err != nil {
		return "", "", fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	return workspace, strings.TrimSpace(string(base)), nil
}

func (e *SandboxExecutor) prepareRunStageWorkspace(ctx context.Context, spec *SandboxKickSpec) (string, string, error) {
	if strings.TrimSpace(spec.RunKey) == "" || spec.Generation == 0 {
		return "", "", errors.New("sandbox run-stage workspace prep requires run key and generation")
	}
	repoURL, err := sandboxRepoURL(*spec)
	if err != nil {
		return "", "", err
	}
	source := runStageSourceRepo(*spec)
	authArgs, cleanupAuth, err := e.cloneAuthArgs(ctx, spec.ForgeBaseURL, spec.Org+"/"+spec.Repo, spec.WorkspaceDir)
	if err != nil {
		return "", "", err
	}

	defer cleanupAuth()
	if _, err := os.Stat(filepath.Join(source, ".git")); err != nil {
		if !os.IsNotExist(err) {
			return "", "", err
		}
		if err := os.MkdirAll(filepath.Dir(source), 0o770); err != nil {
			return "", "", err
		}
		cloneArgs := append(append([]string{}, authArgs...), "clone", "--no-checkout", repoURL, source)
		if out, err := e.runner().Run(ctx, "", pushbroker.PushEnv(os.Environ()), "git", cloneArgs...); err != nil {
			return "", "", fmt.Errorf("git clone: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	if strings.TrimSpace(spec.BaseRef) == "" {
		ref, err := e.resolveBaseRef(ctx, source)
		if err != nil {
			return "", "", fmt.Errorf("sandbox workspace prep: could not resolve %s/%s's default branch and no explicit base ref was given (refusing to guess %q): %w", spec.Org, spec.Repo, FallbackSandboxBaseRef, err)
		}
		spec.BaseRef = ref
	}
	fetchArgs := append(append([]string{}, authArgs...), "fetch", "origin", spec.BaseRef)
	if out, err := e.runner().Run(ctx, source, pushbroker.PushEnv(os.Environ()), "git", fetchArgs...); err != nil {
		return "", "", fmt.Errorf("git fetch %s: %w: %s", spec.BaseRef, err, strings.TrimSpace(string(out)))
	}
	mgr := sandbox.WorktreeManager{Runner: func(ctx context.Context, dir string, name string, args ...string) ([]byte, error) {
		return e.runner().Run(ctx, dir, pushbroker.PushEnv(os.Environ()), name, args...)
	}}
	wt, err := mgr.Add(ctx, sandbox.WorktreeSpec{
		SourceRepo:     source,
		WorkspaceDir:   spec.WorkspaceDir,
		RunKey:         spec.RunKey,
		Stage:          spec.Stage,
		Generation:     spec.Generation,
		TargetRef:      "FETCH_HEAD",
		MaxWorktrees:   spec.MaxWorktrees,
		SparseCheckout: spec.SparseCheckout,
	})
	if err != nil {
		return "", "", err
	}
	return wt.Path, wt.SHA, nil
}

func runStageSourceRepo(spec SandboxKickSpec) string {
	return filepath.Join(spec.WorkspaceDir, "_repos", sanitizeBranchPart(spec.Org), sanitizeBranchPart(spec.Repo))
}

// applySparseCheckout turns a --no-checkout clone at dir into a sparse one
// before the first checkout populates the working tree, so the repo's ignore
// paths (hivecommons/hive#22190) are never written to disk. Each pattern is
// one argv entry behind a "--" separator, so a pattern containing spaces
// cannot bleed into another and a leading "-" cannot read as a flag. A
// failure fails the kick: silently falling back would hand the agent the
// full tree the operator asked to keep out of scope.
func (e *SandboxExecutor) applySparseCheckout(ctx context.Context, dir string, patterns []string) error {
	args := append([]string{"sparse-checkout", "set", "--no-cone", "--"}, patterns...)
	if out, err := e.runner().Run(ctx, dir, pushbroker.PushEnv(os.Environ()), "git", args...); err != nil {
		return fmt.Errorf("git sparse-checkout set: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// FallbackSandboxBaseRef names the branch resolveBaseRef would have used had
// it not been made an error instead (kubestellar/hive#4928) — kept as a named
// constant purely so the "refusing to guess" error message above never has a
// bare string literal to drift out of sync with intent.
const FallbackSandboxBaseRef = "main"

// resolveBaseRef reports the default branch of the freshly cloned repo. `git
// clone` records the remote's HEAD in refs/remotes/origin/HEAD, so the answer
// is already on disk — no API call, no extra token scope. An unreadable or
// empty answer is returned as an error so the caller can fail the kick rather
// than silently branching off an assumed "main" (kubestellar/hive#4928).
func (e *SandboxExecutor) resolveBaseRef(ctx context.Context, workspace string) (string, error) {
	out, err := e.runner().Run(ctx, workspace, pushbroker.PushEnv(os.Environ()),
		"git", "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return "", fmt.Errorf("reading refs/remotes/origin/HEAD: %w", err)
	}
	ref := strings.TrimSpace(string(out))
	// symbolic-ref --short renders it as "origin/<branch>".
	if _, branch, found := strings.Cut(ref, "/"); found {
		ref = branch
	}
	if ref == "" {
		return "", errors.New("refs/remotes/origin/HEAD resolved to an empty branch name")
	}
	return ref, nil
}

// sandboxRepoURL is the clone URL of the kick's repo on its forge
// (spec.ForgeBaseURL, github.com when empty). The push broker pins the push
// to the same URL.
func sandboxRepoURL(spec SandboxKickSpec) (string, error) {
	if _, err := pushbroker.NormalizeForgeBaseURL(spec.ForgeBaseURL); err != nil {
		return "", fmt.Errorf("sandbox workspace prep: %w", err)
	}
	url := pushbroker.ForgeRepoURL(spec.ForgeBaseURL, spec.Org+"/"+spec.Repo)
	if url == "" {
		return "", fmt.Errorf("sandbox workspace prep: %q is not an owner/name repo", spec.Org+"/"+spec.Repo)
	}
	return url, nil
}

// cloneAuthArgs mints a clone token for repo and writes it to a one-shot
// credential-store file that answers only for the forge at base, so the
// token never reaches another host.
func (e *SandboxExecutor) cloneAuthArgs(ctx context.Context, base, repo, dir string) ([]string, func(), error) {
	minter := e.CloneMinter
	if minter == nil {
		minter = e.Minter
	}
	if minter == nil {
		return nil, func() {}, nil
	}
	token, err := minter.MintPushToken(ctx, repo)
	if err != nil {
		return nil, func() {}, fmt.Errorf("minting clone token: %w", err)
	}
	if strings.TrimSpace(token) == "" {
		return nil, func() {}, errors.New("sandbox workspace prep: minter returned empty clone token")
	}
	path := filepath.Join(dir, ".hive-git-credentials-"+sanitizeBranchPart(repo)+"-"+fmt.Sprint(e.now().UnixNano()))
	line, err := pushbroker.CredentialStoreLine(base, token)
	if err != nil {
		return nil, func() {}, fmt.Errorf("sandbox workspace prep: %w", err)
	}
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		return nil, func() {}, fmt.Errorf("writing sandbox clone credential helper: %w", err)
	}
	cleanup := func() { _ = os.Remove(path) }
	return []string{"-c", "credential.helper=store --file=" + path}, cleanup, nil
}

// prepareVenvForKick links the workspace's .venv to its shared,
// content-addressed cache entry (#21499). Failure is logged and ignored: a
// cache miss must never fail the kick, it only costs the per-kick build.
func (e *SandboxExecutor) prepareVenvForKick(spec *SandboxKickSpec, workspace string) {
	if strings.TrimSpace(spec.VenvCacheDir) == "" {
		return
	}
	dir, linked, err := sandbox.PrepareVenv(workspace, spec.VenvCacheDir, spec.Org+"/"+spec.Repo, e.now(), spec.VenvExtraKeyFiles...)
	if err != nil {
		if e.Logger != nil {
			e.Logger.Warn("sandbox venv cache unavailable; the kick will build its own .venv",
				"agent", spec.Agent, "workspace", workspace, "error", err)
		}
		return
	}
	if linked {
		spec.venvDir = dir
	}
}

// teardownWorkspace removes a successful kick's workspace once its artifacts
// have been collected. The transcript is moved to the retained-transcript
// directory first so the dashboard's job-terminal pane can still show it.
func (e *SandboxExecutor) teardownWorkspace(spec SandboxKickSpec, res SandboxKickResult) {
	if strings.TrimSpace(res.Workspace) == "" {
		return
	}
	if _, err := sandbox.RetainTranscript(spec.WorkspaceDir, spec.Agent, res.Workspace, 0); err != nil && e.Logger != nil {
		e.Logger.Warn("sandbox workspace teardown: could not retain transcript",
			"agent", spec.Agent, "workspace", res.Workspace, "error", err)
	}
	if err := sandbox.RemoveWorkspaceTree(res.Workspace); err != nil {
		// Leave it to the liveness-aware workspace sweep, which knows how to
		// remove a tree owned by another UID.
		if e.Logger != nil {
			e.Logger.Warn("sandbox workspace teardown failed; the sweep will retry",
				"agent", spec.Agent, "workspace", res.Workspace, "error", err)
		}
	}
}

func (e *SandboxExecutor) commitsSince(ctx context.Context, workspace, baseSHA string) (string, int, error) {
	head, err := e.runner().Run(ctx, workspace, pushbroker.PushEnv(os.Environ()), "git", "rev-parse", "HEAD")
	if err != nil {
		return "", 0, err
	}
	headSHA := strings.TrimSpace(string(head))
	if headSHA == baseSHA {
		return headSHA, 0, nil
	}
	countOut, err := e.runner().Run(ctx, workspace, pushbroker.PushEnv(os.Environ()), "git", "rev-list", "--count", baseSHA+"..HEAD")
	if err != nil {
		return headSHA, 0, err
	}
	var count int
	_, _ = fmt.Sscanf(strings.TrimSpace(string(countOut)), "%d", &count)
	return headSHA, count, nil
}
