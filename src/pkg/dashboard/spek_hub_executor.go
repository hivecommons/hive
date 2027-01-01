package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/hivecommons/hive/crux/agent"
	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/pkg/agentaudit"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/timeline"
	"github.com/hivecommons/hive/pkg/worksource"
)

const (
	spekHubExecutorTaskPrefix     = "run-hub-"
	spekHubPromptRelPath          = ".hive/spek-stage-prompt.txt"
	spekHubOutputTailBytes        = 64 * 1024
	spekHubLastErrorMaxBytes      = 2 * 1024
	spekHubLogPartialLineMaxBytes = 64 * 1024
	// spekHubLogMaxBytes caps the per-generation CLI log on disk; output
	// past it is dropped and a single marker line is appended.
	spekHubLogMaxBytes        = 32 * 1024 * 1024
	spekHubLogTruncatedMarker = "\n[hive] log truncated: size limit reached\n"
	spekHubExecutorTier       = "trusted"
	spekHubFailureReason      = "hub_executor_failed"
	spekHubNonFinalReason     = "hub_executor_cli_exited_nonfinal"
	spekHubLeaseRenewInterval = 5 * time.Minute
	// SpekHubCloneCredentialFilePrefix names the per-clone git credential
	// store files written beside the shared clones.
	SpekHubCloneCredentialFilePrefix = ".hive-git-credentials-" // #nosec G101 -- temp file name prefix, not a credential
	// spekHubCloneCredentialMaxAge matches the lifetime of the installation
	// token a credential file holds; an older file is never in use.
	spekHubCloneCredentialMaxAge = time.Hour
	// spekHubPostExitTimeout bounds the post-exit status check and capture,
	// which run after the stage deadline so an agent that exits just before
	// it does not lose its final check (#10110).
	spekHubPostExitTimeout = 2 * time.Minute
	// Infrastructure failures before the agent launches (claim, clone, fetch,
	// init) back off from the base to the cap instead of spending a stage
	// generation (#10077).
	spekHubInfraBackoffBase = time.Minute
	spekHubInfraBackoffMax  = 30 * time.Minute
)

type SpekHubCloneAuth func(ctx context.Context, repo, dir string) (authArgs []string, token string, cleanup func(), err error)

type StageExecutor interface {
	Tick(ctx context.Context, now time.Time)
	Status() FrontendSpektacularHubExecutor
}

type StageExecutionTracker interface {
	IsExecuting(runKey, stage string) bool
}

type SpekHubExecutor struct {
	Server  *Server
	Config  config.RunsConfig
	Backend string
	Model   string
	// ReasoningEffort is the configured hub-executor reasoning effort
	// (runs.spektacular.hub_executor.reasoning_effort), passed to the
	// stage CLI the same way agent sessions pass theirs.
	ReasoningEffort string
	Identity        string
	CloneAuth       SpekHubCloneAuth
	Logger          *slog.Logger
	Exec            func(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error)
	// LookPath resolves the spektacular binary before a stage launches. Nil
	// means exec.LookPath when Exec is nil (real processes) and no check
	// when Exec is an injected double.
	LookPath func(file string) (string, error)
	CloneURL func(repo string) string
	Artifact func(runKey string) string

	tickMu   sync.Mutex
	mu       sync.Mutex
	stopped  bool
	inFlight map[string]*spekHubExecution
	// held marks generations (executionKey) Tick must not launch again: the
	// document is already final, or the generation was spent and settled
	// against the stage budget. The key changes with every new generation.
	held map[string]bool
	// backoff delays relaunching a generation whose workspace could not be
	// prepared; the generation is not spent.
	backoff map[string]spekHubBackoff
	// unsettled holds spent generations whose settlement failed to persist;
	// Tick retries them so the run is neither stuck nor double-launched.
	unsettled map[string]spekHubUnsettled
	activity  map[string]runActivitySignal
	lastError string
}

type spekHubBackoff struct {
	until    time.Time
	failures int
}

type spekHubUnsettled struct {
	stage  spekHubStage
	reason string
}

// spekHubInfraError marks a failure before the agent launched (claim,
// workspace preparation, executor env). It says nothing about the stage, so
// it is retried with backoff instead of spending a generation.
type spekHubInfraError struct{ err error }

func (e *spekHubInfraError) Error() string { return e.err.Error() }
func (e *spekHubInfraError) Unwrap() error { return e.err }

type spekHubExecution struct {
	started time.Time
	stage   spekHubStage
	cancel  context.CancelFunc
	done    chan struct{}
}

// Stop prevents new launches, cancels every owned process group, and waits for
// workers (including their status pollers) with a shutdown bound.
func (e *SpekHubExecutor) Stop() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.stopped = true
	var done []<-chan struct{}
	for _, run := range e.inFlight {
		run.cancel()
		done = append(done, run.done)
	}
	e.mu.Unlock()
	timer := time.NewTimer(2 * spekHubWaitDelay)
	defer timer.Stop()
	for _, ch := range done {
		select {
		case <-ch:
		case <-timer.C:
			e.log().Warn("[spektacular] executor shutdown timed out")
			return
		}
	}
}

type spekHubStage struct {
	runKey, key, stage, identity, taskID, repo, title string
	number                                            int
	gen                                               uint64
	workItem                                          worksource.WorkItemContext
}

type FrontendSpektacularHubExecutor struct {
	Running   int    `json:"running"`
	LastError string `json:"last_error,omitempty"`
}

func NewSpekHubExecutor(s *Server, runs config.RunsConfig, backend, model string, cloneAuth SpekHubCloneAuth, logger *slog.Logger) *SpekHubExecutor {
	return &SpekHubExecutor{
		Server:          s,
		Config:          runs,
		Backend:         runs.Spektacular.HubExecutor.BackendOrDefault(backend),
		Model:           firstSpekNonEmpty(strings.TrimSpace(runs.Spektacular.HubExecutor.Model), strings.TrimSpace(model)),
		ReasoningEffort: runs.Spektacular.HubExecutor.NormalizedReasoningEffort(),
		Identity:        runs.Spektacular.HubExecutor.IdentityOrDefault(),
		CloneAuth:       cloneAuth,
		Logger:          logger,
	}
}

func (e *SpekHubExecutor) Tick(ctx context.Context, now time.Time) {
	if e == nil || e.Server == nil || !e.Config.Spektacular.Enabled || !e.Config.Spektacular.HubExecutorEnabled() {
		return
	}
	e.tickMu.Lock()
	defer e.tickMu.Unlock()
	e.mu.Lock()
	stopped := e.stopped
	e.mu.Unlock()
	if stopped {
		return
	}
	// Sweep first: it runs git and can take a while, and the lease snapshot
	// below must be as fresh as possible before it is compared with inFlight.
	if err := e.sweepStaleWorktrees(ctx); err != nil {
		e.log().Warn("[spektacular] hub executor worktree sweep failed", "error", err)
	}
	e.retryUnsettled()
	stages, err := e.unclaimedStages()
	if err != nil {
		e.setLastError(err.Error())
		return
	}
	for _, st := range stages {
		if st.stage != StageSpec && st.stage != StagePlan {
			continue
		}
		if e.stageInterviewMode() != "auto" {
			if _, _, _, _, pending := spekInterviewPending(spekHubRunWorktreePath(e.Identity, st.runKey)); pending {
				continue
			}
		}
		key := e.executionKey(st)
		e.mu.Lock()
		if e.inFlight == nil {
			e.inFlight = map[string]*spekHubExecution{}
		}
		if e.held == nil {
			e.held = map[string]bool{}
		}
		if _, running := e.inFlight[key]; e.stopped || running || e.held[key] || now.Before(e.backoff[key].until) || e.runningLocked() >= e.maxConcurrent() {
			e.mu.Unlock()
			continue
		}
		runCtx, cancel := context.WithCancel(ctx)
		e.inFlight[key] = &spekHubExecution{started: now, stage: st, cancel: cancel, done: make(chan struct{})}
		e.recordActivityLocked(st, now, "executor claimed stage slot", 0)
		e.mu.Unlock()
		go e.runStage(runCtx, st, key)
	}
}

func (e *SpekHubExecutor) Status() FrontendSpektacularHubExecutor {
	if e == nil {
		return FrontendSpektacularHubExecutor{}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return FrontendSpektacularHubExecutor{Running: e.runningLocked(), LastError: spekHubLastErrorSummary(e.lastError)}
}

// Stopped reports whether Stop has been called. Exported for cmd/hive's
// rewire tests (hivecommons/hive#10069): the keep-executor path must never
// stop the executor it means to keep running.
func (e *SpekHubExecutor) Stopped() bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stopped
}

func (e *SpekHubExecutor) IsExecuting(runKey, stage string) bool {
	if e == nil {
		return false
	}
	prefix := e.executionKeyPrefix(runKey, stage)
	e.mu.Lock()
	defer e.mu.Unlock()
	for key := range e.inFlight {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func (e *SpekHubExecutor) sweepStaleWorktrees(ctx context.Context) error {
	live := map[string]bool{}
	active := map[string]bool{}
	if err := e.Server.VisitActiveStageLeases(func(runKey, key, stage, identity, taskID, repo string, gen uint64, expiresAt time.Time) {
		active[e.executionKey(spekHubStage{runKey: runKey, stage: stage, gen: gen})] = true
		// A run's single worktree carries its spec/plan artifacts across
		// generations, so it stays live while ANY lease on the run is
		// active — including a freshly minted, not-yet-claimed retry
		// generation or an admission lease. Only stage-scoped worktrees are
		// tied to this executor's own leases.
		if path := spekHubRunWorktreePath(e.Identity, runKey); path != "" {
			live[path] = true
		}
		for _, path := range existingRunWorktreeDirs(e.Identity, runKey) {
			live[path] = true
		}
		if identity == e.Identity {
			if path := runStageWorktreePath(identity, runKey, stage, gen); path != "" {
				live[path] = true
			}
		}
	}); err != nil {
		return err
	}
	// A revoked generation must finish cancellation before its directory can
	// be swept. Keep its bookkeeping until that worker has joined as well.
	e.mu.Lock()
	for key, run := range e.inFlight {
		if !active[key] {
			run.cancel()
		}
		active[key] = true
		live[spekHubRunWorktreePath(e.Identity, run.stage.runKey)] = true
		for _, path := range existingRunWorktreeDirs(e.Identity, run.stage.runKey) {
			live[path] = true
		}
	}
	for key := range e.held {
		if !active[key] {
			delete(e.held, key)
		}
	}
	for key := range e.backoff {
		if !active[key] {
			delete(e.backoff, key)
		}
	}
	for key := range e.unsettled {
		if !active[key] {
			delete(e.unsettled, key)
		}
	}
	for key := range e.activity {
		if !active[key] {
			delete(e.activity, key)
		}
	}
	e.mu.Unlock()
	e.sweepStaleCloneCredentials(time.Now())
	root := filepath.Join(currentAgentWorkspaceRoot(), e.Identity, "runs")
	runDirs, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}
	repos := e.sharedRepoDirs()
	for _, runDir := range runDirs {
		if !runDir.IsDir() {
			continue
		}
		runPath := filepath.Join(root, runDir.Name())
		lockPath := filepath.Join(runPath, ".executor.lock")
		// The stable lock lives outside the removable worktree. Another hub or
		// an orphaned CLI may still hold it, so it is only unlinked below while
		// this sweep holds it; acquireSpekHubFence rejects a lock whose path
		// was unlinked or replaced after it was opened.
		fence, err := acquireSpekHubFence(lockPath)
		if err != nil {
			continue
		}
		stageDirs, err := os.ReadDir(runPath)
		if err != nil {
			fence.Close()
			continue
		}
		runLive := false
		for path := range live {
			if strings.HasPrefix(path, runPath+string(filepath.Separator)) {
				runLive = true
				break
			}
		}
		for _, stageDir := range stageDirs {
			if !stageDir.IsDir() {
				continue
			}
			path := filepath.Join(runPath, stageDir.Name())
			if live[path] {
				continue
			}
			if err := e.removeWorktree(ctx, repos, path); errors.Is(err, errSpekHubFenceBusy) {
				e.log().Debug("[spektacular] stale worktree removal deferred; shared clone busy", "path", path, "error", err)
			} else if err != nil {
				e.log().Warn("[spektacular] removing stale worktree failed", "path", path, "error", err)
			}
		}
		if !runLive && spekHubRunDirOnlyLock(runPath) {
			// A finished run leaves only its lock behind; drop it and the run
			// directory so they do not accumulate on the workspace (#10111).
			if err := os.Remove(lockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				e.log().Warn("[spektacular] removing finished run lock failed", "path", lockPath, "error", err)
			}
			fence.Close()
			if err := os.Remove(runPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				e.log().Debug("[spektacular] removing finished run directory skipped", "path", runPath, "error", err)
			}
			continue
		}
		fence.Close()
	}
	return nil
}

// sweepStaleCloneCredentials removes clone credential files whose in-process
// cleanup never ran (hub crash or kill during clone/fetch).
func (e *SpekHubExecutor) sweepStaleCloneCredentials(now time.Time) {
	root := filepath.Join(currentAgentWorkspaceRoot(), e.Identity)
	owners, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, owner := range owners {
		if !owner.IsDir() || owner.Name() == "runs" || owner.Name() == "home" {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(root, owner.Name()))
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasPrefix(entry.Name(), SpekHubCloneCredentialFilePrefix) {
				continue
			}
			info, err := entry.Info()
			if err != nil || now.Sub(info.ModTime()) < spekHubCloneCredentialMaxAge {
				continue
			}
			path := filepath.Join(root, owner.Name(), entry.Name())
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				e.log().Warn("[spektacular] removing stale clone credential file failed", "path", path, "error", err)
			}
		}
	}
}

