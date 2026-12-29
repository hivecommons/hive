package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/agentaudit"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/planning"
	"github.com/hivecommons/hive/pkg/timeline"
	"github.com/hivecommons/hive/pkg/worksource"
)

// This file is the dashboard half of the Spektacular stage runner
// (hivecommons/hive#8303). The runner itself lives in pkg/spektacular and is
// wired in at boot (cmd/hive), because pkg/dashboard's internal-import
// ratchet keeps this package free of spektacular, escalate, and outputschema.
// Everything here is spelled in primitives: *Server satisfies
// spektacular.LeaseRegistry structurally, and the runner reaches the hub
// through the StageRunner interface below.

// StageRunner is what the contribute hub's stage worker drives once per tick
// when a runner has been installed with SetStageRunner.
type StageRunner interface {
	Tick(ctx context.Context, now time.Time)
}

// Attribute keys exchanged with the stage runner. They mirror the Attr*
// constants in pkg/spektacular (asserted equal by this package's tests) so the
// two sides agree without an import.
const (
	stageAttrRunKey         = "run_key"
	stageAttrStage          = "stage"
	stageAttrGen            = "gen"
	stageAttrReceipt        = "receipt"
	stageAttrArtifact       = "artifact"
	stageAttrArtifactBody   = "artifact_body"
	stageAttrDocumentStatus = "document_status"
	stageAttrCurrentStep    = "current_step"
	stageAttrReason         = "reason"
)

// Attribute keys the dashboard records on its own stage events.
const (
	stageAttrSeverity        = "severity"
	stageAttrAttempts        = "attempts"
	stageAttrBudget          = "budget"
	stageAttrPath            = "path"
	stageAttrTriageVerdict   = "triage_verdict"
	stageAttrTriageRationale = "triage_rationale"
)

// stageEscalationSeverity is escalate.SeverityDecision, spelled here because
// this package may not import pkg/escalate (asserted equal by its tests).
const stageEscalationSeverity = "decision"

// runWaitingReasonStageBudgetExhausted is the /api/runs waiting_reason of a
// stage that spent runs.max_stage_retries without a final document (#9143).
const runWaitingReasonStageBudgetExhausted = "stage_budget_exhausted"

const (
	runAdmissionIdentity   = worksource.RunAdmissionIdentity
	runAdmissionTaskPrefix = "run-admit-"
	runFanoutIdentity      = "hive-run-fanout"
	runFanoutTaskPrefix    = "run-fanout-"
)

// Audit and timeline keys for checkpoint decisions. `auto` is the actor
// recorded when a disabled checkpoint approves a plan without a human.
const (
	runCheckpointAutoActor       = "auto"
	runCheckpointConfigSourceKey = "config_source"
	runCheckpointReasonKey       = "checkpoint_reason"
	runCheckpointActorKey        = "approval_actor"
	runCheckpointEpicKey         = "plan_epic_id"
	runCheckpointDisabledReason  = "checkpoint_disabled"
)

// runReceiptsDir is where AdvanceStageLease persists one stage receipt per
// advanced generation: <dir>/<run key>/<stage>-gen<gen>.json. Tests redirect
// it the same way taskLeasesFile is redirected.
var runReceiptsDir = "/data/runs/receipts"

// receiptFileMode / receiptDirMode are the permissions for persisted
// receipts; they carry no secrets, so group/other may read them.
const (
	receiptFileMode = 0o644
	receiptDirMode  = 0o755
)

// SetSpektacularStatus stores the startup Spektacular binary probe for /api/status.
func (s *Server) SetSpektacularStatus(status FrontendSpektacular) {
	if s == nil {
		return
	}
	s.spektacularMu.Lock()
	defer s.spektacularMu.Unlock()
	copy := status
	s.spektacularStatus = &copy
}

// SpektacularStatus returns a copy of the startup Spektacular binary probe.
func (s *Server) SpektacularStatus() *FrontendSpektacular {
	if s == nil {
		return nil
	}
	s.spektacularMu.RLock()
	defer s.spektacularMu.RUnlock()
	if s.spektacularStatus == nil {
		return nil
	}
	copy := *s.spektacularStatus
	s.stageExecutorMu.Lock()
	exec := s.stageExecutor
	s.stageExecutorMu.Unlock()
	if exec != nil {
		status := exec.Status()
		copy.HubExecutor = &status
	}
	return &copy
}

// ClearSpektacularStatus drops the binary probe, e.g. when the operator
// turns Spektacular off from the dashboard (#9172).
func (s *Server) ClearSpektacularStatus() {
	if s == nil {
		return
	}
	s.spektacularMu.Lock()
	defer s.spektacularMu.Unlock()
	s.spektacularStatus = nil
}

// SetSpektacularReconfigureFn installs the callback that re-reads
// runs.spektacular from the live config and rewires the stage runner,
// hub executor and binary probe (#9172). cmd/hive owns it because only it may
// import pkg/spektacular. The callback reports whether the new config is
// fully in effect; false means part of it had to wait (a busy hub executor)
// and the cleanup loop retries it on every tick until it applies.
func (s *Server) SetSpektacularReconfigureFn(fn func() bool) {
	if s == nil {
		return
	}
	s.spektacularReconfMu.Lock()
	defer s.spektacularReconfMu.Unlock()
	s.spektacularReconfigureFn = fn
}

// ReconfigureSpektacular applies the current runs.spektacular config to the
// running hub. It returns false when no callback is wired (the change takes
// effect on the next boot) or when the callback deferred part of the change;
// in the latter case the retry stays pending for tickStageRunner.
func (s *Server) ReconfigureSpektacular() bool {
	if s == nil {
		return false
	}
	s.spektacularReconfMu.Lock()
	fn := s.spektacularReconfigureFn
	s.spektacularReconfMu.Unlock()
	if fn == nil {
		return false
	}
	applied := fn()
	s.spektacularReconfMu.Lock()
	s.spektacularReconfPending = !applied
	s.spektacularReconfMu.Unlock()
	return applied
}

// SpektacularReconfigurePending reports whether a dashboard change to
// runs.spektacular is still waiting to be applied.
func (s *Server) SpektacularReconfigurePending() bool {
	if s == nil {
		return false
	}
	s.spektacularReconfMu.Lock()
	defer s.spektacularReconfMu.Unlock()
	return s.spektacularReconfPending
}

// StageRunner returns the installed stage runner, or nil.
func (s *Server) StageRunner() StageRunner {
	if s == nil {
		return nil
	}
	s.stageRunnerMu.Lock()
	defer s.stageRunnerMu.Unlock()
	return s.stageRunner
}

// StageExecutor returns the installed hub stage executor, or nil.
func (s *Server) StageExecutor() StageExecutor {
	if s == nil {
		return nil
	}
	s.stageExecutorMu.Lock()
	defer s.stageExecutorMu.Unlock()
	return s.stageExecutor
}

// SetStageRunner installs the runner the hub's cleanup loop ticks. nil
// removes it. Installed at boot when runs.spektacular.enabled is set and
// rewired by ReconfigureSpektacular when the Features/Extensions dialog
// changes runs.spektacular (#9172).
func (s *Server) SetStageRunner(r StageRunner) {
	if s == nil {
		return
	}
	s.stageRunnerMu.Lock()
	defer s.stageRunnerMu.Unlock()
	s.stageRunner = r
}

// SetStageExecutor installs the optional hub-resident Spektacular stage
// executor. It is ticked before the poll runner so newly claimed leases can be
// observed on a later cleanup tick.
func (s *Server) SetStageExecutor(e StageExecutor) {
	if s == nil {
		return
	}
	s.stageExecutorMu.Lock()
	old := s.stageExecutor
	s.stageExecutor = e
	s.stageExecutorMu.Unlock()
	if old != e {
		if stopper, ok := old.(interface{ Stop() }); ok {
			stopper.Stop()
		}
	}
}

func (s *Server) stageExecutorExecuting(runKey, stage string) bool {
	if s == nil {
		return false
	}
	s.stageExecutorMu.Lock()
	e := s.stageExecutor
	s.stageExecutorMu.Unlock()
	tracker, ok := e.(StageExecutionTracker)
	return ok && tracker.IsExecuting(runKey, stage)
}