// spekHubRunDirOnlyLock reports whether a run directory holds nothing but its
// `.executor.lock`.
func spekHubRunDirOnlyLock(runPath string) bool {
	entries, err := os.ReadDir(runPath)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.Name() != ".executor.lock" {
			return false
		}
	}
	return true
}

func (e *SpekHubExecutor) sharedRepoDirs() []string {
	root := filepath.Join(currentAgentWorkspaceRoot(), e.Identity)
	owners, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	out := []string{}
	for _, owner := range owners {
		if !owner.IsDir() || owner.Name() == "runs" || owner.Name() == "home" {
			continue
		}
		repos, err := os.ReadDir(filepath.Join(root, owner.Name()))
		if err != nil {
			continue
		}
		for _, repo := range repos {
			if repo.IsDir() {
				dir := filepath.Join(root, owner.Name(), repo.Name())
				if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
					out = append(out, dir)
				}
			}
		}
	}
	return out
}

func (e *SpekHubExecutor) removeWorktree(ctx context.Context, repos []string, path string) error {
	var last error
	for _, repo := range repos {
		// A launch may be cloning, fetching or adding a worktree in this
		// clone; leave the path for a later sweep rather than race it.
		lock, err := acquireSpekHubFence(spekHubRepoLockPath(repo))
		if err != nil {
			return fmt.Errorf("shared clone %s: %w", repo, err)
		}
		_, err = e.runner()(ctx, repo, spekGitEnv(os.Environ()), "git", "worktree", "remove", "--force", path)
		lock.Close()
		if err == nil {
			return nil
		}
		last = err
	}
	if err := removeRunStageWorktreeByPath(path); err != nil {
		if last != nil {
			return fmt.Errorf("%w; fallback remove: %v", last, err)
		}
		return err
	}
	return nil
}

func removeRunStageWorktreeByPath(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	return os.RemoveAll(path)
}

// spekHubRunKeyMarkerFile records which run key owns a run worktree. The
// worktree/lock/artifact slot is named after sanitizeRunPromptPath(runKey),
// which collapses distinct run keys onto the same slug (e.g. "foo/bar-baz#1"
// and "foo-bar/baz#1" both become "foo-bar-baz-1"), so two unrelated runs can
// otherwise silently share one worktree, lock and Spektacular project. The
// marker lets a later prepare detect the collision instead of reusing another
// run's checkout (hivecommons/hive#10080).
const spekHubRunKeyMarkerFile = ".hive-run-key"

// verifySpekHubRunWorktreeOwner rejects reusing a run worktree whose slug
// already belongs to a different run key. A worktree created before this
// marker existed has none yet and is adopted the next time it is prepared.
func verifySpekHubRunWorktreeOwner(worktree, runKey string) error {
	data, err := os.ReadFile(filepath.Join(worktree, spekHubRunKeyMarkerFile))
	if err != nil {
		return nil
	}
	if owner := strings.TrimSpace(string(data)); owner != "" && owner != runKey {
		return fmt.Errorf("run worktree slug collision: %q is owned by run %q, refusing to reuse it for %q", worktree, owner, runKey)
	}
	return nil
}

// recordSpekHubRunWorktreeOwner writes the marker verifySpekHubRunWorktreeOwner
// reads. A write failure only loses collision detection for this generation,
// so it is logged, not fatal.
func (e *SpekHubExecutor) recordSpekHubRunWorktreeOwner(worktree, runKey string) {
	if err := os.WriteFile(filepath.Join(worktree, spekHubRunKeyMarkerFile), []byte(runKey), 0o644); err != nil {
		e.log().Warn("[spektacular] recording run worktree owner failed", "run", runKey, "worktree", worktree, "error", err)
	}
}

func spekHubRunWorktreePath(identity, runKey string) string {
	if identity == "" || runKey == "" {
		return ""
	}
	return filepath.Join(currentAgentWorkspaceRoot(), identity, "runs", sanitizeRunPromptPath(runKey), "work")
}

func existingRunWorktreeDirs(identity, runKey string) []string {
	root := filepath.Join(currentAgentWorkspaceRoot(), identity, "runs", sanitizeRunPromptPath(runKey))
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	out := []string{}
	for _, entry := range entries {
		if entry.IsDir() {
			out = append(out, filepath.Join(root, entry.Name()))
		}
	}
	return out
}

func (e *SpekHubExecutor) runStage(parent context.Context, st spekHubStage, key string) {
	defer func() {
		e.mu.Lock()
		if run := e.inFlight[key]; run != nil {
			run.cancel()
			close(run.done)
			delete(e.inFlight, key)
		}
		e.mu.Unlock()
	}()
	// The snapshot in Tick may predate a stage advance made by a run that
	// finished in the meantime; never relaunch a stage the lease has left.
	if !e.stageStillActive(st) {
		e.log().Info("[spektacular] hub executor skipping stale stage snapshot", "run", st.runKey, "stage", st.stage, "gen", st.gen)
		return
	}
	err := e.executeStage(parent, st)
	var infra *spekHubInfraError
	switch {
	// A canceled parent is hub shutdown, not a failed generation: spending
	// the stage budget on it would burn a retry on every restart.
	// A fence held by another process is not a failed generation either.
	case err == nil, parent.Err() != nil, errors.Is(err, errSpekHubFenceBusy):
		e.clearBackoff(key)
	case errors.As(err, &infra):
		e.recordInfraFailure(st, key, err)
	default:
		e.clearBackoff(key)
		e.recordFailure(st, key, err)
		e.settleGeneration(st, spekHubFailureReason)
	}
}

// executeStage runs one generation. The agent runs under the stage timeout;
// the post-exit status check gets its own bound from parent so an agent that
// exits right at the deadline is still judged by its document.
func (e *SpekHubExecutor) executeStage(parent context.Context, st spekHubStage) error {
	ctx, cancel := context.WithTimeout(parent, e.Config.Spektacular.HubExecutor.Timeout())
	defer cancel()
	fence, err := acquireSpekHubFence(filepath.Join(filepath.Dir(spekHubRunWorktreePath(e.Identity, st.runKey)), ".executor.lock"))
	if err != nil {
		return err
	}
	defer fence.Close()
	ctx = context.WithValue(ctx, spekHubFenceContextKey{}, fence)
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now().UTC()
	receiptDir := runReceiptsDir
	taskID := e.stageTaskID(st)
	if st.identity != e.Identity {
		e.log().Info("[spektacular] hub executor claiming stage", "run", st.runKey, "stage", st.stage, "gen", st.gen, "task", taskID)
		if err := e.Server.contributeHub.recordLeaseForKeyStage(e.Identity, taskID, st.repo, st.number, st.key, spekHubExecutorTier, st.stage, st.gen, now); err != nil {
			return &spekHubInfraError{err: err}
		}
	}
	stopRenew := e.startRenewing(ctx, taskID)
	defer stopRenew()
	if err := validateSpekHubRepoPath(st.repo); err != nil {
		// Never succeeds on a retry, so it spends the generation.
		return err
	}
	worktree := spekHubRunWorktreePath(e.Identity, st.runKey)
	if err := verifySpekHubRunWorktreeOwner(worktree, st.runKey); err != nil {
		// A slug collision is permanent until an operator intervenes, so spend
		// the generation instead of treating it like retryable infrastructure.
		return err
	}
	if err := e.checkBinary(); err != nil {
		// An image whose spektacular download was skipped (the layer only
		// warns) would otherwise back off on `spektacular init` as a
		// workspace failure indefinitely, or run an agent that cannot drive
		// the stage and fail later on an opaque exec error. Fail the
		// generation here, with the reason on the run (hivecommons/hive#20858).
		return err
	}
	if err := e.prepareWorkspace(ctx, st); err != nil {
		return &spekHubInfraError{err: err}
	}
	if err := e.Server.contributeHub.renewLease(e.Identity, taskID, time.Now().UTC()); err != nil {
		e.log().Warn("[spektacular] hub executor lease renew failed", "task", taskID, "error", err)
	}
	if e.stageInterviewMode() != "auto" {
		if req, _, pending, askedAt, ok := spekInterviewPending(worktree); ok {
			e.recordInterviewWait(st, taskID, worktree, req, pending, askedAt)
			return nil
		}
	}
	e.recordStageProgress(st, "worktree_prepared", map[string]string{"worktree": worktree, "backend": e.backend()})
	artifact := e.artifact(st.runKey)
	env, err := e.executorEnv()
	if err != nil {
		return &spekHubInfraError{err: err}
	}
	if status, final := e.finalArtifact(ctx, worktree, env, st.stage, artifact); final {
		// The document is already final (e.g. the plan is held for human
		// approval); launching the agent again would only burn a slot.
		e.log().Info("[spektacular] hub executor stage document already final; not relaunching", "run", st.runKey, "stage", st.stage, "gen", st.gen, "artifact", status.JoinKey())
		e.recordStageProgress(st, "document_already_final", map[string]string{stageAttrArtifact: status.JoinKey(), stageAttrDocumentStatus: status.DocumentStatus})
		if err := e.captureCompletedStage(st, worktree, artifact, status, nil, now, nil, receiptDir, spekCaptureAlreadyFinal); err != nil {
			e.log().Warn("[spektacular] stage transcript capture failed", "run", st.runKey, "stage", st.stage, "gen", st.gen, "error", err)
		}
		// The capture above has recorded any answered round; clear it so the
		// next stage in this shared worktree is not prompted with it.
		if e.stageInterviewMode() != "auto" {
			if err := clearConsumedSpekInterview(worktree, readSpekInterviewAnswers(worktree)); err != nil {
				e.log().Warn("[spektacular] clearing consumed interview failed", "run", st.runKey, "error", err)
			}
		}
		e.holdGeneration(st)
		e.Server.tickStageRunner(time.Now().UTC())
		return nil
	}
	var interviewAnswers []byte
	prompt := e.stagePrompt(st, worktree, artifact)
	if e.stageInterviewMode() != "auto" {
		interviewAnswers = readSpekInterviewAnswers(worktree)
		prompt += spekInterviewPromptBlock(st.stage, artifact, interviewAnswers)
	}
	if err := writeSpekHubPrompt(worktree, prompt); err != nil {
		return err
	}
	cmd, err := agent.HeadlessPromptCommandWithEffort(e.backend(), e.Model, e.ReasoningEffort, spekHubPromptRelPath)
	if err != nil {
		return err
	}
	started := time.Now()
	e.log().Info("[spektacular] hub executor launching stage", "run", st.runKey, "stage", st.stage, "gen", st.gen, "worktree", worktree, "cmd", cmd[0])
	e.recordStageProgress(st, "cli_launching", map[string]string{"backend": e.backend(), "worktree": worktree})
	statusHistory, stopStatusPolling := e.startStageStatusCapture(ctx, st, worktree, env, st.stage, artifact)
	out, pid, err := e.runStageCommand(ctx, worktree, env, st, cmd)
	stopStatusPolling()
	// Preserve files through transcript capture, and keep them on launch failure.
	if err == nil || pid > 0 {
		defer func() {
			if cleanupErr := clearConsumedSpekInterview(worktree, interviewAnswers); cleanupErr != nil {
				e.log().Warn("[spektacular] clearing consumed interview failed", "run", st.runKey, "error", cleanupErr)
			}
		}()
	}
	exitCode := 0
	if err != nil {
		exitCode = commandExitCode(err)
	}
	e.log().Info("[spektacular] hub executor finished stage", "run", st.runKey, "stage", st.stage, "gen", st.gen, "worktree", worktree, "pid", pid, "exit_code", exitCode, "duration", time.Since(started).String())
	e.recordStageProgress(st, "cli_exited", map[string]string{"backend": e.backend(), "pid": strconv.Itoa(pid), "exit_code": strconv.Itoa(exitCode), "duration": time.Since(started).String(), "worktree": worktree})
	postCtx, postCancel := context.WithTimeout(parent, spekHubPostExitTimeout)
	defer postCancel()
	postCtx = context.WithValue(postCtx, spekHubFenceContextKey{}, fence)
	if e.stageInterviewMode() != "auto" {
		if req, _, pending, askedAt, ok := spekInterviewPending(worktree); ok {
			final := false
			if err == nil {
				_, final = e.finalArtifact(postCtx, worktree, env, st.stage, artifact)
			}
			if !final {
				e.recordInterviewWait(st, taskID, worktree, req, pending, askedAt)
				return nil
			}
			// The document is already final, so the request is moot: capture
			// this pass and drop the request instead of holding the run (and
			// the next stage in this shared worktree) on a human answer.
			e.log().Info("[spektacular] discarding interview request left beside a final document", "run", st.runKey, "stage", st.stage, "gen", st.gen, "questions", len(pending))
			if cleanupErr := clearSpekInterviewRound(worktree, req.RequestID); cleanupErr != nil {
				e.log().Warn("[spektacular] discarding interview request failed", "run", st.runKey, "error", cleanupErr)
			}
		}
	}
	if err != nil {
		return fmt.Errorf("agent CLI failed: %w: %s", err, tailString(string(out), spekHubOutputTailBytes))
	}
	if err := e.afterCLIExit(postCtx, st, taskID, worktree, env, artifact, out, started, statusHistory(), receiptDir); err != nil {
		// The CLI exited but whether it reached final is unknown; treat the
		// generation as spent rather than relaunching it on every tick. If the
		// document is in fact final the poll runner still advances it.
		return fmt.Errorf("post-cli status check failed: %w", err)
	}
	return nil
}

// spekHubWaitDelay bounds how long exec.Cmd.Wait may block on inherited
// pipes after the stage process itself has exited or been killed.
const spekHubWaitDelay = 10 * time.Second

// spekHubRepoLockPoll is how often a launch retries a busy shared-clone lock.
const spekHubRepoLockPoll = 200 * time.Millisecond

func (e *SpekHubExecutor) runStageCommand(ctx context.Context, worktree string, env []string, st spekHubStage, cmd []string) ([]byte, int, error) {
	logPath := filepath.Join(worktree, ".hive", fmt.Sprintf("spek-stage-%s-%d.log", sanitizeRunPromptPath(st.stage), st.gen))
	writeLog := func(out []byte) {
		if writeErr := writeSpekHubWorktreeFile(logPath, out); writeErr != nil {
			e.log().Warn("[spektacular] writing hub executor cli log failed", "path", logPath, "error", writeErr)
		}
	}
	if e.Exec == nil {
		cmd, err := spekHubDropCapsCommand(cmd)
		if err != nil {
			return nil, 0, err
		}
		userSpec, err := spekHubExecUserSpec(e.Identity)
		if err != nil {
			return nil, 0, err
		}
		if userSpec != "" {
			home := spekHubExecutorHome(e.Identity)
			if err := spekHubShareWithExecUser(worktree, home); err != nil {
				return nil, 0, fmt.Errorf("granting the executor user access to the worktree: %w", err)
			}
			cmd = spekHubRunAsCommand(cmd, userSpec, home)
			env = spekHubExecUserEnv(env, e.Identity)
			defer e.reclaimFromExecUser(userSpec, worktree, home)
		}
		var buf spekHubTailWriter
		f, err := createSpekHubWorktreeFile(logPath)
		if err != nil {
			return nil, 0, err
		}
		defer f.Close()
		logWriter := newSpekHubScrubWriter(&spekHubCappedWriter{dst: f, limit: spekHubLogMaxBytes})
		c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
		c.Dir = worktree
		c.Env = env
		// The agent CLI is `sh -c …` that forks node grandchildren. Kill the
		// whole group on timeout/cancel and bound Wait so an orphan holding
		// the inherited output pipe cannot pin the executor slot forever.
		spekHubConfigureProcessGroup(c, userSpec)
		spekHubInheritFence(c, ctx)
		c.WaitDelay = spekHubWaitDelay
		w := io.MultiWriter(&buf, logWriter)
		c.Stdout = w
		c.Stderr = w
		if err := c.Start(); err != nil {
			closeErr := logWriter.Close()
			out := []byte(scrubSpekHubOutput(buf.String()))
			if closeErr != nil {
				e.log().Warn("[spektacular] flushing hub executor cli log failed", "path", logPath, "error", closeErr)
			}
			return out, 0, err
		}
		pid := c.Process.Pid
		e.log().Info("[spektacular] hub executor process started", "run", st.runKey, "stage", st.stage, "gen", st.gen, "worktree", worktree, "pid", pid)
		e.recordStageProgress(st, "cli_launched", map[string]string{"backend": e.backend(), "pid": strconv.Itoa(pid), "worktree": worktree})
		err = c.Wait()
		// The process has exited: reap any orphan still holding the output
		// pipe or the inherited fence fd, then judge the run by the exit
		// status rather than by pipe EOF (ErrWaitDelay implies exit 0).
		spekHubKillProcessGroup(c, userSpec)
		if errors.Is(err, exec.ErrWaitDelay) {
			err = nil
		}
		if closeErr := logWriter.Close(); closeErr != nil {
			e.log().Warn("[spektacular] flushing hub executor cli log failed", "path", logPath, "error", closeErr)
		}
		out := []byte(scrubSpekHubOutput(buf.String()))
		return out, pid, err
	}
	out, err := e.runner()(ctx, worktree, env, cmd[0], cmd[1:]...)
	out = []byte(scrubSpekHubOutput(string(out)))
	writeLog(out)
	return out, 0, err
}

// spekHubUIDMapPaths lists the UID maps the entrypoint writes, durable copy
// first (the same order the agent manager loads them in).
var spekHubUIDMapPaths = func() []string {
	return []string{agent.PersistedUIDMapPath, agent.UIDMapPath}
}

// spekHubExecUserSpec returns the su-exec user spec the stage CLI runs as, or
// "" when the deployment has no per-agent UID isolation. With isolation
// active, the CLI must not run as the hive uid (which can read the GitHub App
// key, is exempt from the forced-egress redirect, and holds NET_ADMIN), so a
// missing executor UID or su-exec fails the launch instead of falling back.
func spekHubExecUserSpec(identity string) (string, error) {
	var uidMap *agent.UIDMap
	for _, path := range spekHubUIDMapPaths() {
		if loaded, err := agent.LoadUIDMap(path); err == nil {
			uidMap = loaded
			break
		}
	}
	if uidMap == nil {
		return "", nil
	}
	uid := uidMap.LookupByName(identity)
	if uid <= 0 {
		return "", fmt.Errorf("per-agent UID isolation is active but the CLI user identity %q has no UID; restart hive so the entrypoint provisions it", identity)
	}
	if _, err := exec.LookPath("su-exec"); err != nil {
		return "", fmt.Errorf("su-exec unavailable to run the agent CLI as its own user: %w", err)
	}
	name := "hive-" + identity
	if _, err := user.Lookup(name); err == nil {
		return name, nil
	}
	return fmt.Sprintf("%d:%d", uid, os.Getgid()), nil
}

// spekHubRunAsCommand runs cmd as userSpec with the executor HOME (su-exec
// resets HOME from passwd) and a group-writable umask, so the hive uid can
// still update and remove what the CLI writes.
func spekHubRunAsCommand(cmd []string, userSpec, home string) []string {
	wrapped := []string{"su-exec", userSpec, "env", "HOME=" + home, "sh", "-c", `umask 002 && exec "$@"`, "sh"}
	return append(wrapped, cmd...)
}

// spekHubExecUserEnv points the CLI running as the executor user at the
// egress proxy the way the agent manager does for regular agents: explicit
// HTTP(S)_PROXY (the :443 redirect alone misses non-443 ports and clients
// that pin a direct connection), the proxy CA, the identity the proxy
// attributes the UID to, and no interactive git credential prompts.
// Forwarded proxy settings from the hive process are replaced; CA paths the
// hive process already exports (e.g. the combined bundle) are kept.
func spekHubExecUserEnv(env []string, identity string) []string {
	override := map[string]string{
		"HTTPS_PROXY":         agent.ProxyURL(),
		"HTTP_PROXY":          agent.ProxyURL(),
		"HIVE_PROXY_AGENT":    identity,
		"GIT_TERMINAL_PROMPT": "0",
	}
	defaults := map[string]string{
		"NODE_EXTRA_CA_CERTS": agent.ProxyCACertPath,
		"GIT_SSL_CAINFO":      agent.ProxyCACertPath,
	}
	out := make([]string, 0, len(env)+len(override)+len(defaults))
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		if _, ok := override[upper]; ok {
			continue
		}
		if _, ok := defaults[upper]; ok {
			if key != upper || value == "" {
				continue
			}
			delete(defaults, upper)
		}
		out = append(out, entry)
	}
	for _, key := range []string{"HTTPS_PROXY", "HTTP_PROXY", "HIVE_PROXY_AGENT", "GIT_TERMINAL_PROMPT", "NODE_EXTRA_CA_CERTS", "GIT_SSL_CAINFO"} {
		if value, ok := override[key]; ok {
			out = append(out, key+"="+value)
		} else if value, ok := defaults[key]; ok {
			out = append(out, key+"="+value)
		}
	}
	return out
}