// IsPendingStageIdentity exposes the dashboard's server-side stage holders to
// the Spektacular poll adapter without importing dashboard from that package.
func (s *Server) IsPendingStageIdentity(identity string) bool {
	if s == nil || s.contributeHub == nil {
		return identity == runAdmissionIdentity || identity == runFanoutIdentity || identity == config.DefaultSpektacularHubExecutorIdentity
	}
	return s.contributeHub.isPendingStageIdentity(identity)
}

// tickStageRunner runs one tick of the installed runner and reports whether
// one was installed.
func (s *Server) tickStageRunner(now time.Time) bool {
	return s.tickStageRunnerContext(context.Background(), now)
}

func (s *Server) tickStageRunnerContext(ctx context.Context, now time.Time) bool {
	if s == nil {
		return false
	}
	if s.SpektacularReconfigurePending() {
		s.ReconfigureSpektacular()
	}
	s.stageRunnerMu.Lock()
	r := s.stageRunner
	s.stageRunnerMu.Unlock()
	if r == nil {
		return false
	}
	s.stageExecutorMu.Lock()
	e := s.stageExecutor
	s.stageExecutorMu.Unlock()
	if e != nil {
		e.Tick(ctx, now)
	}
	// Executor jobs retain the lifecycle context and their own stage timeout;
	// the shorter poll budget must not cancel an agent launched by e.Tick.
	pollCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r.Tick(pollCtx, now)
	return true
}

// stageRunnerLoop serializes polling on a dedicated worker. Slow ticks coalesce
// instead of accumulating goroutines or delaying lease and websocket cleanup.
// server is resolved on every tick, not once at start: the hub launches this
// worker from its constructor, before callers that wire the server afterwards
// have done so.
func stageRunnerLoop(ctx context.Context, ticks <-chan time.Time, server func() *Server) {
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticks:
			if ctx.Err() != nil {
				return
			}
			server().tickStageRunnerContext(ctx, now)
		}
	}
}

// Artifact address spellings the dashboard reduces to the bare name. They
// mirror spektacular.ArtifactKey (asserted equal by this package's tests)
// without importing it: Spektacular's `file` verbs address a spec as
// `<name>.md` and a plan as `<name>/plan.md`, but the bare name is the only
// stable join key across stages (jumppad-labs/spektacular#45, #46).
const (
	artifactPathSeparator   = "/"
	artifactExtMarkdown     = ".md"
	artifactExtMarkdownLong = ".markdown"
)

// bareArtifactName strips a document path segment and a markdown extension
// from an artifact address so `000057_git-commit.md`,
// `000057_git-commit/plan.md` and `000057_git-commit` all key the same run.
func bareArtifactName(name string) string {
	key := strings.TrimSpace(name)
	// `<name>/plan.md`: drop the document segment, but only when it is a
	// markdown document, so an issue-style key such as `org/repo#42` is
	// left alone.
	if i := strings.LastIndex(key, artifactPathSeparator); i >= 0 && hasMarkdownExt(key[i+1:]) {
		key = key[:i]
	}
	if ext := markdownExt(key); ext != "" {
		key = key[:len(key)-len(ext)]
	}
	return strings.TrimSpace(key)
}

// markdownExt returns the markdown extension name carries, or "".
func markdownExt(name string) string {
	lower := strings.ToLower(name)
	for _, ext := range []string{artifactExtMarkdown, artifactExtMarkdownLong} {
		if strings.HasSuffix(lower, ext) {
			return ext
		}
	}
	return ""
}

func hasMarkdownExt(name string) bool { return markdownExt(name) != "" }

// runKeyOfLease derives the run key (Spektacular's bare artifact name, the
// workflow's data.name) from a lease's canonical work-item key. Run-stage
// items are keyed `<repo>!<runKey>:<stage>` (docs/work-sources.md); anything
// else is used verbatim, which only works when the operator named the run
// after the artifact. A run key spelled as a file address (`<name>.md`,
// `<name>/plan.md`) is reduced to the bare name so the lease joins the same
// artifact across spec, plan and implement.
func runKeyOfLease(key, repo string) string {
	k := key
	if repo != "" {
		k = strings.TrimPrefix(k, repo+"!")
	}
	if i := strings.LastIndex(k, ":"); i > 0 && validStage(k[i+1:]) {
		k = k[:i]
	}
	if bare := bareArtifactName(k); bare != "" {
		return bare
	}
	return k
}

func leaseWorkKey(l *taskLease) string {
	if l.key != "" {
		return l.key
	}
	return worksource.Ref{Repo: l.repo, Number: l.number}.Key()
}

// AdmitRun creates the first, unowned spec-stage lease for an issue that the
// triage pass promoted into a long-running run. It is idempotent for the
// repo/number run key and refuses admission unless the Spektacular runner is
// enabled, because that runner is what advances spec and plan stages.
func (s *Server) AdmitRun(repo string, number int, title string, now time.Time) error {
	return s.AdmitTriagedRun(repo, number, title, "", "", now)
}

// AdmitTriagedRun is AdmitRun plus the triage decision recorded on the lease.
func (s *Server) AdmitTriagedRun(repo string, number int, title, verdict, rationale string, now time.Time) error {
	return s.AdmitTriagedRunRef(worksource.Ref{Repo: repo, Number: number}, title, verdict, rationale, now)
}

// AdmitRunRef creates the first spec-stage lease for a source-aware work item.
func (s *Server) AdmitRunRef(ref worksource.Ref, title string, now time.Time) error {
	return s.AdmitTriagedRunRef(ref, title, "", "", now)
}

// AdmitTriagedRunRef is AdmitTriagedRun over a canonical worksource ref. It
// accepts string-keyed sources such as Jira and Linear in addition to GitHub
// issue numbers.
func (s *Server) AdmitTriagedRunRef(ref worksource.Ref, title, verdict, rationale string, now time.Time) error {
	return s.AdmitTriagedRunRefWithContext(ref, worksource.WorkItemContextFromRef(ref, title), verdict, rationale, now)
}

func (s *Server) AdmitTriagedRunRefWithContext(ref worksource.Ref, ctx worksource.WorkItemContext, verdict, rationale string, now time.Time) error {
	if s == nil || s.contributeHub == nil {
		return errors.New("run lease registry unavailable")
	}
	if s.deps == nil || s.deps.Config == nil || !s.deps.Config.Runs.PlanningEngineEnabled() {
		setting := "runs.spektacular.enabled"
		if s.deps != nil && s.deps.Config != nil {
			setting = s.deps.Config.Runs.PlanningEngineSetting()
		}
		return errors.New(setting + " is required to admit run")
	}
	ref.Repo = strings.TrimSpace(ref.Repo)
	ref.ExternalID = strings.TrimSpace(ref.ExternalID)
	if ref.Repo == "" || (ref.Number <= 0 && ref.ExternalID == "") {
		return errors.New("repo and issue number or external id are required")
	}
	if err := validateSpekHubRepoPath(ref.Repo); err != nil {
		return err
	}
	ctx = ctx.Normalized()
	if ctx.Repo == "" {
		ctx.Repo = ref.Repo
	}
	if ctx.ExternalID == "" {
		ctx.ExternalID = ref.ExternalID
	}
	if ctx.Number == 0 {
		ctx.Number = ref.Number
	}
	if ctx.SourceType == "" {
		ctx.SourceType = ref.SourceType
	}
	if ctx.URL == "" {
		ctx.URL = ref.URL
	}
	ctx = ctx.Normalized()
	if now.IsZero() {
		now = time.Now()
	}
	runKey := ref.Key()
	leaseKeyForRun := ref.Repo + "!" + runKey + ":" + StageSpec
	taskID := runAdmissionTaskPrefix + sanitizeReceiptSegment(runKey)
	h := s.contributeHub
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	if h.retiredRuns[runKey] == runRetiredAbandoned {
		return fmt.Errorf("run %s was abandoned", runKey)
	}
	if h.leases == nil {
		h.leases = make(map[string]*taskLease)
	}
	for _, l := range h.leases {
		if l != nil && l.stage != "" && runKeyOfLease(l.key, l.repo) == runKey && !l.expiresAt.IsZero() && now.Before(l.expiresAt) {
			return nil
		}
	}
	h.leases[leaseKey(runAdmissionIdentity, taskID)] = &taskLease{
		identity:        runAdmissionIdentity,
		taskID:          taskID,
		repo:            ref.Repo,
		number:          ref.Number,
		key:             leaseKeyForRun,
		title:           ctx.Title,
		tier:            "triage",
		stage:           StageSpec,
		gen:             nextRunAdmissionGen(runKey),
		triageVerdict:   strings.TrimSpace(verdict),
		triageRationale: strings.TrimSpace(rationale),
		workItem:        ctx,
		expiresAt:       now.Add(leaseTTL),
	}
	if err := h.saveLeasesLocked(); err != nil {
		delete(h.leases, leaseKey(runAdmissionIdentity, taskID))
		return fmt.Errorf("persisting admitted run lease for %s: %w", taskID, err)
	}
	return nil
}