// spekHubShareWithExecUser gives the executor user (primary group node) write
// access to the stage worktree and its HOME. The worktree's .git entry is left
// as is and the worktree root gets the sticky bit, so the CLI cannot replace
// the gitdir pointer that hive's own git and spektacular commands trust.
func spekHubShareWithExecUser(worktree, home string) error {
	if err := os.MkdirAll(home, 0o755); err != nil {
		return err
	}
	if err := spekHubGrantGroupWrite(home, ""); err != nil {
		return err
	}
	if err := spekHubGrantGroupWrite(worktree, ".git"); err != nil {
		return err
	}
	info, err := os.Lstat(worktree)
	if err != nil {
		return err
	}
	return os.Chmod(worktree, info.Mode()|os.ModeSticky|0o070)
}

// spekHubGrantGroupWrite adds group rw (and x for directories and
// executables) to every hive-owned regular file and directory under dir. It
// works through os.Root so a symlink planted by the CLI cannot redirect the
// chmod outside dir. Entries owned by the executor user are skipped.
func spekHubGrantGroupWrite(dir, skip string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == "." {
				return err
			}
			return nil
		}
		if skip != "" && path == skip {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		mode := info.Mode() | 0o060
		if d.IsDir() || info.Mode().Perm()&0o100 != 0 {
			mode |= 0o010
		}
		if mode == info.Mode() {
			return nil
		}
		if err := root.Chmod(path, mode); err != nil && !errors.Is(err, fs.ErrPermission) && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}

// reclaimFromExecUser makes what the CLI created group-writable again (a tool
// may create entries with an explicit 0755/0644 mode that umask cannot widen),
// so worktree reuse and sweeping keep working as the hive uid.
func (e *SpekHubExecutor) reclaimFromExecUser(userSpec, worktree, home string) {
	script := `find "$@" -user "$(id -u)" \( -type d -o -type f \) -exec chmod g+rwX {} +`
	out, err := exec.Command("su-exec", userSpec, "sh", "-c", script, "sh", worktree, home).CombinedOutput()
	if err != nil {
		e.log().Warn("[spektacular] restoring group access to executor files failed", "worktree", worktree, "error", err, "output", tailString(string(out), spekHubOutputTailBytes))
	}
}

// spekHubCappedWriter forwards at most limit bytes to dst, then swallows the
// rest so a chatty agent cannot fill the disk; the caller's writes still
// succeed and the executor's in-memory tail is unaffected.
type spekHubCappedWriter struct {
	dst     io.Writer
	limit   int64
	written int64
	capped  bool
}

func (w *spekHubCappedWriter) Write(p []byte) (int, error) {
	n := len(p)
	if w.capped {
		return n, nil
	}
	if room := w.limit - w.written; int64(len(p)) > room {
		p = p[:room]
		w.capped = true
	}
	m, err := w.dst.Write(p)
	w.written += int64(m)
	if err != nil {
		return m, err
	}
	if w.capped {
		_, err = io.WriteString(w.dst, spekHubLogTruncatedMarker)
	}
	return n, err
}

type spekHubScrubWriter struct {
	dst     io.Writer
	partial []byte
}

func newSpekHubScrubWriter(dst io.Writer) *spekHubScrubWriter {
	return &spekHubScrubWriter{dst: dst}
}

func (w *spekHubScrubWriter) Write(p []byte) (int, error) {
	if w == nil || w.dst == nil {
		return len(p), nil
	}
	written := len(p)
	for len(p) > 0 {
		if i := bytes.IndexByte(p, '\n'); i >= 0 {
			w.appendPartial(p[:i+1])
			if err := w.flushPartial(); err != nil {
				return written, err
			}
			p = p[i+1:]
			continue
		}
		for len(p) > 0 {
			space := spekHubLogPartialLineMaxBytes - len(w.partial)
			if space <= 0 {
				if err := w.flushPartial(); err != nil {
					return written, err
				}
				space = spekHubLogPartialLineMaxBytes
			}
			if len(p) <= space {
				w.appendPartial(p)
				p = nil
				break
			}
			w.appendPartial(p[:space])
			p = p[space:]
			if err := w.flushPartial(); err != nil {
				return written, err
			}
		}
	}
	return written, nil
}

func (w *spekHubScrubWriter) Close() error {
	if w == nil || len(w.partial) == 0 {
		return nil
	}
	return w.flushPartial()
}

func (w *spekHubScrubWriter) appendPartial(p []byte) {
	w.partial = append(w.partial, p...)
}

func (w *spekHubScrubWriter) flushPartial() error {
	if len(w.partial) == 0 {
		return nil
	}
	_, err := io.WriteString(w.dst, scrubSpekHubOutput(string(w.partial)))
	w.partial = w.partial[:0]
	return err
}

func (e *SpekHubExecutor) afterCLIExit(ctx context.Context, st spekHubStage, taskID, worktree string, env []string, artifact string, cliOut []byte, started time.Time, history []RunDetailStageStatus, receiptDir string) error {
	kind := st.stage
	if kind != StageSpec && kind != StagePlan {
		return nil
	}
	status, err := e.spekStatus(ctx, worktree, env, kind, artifact)
	if err != nil {
		if resolved := resolveSpekArtifactFromFiles(worktree, kind, artifact); resolved != "" && resolved != artifact {
			e.recordStageProgress(st, "artifact_resolved", map[string]string{stageAttrArtifact: resolved})
			status, err = e.spekStatus(ctx, worktree, env, kind, resolved)
		}
	}
	if err != nil {
		return err
	}
	if strings.EqualFold(status.DocumentStatus, "final") {
		e.recordStageProgress(st, "document_status", map[string]string{stageAttrArtifact: status.JoinKey(), stageAttrDocumentStatus: status.DocumentStatus, stageAttrCurrentStep: status.CurrentStep})
		if err := e.captureCompletedStage(st, worktree, artifact, status, cliOut, started, history, receiptDir, "session"); err != nil {
			e.log().Warn("[spektacular] stage transcript capture failed", "run", st.runKey, "stage", st.stage, "gen", st.gen, "error", err)
		}
		// Run the poll runner immediately instead of waiting for the next
		// cleanup cadence; it owns advancement/receipts.
		e.Server.tickStageRunner(time.Now().UTC())
		return nil
	}
	e.log().Warn("[spektacular] hub executor cli exited before final document",
		"run", st.runKey, "stage", st.stage, "gen", st.gen, "artifact", status.JoinKey(), "document_status", status.DocumentStatus,
		"output_tail", tailString(string(cliOut), spekHubOutputTailBytes))
	e.recordNonFinal(st, taskID, status)
	if strings.EqualFold(status.DocumentStatus, "stale") {
		// Spek invalidated the plan; the poll runner parks the run as
		// stale_plan for a fresh plan or re-approval. Retrying the generation
		// cannot fix that, so it spends nothing and stays held.
		return nil
	}
	e.settleGeneration(st, spekHubNonFinalReason)
	return nil
}

func (e *SpekHubExecutor) startStageStatusCapture(ctx context.Context, st spekHubStage, worktree string, env []string, kind, artifact string) (func() []RunDetailStageStatus, func()) {
	pollCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var mu sync.Mutex
	var history []RunDetailStageStatus
	remember := func(status spekHubArtifactStatus) {
		snap := RunDetailStageStatus{
			At:             time.Now().UTC().Format(time.RFC3339Nano),
			Step:           status.CurrentStep,
			DocumentStatus: status.DocumentStatus,
			CompletedSteps: append([]string(nil), status.CompletedSteps...),
			Artifact:       status.JoinKey(),
			Raw:            status.Raw,
		}
		key := stageStatusCaptureKey(snap)
		mu.Lock()
		defer mu.Unlock()
		if len(history) > 0 {
			last := history[len(history)-1]
			lastKey := stageStatusCaptureKey(last)
			if key == lastKey {
				return
			}
		}
		history = append(history, snap)
	}
	poll := func() {
		resolved := firstRunNonEmpty(resolveSpekArtifactFromFiles(worktree, kind, artifact), artifact)
		if status, err := e.spekStatus(pollCtx, worktree, env, kind, resolved); err == nil {
			remember(status)
			e.recordStageProgress(st, "status_poll", map[string]string{stageAttrArtifact: status.JoinKey(), stageAttrDocumentStatus: status.DocumentStatus, stageAttrCurrentStep: status.CurrentStep})
		} else if isSpekArtifactNotFound(err) {
			e.recordActivity(st, "artifact_missing", map[string]string{stageAttrStage: kind}, 0)
		}
	}
	go func() {
		defer close(done)
		poll()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				poll()
			case <-pollCtx.Done():
				return
			}
		}
	}()
	return func() []RunDetailStageStatus {
			mu.Lock()
			defer mu.Unlock()
			return append([]RunDetailStageStatus(nil), history...)
		}, func() {
			cancel()
			<-done
		}
}

func (e *SpekHubExecutor) captureCompletedStage(st spekHubStage, worktree, artifact string, status spekHubArtifactStatus, cliOut []byte, started time.Time, history []RunDetailStageStatus, receiptDir, captureMode string) error {
	if st.stage != StageSpec && st.stage != StagePlan {
		return nil
	}
	ended := time.Now().UTC()
	if started.IsZero() {
		started = ended
	}
	promptBytes, _ := readSpekWorktreeFile(worktree, filepath.Join(worktree, spekHubPromptRelPath))
	artifactKey := firstRunNonEmpty(status.JoinKey(), artifact)
	docs, files, interview, notes := collectSpekArtifactFiles(worktree, st.stage, artifactKey)
	interview = appendSpekHumanInterview(worktree, interview, ended.Format(time.RFC3339Nano))
	if len(interview) == 0 {
		for _, step := range status.CompletedSteps {
			interview = append(interview, RunDetailInterview{
				Step:       step,
				Question:   step,
				Answer:     "Answer text was captured in the final document and agent transcript.",
				AnsweredAt: ended.Format(time.RFC3339Nano),
				Source:     "agent_assumed",
			})
		}
	}
	capture := RunDetailStageCapture{
		SchemaVersion: spekStageTranscriptSchema,
		RunKey:        st.runKey,
		Stage:         st.stage,
		Generation:    st.gen,
		Artifact:      artifactKey,
		Capture:       captureMode,
		CapturedAt:    ended.Format(time.RFC3339Nano),
		StartedAt:     started.Format(time.RFC3339Nano),
		EndedAt:       ended.Format(time.RFC3339Nano),
		Backend:       e.backend(),
		Model:         e.Model,
		StatusHistory: appendDistinctStageStatus(history, RunDetailStageStatus{
			At:             ended.Format(time.RFC3339Nano),
			Step:           status.CurrentStep,
			DocumentStatus: status.DocumentStatus,
			CompletedSteps: append([]string(nil), status.CompletedSteps...),
			Artifact:       status.JoinKey(),
			Raw:            status.Raw,
		}),
		Documents: docs,
		Files:     files,
		Interview: interview,
		Notes:     notes,
	}
	prompt := textBlock(promptBytes, spekStagePromptMaxTextBytes)
	if prompt.Text != "" {
		capture.Prompt = &prompt
	}
	out := textBlock([]byte(scrubSpekHubOutput(string(cliOut))), spekStageTranscriptMaxTextBytes)
	if out.Text != "" {
		capture.AgentTranscript = &out
		capture.AgentStdoutStderr = &out
	}
	return writeSpekStageCaptureInDir(receiptDir, st.runKey, st.stage, st.gen, capture)
}