// nextRunAdmissionGen returns the generation a freshly admitted spec lease
// starts at. Generations increase monotonically across a run's stages and key
// its receipts, so a re-admitted run key must start past every generation an
// earlier run already wrote; otherwise a stale receipt makes the new stage look
// finished and parked at its checkpoint before any work.
func nextRunAdmissionGen(runKey string) uint64 {
	entries, err := os.ReadDir(filepath.Join(runReceiptsDir, sanitizeReceiptSegment(runKey)))
	if err != nil {
		return 1
	}
	var maxGen uint64
	for _, entry := range entries {
		_, rest, ok := strings.Cut(entry.Name(), "-gen")
		if !ok {
			continue
		}
		raw, _, _ := strings.Cut(rest, ".")
		if gen, err := strconv.ParseUint(raw, 10, 64); err == nil && gen > maxGen {
			maxGen = gen
		}
	}
	return maxGen + 1
}

// RunTriageFixRetired reports whether an owner reset retired this triaged run
// back to the direct-fix path. The scheduler treats this as a suppression unless
// the issue now carries an explicit run/spec override.
func (s *Server) RunTriageFixRetired(repo string, number int) bool {
	if s == nil || number <= 0 {
		return false
	}
	runKey := worksource.Ref{Repo: strings.TrimSpace(repo), Number: number}.Key()
	if runKey == "" {
		return false
	}
	if s.runRetirement(runKey) == runResetReasonTriageFix {
		return true
	}
	issueRefs := []string{runKey, strings.TrimSpace(repo) + "!" + runKey + ":" + StageSpec}
	for _, issueRef := range issueRefs {
		for _, ev := range s.LifecycleTimeline().ByIssue(issueRef) {
			if ev.Attrs != nil && ev.Attrs[stageAttrReason] == runResetReasonTriageFix {
				return true
			}
		}
	}
	return false
}

// ResolveRunStageWorkDir returns the per-stage worktree for an active run when
// the contributor has created it, falling back to the contributor's shared repo
// checkout. The Spektacular runner uses this to avoid ever polling from the hub
// process cwd.
func (s *Server) ResolveRunStageWorkDir(runKey, stage, identity, repo string, gen uint64) (string, error) {
	if s == nil {
		return "", errors.New("run lease registry unavailable")
	}
	candidates := []string{spekHubRunWorktreePath(identity, runKey), runStageWorktreePath(identity, runKey, stage, gen)}
	if strings.TrimSpace(identity) != "" && strings.TrimSpace(repo) != "" {
		candidates = append(candidates, filepath.Join(currentAgentWorkspaceRoot(), identity, filepath.FromSlash(strings.TrimSpace(repo))))
	}
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		info, err := os.Stat(candidate)
		if err == nil && info.IsDir() {
			return candidate, nil
		}
	}
	return "", nil
}

// VisitActiveStageLeases calls visit for every lease that carries a stage,
// expired or not: the runner decides what expiry means.
func (s *Server) VisitActiveStageLeases(visit func(runKey, key, stage, identity, taskID, repo string, gen uint64, expiresAt time.Time)) error {
	if s == nil || s.contributeHub == nil {
		return errors.New("run lease registry unavailable")
	}
	h := s.contributeHub
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	for _, l := range h.leases {
		if l == nil || l.stage == "" || l.expiresAt.IsZero() {
			continue
		}
		key := leaseWorkKey(l)
		visit(runKeyOfLease(key, l.repo), key, l.stage, l.identity, l.taskID, l.repo, l.gen, l.expiresAt)
	}
	return nil
}

// AdvanceStageLease persists the receipt for the lease's current generation,
// records a stage_receipt timeline event on the lease's journey, and then
// advances the lease to stage `to` through the same path the API uses (so the
// stage_completed hook, CEL trigger, and lease_stage_advanced audit fire
// exactly as a manual advance would).
func (s *Server) AdvanceStageLease(identity, taskID, to string, now time.Time, receipt []byte, attrs map[string]string) error {
	if s == nil || s.contributeHub == nil {
		return errors.New("run lease registry unavailable")
	}
	h := s.contributeHub
	h.leaseMu.Lock()
	l := h.leaseForLocked(identity, taskID)
	var key, stage string
	var gen uint64
	if l != nil {
		key, stage, gen = leaseWorkKey(l), l.stage, l.gen
	}
	h.leaseMu.Unlock()
	if l == nil {
		return fmt.Errorf("lease not found for %s", taskID)
	}
	runKey := attrs[stageAttrRunKey]
	if runKey == "" {
		runKey = runKeyOfLease(key, l.repo)
	}
	path, err := writeStageReceipt(runKey, stage, gen, receipt)
	if err != nil {
		return err
	}
	eventAttrs := make(map[string]string, len(attrs)+5)
	for k, v := range attrs {
		if k == stageAttrArtifactBody {
			continue
		}
		eventAttrs[k] = v
	}
	if l.triageVerdict != "" {
		eventAttrs[stageAttrTriageVerdict] = l.triageVerdict
	}
	if l.triageRationale != "" {
		eventAttrs[stageAttrTriageRationale] = l.triageRationale
	}
	if stage == StageSpec {
		if store, epic := s.findRunEpic(runKey); epic != nil {
			if epic.Meta(planning.MetaDesignVia) == planning.DesignViaSpektacular {
				body := attrs[stageAttrArtifactBody]
				digest := attrs[stageAttrReceipt]
				if strings.TrimSpace(body) != "" {
					digest = designArtifactDigest(body)
				}
				// Best-effort: the digest is stored only on success, so a failed
				// forge write is retried on the next advance without blocking it.
				if err := s.postDesignArtifact(context.Background(), store, epic, digest, body); err != nil {
					s.logger.Warn("[runs] design artifact comment failed", "run", runKey, "epic", epic.ID, "error", err)
					s.recordDesignArtifactFailed(runKey, epic.ID, l.identity, err, now)
				}
			}
		}
	}
	eventAttrs[stageAttrStage] = stage
	eventAttrs[stageAttrGen] = strconv.FormatUint(gen, 10)
	eventAttrs[stageAttrPath] = path
	// Recorded before the stage can move: a reader that sees the next stage
	// must also find this receipt.
	s.LifecycleTimeline().Record(timeline.Event{
		IssueRef: key,
		Kind:     timeline.KindStageReceipt,
		Agent:    l.identity,
		At:       now.UnixMilli(),
		Attrs:    eventAttrs,
	})
	// Checkpoints park the just-finished stage before the next boundary. Holding
	// is not an error - the stage did its work and the receipt stands - so the
	// lease is extended and the runner is told nothing went wrong.
	if s.stageCheckpointHolds(runKey, stage, to) {
		if err := s.extendHeldCheckpointLease(identity, taskID, stage, now); err != nil {
			return err
		}
		s.logger.Info("[runs] holding stage until checkpoint approval", "run", runKey, "stage", stage, "task", taskID)
		return nil
	}
	advanced, err := h.advanceLeaseStage(identity, taskID, to, now)
	if err != nil {
		return err
	}
	if stage == StageSpec {
		if decision := s.runCheckpointPolicy(StageSpec); !decision.blocks {
			s.recordRunCheckpointAutoApproval(runKey, "", StageSpec, advanced.gen, now, decision)
			// A disabled Spec checkpoint still has to open Gate 1 on a
			// design-mode epic, or the run reaches plan with the design
			// still pending (hivecommons/hive#9181).
			if store, epic := s.findRunEpic(runKey); epic != nil {
				if err := s.approveRunDesign(context.Background(), store, epic.ID, runKey, runCheckpointAutoActor); err != nil {
					s.logger.Warn("[runs] auto-approving design at disabled spec checkpoint failed", "run", runKey, "epic", epic.ID, "error", err)
				}
			}
		}
	}
	return nil
}