func appendDistinctStageStatus(history []RunDetailStageStatus, statuses ...RunDetailStageStatus) []RunDetailStageStatus {
	for _, final := range statuses {
		key := stageStatusCaptureKey(final)
		found := false
		for _, item := range history {
			itemKey := stageStatusCaptureKey(item)
			if itemKey == key {
				found = true
				break
			}
		}
		if !found {
			history = append(history, final)
		}
	}
	return history
}

func stageStatusCaptureKey(st RunDetailStageStatus) string {
	raw, _ := json.Marshal(st.Raw)
	return st.Step + "\x00" + st.DocumentStatus + "\x00" + strings.Join(st.CompletedSteps, "\x00") + "\x00" + string(raw)
}

func (e *SpekHubExecutor) recordStageProgress(st spekHubStage, event string, attrs map[string]string) {
	if e == nil || e.Server == nil {
		return
	}
	pid := 0
	if raw := strings.TrimSpace(attrs["pid"]); raw != "" {
		pid, _ = strconv.Atoi(raw)
	}
	e.recordActivity(st, event, attrs, pid)
	eventAttrs := map[string]string{
		stageAttrRunKey: st.runKey,
		stageAttrStage:  st.stage,
		stageAttrGen:    strconv.FormatUint(st.gen, 10),
		"event":         event,
		"identity":      e.Identity,
	}
	for k, v := range attrs {
		if v != "" {
			eventAttrs[k] = v
		}
	}
	e.Server.RecordStageProgress(st.runKey, st.taskID, eventAttrs, time.Now())
}

func (e *SpekHubExecutor) recordActivity(st spekHubStage, event string, attrs map[string]string, pid int) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.recordActivityLocked(st, time.Now().UTC(), spekActivityEvent(event, attrs), pid)
}

func (e *SpekHubExecutor) recordActivityLocked(st spekHubStage, at time.Time, event string, pid int) {
	if e.activity == nil {
		e.activity = map[string]runActivitySignal{}
	}
	key := spekActivityKey(st.runKey, st.stage, st.gen)
	sig := e.activity[key]
	if sig.lastEvent == event && (strings.HasPrefix(event, "agent polled status") || strings.HasPrefix(event, "waiting for agent")) {
		return
	}
	if sig.stageStartedAt.IsZero() {
		if run := e.inFlight[e.executionKey(st)]; run != nil {
			sig.stageStartedAt = run.started.UTC()
		} else {
			sig.stageStartedAt = at.UTC()
		}
	}
	sig.lastActivityAt = at.UTC()
	sig.lastEvent = event
	if pid > 0 {
		sig.agentPID = pid
	}
	e.activity[key] = sig
}

func (e *SpekHubExecutor) RunActivitySnapshot(runKey, stage string, gen uint64) (runActivitySignal, bool) {
	if e == nil {
		return runActivitySignal{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	sig, ok := e.activity[spekActivityKey(runKey, stage, gen)]
	if !ok {
		return runActivitySignal{}, false
	}
	return sig, true
}

func spekActivityKey(runKey, stage string, gen uint64) string {
	return runKey + "\x1f" + stage + "\x1f" + strconv.FormatUint(gen, 10)
}

func spekActivityEvent(event string, attrs map[string]string) string {
	switch event {
	case "status_poll":
		status := firstRunNonEmpty(attrs[stageAttrDocumentStatus], "running")
		step := strings.TrimSpace(attrs[stageAttrCurrentStep])
		if step != "" {
			return "agent polled status (" + status + ", step " + step + ")"
		}
		return "agent polled status (" + status + ")"
	case "cli_launched":
		if pid := strings.TrimSpace(attrs["pid"]); pid != "" {
			return "agent process started (pid " + pid + ")"
		}
		return "agent process started"
	case "cli_launching":
		return "agent launching"
	case "worktree_prepared":
		return "worktree prepared"
	case "document_already_final":
		return "document already final"
	case "document_status":
		status := firstRunNonEmpty(attrs[stageAttrDocumentStatus], "updated")
		return "document status " + status
	case "cli_exited":
		return "agent CLI exited (" + firstRunNonEmpty(attrs["exit_code"], "unknown") + ")"
	case "artifact_resolved":
		return "artifact resolved"
	case "artifact_missing":
		stage := firstRunNonEmpty(attrs[stageAttrStage], "stage")
		return "waiting for agent to create the " + stage + " artifact"
	default:
		event = strings.TrimSpace(strings.ReplaceAll(event, "_", " "))
		if event == "" {
			return "spektacular activity observed"
		}
		return event
	}
}

func isSpekArtifactNotFound(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") || strings.Contains(msg, "artifact_not_found")
}

type spekHubArtifactStatus struct {
	Name           string         `json:"name"`
	ArtifactID     string         `json:"artifact_id"`
	DocumentStatus string         `json:"document_status"`
	CurrentStep    string         `json:"current_step"`
	CompletedSteps []string       `json:"completed_steps"`
	Raw            map[string]any `json:"-"`
}

func (s spekHubArtifactStatus) JoinKey() string {
	if strings.TrimSpace(s.ArtifactID) != "" {
		return strings.TrimSpace(s.ArtifactID)
	}
	return strings.TrimSpace(s.Name)
}

// spekStatusReport is the subset of `spektacular status <name> --format
// json` (spektacular internal/status.Report) the hub executor reads: the
// specs listed for the name, each with its plan, and the workflow in
// progress. The per-kind `spec status` / `plan status` verbs were removed
// upstream in 0.25.0 (hivecommons/hive#20838).
type spekStatusReport struct {
	Workflow *struct {
		Kind           string   `json:"kind"`
		Name           string   `json:"name"`
		CompletedSteps []string `json:"completed_steps"`
	} `json:"workflow"`
	Specs []json.RawMessage `json:"specs"`
}

// spekStatusEntry is one spec, or its plan, in the status report.
type spekStatusEntry struct {
	Name           string          `json:"name"`
	DocumentStatus string          `json:"document_status"`
	CurrentStep    string          `json:"current_step"`
	Plan           json.RawMessage `json:"plan"`
}

func (e *SpekHubExecutor) spekStatus(ctx context.Context, worktree string, env []string, kind, artifact string) (spekHubArtifactStatus, error) {
	out, err := e.runner()(ctx, worktree, env, e.binary(), "status", artifact, "--format", "json")
	if err != nil {
		return spekHubArtifactStatus{}, fmt.Errorf("spektacular status %s: %w: %s", artifact, err, tailString(scrubSpekHubOutput(string(out)), spekHubOutputTailBytes))
	}
	var report spekStatusReport
	if err := json.Unmarshal(bytes.TrimSpace(out), &report); err != nil {
		return spekHubArtifactStatus{}, err
	}
	raw, entry, found, err := spekReportEntry(report.Specs, artifact)
	if err != nil {
		return spekHubArtifactStatus{}, fmt.Errorf("spektacular status %s: %w", artifact, err)
	}
	if !found {
		return spekHubArtifactStatus{}, fmt.Errorf("spektacular status %s: artifact_not_found: the report lists no spec named %q", artifact, artifact)
	}
	if kind == StagePlan {
		plan := bytes.TrimSpace(entry.Plan)
		if len(plan) == 0 || bytes.Equal(plan, []byte("null")) {
			return spekHubArtifactStatus{}, fmt.Errorf("spektacular status %s: artifact_not_found: spec %q has no plan yet", artifact, entry.Name)
		}
		raw = plan
		entry = spekStatusEntry{}
		if err := json.Unmarshal(plan, &entry); err != nil {
			return spekHubArtifactStatus{}, err
		}
		// The plan must be the requested artifact's own, as the runner's
		// statusReport.plan requires; never another document's status.
		if bareArtifactName(entry.Name) != bareArtifactName(artifact) {
			return spekHubArtifactStatus{}, fmt.Errorf("spektacular status %s: plan %q does not match requested %q", artifact, entry.Name, artifact)
		}
	}
	st := spekHubArtifactStatus{Name: entry.Name, DocumentStatus: entry.DocumentStatus, CurrentStep: entry.CurrentStep}
	if w := report.Workflow; w != nil && w.Kind == kind && w.Name == entry.Name {
		st.CompletedSteps = append([]string(nil), w.CompletedSteps...)
	}
	_ = json.Unmarshal(raw, &st.Raw)
	return st, nil
}

// spekReportEntry picks the spec named artifact from the report's specs,
// matching on bareArtifactName (pkg/spektacular ArtifactKey's twin) as the
// runner's statusReport.spec does.
// There is deliberately no single-entry fallback: upstream resolves a plan
// name through its `spec:` frontmatter and an epic name to its members, so a
// report for X can list one spec S != X, and taking it would report S's status
// as X's (#8227 no-rebind, hivecommons/hive#20858). found is false when no
// listed spec has the name; err is set only for a malformed entry.
func spekReportEntry(specs []json.RawMessage, artifact string) (raw json.RawMessage, entry spekStatusEntry, found bool, err error) {
	want := bareArtifactName(artifact)
	if want == "" {
		return nil, spekStatusEntry{}, false, nil
	}
	for _, r := range specs {
		var e spekStatusEntry
		if err := json.Unmarshal(r, &e); err != nil {
			return nil, spekStatusEntry{}, false, fmt.Errorf("decoding status report spec: %w", err)
		}
		if bareArtifactName(e.Name) == want {
			return r, e, true, nil
		}
	}
	return nil, spekStatusEntry{}, false, nil
}

// finalArtifact reports whether the stage's artifact already exists in the
// worktree with document_status final.
func (e *SpekHubExecutor) finalArtifact(ctx context.Context, worktree string, env []string, kind, artifact string) (spekHubArtifactStatus, bool) {
	if kind != StageSpec && kind != StagePlan {
		return spekHubArtifactStatus{}, false
	}
	resolved := resolveSpekArtifactFromFiles(worktree, kind, artifact)
	if resolved == "" {
		return spekHubArtifactStatus{}, false
	}
	status, err := e.spekStatus(ctx, worktree, env, kind, resolved)
	if err != nil {
		return spekHubArtifactStatus{}, false
	}
	return status, strings.EqualFold(status.DocumentStatus, "final")
}

// holdGeneration stops Tick from relaunching this stage generation; the
// key changes as soon as the lease advances or a new generation is minted.
func (e *SpekHubExecutor) holdGeneration(st spekHubStage) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.holdLocked(e.executionKey(st))
}

func (e *SpekHubExecutor) holdLocked(key string) {
	if e.held == nil {
		e.held = map[string]bool{}
	}
	e.held[key] = true
}

func (e *SpekHubExecutor) recordNonFinal(st spekHubStage, taskID string, status spekHubArtifactStatus) {
	e.mu.Lock()
	e.holdLocked(e.executionKey(st))
	e.lastError = spekHubNonFinalReason
	e.mu.Unlock()
	attrs := map[string]string{
		stageAttrRunKey:         st.runKey,
		stageAttrStage:          st.stage,
		stageAttrGen:            strconv.FormatUint(st.gen, 10),
		stageAttrReason:         spekHubNonFinalReason,
		stageAttrArtifact:       status.JoinKey(),
		stageAttrDocumentStatus: status.DocumentStatus,
		stageAttrCurrentStep:    status.CurrentStep,
		"waiting_on":            worksource.RunWaitingOnHuman,
	}
	e.Server.AgentAuditSink().Record("system", agentaudit.AuditLeaseStageRefused, taskID, agentaudit.Fields("run", st.runKey, "stage", st.stage, "gen", st.gen, "reason", spekHubNonFinalReason, "artifact", status.JoinKey(), "document_status", status.DocumentStatus))
	e.Server.LifecycleTimeline().Record(timeline.Event{IssueRef: st.runKey, Kind: timeline.KindBlocked, At: time.Now().UnixMilli(), Attrs: attrs})
}

func resolveSpekArtifactFromFiles(worktree, kind, slug string) string {
	slug = worksource.CapArtifactSlug(sanitizeRunPromptPath(slug))
	rootName := "specs"
	if kind == StagePlan {
		rootName = "plans"
	}
	root := filepath.Join(worktree, ".spektacular", rootName)
	type candidate struct {
		id string
		mt time.Time
	}
	var matches []candidate
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		id := bareArtifactName(filepath.ToSlash(rel))
		// Timestamp ids are `<id>-<slug>`; counter ids are `000001_<slug>`.
		if id == slug || strings.HasSuffix(id, "-"+slug) || strings.HasSuffix(id, "_"+slug) {
			mt := time.Time{}
			if info, statErr := d.Info(); statErr == nil {
				mt = info.ModTime()
			}
			matches = append(matches, candidate{id: id, mt: mt})
		}
		return nil
	})
	if len(matches) == 0 {
		return ""
	}
	sort.Slice(matches, func(i, j int) bool {
		if !matches[i].mt.Equal(matches[j].mt) {
			return matches[i].mt.After(matches[j].mt)
		}
		return matches[i].id > matches[j].id
	})
	return matches[0].id
}

func commandExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

func (e *SpekHubExecutor) startRenewing(ctx context.Context, taskID string) func() {
	done := make(chan struct{})
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		ticker := time.NewTicker(spekHubLeaseRenewInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				if err := e.Server.contributeHub.renewLease(e.Identity, taskID, time.Now().UTC()); err != nil {
					e.log().Warn("[spektacular] hub executor lease renew failed", "task", taskID, "error", err)
				}
			case <-ctx.Done():
				return
			case <-done:
				return
			}
		}
	}()
	return func() { close(done); <-joined }
}

// prepareWorkspace clones/fetches the repo and adds the run worktree. The clone
// credential is used only for these git calls; it is never handed to the
// agent CLI.
func (e *SpekHubExecutor) prepareWorkspace(ctx context.Context, st spekHubStage) error {
	if err := validateSpekHubRepoPath(st.repo); err != nil {
		return err
	}
	repoDir := filepath.Join(currentAgentWorkspaceRoot(), e.Identity, filepath.FromSlash(st.repo))
	if err := os.MkdirAll(filepath.Dir(repoDir), 0o755); err != nil {
		return err
	}
	worktree := spekHubRunWorktreePath(e.Identity, st.runKey)
	if err := verifySpekHubRunWorktreeOwner(worktree, st.runKey); err != nil {
		// executeStage checks this before wrapping prepare errors as
		// infrastructure failures; keep direct prepareWorkspace callers safe too.
		return err
	}
	authArgs, _, cleanup, err := e.cloneAuthArgs(ctx, st.repo, filepath.Dir(repoDir))
	if err != nil {
		return err
	}
	defer cleanup()
	if err := e.syncRunWorktree(ctx, st, repoDir, worktree, authArgs); err != nil {
		return err
	}
	e.recordSpekHubRunWorktreeOwner(worktree, st.runKey)
	if _, err := os.Stat(filepath.Join(worktree, ".spektacular")); errors.Is(err, os.ErrNotExist) {
		copied, copyErr := copyPreviousSpektacularProject(e.Identity, st.runKey, worktree)
		if copyErr != nil {
			e.log().Warn("[spektacular] copying previous Spektacular project failed", "run", st.runKey, "worktree", worktree, "error", copyErr)
		}
		if !copied || copyErr != nil {
			if _, err := e.runner()(ctx, worktree, spekGitEnv(os.Environ()), e.binary(), "init", spekInitAgent(e.backend()), "--name", spekProjectName(st.repo)); err != nil {
				return err
			}
			return nil
		}
	}
	// A project committed to the repo (or copied from an earlier generation)
	// may come from another Spektacular version, which gates every verb behind
	// `upgrade_required` until `migrate` runs.
	if out, err := e.runner()(ctx, worktree, spekGitEnv(os.Environ()), e.binary(), "migrate"); err != nil {
		e.log().Warn("[spektacular] migrate of existing Spektacular project failed", "run", st.runKey, "worktree", worktree, "error", err, "output", tailString(string(out), spekHubOutputTailBytes))
	}
	return nil
}

// syncRunWorktree clones/fetches the shared clone and creates or refreshes the
// run worktree. Every git command on the shared clone runs under its repo lock
// so concurrent runs and the sweep never interleave on one clone (#10107).
func (e *SpekHubExecutor) syncRunWorktree(ctx context.Context, st spekHubStage, repoDir, worktree string, authArgs []string) error {
	lock, err := waitSpekHubRepoLock(ctx, repoDir)
	if err != nil {
		return err
	}
	defer lock.Close()
	gitOut := func(dir string, args ...string) (string, error) {
		full := append([]string{}, authArgs...)
		full = append(full, args...)
		out, err := e.runner()(ctx, dir, spekGitEnv(os.Environ()), "git", full...)
		if err != nil {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, tailString(string(out), spekHubOutputTailBytes))
		}
		return strings.TrimSpace(string(out)), nil
	}
	runGit := func(dir string, args ...string) error {
		_, err := gitOut(dir, args...)
		return err
	}
	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
		if err := runGit(filepath.Dir(repoDir), "clone", "--no-checkout", e.cloneURL(st.repo), filepath.Base(repoDir)); err != nil {
			return err
		}
	}
	if err := runGit(repoDir, "fetch", "origin", "HEAD"); err != nil {
		return err
	}
	if _, err := os.Stat(worktree); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
			return err
		}
		// A swept directory can leave git with a "missing but already
		// registered" worktree entry that makes `worktree add` refuse.
		if err := runGit(repoDir, "worktree", "prune"); err != nil {
			e.log().Warn("[spektacular] git worktree prune failed", "repo", repoDir, "error", err)
		}
		return runGit(repoDir, "worktree", "add", "--detach", worktree, "FETCH_HEAD")
	}
	if _, err := os.Stat(filepath.Join(worktree, ".git")); err != nil {
		return nil
	}
	// The run worktree is reused across stages and generations; move it to
	// the freshly fetched commit so a later stage reads current code (#10105).
	// FETCH_HEAD is per worktree, so resolve it in the shared clone. A plain
	// checkout keeps the untracked .spektacular/ and .hive/ files and refuses
	// rather than overwrite local changes; then the old checkout is kept.
	head, err := gitOut(repoDir, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err == nil {
		err = runGit(worktree, "checkout", "--detach", head)
	}
	if err != nil {
		e.log().Warn("[spektacular] refreshing run worktree failed; keeping its current checkout", "run", st.runKey, "worktree", worktree, "error", err)
	}
	return nil
}

// spekHubRepoLockPath is the lock serialising git on one shared clone. It sits
// beside the clone so neither git nor the sweep removes it.
func spekHubRepoLockPath(repoDir string) string {
	return filepath.Join(filepath.Dir(repoDir), "."+filepath.Base(repoDir)+".executor.lock")
}

// waitSpekHubRepoLock blocks until the shared clone's lock is held or ctx ends.
func waitSpekHubRepoLock(ctx context.Context, repoDir string) (*os.File, error) {
	for {
		lock, err := acquireSpekHubFence(spekHubRepoLockPath(repoDir))
		if !errors.Is(err, errSpekHubFenceBusy) {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(spekHubRepoLockPoll):
		}
	}
}

// validateSpekHubRepoPath rejects a repo that cannot be joined under the
// executor workspace as owner/name (or a nested group path): absolute paths,
// backslashes, and empty, "." or ".." segments would escape it (#10080).
func validateSpekHubRepoPath(repo string) error {
	if repo == "" || strings.ContainsAny(repo, "\\\x00") || strings.HasPrefix(repo, "/") || filepath.IsAbs(repo) {
		return fmt.Errorf("invalid run repo %q: must be a relative owner/name path", repo)
	}
	for _, seg := range strings.Split(repo, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.TrimSpace(seg) != seg {
			return fmt.Errorf("invalid run repo %q: must be a relative owner/name path", repo)
		}
	}
	return nil
}

// spekProjectName turns a repo basename into a name `spektacular init`
// accepts: lowercase letters, digits, '-' or '_', starting with a letter or
// digit (`hive.github.io` -> `hive-github-io`, `.github` -> `github`).
func spekProjectName(repo string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(filepath.Base(repo)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	name := strings.TrimLeft(b.String(), "-_")
	if name == "" {
		return "project"
	}
	return name
}

func copyPreviousSpektacularProject(identity, runKey, worktree string) (bool, error) {
	runRoot := filepath.Join(currentAgentWorkspaceRoot(), identity, "runs", sanitizeRunPromptPath(runKey))
	entries, err := os.ReadDir(runRoot)
	if err != nil {
		return false, nil
	}
	type candidate struct {
		path string
		mt   time.Time
	}
	var candidates []candidate
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == "work" {
			continue
		}
		src := filepath.Join(runRoot, entry.Name(), ".spektacular")
		// Lstat: a .spektacular the CLI replaced with a symlink is not a
		// project to copy (#29344).
		info, statErr := os.Lstat(src)
		if statErr == nil && info.IsDir() {
			candidates = append(candidates, candidate{path: src, mt: info.ModTime()})
		}
	}
	if len(candidates) == 0 {
		return false, nil
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].mt.After(candidates[j].mt) })
	return true, copyDir(candidates[0].path, filepath.Join(worktree, ".spektacular"))
}

// copyDir copies the regular files and directories under src into dst. The
// source is a previous generation's stage worktree, which the executor user
// can write, while the copy runs as the hive uid; so a symlink the CLI planted
// there must never be followed (#29344). src itself is opened through a root
// on its parent, so a .spektacular that is (or is swapped for) a symlink
// leaving that parent is refused; every read and write goes through os.Root,
// and entries that are not regular files (symlinks, fifos, devices) are
// skipped.
func copyDir(src, dst string) error {
	parent, err := os.OpenRoot(filepath.Dir(src))
	if err != nil {
		return err
	}
	defer parent.Close()
	if info, err := parent.Lstat(filepath.Base(src)); err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("copy %s: not a directory", src)
	}
	srcRoot, err := parent.OpenRoot(filepath.Base(src))
	if err != nil {
		return err
	}
	defer srcRoot.Close()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	dstRoot, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer dstRoot.Close()
	return fs.WalkDir(srcRoot.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == "." {
				return nil
			}
			return dstRoot.MkdirAll(path, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, ok, err := copyDirReadRegular(srcRoot, path)
		if err != nil || !ok {
			return err
		}
		mode := os.FileMode(0o644)
		if info, statErr := d.Info(); statErr == nil {
			mode = info.Mode().Perm()
		}
		return dstRoot.WriteFile(path, data, mode)
	})
}