// RefuseStageLease records that the runner declined to advance a stage (a
// final artifact went back to draft, or the document it was bound to
// vanished) so an operator can see why the run is parked.
func (s *Server) RefuseStageLease(taskID string, attrs map[string]string) {
	if s == nil {
		return
	}
	fields := make([]any, 0, 2*len(attrs))
	for k, v := range attrs {
		fields = append(fields, k, v)
	}
	s.AgentAuditSink().Record("system", agentaudit.AuditLeaseStageRefused, taskID, agentaudit.Fields(fields...))
	eventAttrs := make(map[string]string, len(attrs)+1)
	for k, v := range attrs {
		eventAttrs[k] = v
	}
	if attrs[stageAttrReason] == planning.WaitingReasonStalePlan {
		eventAttrs[planning.MetaRunWaitingOn] = worksource.RunWaitingOnHuman
		runKey := attrs[stageAttrRunKey]
		if store, epic := s.findRunEpic(runKey); store != nil && epic != nil {
			_ = store.SetMetadata(epic.ID, planning.MetaRunWaitingOn, worksource.RunWaitingOnHuman)
			_ = store.SetMetadata(epic.ID, planning.MetaRunWaitingReason, planning.WaitingReasonStalePlan)
		}
	}
	if runKey := attrs[stageAttrRunKey]; runKey != "" {
		s.LifecycleTimeline().Record(timeline.Event{
			IssueRef: runKey,
			Kind:     timeline.KindBlocked,
			At:       time.Now().UnixMilli(),
			Attrs:    eventAttrs,
		})
	}
	s.logger.Warn("[spektacular] refusing to advance stage", "task", taskID,
		"run", attrs[stageAttrRunKey], "stage", attrs[stageAttrStage], "gen", attrs[stageAttrGen], "reason", attrs[stageAttrReason])
}