// copyDirReadRegular reads path inside root only if it is still a regular
// file once opened; an entry swapped for a fifo or device after the walk
// listed it is skipped (ok false) rather than read. O_NONBLOCK keeps such a
// fifo from stalling the open, and os.Root keeps a swapped-in symlink from
// leaving root.
func copyDirReadRegular(root *os.Root, path string) ([]byte, bool, error) {
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, nil
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func (e *SpekHubExecutor) cloneAuthArgs(ctx context.Context, repo, dir string) ([]string, string, func(), error) {
	if e.CloneAuth == nil {
		return nil, "", func() {}, nil
	}
	return e.CloneAuth(ctx, repo, dir)
}

func spekHubExecutorHome(identity string) string {
	return filepath.Join(currentAgentWorkspaceRoot(), identity, "home")
}

func (e *SpekHubExecutor) executorEnv() ([]string, error) {
	home := spekHubExecutorHome(e.Identity)
	if err := os.MkdirAll(home, 0o755); err != nil {
		return nil, err
	}
	env := allowedSpekHubExecutorEnv(os.Environ())
	env = spekGitEnv(env)
	env = append(env, "HOME="+home, "npm_config_cache="+filepath.Join(home, ".npm-cache"))
	creds, err := agent.HeadlessCredentialEnv(e.backend(), agent.HeadlessCredentialSources{BobAPIKey: e.bobAPIKey})
	if err != nil {
		// A missing credential means the agent cannot authenticate; launching
		// it anyway only burns the stage budget on a predictable failure.
		// The caller wraps this as a spekHubInfraError so it backs off and
		// retries instead of spending a generation (hivecommons/hive#10077).
		return nil, fmt.Errorf("headless credential env unavailable for backend %s: %w", e.backend(), err)
	}
	env = append(env, creds...)
	return env, nil
}

func (e *SpekHubExecutor) bobAPIKey() string {
	if e.Server == nil || e.Server.deps == nil || e.Server.deps.Config == nil {
		return ""
	}
	bob := e.Server.deps.Config.Governor.Bob
	return bob.ResolveAPIKey()
}

func allowedSpekHubExecutorEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if spekHubExecutorEnvAllowed(key) {
			out = append(out, entry)
		}
	}
	return out
}

func spekHubExecutorEnvAllowed(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	switch upper {
	case "PATH", "LANG", "LANGUAGE", "TERM", "TZ", "NPM_CONFIG_CACHE":
		return true
	case "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY":
		return true
	// The proxy CA, as regular agents receive it. SSL_CERT_FILE stays out:
	// it replaces the system bundle and breaks Copilot API TLS.
	case "NODE_EXTRA_CA_CERTS", "GIT_SSL_CAINFO":
		return true
	}
	return strings.HasPrefix(upper, "LC_")
}

// spekGitEnv marks the executor's own workspace root as a safe git directory.
// The hub process may run as a different uid than the one that originally
// created the shared clone (e.g. after an image change), and git otherwise
// refuses every command there with "detected dubious ownership".
func spekGitEnv(env []string) []string {
	env = filteredSpekEnv(env, "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0")
	return append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*")
}

func filteredSpekEnv(env []string, keys ...string) []string {
	block := map[string]bool{}
	for _, key := range keys {
		block[key] = true
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if !block[key] {
			out = append(out, entry)
		}
	}
	return out
}

// retryUnsettled settles again every spent generation whose settlement
// failed to persist.
func (e *SpekHubExecutor) retryUnsettled() {
	e.mu.Lock()
	pending := make([]spekHubUnsettled, 0, len(e.unsettled))
	for _, p := range e.unsettled {
		pending = append(pending, p)
	}
	e.mu.Unlock()
	for _, p := range pending {
		e.settleGeneration(p.stage, p.reason)
	}
}

// recordInfraFailure reports a failure before the agent launched and backs
// the generation off without holding or spending it (#10077).
func (e *SpekHubExecutor) recordInfraFailure(st spekHubStage, key string, err error) {
	msg := spekHubLastErrorSummary(err.Error())
	now := time.Now().UTC()
	e.mu.Lock()
	if e.backoff == nil {
		e.backoff = map[string]spekHubBackoff{}
	}
	b := e.backoff[key]
	b.failures++
	delay := spekHubInfraBackoffMax
	if b.failures <= 10 {
		delay = min(spekHubInfraBackoffBase<<(b.failures-1), spekHubInfraBackoffMax)
	}
	b.until = now.Add(delay)
	e.backoff[key] = b
	e.lastError = msg
	e.mu.Unlock()
	e.recordStageProgress(st, "workspace_unavailable", map[string]string{
		"attempt":     strconv.Itoa(b.failures),
		"retry_after": b.until.Format(time.RFC3339),
	})
	e.log().Warn("[spektacular] hub executor could not prepare stage; retrying without spending the generation", "run", st.runKey, "stage", st.stage, "gen", st.gen, "attempt", b.failures, "retry_after", b.until, "error", msg)
}

func (e *SpekHubExecutor) clearBackoff(key string) {
	e.mu.Lock()
	delete(e.backoff, key)
	e.mu.Unlock()
}

func (e *SpekHubExecutor) recordFailure(st spekHubStage, key string, err error) {
	msg := spekHubLastErrorSummary(err.Error())
	e.mu.Lock()
	e.holdLocked(key)
	e.lastError = msg
	e.mu.Unlock()
	attrs := map[string]string{
		stageAttrRunKey: st.runKey,
		stageAttrStage:  st.stage,
		stageAttrGen:    strconv.FormatUint(st.gen, 10),
		stageAttrReason: spekHubFailureReason,
		"waiting_on":    worksource.RunWaitingOnHuman,
	}
	e.Server.AgentAuditSink().Record("system", agentaudit.AuditLeaseStageRefused, st.taskID, agentaudit.Fields("run", st.runKey, "stage", st.stage, "gen", st.gen, "reason", spekHubFailureReason, "error", msg))
	e.Server.LifecycleTimeline().Record(timeline.Event{IssueRef: st.runKey, Kind: timeline.KindBlocked, At: time.Now().UnixMilli(), Attrs: attrs})
	e.log().Warn("[spektacular] hub executor failed", "run", st.runKey, "stage", st.stage, "gen", st.gen, "error", msg)
}

// settleGeneration spends one generation of the stage budget
// (runs.max_stage_retries) once a generation has ended without a final
// document — the agent CLI failed, or exited with the document still draft —
// and either mints the retry generation Tick launches next or raises the
// decision escalation (#9143). The executor is the budget's only owner: it is
// the one component that knows a generation is spent. Leases it holds are kept
// alive by keepPendingStageLeasesAlive, so waiting for them to lapse would
// never settle anything.
func (e *SpekHubExecutor) settleGeneration(st spekHubStage, reason string) {
	hub := e.Server.contributeHub
	if hub == nil {
		return
	}
	now := time.Now().UTC()
	budget := e.budget()
	identity, taskID := e.Identity, e.stageTaskID(st)
	outcome, lease, attempts, err := hub.settleStageGeneration(identity, taskID, st.gen, budget, now)
	if errors.Is(err, errLeaseNotFound) && st.identity != identity {
		// The claim itself failed, so the spent generation is still held by
		// the placeholder the executor was claiming.
		identity, taskID = st.identity, st.taskID
		outcome, lease, attempts, err = hub.settleStageGeneration(identity, taskID, st.gen, budget, now)
	}
	key := e.executionKey(st)
	if err != nil {
		e.log().Warn("[spektacular] settling spent stage generation failed", "run", st.runKey, "stage", st.stage, "gen", st.gen, "task", taskID, "error", err)
		if !errors.Is(err, errLeaseNotFound) {
			// The lease rolled back to this generation; Tick settles it again
			// rather than leaving the run held in memory only (#10108).
			e.mu.Lock()
			if e.unsettled == nil {
				e.unsettled = map[string]spekHubUnsettled{}
			}
			e.unsettled[key] = spekHubUnsettled{stage: st, reason: reason}
			e.mu.Unlock()
			return
		}
	}
	e.mu.Lock()
	delete(e.unsettled, key)
	e.mu.Unlock()
	if err != nil {
		return
	}
	switch outcome {
	case stageSettleRetried:
		e.recordStageProgress(st, "retry_generation_minted", map[string]string{
			stageAttrReason:   reason,
			stageAttrAttempts: strconv.Itoa(attempts + 1),
			stageAttrBudget:   strconv.Itoa(budget),
			"next_gen":        strconv.FormatUint(lease.gen, 10),
		})
		e.log().Info("[spektacular] stage generation spent without final; retry generation minted",
			"run", st.runKey, "stage", st.stage, "gen", st.gen, "next_gen", lease.gen, "attempt", attempts+1, "budget", budget, "reason", reason)
	case stageSettleEscalated:
		e.Server.escalateStageLease(st.runKey, now, map[string]string{
			stageAttrStage:    st.stage,
			stageAttrGen:      strconv.FormatUint(st.gen, 10),
			stageAttrAttempts: strconv.Itoa(attempts),
			stageAttrBudget:   strconv.Itoa(budget),
			stageAttrSeverity: stageEscalationSeverity,
			stageAttrReason:   fmt.Sprintf("%d of %d stage generations spent without document_status final (last: %s)", attempts, budget, reason),
			"waiting_on":      worksource.RunWaitingOnHuman,
		})
	}
}

func (e *SpekHubExecutor) unclaimedStages() ([]spekHubStage, error) {
	out := []spekHubStage{}
	err := e.Server.VisitActiveStageLeases(func(runKey, key, stage, identity, taskID, repo string, gen uint64, expiresAt time.Time) {
		if identity != runAdmissionIdentity && identity != worksource.RunAdmissionIdentity && identity != e.Identity {
			return
		}
		if e.Server.runCheckpointStageHeld(runKey, stage, gen) {
			return
		}
		number := 0
		if ref, ok := worksource.ParseKey(runKey); ok {
			number = ref.Number
		}
		out = append(out, spekHubStage{runKey: runKey, key: key, stage: stage, identity: identity, taskID: taskID, repo: repo, number: number, gen: gen})
	})
	// An escalated generation spent the stage budget; it waits for a person,
	// across restarts too (the flag is persisted on the lease).
	live := out[:0]
	for _, st := range out {
		if e.Server.contributeHub.stageLeaseEscalated(st.identity, st.taskID) {
			continue
		}
		st.title = e.Server.stageLeaseTitle(st.identity, st.taskID)
		st.workItem = e.Server.workItemContextForRun(st.runKey)
		live = append(live, st)
	}
	return live, err
}

// stageStillActive reports whether some active lease on st's run key is
// still at st.stage / st.gen.
func (e *SpekHubExecutor) stageStillActive(st spekHubStage) bool {
	active := false
	if err := e.Server.VisitActiveStageLeases(func(runKey, _, stage, _, _, _ string, gen uint64, _ time.Time) {
		if runKey == st.runKey && stage == st.stage && gen == st.gen {
			active = true
		}
	}); err != nil {
		return false
	}
	return active
}

func (s *Server) stageLeaseTitle(identity, taskID string) string {
	if s == nil || s.contributeHub == nil {
		return ""
	}
	s.contributeHub.leaseMu.Lock()
	defer s.contributeHub.leaseMu.Unlock()
	if l := s.contributeHub.leaseForLocked(identity, taskID); l != nil {
		return l.title
	}
	return ""
}

func (e *SpekHubExecutor) executionKey(st spekHubStage) string {
	return e.executionKeyPrefix(st.runKey, st.stage) + strconv.FormatUint(st.gen, 10)
}

func (e *SpekHubExecutor) executionKeyPrefix(runKey, stage string) string {
	return strings.TrimSpace(runKey) + "\x1f" + strings.TrimSpace(stage) + "\x1f"
}

// budget is runs.max_stage_retries: how many generations one stage may spend,
// the first included, before settleGeneration escalates instead of retrying.
// Each generation is launched once; a launch failure spends it like a
// non-final exit does.
func (e *SpekHubExecutor) budget() int { return e.Config.MaxStageRetriesOrDefault() }

// stageTaskID is the task the executor holds st under: the lease's own task
// when the executor already owns it, else the task it claims st as.
func (e *SpekHubExecutor) stageTaskID(st spekHubStage) string {
	if st.identity == e.Identity && strings.TrimSpace(st.taskID) != "" {
		return st.taskID
	}
	return spekHubExecutorTaskPrefix + sanitizeReceiptSegment(st.runKey) + "-" + st.stage + "-" + strconv.FormatUint(st.gen, 10)
}

func (e *SpekHubExecutor) maxConcurrent() int {
	return e.Config.Spektacular.HubExecutor.MaxConcurrentOrDefault()
}

func (e *SpekHubExecutor) runningLocked() int {
	n := 0
	for range e.inFlight {
		n++
	}
	return n
}

func (e *SpekHubExecutor) setLastError(msg string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lastError = spekHubLastErrorSummary(msg)
}

func scrubSpekHubOutput(text string) string {
	return redactTokens(logscrub.ScrubString(text, logscrub.WithMarkers()))
}

func spekHubLastErrorSummary(msg string) string {
	msg = scrubSpekHubOutput(msg)
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) <= spekHubLastErrorMaxBytes {
		return msg
	}
	out := msg[:spekHubLastErrorMaxBytes]
	for len(out) > 0 && !utf8.ValidString(out) {
		out = out[:len(out)-1]
	}
	return out
}

func (e *SpekHubExecutor) binary() string {
	return e.Config.Spektacular.BinaryOrDefault()
}

// checkBinary reports an error when the spektacular binary the stage drives
// does not resolve. See LookPath for when the check runs.
func (e *SpekHubExecutor) checkBinary() error {
	look := e.LookPath
	if look == nil {
		if e.Exec != nil {
			return nil
		}
		look = exec.LookPath
	}
	binary := e.binary()
	if _, err := look(binary); err != nil {
		return fmt.Errorf("spektacular binary %q is not installed, so the stage was not launched (the image's spektacular download may have been skipped, or runs.spektacular.binary is wrong): %w", binary, err)
	}
	return nil
}

func (e *SpekHubExecutor) stagePrompt(st spekHubStage, worktree, artifact string) string {
	if st.stage == StagePlan {
		// Spektacular resolves a plan's spec by the plan name, so the plan
		// must be named after the full ID-prefixed spec, not the bare slug.
		if spec := resolveSpekArtifactFromFiles(worktree, StageSpec, artifact); spec != "" {
			artifact = spec
		}
	}
	return spekHubStagePromptWithBinary(st.stage, st.repo, st.number, st.runKey, st.title, artifact, st.workItem, e.binary())
}

func (e *SpekHubExecutor) runner() func(context.Context, string, []string, string, ...string) ([]byte, error) {
	if e.Exec != nil {
		return e.Exec
	}
	return func(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
		var buf bytes.Buffer
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = dir
		cmd.Env = env
		spekHubConfigureProcessGroup(cmd, "")
		spekHubInheritFence(cmd, ctx)
		cmd.WaitDelay = spekHubWaitDelay
		cmd.Stdout = &buf
		cmd.Stderr = &buf
		err := cmd.Run()
		return buf.Bytes(), err
	}
}

func (e *SpekHubExecutor) cloneURL(repo string) string {
	if e.CloneURL != nil {
		return e.CloneURL(repo)
	}
	return "https://github.com/" + strings.TrimSpace(repo) + ".git"
}

func (e *SpekHubExecutor) artifact(runKey string) string {
	if e.Artifact != nil {
		return e.Artifact(runKey)
	}
	return worksource.CapArtifactSlug(sanitizeRunPromptPath(runKey))
}

func (e *SpekHubExecutor) backend() string {
	if b := strings.TrimSpace(e.Backend); b != "" {
		return b
	}
	return config.DefaultSpektacularHubExecutorBackend
}

func (e *SpekHubExecutor) log() *slog.Logger {
	if e.Logger != nil {
		return e.Logger
	}
	return slog.Default()
}

func writeSpekHubPrompt(worktree, prompt string) error {
	return writeSpekHubWorktreeFile(filepath.Join(worktree, spekHubPromptRelPath), []byte(prompt))
}

func writeSpekHubWorktreeFile(path string, data []byte) error {
	f, err := createSpekHubWorktreeFile(path)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// createSpekHubWorktreeFile creates a fresh executor-owned file in the reused
// worktree. The agent can write there, so a symlinked parent directory is
// refused and any existing entry (a planted symlink or hard link) is unlinked
// rather than written through.
func createSpekHubWorktreeFile(path string) (*os.File, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("refusing to write %s: %s is not a directory", path, dir)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
}

func SpekHubStagePrompt(stage, repo string, number int, runKey, title, artifact string) string {
	return SpekHubStagePromptWithContext(stage, repo, number, runKey, title, artifact, worksource.WorkItemContextFromRef(worksource.Ref{Repo: repo, Number: number}, title))
}

func SpekHubStagePromptWithContext(stage, repo string, number int, runKey, title, artifact string, item worksource.WorkItemContext) string {
	return spekHubStagePromptWithBinary(stage, repo, number, runKey, title, artifact, item, config.DefaultSpektacularBinary)
}

func spekHubStagePromptWithBinary(stage, repo string, number int, runKey, title, artifact string, item worksource.WorkItemContext, binary string) string {
	// Quote custom executable names for the shell, including paths with spaces.
	cli := binary
	if binary != config.DefaultSpektacularBinary {
		cli = "'" + strings.ReplaceAll(binary, "'", "'\"'\"'") + "'"
	}
	item = item.Normalized()
	if item.Repo == "" {
		item.Repo = repo
	}
	if item.Number == 0 {
		item.Number = number
	}
	if item.Title == "" {
		item.Title = title
	}
	item = item.Normalized()
	issue := runKey
	if item.Repo != "" && item.Number > 0 {
		issue = item.Repo + "#" + strconv.Itoa(item.Number)
	}
	title = strings.TrimSpace(firstSpekNonEmpty(item.Title, title))
	titleText := ""
	if title != "" {
		titleText = " " + strconv.Quote(title)
	}
	// Spektacular stores documents under an ID-prefixed name (`<id>-<slug>`
	// or `000001_<slug>`) and only resolves that full name, so the prompt
	// must steer every status/file command (and the plan name) to it.
	stageNoun, cliSteps := "spec", fmt.Sprintf("Use the `%[1]s` CLI configured for this run: run `%[1]s spec new --data '{\"name\":\"%[2]s\"}'` (if `.spektacular/specs/` already holds a spec named `<id>-%[2]s` or `<id>_%[2]s`, continue that spec instead of creating another). Spektacular stores the spec under that ID-prefixed name — the spec file name under `.spektacular/specs/` without `.md` (e.g. `20260102150405-%[2]s`), referred to below as `<spec-id>`; every other spec command needs `<spec-id>`, not `%[2]s`. Follow each step it returns (`%[1]s status <spec-id> --format json` reports the spec's `document_status` and `current_step`; `%[1]s spec goto --data '{\"step\":\"<step>\"}'` returns a step's instruction again; `%[1]s spec file ...` reads/writes the spec document, addressed as `<spec-id>`) until the spec's `document_status` is `final`. Do not implement code, do not commit, do not push, do not open PRs. Stop when `%[1]s status <spec-id> --format json` reports the spec's `document_status` as `final`.", cli, artifact)
	if stage == StagePlan {
		stageNoun, cliSteps = "plan", fmt.Sprintf("Use the `%[1]s` CLI configured for this run: run `%[1]s plan new --data '{\"name\":\"%[2]s\"}'`, then follow each step it returns (`%[1]s status %[2]s --format json` reports the plan's `document_status` and `current_step` under `specs[].plan`; `%[1]s plan file ...` reads/writes the plan documents, addressed as `%[2]s <document>`, e.g. `%[1]s plan file read %[2]s plan`) until the plan's `document_status` is `final`. The plan name must be the spec's full ID-prefixed name (the spec file name under `.spektacular/specs/` without `.md`); if `%[2]s` is not, use that full spec name in every plan command instead, otherwise the plan cannot find its spec and `plan file write` is rejected. Do not implement code, do not commit, do not push, do not open PRs. Stop when `%[1]s status %[2]s --format json` reports the plan's `document_status` as `final`.", cli, artifact)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Hive-Run: %s\n\n", runKey)
	sourceType := strings.TrimSpace(item.SourceType)
	if sourceType == "" {
		sourceType = "github"
	}
	if item.Number <= 0 || (sourceType != "github" && sourceType != "github_projects") {
		fmt.Fprintf(&b, "Source work item: %s %s%s\nTarget repository: %s\n", sourceType, firstSpekNonEmpty(item.ExternalID, runKey), titleText, item.Repo)
		if item.URL != "" {
			fmt.Fprintf(&b, "Source URL: %s\n", item.URL)
		}
		if item.Body != "" {
			fmt.Fprintf(&b, "Source description:\n%s\n\n", item.Body)
		} else {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "You are authoring a Spektacular %s for the source work item above in this repository checkout. Use the target repository %s for code changes and PRs. %s", stageNoun, item.Repo, cliSteps)
		return b.String()
	}
	// The executor env carries no GitHub token, and the image's `gh` is a
	// wrapper that refuses without a per-agent token cache, so the prompt
	// carries the captured description and never sends the agent to `gh`.
	if item.Body != "" {
		fmt.Fprintf(&b, "Issue description:\n%s\n\n", item.Body)
	}
	fmt.Fprintf(&b, "You are authoring a Spektacular %s for GitHub issue %s%s in this repository checkout. Read the issue description above (if it is missing or incomplete, fetch the issue from the GitHub REST API at `https://api.github.com/repos/%s/issues/%d`; the `gh` CLI is not authenticated here) and the relevant code. %s", stageNoun, issue, titleText, item.Repo, item.Number, cliSteps)
	return b.String()
}

// spekInitAgent picks the `spektacular init` agent (claude, codex or bob) that
// matches the CLI binary the stage launch actually execs. Other CLIs read the
// AGENTS.md convention that the codex init writes.
func spekInitAgent(backend string) string {
	binary, err := agent.HeadlessBackendBinary(strings.ToLower(strings.TrimSpace(backend)))
	if err != nil {
		return "claude"
	}
	switch binary {
	case "claude", "bob":
		return binary
	default:
		return "codex"
	}
}

func tailString(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	return s[len(s)-max:]
}

func firstSpekNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// Keep a bounded diagnostic tail in memory; the scrubbed full transcript is
// streamed to disk by the other MultiWriter destination.
type spekHubTailWriter struct{ tail []byte }

func (w *spekHubTailWriter) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) >= spekHubOutputTailBytes {
		w.tail = append(w.tail[:0], p[len(p)-spekHubOutputTailBytes:]...)
	} else {
		if excess := len(w.tail) + len(p) - spekHubOutputTailBytes; excess > 0 {
			copy(w.tail, w.tail[excess:])
			w.tail = w.tail[:len(w.tail)-excess]
		}
		w.tail = append(w.tail, p...)
	}
	return n, nil
}
func (w *spekHubTailWriter) String() string { return string(w.tail) }