func (s *Server) RecordStageProgress(runKey, taskID string, attrs map[string]string, at time.Time) {
	if s == nil {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	eventAttrs := make(map[string]string, len(attrs)+1)
	for k, v := range attrs {
		if v != "" {
			eventAttrs[k] = v
		}
	}
	if eventAttrs[stageAttrRunKey] == "" && strings.TrimSpace(runKey) != "" {
		eventAttrs[stageAttrRunKey] = strings.TrimSpace(runKey)
	}
	s.LifecycleTimeline().Record(timeline.Event{
		IssueRef: strings.TrimSpace(runKey),
		Kind:     timeline.KindProgress,
		Agent:    eventAttrs["identity"],
		At:       at.UnixMilli(),
		Attrs:    eventAttrs,
	})
	s.logger.Info("[spektacular] stage progress", "run", runKey, "task", taskID,
		"stage", eventAttrs[stageAttrStage], "gen", eventAttrs[stageAttrGen],
		"event", eventAttrs["event"], "artifact", eventAttrs[stageAttrArtifact],
		"document_status", eventAttrs[stageAttrDocumentStatus])
}

// escalateStageLease records the hub executor's decision escalation for a
// stage that spent runs.max_stage_retries (#9143): an audit entry and a
// timeline block so the run shows up as waiting on a human.
func (s *Server) escalateStageLease(runKey string, at time.Time, attrs map[string]string) {
	if s == nil {
		return
	}
	fields := make([]any, 0, 2*len(attrs))
	for k, v := range attrs {
		fields = append(fields, k, v)
	}
	s.AgentAuditSink().Record("system", agentaudit.AuditLeaseStageEscalated, runKey, agentaudit.Fields(fields...))
	eventAttrs := make(map[string]string, len(attrs))
	for k, v := range attrs {
		eventAttrs[k] = v
	}
	s.LifecycleTimeline().Record(timeline.Event{
		IssueRef: runKey,
		Kind:     timeline.KindBlocked,
		At:       at.UnixMilli(),
		Attrs:    eventAttrs,
	})
	s.logger.Warn("[spektacular] stage escalated", "run", runKey,
		"stage", attrs[stageAttrStage], "gen", attrs[stageAttrGen], "attempts", attrs[stageAttrAttempts],
		"severity", attrs[stageAttrSeverity], "reason", attrs[stageAttrReason])
}

// writeStageReceipt persists the receipt bytes and returns the path.
func writeStageReceipt(runKey, stage string, gen uint64, receipt []byte) (string, error) {
	dir := filepath.Join(runReceiptsDir, sanitizeReceiptSegment(runKey))
	if err := os.MkdirAll(dir, receiptDirMode); err != nil {
		return "", fmt.Errorf("creating receipt dir: %w", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-gen%d.json", stage, gen))
	if err := os.WriteFile(path, receipt, receiptFileMode); err != nil {
		return "", fmt.Errorf("writing receipt: %w", err)
	}
	return path, nil
}

// sanitizeReceiptSegment keeps a run key usable as one directory name.
func sanitizeReceiptSegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}

// findRunEpic locates the epic bound to runKey across the bead stores.
func (s *Server) findRunEpic(runKey string) (*beads.Store, *beads.Bead) {
	if s == nil || s.deps == nil {
		return nil, nil
	}
	for _, store := range s.deps.BeadStores {
		if store == nil {
			continue
		}
		for _, b := range store.List(beads.ListFilter{}) {
			if b.Type == beads.TypeEpic && (b.Meta(planning.MetaRunKey) == runKey || b.ExternalRef == runKey) {
				return store, b
			}
		}
	}
	return nil, nil
}

// runPlanSource is the MetaSource value stamped on epics minted from a
// plan when no engine name is supplied.
const runPlanSource = "spektacular"

// ImportRunPlan admits a final engine plan as a DRAFT Hive plan: the
// task-list text the runner rendered from Spektacular's export is decomposed
// with AutoApprove false, so children stay gated until ApprovePlan and no
// model is asked to redecompose an already-structured plan. The epic is found
// by its run_key metadata (or created bound to the run key). Importing the
// same plan again is a no-op (idempotent across ticks) apart from retrying
// the Wavefront fan-out of an approved plan that has none yet; a regenerated plan
// replaces the previously imported one and returns the epic to draft. The
// optional engine name stamps MetaSource; omitted names retain the Spektacular
// default. An epic that already carries children from some other planner is
// left alone.
func (s *Server) ImportRunPlan(runKey, repo, taskList string, engineName ...string) error {
	if s == nil {
		return errors.New("no server")
	}
	source := runPlanSource
	if len(engineName) > 1 {
		return errors.New("at most one planning engine name is required")
	}
	if len(engineName) == 1 {
		source = strings.TrimSpace(engineName[0])
		if source == "" {
			return errors.New("planning engine name is required")
		}
	}
	store, epic := s.findRunEpic(runKey)
	designPlanImport := epic != nil && epic.Meta(planning.MetaDesignVia) == planning.DesignViaSpektacular && epic.Meta(planning.MetaRunKey) == runKey
	// Never take over a run epic owned by another planner, even when its
	// plan-status marker is absent. Keep lookup shared with approval/reset.
	if epic != nil && epic.Meta(planning.MetaSource) != "" && epic.Meta(planning.MetaSource) != source && !designPlanImport {
		return nil
	}
	if epic == nil {
		var name string
		store, name = s.planEpicStore()
		if store == nil {
			return errors.New("no bead store configured for plan import")
		}
		created, err := store.Create(runKey, beads.TypeEpic, beads.PriorityMedium, name, runKey)
		if err != nil {
			return fmt.Errorf("creating run epic: %w", err)
		}
		if err := store.MarkHiveFiled(created.ID); err != nil {
			return fmt.Errorf("stamping run epic provenance: %w", err)
		}
		for key, value := range map[string]string{
			planning.MetaRunKey:    runKey,
			planning.MetaIssueRepo: repo,
			planning.MetaSource:    source,
		} {
			if value == "" {
				continue
			}
			if err := store.SetMetadata(created.ID, key, value); err != nil {
				return fmt.Errorf("tagging run epic: %w", err)
			}
		}
		epic, _ = store.Get(created.ID)
	}
	digest := runPlanDigest(taskList)
	imported := epic.Meta(runPlanDigestMeta)
	if imported == digest {
		// A fan-out that failed after the import is retried here, or the
		// remaining waves are never created (hivecommons/hive#10089).
		return s.fanOutApprovedRunPlan(context.Background(), store, epic.ID, runKey)
	}
	previous := runPlanChildren(store, epic.ID)
	if imported == "" && len(previous) > 0 && !designPlanImport {
		return nil
	}
	// Epics bound by external ref may predate run metadata. Record their
	// producing engine too, without retagging an already imported plan.
	if epic.Meta(planning.MetaSource) == "" {
		if err := store.SetMetadata(epic.ID, planning.MetaSource, source); err != nil {
			return fmt.Errorf("tagging run epic: %w", err)
		}
	}
	result, err := planning.DecomposeFromOutput(store, epic, taskList, planning.Options{AutoApprove: false, Replace: true})
	if err != nil {
		return fmt.Errorf("importing %s plan: %w", source, err)
	}
	for _, child := range previous {
		if child.Status == beads.StatusClosed || child.Status == beads.StatusDone {
			continue
		}
		if err := planning.RemoveChild(store, epic.ID, child.ID); err != nil {
			return fmt.Errorf("retiring superseded run plan: %w", err)
		}
	}
	if err := store.SetMetadata(epic.ID, runPlanDigestMeta, digest); err != nil {
		return fmt.Errorf("recording run plan digest: %w", err)
	}
	// The replaced plan's waves are not this plan's; it fans out afresh once
	// approved.
	if epic.Meta(planning.MetaRunWaveIDs) != "" {
		if err := store.UnsetMetadata(epic.ID, planning.MetaRunWaveIDs); err != nil {
			return fmt.Errorf("clearing superseded run wave ids: %w", err)
		}
	}
	// The hive writes the imported children under the architect actor; stamp
	// them so kick outcomes do not count them as architect work
	// (hivecommons/hive#20487).
	for _, child := range result.Children {
		if child == nil {
			continue
		}
		if err := store.MarkHiveFiled(child.ID); err != nil {
			return fmt.Errorf("stamping plan child provenance: %w", err)
		}
	}
	if updated, err := store.Get(epic.ID); err == nil {
		epic = updated
	}
	// A disabled plan checkpoint approves the freshly imported plan here, with
	// `auto` recorded as the approving actor (hivecommons/hive#8550).
	if decision := s.runCheckpointPolicy(StagePlan); !decision.blocks {
		if err := s.autoApproveRunCheckpoint(store, epic, runKey, StagePlan, decision); err != nil {
			return err
		}
	}
	return s.fanOutApprovedRunPlan(context.Background(), store, epic.ID, runKey)
}

// runPlanDigestMeta records which Spektacular task list a run epic's plan was
// imported from, so a regenerated plan is re-imported and a repeat is not.
const runPlanDigestMeta = "run_plan_digest"

// runPlanDigestReplan marks an imported plan as superseded by an owner reset;
// it never equals a real digest, so the next import replaces the plan.
const runPlanDigestReplan = "replan"

func runPlanDigest(taskList string) string {
	sum := sha256.Sum256([]byte(taskList))
	return hex.EncodeToString(sum[:])
}

func runPlanChildren(store *beads.Store, epicID string) []*beads.Bead {
	var out []*beads.Bead
	for _, b := range store.List(beads.ListFilter{}) {
		if b.Meta(planning.MetaParentEpic) == epicID {
			out = append(out, b)
		}
	}
	return out
}

// resetRunPlanForReplan runs when an owner resets a run back to the plan stage
// (or earlier): the old plan goes back to draft so the re-run plan stage is
// held for review again, and the import digest is invalidated so the
// regenerated plan replaces the old one even when its text is unchanged.
func (s *Server) resetRunPlanForReplan(runKey string) error {
	store, epic := s.findRunEpic(runKey)
	if epic == nil {
		return nil
	}
	if epic.Meta(planning.MetaPlanStatus) == planning.PlanStatusApproved {
		if err := planning.RejectPlan(store, epic.ID); err != nil {
			return err
		}
	}
	return supersedeRunPlanImport(store, epic)
}

// resetRunDesignForRespec runs when an owner resets a run back to the spec
// stage: the rejected design artifact digest is forgotten so the spec the
// re-run Spec stage drafts is posted to the work item again even when its text
// is unchanged, as rejecting the Spec checkpoint already does - otherwise the
// reset silently leaves the owner reading the superseded artifact
// (hivecommons/hive#10062).
func (s *Server) resetRunDesignForRespec(runKey string) error {
	store, epic := s.findRunEpic(runKey)
	if epic == nil || epic.Meta(planning.MetaDesignVia) != planning.DesignViaSpektacular {
		return nil
	}
	return clearDesignArtifactDigest(store, epic.ID)
}

// supersedeRunPlanImport invalidates a run epic's import digest so the next
// plan ImportRunPlan receives replaces the superseded one even when its text
// is unchanged. An epic with no imported plan is left alone.
func supersedeRunPlanImport(store *beads.Store, epic *beads.Bead) error {
	if store == nil || epic == nil || epic.Meta(runPlanDigestMeta) == "" {
		return nil
	}
	return store.SetMetadata(epic.ID, runPlanDigestMeta, runPlanDigestReplan)
}

// fanOutApprovedRunPlan fans an approved, not yet fanned-out run plan out
// into implementation leases. A draft plan is left alone: its implement
// leases would outrank the plan lease parked at the checkpoint and mask it
// from the owner (hivecommons/hive#10089). Recorded wave ids mark a plan
// already fanned out.
func (s *Server) fanOutApprovedRunPlan(ctx context.Context, store *beads.Store, epicID, runKey string) error {
	if s == nil || s.deps == nil || s.deps.RunFanout == nil || store == nil || epicID == "" || strings.TrimSpace(runKey) == "" {
		return nil
	}
	epic, err := store.Get(epicID)
	if err != nil || epic.Meta(planning.MetaPlanStatus) != planning.PlanStatusApproved || epic.Meta(planning.MetaRunWaveIDs) != "" {
		return nil
	}
	var children []*beads.Bead
	for _, child := range runPlanChildren(store, epicID) {
		if child.Status != beads.StatusClosed && child.Status != beads.StatusDone {
			children = append(children, child)
		}
	}
	if len(children) == 0 {
		return nil
	}
	repos := reposFromPlanChildren(store, children)
	if len(repos) == 0 {
		return nil
	}
	waveIDs, err := s.deps.RunFanout(ctx, runKey, repos)
	if err != nil {
		return fmt.Errorf("fanning out run plan: %w", err)
	}
	if len(waveIDs) == 0 {
		return nil
	}
	if err := store.SetMetadata(epicID, planning.MetaRunWaveIDs, strings.Join(waveIDs, ",")); err != nil {
		return fmt.Errorf("recording run wave ids: %w", err)
	}
	return nil
}

func reposFromPlanChildren(store *beads.Store, children []*beads.Bead) []string {
	seen := map[string]bool{}
	var repos []string
	for _, child := range children {
		if child == nil {
			continue
		}
		latest, err := store.Get(child.ID)
		if err == nil && latest != nil {
			child = latest
		}
		repo := strings.TrimSpace(child.Meta(planning.MetaPlanRepo))
		key := strings.ToLower(repo)
		if repo == "" || seen[key] {
			continue
		}
		seen[key] = true
		repos = append(repos, repo)
	}
	return repos
}

// CreateImplementationLease is the worksource.RunFanoutLeaseCreator endpoint
// used by cmd/hive when wavefront fan-out is enabled.
func (s *Server) CreateImplementationLease(_ context.Context, lease worksource.RunImplementationLease) error {
	if s == nil || s.contributeHub == nil {
		return errors.New("run lease registry unavailable")
	}
	runKey := strings.TrimSpace(lease.RunKey)
	repo := strings.TrimSpace(lease.Repo)
	if runKey == "" || repo == "" || lease.Wave <= 0 {
		return errors.New("run key, repo, and wave are required")
	}
	stage := strings.TrimSpace(lease.Stage)
	if stage == "" {
		stage = StageImplement
	}
	if stage != StageImplement {
		return fmt.Errorf("fan-out implementation lease stage %q is not supported", stage)
	}
	taskID := runFanoutTaskPrefix + sanitizeReceiptSegment(runKey) + "-wave-" + strconv.Itoa(lease.Wave) + "-" + sanitizeReceiptSegment(repo)
	key := repo + "!" + runKey + ":" + stage
	return s.contributeHub.recordLeaseForKeyStage(runFanoutIdentity, taskID, repo, 0, key, "contributor", stage, uint64(lease.Wave), time.Now())
}

// runPlanApproved reports whether the run's imported plan has been approved.
func (s *Server) runPlanApproved(runKey string) bool {
	_, epic := s.findRunEpic(runKey)
	return epic != nil && epic.Meta(planning.MetaPlanStatus) == planning.PlanStatusApproved
}

// runSpecApproved reports whether the run's imported design artifact has been
// approved through the Spec checkpoint.
func (s *Server) runSpecApproved(runKey string) bool {
	_, epic := s.findRunEpic(runKey)
	return epic != nil && epic.Meta(planning.MetaDesignVia) == planning.DesignViaSpektacular && planning.DesignStatus(epic) == planning.DesignStatusApproved
}

// runCheckpointApproved reports whether the checkpoint gate for stage may open.
func (s *Server) runCheckpointApproved(runKey, stage string) bool {
	switch stage {
	case StageSpec:
		return s.runSpecApproved(runKey)
	case StagePlan:
		return s.runPlanApproved(runKey)
	default:
		return true
	}
}

// stageCheckpointHolds reports whether an advance across a stage checkpoint
// must wait for a human approval.
func (s *Server) stageCheckpointHolds(runKey, stage, to string) bool {
	if (stage != StageSpec || to != StagePlan) && (stage != StagePlan || to != StageImplement) {
		return false
	}
	decision := s.runCheckpointPolicy(stage)
	return decision.blocks && !s.runCheckpointApproved(runKey, stage)
}

// runCheckpointStageHeld reports whether a stage has already produced its
// receipt and is now parked at a blocking checkpoint. Before the receipt exists,
// the stage is still executable work and must remain claimable.
func (s *Server) runCheckpointStageHeld(runKey, stage string, gen uint64) bool {
	_, held := s.runCheckpointHeldSince(runKey, stage, gen)
	return held
}

// runCheckpointHeldSince is runCheckpointStageHeld plus the moment the hold
// began: the write time of the receipt that parked the stage.
func (s *Server) runCheckpointHeldSince(runKey, stage string, gen uint64) (time.Time, bool) {
	if stage != StageSpec && stage != StagePlan {
		return time.Time{}, false
	}
	decision := s.runCheckpointPolicy(stage)
	if !decision.blocks || s.runCheckpointApproved(runKey, stage) {
		return time.Time{}, false
	}
	path := filepath.Join(runReceiptsDir, sanitizeReceiptSegment(runKey), fmt.Sprintf("%s-gen%d.json", stage, gen))
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime(), true
}

// heldSpecCheckpointLease returns the live lease holding run key at a spec
// checkpoint its receipt has already parked. It is how a spec run admitted
// without a Spektacular design epic (triage, non-design POST /api/runs/spec,
// nous, inception) is recognised as awaiting review (hivecommons/hive#9182):
// the epic-based signals never fire for such a run.
func (s *Server) heldSpecCheckpointLease(key string, now time.Time) (taskLease, bool) {
	if s == nil || s.contributeHub == nil {
		return taskLease{}, false
	}
	l, ok := s.contributeHub.runLeaseHolder(key, now)
	if !ok || l.stage != StageSpec {
		return taskLease{}, false
	}
	if !s.runCheckpointStageHeld(runKeyOfLease(leaseWorkKey(&l), l.repo), StageSpec, l.gen) {
		return taskLease{}, false
	}
	return l, true
}

// extendHeldCheckpointLease pushes a held lease's expiry out to the checkpoint
// wait budget so the hold survives until an owner can act on it. A lease that
// has already left the held stage is left alone.
func (s *Server) extendHeldCheckpointLease(identity, taskID, stage string, now time.Time) error {
	if s == nil || s.contributeHub == nil {
		return errors.New("run lease registry unavailable")
	}
	h := s.contributeHub
	h.leaseMu.Lock()
	l := h.leaseForLocked(identity, taskID)
	if l == nil {
		h.leaseMu.Unlock()
		return fmt.Errorf("%w for %s", errLeaseNotFound, taskID)
	}
	if l.stage != stage {
		h.leaseMu.Unlock()
		return nil
	}
	prev := l.expiresAt
	until := now.Add(s.runCheckpointHoldDuration())
	if l.expiresAt.Before(until) {
		l.expiresAt = until
	}
	if err := h.saveLeasesLocked(); err != nil {
		l.expiresAt = prev
		h.leaseMu.Unlock()
		return fmt.Errorf("persisting held %s lease for %s: %w", stage, taskID, err)
	}
	h.leaseMu.Unlock()
	return nil
}

// runCheckpointHoldDuration is the checkpoint wait budget, floored at leaseTTL
// so a short configured timeout can never shorten a lease below its normal
// life.
func (s *Server) runCheckpointHoldDuration() time.Duration {
	seconds := config.DefaultRunsWaitTimeoutSeconds
	if s != nil && s.deps != nil && s.deps.Config != nil {
		seconds = s.deps.Config.Runs.EffectiveWaitTimeoutSeconds()
	}
	d := time.Duration(seconds) * time.Second
	if d < leaseTTL {
		return leaseTTL
	}
	return d
}

// ensureRunPlanApproved reports whether implement may be offered: either the
// plan is already approved, or the implement checkpoint is disabled and the
// plan is auto-approved here with `auto` recorded as the actor.
func (s *Server) ensureRunPlanApproved(runKey string, gen uint64) bool {
	store, epic := s.findRunEpic(runKey)
	if epic == nil {
		return false
	}
	if epic.Meta(planning.MetaPlanStatus) == planning.PlanStatusApproved {
		return true
	}
	decision := s.runCheckpointPolicy(StageImplement)
	if decision.blocks {
		return false
	}
	if err := s.autoApproveRunCheckpointWithGen(store, epic, runKey, StageImplement, gen, decision); err != nil {
		s.logger.Warn("[runs] auto-approve checkpoint failed", "run", runKey, "stage", StageImplement, "error", err)
		return false
	}
	return true
}

func (s *Server) autoApproveRunCheckpoint(store *beads.Store, epic *beads.Bead, runKey, stage string, decision runCheckpointPolicy) error {
	gen := s.activeRunStageGen(runKey, stage, time.Now())
	return s.autoApproveRunCheckpointWithGen(store, epic, runKey, stage, gen, decision)
}

// AutoApproveRunPlanCheckpointForACMM approves a Spek run's plan only after the
// run checkpoint policy has explicitly opened that gate. It is the governor's
// bridge from the ACMM pack's plan_auto_approve knob to the dashboard timeline:
// absent runs.checkpoints.plan still holds, while an explicit false records the
// same `auto` approval provenance as other disabled-checkpoint paths.
func (s *Server) AutoApproveRunPlanCheckpointForACMM(store *beads.Store, epic *beads.Bead, runKey string, acmmLevel int) error {
	decision := s.runCheckpointPolicy(StagePlan)
	if decision.blocks {
		return fmt.Errorf("run checkpoint %s still blocks", StagePlan)
	}
	decision.reason = strings.TrimSpace(decision.reason)
	if decision.reason == "" {
		decision.reason = runCheckpointDisabledReason
	}
	decision.reason = fmt.Sprintf("%s; ACMM L%d plan_auto_approve", decision.reason, acmmLevel)
	return s.autoApproveRunCheckpoint(store, epic, runKey, StagePlan, decision)
}

func (s *Server) autoApproveRunCheckpointWithGen(store *beads.Store, epic *beads.Bead, runKey, stage string, gen uint64, decision runCheckpointPolicy) error {
	if store == nil || epic == nil {
		return errors.New("run plan unavailable for checkpoint auto-approval")
	}
	if epic.Meta(planning.MetaPlanStatus) == planning.PlanStatusApproved {
		return nil
	}
	if err := planning.ApprovePlan(store, epic.ID); err != nil {
		return fmt.Errorf("auto-approving %s checkpoint for %s: %w", stage, runKey, err)
	}
	s.recordRunCheckpointAutoApproval(runKey, epic.ID, stage, gen, time.Now(), decision)
	if err := s.fanOutApprovedRunPlan(context.Background(), store, epic.ID, runKey); err != nil {
		s.logger.Warn("[runs] fanning out auto-approved run plan failed", "run", runKey, "epic", epic.ID, "error", err)
	}
	return nil
}

// recordRunCheckpointAutoApproval leaves the paper trail for an approval no
// human made: who (auto), which config said the checkpoint was off, and why.
func (s *Server) recordRunCheckpointAutoApproval(runKey, epicID, stage string, gen uint64, at time.Time, decision runCheckpointPolicy) {
	if s == nil {
		return
	}
	if decision.source == "" {
		decision.source = "runtime config"
	}
	detail := auditDetail("epic", epicID, "run", runKey, "surface", "plan", "stage", stage, runCheckpointConfigSourceKey, decision.source, runCheckpointReasonKey, decision.reason)
	s.audit.Log(runCheckpointAutoActor, "plan_approve", detail, planning.ArchitectAgentName)
	s.recordRunCheckpointApproval(runKey, epicID, stage, runCheckpointAutoActor, gen, at, map[string]string{
		runCheckpointConfigSourceKey: decision.source,
		runCheckpointReasonKey:       decision.reason,
	})
}

func (s *Server) recordRunCheckpointApproval(runKey, epicID, stage, actor string, gen uint64, at time.Time, extra map[string]string) {
	if s == nil || strings.TrimSpace(runKey) == "" {
		return
	}
	if actor == "" {
		actor = "unknown"
	}
	if at.IsZero() {
		at = time.Now()
	}
	attrs := map[string]string{
		stageAttrRunKey:       runKey,
		stageAttrStage:        stage,
		runCheckpointActorKey: actor,
		runCheckpointStageAttr(stage, runCheckpointActorKey): actor,
	}
	if gen > 0 {
		attrs[stageAttrGen] = strconv.FormatUint(gen, 10)
		attrs[runCheckpointStageAttr(stage, stageAttrGen)] = strconv.FormatUint(gen, 10)
	}
	if epicID != "" {
		attrs[runCheckpointEpicKey] = epicID
		attrs[runCheckpointStageAttr(stage, runCheckpointEpicKey)] = epicID
	}
	for k, v := range extra {
		if strings.TrimSpace(v) != "" {
			attrs[k] = v
			attrs[runCheckpointStageAttr(stage, k)] = v
		}
	}
	s.LifecycleTimeline().Record(timeline.Event{
		IssueRef: runKey,
		Kind:     timeline.KindStageApproval,
		Agent:    actor,
		At:       at.UnixMilli(),
		Attrs:    attrs,
	})
}

func runCheckpointStageAttr(stage, key string) string {
	stage = strings.TrimSpace(strings.ToLower(stage))
	key = strings.TrimSpace(key)
	if stage == "" || key == "" {
		return key
	}
	return key + "_" + stage
}

func (s *Server) activeRunStageGen(runKey, stage string, now time.Time) uint64 {
	var gen uint64
	_ = s.VisitActiveStageLeases(func(rk, _, st, _, _, repo string, g uint64, expiresAt time.Time) {
		if gen != 0 || !s.sameRunKey(runKey, rk, repo) || st != stage || now.After(expiresAt) {
			return
		}
		gen = g
	})
	return gen
}

// runKeyForEpic resolves the canonical run key an epic belongs to, preferring
// an explicit MetaRunKey over the issue repo/number pair.
func (s *Server) runKeyForEpic(repo, number, runKey string) string {
	if ref, ok := worksource.ParseKey(runKey); ok && ref.Number > 0 {
		return worksource.Ref{Repo: s.qualifyRunRepo(ref.Repo), Number: ref.Number}.Key()
	}
	if repo != "" && number != "" {
		return s.canonicalRunKey(repo, atoiOrZero(number), "", "")
	}
	return strings.TrimSpace(runKey)
}

// advanceApprovedPlanLease releases the lease AdvanceStageLease parked at the
// plan checkpoint, once the plan has actually been approved. A run with no
// live held plan lease is a no-op, not an error.
func (s *Server) advanceApprovedPlanLease(runKey, epicID, actor string, now time.Time) error {
	_, err := s.advanceCheckpointLease(runKey, epicID, StagePlan, StageImplement, 0, actor, now)
	if errors.Is(err, errRunCheckpointNotHeld) {
		return nil
	}
	return err
}

// advanceCheckpointLease moves the run's live fromStage lease to toStage and
// records the stage approval. A non-zero gen pins the generation the approver
// reviewed, checked again under leaseMu. With no matching live lease it returns
// errRunCheckpointNotHeld, so a checkpoint decision can never report success
// without a transition; callers for which that is benign filter it.
func (s *Server) advanceCheckpointLease(runKey, epicID, fromStage, toStage string, gen uint64, actor string, now time.Time) (string, error) {
	if s == nil || s.contributeHub == nil || runKey == "" {
		return "", errRunCheckpointNotHeld
	}
	var identity, taskID, leaseRunKey string
	var leaseGen uint64
	found := false
	err := s.VisitActiveStageLeases(func(rk, key, stage, id, task, repo string, g uint64, expiresAt time.Time) {
		// runKey may be the canonical run key or, for a run without a numbered
		// issue, the lease work key the runs API reports as Run.Key.
		if found || (key != runKey && !s.sameRunKey(runKey, rk, repo)) || stage != fromStage || now.After(expiresAt) || (gen != 0 && g != gen) {
			return
		}
		identity, taskID, leaseRunKey, leaseGen, found = id, task, rk, g, true
	})
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("%w: no live %s lease for %s", errRunCheckpointNotHeld, fromStage, runKey)
	}
	if _, err := s.contributeHub.advanceLeaseStageFromGen(identity, taskID, toStage, leaseGen, now, now.Add(time.Millisecond)); err != nil {
		return "", err
	}
	s.recordRunCheckpointApproval(leaseRunKey, epicID, fromStage, actor, leaseGen, now, nil)
	return leaseRunKey, nil
}

// retryCheckpointLease is the reject counterpart of advanceCheckpointLease: it
// finds the run's live stage lease at the reviewed generation and, when that
// generation's receipt has parked it at the checkpoint, re-mints it so the
// stage is drafted again. A stage still drafting (no receipt) is left alone
// and reports false. With no matching live lease it returns
// errRunCheckpointNotHeld, so a reject never answers success for a run whose
// lease it could not find (hivecommons/hive#10063).
func (s *Server) retryCheckpointLease(runKey, stage string, gen uint64, now time.Time) (bool, error) {
	if s == nil || s.contributeHub == nil || runKey == "" {
		return false, errRunCheckpointNotHeld
	}
	var identity, taskID, leaseRunKey string
	found := false
	err := s.VisitActiveStageLeases(func(rk, key, st, id, task, repo string, g uint64, expiresAt time.Time) {
		if found || (key != runKey && !s.sameRunKey(runKey, rk, repo)) || st != stage || now.After(expiresAt) || g != gen {
			return
		}
		identity, taskID, leaseRunKey, found = id, task, rk, true
	})
	if err != nil {
		return false, err
	}
	if !found {
		return false, fmt.Errorf("%w: no live %s lease for %s at gen %d", errRunCheckpointNotHeld, stage, runKey, gen)
	}
	if !s.runCheckpointStageHeld(leaseRunKey, stage, gen) {
		return false, nil
	}
	if _, err := s.contributeHub.retryLeaseStage(identity, taskID, gen, now); err != nil {
		return false, err
	}
	return true, nil
}

// approveRunDesign records a crossed Spec checkpoint on the run's Spektacular
// design epic. It is idempotent. The lease move that precedes it is the
// authoritative transition, so the forge signal (approved label / status) is
// best effort: a failure is logged, audited, and put on the run's timeline
// instead of undoing or failing an approval that already happened.
func (s *Server) approveRunDesign(ctx context.Context, store *beads.Store, epicID, runKey, actor string) error {
	if store == nil || epicID == "" {
		return nil
	}
	epic, err := store.Get(epicID)
	if err != nil {
		return err
	}
	if epic.Meta(planning.MetaDesignVia) != planning.DesignViaSpektacular || planning.DesignStatus(epic) == planning.DesignStatusApproved {
		return nil
	}
	if err := planning.ApproveDesign(store, epicID); err != nil {
		return err
	}
	if s.deps == nil || s.deps.GHClient == nil {
		return nil
	}
	if err := s.applyDesignSignal(designWritebackContext(ctx, epic), issueFromEpic(epic), s.designConfig().ApprovedLabelOrDefault(), s.designApprovedStatus()); err != nil {
		s.logger.Warn("[runs] design approved but forge signal failed", "run", runKey, "epic", epicID, "error", err)
		s.audit.Log(actor, "design_signal_failed", auditDetail("epic", epicID, "run", runKey, "error", err.Error()), planning.ArchitectAgentName)
		s.LifecycleTimeline().Record(timeline.Event{
			IssueRef: runKey,
			Kind:     timeline.KindProgress,
			Agent:    actor,
			At:       time.Now().UnixMilli(),
			Attrs: map[string]string{
				stageAttrRunKey: runKey,
				stageAttrStage:  StageSpec,
				stageAttrReason: "design_signal_failed",
				"error":         err.Error(),
			},
		})
	}
	return nil
}

// recordDesignArtifactFailed puts a dropped design artifact comment where an
// owner can see it, exactly as a failed design signal already is: the advance
// stands and the next one retries the comment, but without an audit entry and
// a timeline note the only trace of a work item that never received the spec
// is a log line (hivecommons/hive#10094).
func (s *Server) recordDesignArtifactFailed(runKey, epicID, actor string, cause error, at time.Time) {
	if s == nil || cause == nil {
		return
	}
	if actor == "" {
		actor = "unknown"
	}
	if at.IsZero() {
		at = time.Now()
	}
	s.audit.Log(actor, "design_artifact_failed", auditDetail("epic", epicID, "run", runKey, "error", cause.Error()), planning.ArchitectAgentName)
	s.LifecycleTimeline().Record(timeline.Event{
		IssueRef: runKey,
		Kind:     timeline.KindProgress,
		Agent:    actor,
		At:       at.UnixMilli(),
		Attrs: map[string]string{
			stageAttrRunKey: runKey,
			stageAttrStage:  StageSpec,
			stageAttrReason: "design_artifact_failed",
			"error":         cause.Error(),
		},
	})
}

func (s *Server) activeRunStage(runKey string) string {
	if s == nil || s.contributeHub == nil || runKey == "" {
		return ""
	}
	stage := ""
	_ = s.VisitActiveStageLeases(func(rk, _, st, _, _, repo string, _ uint64, expiresAt time.Time) {
		if stage == "" && s.sameRunKey(runKey, rk, repo) && time.Now().Before(expiresAt) {
			stage = st
		}
	})
	return stage
}

// sameRunKey compares two run keys through their canonical form, so an
// unqualified `repo#7` matches the stored `org/repo#7`.
func (s *Server) sameRunKey(target, candidate, repo string) bool {
	target = strings.TrimSpace(target)
	candidate = strings.TrimSpace(candidate)
	if target == "" || candidate == "" {
		return false
	}
	if target == candidate {
		return true
	}
	return s.canonicalRunKey(repo, 0, target, "") == s.canonicalRunKey(repo, 0, candidate, "")
}

func (s *Server) runPlanHasWaves(runKey string) bool {
	_, epic := s.findRunEpic(runKey)
	return epic != nil && strings.TrimSpace(epic.Meta(planning.MetaRunWaveIDs)) != ""
}

// runStageAccessor is the dashboard's worksource.RunStageLeaseAccessor: the
// registry's current stage per run is offerable, except that `implement` is
// listed only once the imported plan is approved through ApprovePlan.
type runStageAccessor struct {
	s *Server
}

// RunStageAccessor exposes the lease registry to worksource.NewRunStageSource.
func (s *Server) RunStageAccessor() worksource.RunStageLeaseAccessor {
	return &runStageAccessor{s: s}
}

func (a *runStageAccessor) PendingRunStages(_ context.Context) ([]worksource.RunStage, error) {
	s := a.s
	out := []worksource.RunStage{}
	type pendingLease struct {
		runKey, stage, identity, repo string
		gen                           uint64
	}
	// Snapshot under leaseMu, decide afterwards: ensureRunPlanApproved may
	// auto-approve a plan and must not re-enter the lease lock from inside
	// the visit callback.
	var pending []pendingLease
	now := time.Now()
	err := s.VisitActiveStageLeases(func(runKey, _, stage, identity, _, repo string, gen uint64, expiresAt time.Time) {
		if now.After(expiresAt) {
			return
		}
		pending = append(pending, pendingLease{runKey: runKey, stage: stage, identity: identity, repo: repo, gen: gen})
	})
	if err != nil {
		return nil, err
	}
	for _, l := range pending {
		if s.deps != nil && s.deps.Config != nil && s.deps.Config.Runs.Spektacular.Enabled && s.deps.Config.Runs.Spektacular.HubExecutorEnabled() &&
			(l.stage == StageSpec || l.stage == StagePlan) {
			continue
		}
		if s.runCheckpointStageHeld(l.runKey, l.stage, l.gen) {
			continue
		}
		if s.stageExecutorExecuting(l.runKey, l.stage) {
			continue
		}
		if l.stage == StageImplement && !s.ensureRunPlanApproved(l.runKey, l.gen) {
			continue
		}
		if l.stage == StageImplement && l.identity != runFanoutIdentity && s.runPlanHasWaves(l.runKey) {
			continue
		}
		item := s.workItemContextForRun(l.runKey)
		title := firstRunNonEmpty(item.Title, l.runKey)
		out = append(out, worksource.RunStage{RunKey: l.runKey, Stage: l.stage, Repo: l.repo, Title: title, URL: item.URL})
	}
	return out, nil
}

func (s *Server) workItemContextForRun(runKey string) worksource.WorkItemContext {
	if s == nil || s.contributeHub == nil {
		return worksource.WorkItemContext{}
	}
	s.contributeHub.leaseMu.Lock()
	defer s.contributeHub.leaseMu.Unlock()
	for _, l := range s.contributeHub.leases {
		if l == nil || l.stage == "" {
			continue
		}
		if runKeyOfLease(leaseWorkKey(l), l.repo) == runKey {
			return l.workItem.Normalized()
		}
	}
	return worksource.WorkItemContext{}
}

// StageHasLiveLease reports whether a connection is currently working that
// exact run stage, in which case it must not be offered again.
func (a *runStageAccessor) StageHasLiveLease(_ context.Context, runKey, stage string) (bool, error) {
	s := a.s
	if s == nil || s.contributeHub == nil {
		return false, errors.New("run lease registry unavailable")
	}
	infos := s.contributeHub.currentTaskInfos()
	live := false
	err := s.VisitActiveStageLeases(func(rk, _, st, identity, taskID, _ string, _ uint64, _ time.Time) {
		if rk != runKey || st != stage {
			return
		}
		if s.stageExecutorExecuting(runKey, stage) {
			live = true
			return
		}
		if _, ok := infos[leaseKey(identity, taskID)]; ok {
			live = true
		}
	})
	return live, err
}
