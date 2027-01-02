package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/toolapprove"
	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/dashboard/collect"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/hub"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/ioscan"
	"github.com/hivecommons/hive/pkg/kickoutcome"
	"github.com/hivecommons/hive/pkg/loginscan"
	"github.com/hivecommons/hive/pkg/notify"
	"github.com/hivecommons/hive/pkg/planning"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/spokealerts"
	"github.com/hivecommons/hive/pkg/timeline"
	"github.com/hivecommons/hive/pkg/tokens"
	"github.com/hivecommons/hive/pkg/tracing"
	"github.com/hivecommons/hive/pkg/worksource"
	"go.opentelemetry.io/otel/attribute"
)

// buildRepoActivityWire maps the dashboard activity collector's per-repo
// snapshot into the plain hub wire structs the heartbeat carries. Kept here (in
// the one package that imports both hub and dashboard) so pkg/hub never has to
// import pkg/dashboard back — that would be an import cycle, since dashboard
// already imports hub. A field-by-field copy, mirroring how the fleet-stat
// scalars are lifted out of their snapshot at the beat's build site.
func buildRepoActivityWire(repos []collect.RepoActivity) []spoke.RepoActivityWire {
	if len(repos) == 0 {
		return nil
	}
	stat := func(s collect.ActivityActionStat) spoke.ActivityStatWire {
		return spoke.ActivityStatWire{Count: s.Count, NewestAt: s.NewestAt}
	}
	out := make([]spoke.RepoActivityWire, 0, len(repos))
	for _, r := range repos {
		agents := make([]spoke.AgentRepoActivityWire, 0, len(r.Agents))
		for _, a := range r.Agents {
			agents = append(agents, spoke.AgentRepoActivityWire{
				Agent:      a.Agent,
				Issues:     stat(a.Issues),
				PRs:        stat(a.PRs),
				Comments:   stat(a.Comments),
				Merges:     stat(a.Merges),
				Claims:     stat(a.Claims),
				Reviews:    stat(a.Reviews),
				Advisory:   stat(a.Advisory),
				Reconciled: stat(a.Reconciled),
			})
		}
		out = append(out, spoke.RepoActivityWire{
			Repo:       r.Repo,
			Issues:     stat(r.Issues),
			PRs:        stat(r.PRs),
			Comments:   stat(r.Comments),
			Merges:     stat(r.Merges),
			Claims:     stat(r.Claims),
			Reviews:    stat(r.Reviews),
			Advisory:   stat(r.Advisory),
			Reconciled: stat(r.Reconciled),
			Agents:     agents,
		})
	}
	return out
}

// providerBudgetNotify is the one-shot guard for the provider spend-rebuff
// notification (#4294). Package-level because runEvalCycle is a function called
// once per tick with no state of its own; mutex-guarded inside pkg/governor.
var providerBudgetNotify governor.ProviderBudgetNotifyState

// providerBudgetProbe remembers when the last probe kick was released while a
// provider spend rebuff is latched. Package-level for the same reason as
// providerBudgetNotify: runEvalCycle has no state of its own.
var providerBudgetProbe governor.ProviderBudgetProbeState

// agentQuotaHold remembers, per agent out of provider quota, when its last
// probe kick was delivered (hivecommons/hive#18112). Package-level for the
// same reason as providerBudgetProbe.
var agentQuotaHold agentQuotaHoldState

// governorKickFairness remembers, per agent, how many cycles in a row the
// governor kick was deferred behind a delivered review-fix kick
// (hivecommons/hive#15166). Package-level for the same reason as
// providerBudgetProbe: runEvalCycle has no state of its own.
var governorKickFairness = newKickLaneFairness()

var evalAPIBudgetCycle atomic.Uint64

// applyBudgetAlerts is a thin wrapper around spokealerts.ApplyBudget, kept so
// call sites in this file do not need the package-qualified name (same
// pattern as applyModeUnscheduledAlert below).
func applyBudgetAlerts(gov *governor.Governor, trans governor.BudgetTransitions, dashSrv *dashboard.Server, notifier *notify.Notifier) {
	spokealerts.ApplyBudget(gov, trans, dashSrv, notifier)
	if trans.ExhaustedCrossed {
		budget := gov.GetBudget()
		windowEnd := budget.ResetAt.Add(governor.BudgetWindowDuration)
		msg := fmt.Sprintf("token budget exhausted: %d of %d tokens used — agent kicks suspended until %s (exempt agents keep running)",
			budget.CurrentSpend, budget.WeeklyLimit, windowEnd.Format(time.RFC1123))
		emitBudgetExhaustedEscalation(msg)
	}
}

// applyNoCadenceAlert is a thin wrapper around spokealerts.ApplyNoCadence
// (see that package for the banner's design: #5577).
func applyNoCadenceAlert(gov *governor.Governor, dashSrv *dashboard.Server) {
	spokealerts.ApplyNoCadence(gov, dashSrv)
}

func applyModeUnscheduledAlert(gov *governor.Governor, dashSrv *dashboard.Server) {
	spokealerts.ApplyModeUnscheduled(gov, dashSrv)
}

func activeIssueRefsFromLastActionable(actionable *github.ActionableResult) (map[string]struct{}, map[string]struct{}) {
	if actionable == nil {
		return nil, nil
	}
	refs := make(map[string]struct{})
	coveredRepos := make(map[string]struct{})
	for repo := range actionable.TotalByRepo {
		coveredRepos[repo] = struct{}{}
	}
	for _, issue := range actionable.Issues.Items {
		if ref := planning.IssueRef(issue); ref != "" {
			refs[ref] = struct{}{}
		}
	}
	for _, held := range actionable.Hold.Items {
		if held.Type != "issue" || held.Repo == "" || held.Number <= 0 {
			continue
		}
		ref := planning.IssueRef(github.Issue{Repo: held.Repo, Number: held.Number, Title: held.Title})
		if ref != "" {
			refs[ref] = struct{}{}
		}
	}
	return refs, coveredRepos
}

// agentKicker adapts crux.Runtime to planning.Kicker for the Phase 3
// stall-replan lane. Kick delegates to SendKick, which takes the manager lock
// ITSELF and is only ever called here from the governor tick (never from the
// agent-launch path), so it cannot re-enter a held manager lock. This is the
// same out-of-band kick path the eval loop already uses for governor kicks.
type agentKicker struct{ mgr crux.Runtime }

func (k agentKicker) Kick(agent, message string) error {
	if k.mgr == nil {
		return fmt.Errorf("agent manager unavailable: cannot kick %s", agent)
	}
	return k.mgr.SendKick(agent, message)
}

// planFromLabeledIssues is Phase 4 Part B: for each actionable issue carrying a
// `plan`/`epic` label, mint an epic (idempotent) and hand it to the architect,
// RESPECTING the architect's pause. It is a plain synchronous call on the eval
// tick — no goroutine — and only ever touches the manager via SendKick/IsPaused,
// exactly like every governor kick, so it never re-enters the launch-path mutex.
// Epics are minted into the architect store (falling back to any store) so the
// dashboard plan-review flow and replan lane find them the same way.
//
// A minted epic is decompose_pending (plan_status=draft). While the architect is
// paused, the request stays queued and visible (the PLANNING tile shows it as
// pending) — we never force-unpause. Once the architect is available, we kick it
// each cycle until it decomposes and clears the pending marker.
func planFromLabeledIssues(
	actionable *github.ActionableResult,
	beadStores map[string]*beads.Store,
	agentMgr crux.Runtime,
	gov *governor.Governor,
	dashSrv *dashboard.Server,
	logger *slog.Logger,
	cfg *config.Config,
	acmmLevel int,
) {
	if actionable == nil || len(beadStores) == 0 {
		return
	}
	store, ok := beadStores[planning.ArchitectAgentName]
	if !ok {
		for name := range beadStores {
			store = beadStores[name]
			break
		}
	}
	if store == nil {
		return
	}

	designCfg := planning.DesignConfig{
		PlanLabels:    cfg.Planning.PlanLabelsOrDefault(),
		DesignLabels:  cfg.Planning.DesignLabelsOrDefault(),
		ApprovedLabel: cfg.Planning.DesignApprovedLabelOrDefault(),
		MaxRevisions:  cfg.Planning.MaxDesignRevisionsOrDefault(),
		MaxConcurrent: cfg.Planning.MaxConcurrentDesignsOrDefault(),
	}
	issues := actionable.Issues.Items
	if cfg == nil || !cfg.Planning.PlanFromLabelEnabled(acmmLevel) {
		issues = nil
		for _, issue := range actionable.Issues.Items {
			if store.FindByExternalRef(planning.IssueRef(issue)) != nil {
				issues = append(issues, issue)
			}
		}
	}
	if cfg != nil && cfg.Runs.Spektacular.Enabled && dashSrv != nil {
		// issues may alias actionable.Issues.Items (when PlanFromLabelEnabled),
		// which is already published to lastActionable/dashboard readers, so we
		// must never compact it in place (issues[:0]) — allocate a fresh backing
		// array instead.
		filtered := make([]github.Issue, 0, len(issues))
		for _, issue := range issues {
			if planning.HasDesignLabel(issue, designCfg) {
				if epic, runKey, err := dashSrv.StartDesignSpektacularFromIssue(context.Background(), store, issue); err != nil {
					logger.Warn("design-mode-spektacular: admit failed", "issue", planning.IssueRef(issue), "error", err)
					filtered = append(filtered, issue)
				} else if epic != nil {
					dashSrv.AuditLog("planning", "design_requested_spektacular", "epic="+epic.ID+" ref="+epic.ExternalRef+" run="+runKey, planning.ArchitectAgentName)
					logger.Info("audit: design requested via Spektacular", "epic", epic.ID, "ref", epic.ExternalRef, "run", runKey)
				}
				continue
			}
			filtered = append(filtered, issue)
		}
		issues = filtered
	}
	sink := labelPlanSink{gov: gov, dashSrv: dashSrv, logger: logger}
	planning.PlanIssuesFromLabelsWithConfig(store, agentMgr, issues, designCfg, sink,
		func(ref string, err error) {
			logger.Warn("plan-from-label: minting epic failed", "issue", ref, "error", err)
		}, acmmLevel)
	if config.PlanAutoApproveForLevel(acmmLevel) {
		for _, id := range planning.AutoApproveDraftsExcept(store, func(epic *beads.Bead) bool {
			runKey := strings.TrimSpace(epic.Meta(planning.MetaRunKey))
			if runKey == "" {
				return false
			}
			// Spek run checkpoint policy wins over the ACMM pack: absent
			// runs.checkpoints.plan means "hold for a human". Only an explicit
			// plan:false lets plan_auto_approve open the run gate, and that path
			// records dashboard approval provenance below.
			if dashboard.RunCheckpointBlocksForConfig(cfg, dashboard.StagePlan) {
				logger.Info("audit: plan auto-approve skipped for held run checkpoint", "epic", epic.ID, "run", runKey, "acmm_level", acmmLevel)
				return true
			}
			if dashSrv == nil {
				logger.Warn("plan auto-approve skipped for run epic without dashboard provenance recorder", "epic", epic.ID, "run", runKey, "acmm_level", acmmLevel)
				return true
			}
			if err := dashSrv.AutoApproveRunPlanCheckpointForACMM(store, epic, runKey, acmmLevel); err != nil {
				logger.Warn("plan auto-approve failed for run checkpoint", "epic", epic.ID, "run", runKey, "acmm_level", acmmLevel, "error", err)
				return true
			}
			if dashSrv != nil {
				dashSrv.AuditLog("planning", "plan_auto_approved", "epic="+epic.ID+" run="+runKey, planning.ArchitectAgentName)
			}
			logger.Info("audit: run plan auto-approved by ACMM pack", "epic", epic.ID, "run", runKey, "acmm_level", acmmLevel)
			return true
		}) {
			if dashSrv != nil {
				dashSrv.AuditLog("planning", "plan_auto_approved", "epic="+id, planning.ArchitectAgentName)
			}
			logger.Info("audit: plan auto-approved by ACMM pack", "epic", id, "acmm_level", acmmLevel)
		}
	}
}

// labelPlanSink adapts the governor/dashboard/logger to planning.LabelPlanSink so
// the label-trigger core lives (and is tested) in pkg/planning.
type labelPlanSink struct {
	gov     *governor.Governor
	dashSrv *dashboard.Server
	logger  *slog.Logger
}

func (s labelPlanSink) KickedPlan(epic *beads.Bead) {
	s.gov.RecordKick(planning.ArchitectAgentName)
	if s.dashSrv != nil {
		s.dashSrv.AuditLog("planning", "plan_from_label", "epic="+epic.ID+" ref="+epic.ExternalRef, planning.ArchitectAgentName)
	}
	s.logger.Info("audit: plan requested from labeled issue", "epic", epic.ID, "ref", epic.ExternalRef)
}

func (s labelPlanSink) FailedPlan(epic *beads.Bead) {
	if s.dashSrv != nil {
		s.dashSrv.AuditLog("planning", "plan_decompose_failed", "epic="+epic.ID+" ref="+epic.ExternalRef+" attempts="+strconv.Itoa(planning.DecomposeMaxAttempts)+" reason="+strconv.Quote(planning.DecomposeFailedReason(epic)), planning.ArchitectAgentName)
	}
	s.logger.Warn("plan-from-label: architect produced no plan after max attempts — epic marked stuck; re-request it from the dashboard",
		"epic", epic.ID, "ref", epic.ExternalRef, "attempts", planning.DecomposeMaxAttempts, "reason", planning.DecomposeFailedReason(epic))
}

func (s labelPlanSink) QueuedPlan(epic *beads.Bead, paused bool) {
	if paused {
		// Architect deliberately paused — queue, do not unpause, log once.
		s.logger.Info("plan-from-label: architect paused, plan queued", "epic", epic.ID, "ref", epic.ExternalRef)
		return
	}
	s.logger.Warn("plan-from-label: architect unavailable, plan queued", "epic", epic.ID, "ref", epic.ExternalRef)
}

func (s labelPlanSink) KickedDesign(epic *beads.Bead, revision int) {
	s.gov.RecordKick(planning.ArchitectAgentName)
	if s.dashSrv != nil {
		s.dashSrv.AuditLog("planning", "design_kicked", "epic="+epic.ID+" ref="+epic.ExternalRef+" revision="+strconv.Itoa(revision), planning.ArchitectAgentName)
	}
	s.logger.Info("audit: design requested from labeled issue", "epic", epic.ID, "ref", epic.ExternalRef, "revision", revision)
}

func (s labelPlanSink) ApprovedDesign(epic *beads.Bead) {
	if s.dashSrv != nil {
		s.dashSrv.AuditLog("planning", "design_approved", "epic="+epic.ID+" ref="+epic.ExternalRef, planning.ArchitectAgentName)
	}
	s.logger.Info("audit: design approved from labeled issue", "epic", epic.ID, "ref", epic.ExternalRef)
}

func (s labelPlanSink) DesignNeedsHuman(epic *beads.Bead, revisions int) {
	if s.dashSrv != nil {
		s.dashSrv.AuditLog("planning", "design_needs_human", "epic="+epic.ID+" ref="+epic.ExternalRef+" revisions="+strconv.Itoa(revisions), planning.ArchitectAgentName)
	}
	s.logger.Warn("plan-from-label: design revision cap reached — epic needs a human", "epic", epic.ID, "ref", epic.ExternalRef, "revisions", revisions)
}

// maxTimelineEnumeratePerCycle bounds how many enumerated-issue events a single
// eval cycle records into the lifecycle timeline, keeping the recording loop
// O(1)-bounded so it never slows the eval cycle. Since #5656 the store dedupes
// by (ref, kind) — re-enumeration refreshes the journey instead of appending —
// so the cap no longer protects the ring from eviction floods; it matches the
// endpoint's default journey limit so every renderable journey gets refreshed.
const maxTimelineEnumeratePerCycle = 200

// lifecycleRecorder narrows *dashboard.Server to just the timeline accessor the
// recording helpers need, so they stay trivially testable with a fake and never
// depend on the rest of the Server surface.
type lifecycleRecorder interface {
	LifecycleTimeline() *timeline.Store
}

// recordEnumeratedIssues records a KindEnumerated event for each enumerated
// actionable issue, bounded by maxTimelineEnumeratePerCycle. The store dedupes
// by (ref, kind), so each cycle refreshes the journeys' enumerated stage
// rather than appending a flood (#5656). It is fully guarded: a nil recorder,
// nil store, or nil actionable set is a no-op, and Record itself is nil-safe.
// This must never slow or break the eval loop, so it does no blocking I/O
// (journey persistence is throttled and atomic inside the store).
//
// PR-open/merge lifecycle spans are emitted by the same tracing mapper when
// callers record those timeline events; this helper only has enumerated issues.
func recordEnumeratedIssues(ctx context.Context, rec lifecycleRecorder, actionable *github.ActionableResult) {
	if ctx == nil {
		ctx = context.Background()
	}
	if rec == nil || actionable == nil {
		return
	}
	store := rec.LifecycleTimeline()
	if store == nil {
		return
	}
	limit := maxTimelineEnumeratePerCycle
	if len(actionable.Issues.Items) < limit {
		limit = len(actionable.Issues.Items)
	}
	for i := 0; i < limit; i++ {
		issue := actionable.Issues.Items[i]
		event := timeline.Event{
			IssueRef: issueRef(issue.Repo, issue.Number),
			Kind:     timeline.KindEnumerated,
		}
		// The GitHub created_at is the open→triage / open→merge SLA origin;
		// retained here so the SLA never re-fetches the issue.
		if !issue.CreatedAt.IsZero() {
			event.Attrs = map[string]string{timeline.AttrIssueCreatedAt: issue.CreatedAt.UTC().Format(time.RFC3339)}
		}
		_, span := tracing.StartTimelineSpan(ctx, event)
		store.Record(event)
		span.End()
	}
}

// recordKick records KindKicked events for the given agent. When issue refs are
// supplied it records one issue-scoped event per ref so post-completion lanes
// can reconstruct per-bead kick counts. With no refs, it records one
// agent-scoped event. Guarded and nil-safe; no I/O.
func recordKick(ctx context.Context, rec lifecycleRecorder, agent string, issueRefs ...string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if rec == nil {
		return
	}
	store := rec.LifecycleTimeline()
	if store == nil {
		return
	}
	if len(issueRefs) > 0 {
		for _, ref := range issueRefs {
			if ref == "" {
				continue
			}
			event := timeline.Event{
				IssueRef: ref,
				Kind:     timeline.KindKicked,
				Agent:    agent,
			}
			_, span := tracing.StartTimelineSpan(ctx, event)
			store.Record(event)
			span.End()
		}
		return
	}
	event := timeline.Event{
		Kind:  timeline.KindKicked,
		Agent: agent,
	}
	_, span := tracing.StartTimelineSpan(ctx, event)
	store.Record(event)
	span.End()
}

// issueRef renders the canonical "repo#number" reference the timeline uses to
// group events by issue. An empty repo yields an empty ref (the store tolerates
// it).
func issueRef(repo string, number int) string {
	if repo == "" {
		return ""
	}
	return fmt.Sprintf("%s#%d", repo, number)
}

func actionableIssueRef(issue github.Issue) string {
	ref := worksource.Ref{
		SourceType: issue.SourceType,
		Repo:       issue.Repo,
		ExternalID: issue.ExternalID,
		Number:     issue.Number,
		URL:        issue.URL,
	}
	if key := ref.Key(); key != "" {
		return key
	}
	if issue.Repo != "" {
		return issue.Repo
	}
	return issue.ExternalID
}

// actionableAfterGitHubEnumerate decides whether an eval cycle survives a
// failed GitHub enumeration. On the default (GitHub) work source the answer
// is no: an all-repos failure usually means a rate limit or outage, and a
// zero-count result would idle the agents, so the cycle keeps prior state.
//
// On a non-default work source (e.g. Linear), or a default GitHub source with
// additive work enabled (run stages / Wavefront), the GitHub issue call is not
// the only backlog authority. Aborting here meant a Linear-sourced hive whose
// GitHub App could not list issues (403 "Resource not accessible by
// integration", an Issues permission a Linear hive should not need) never
// enumerated its Linear backlog at all and sat at queue 0; the same rule keeps
// local additive sources reachable during a transient GitHub issue outage. Such
// a hive continues with whatever partial result GitHub returned (nil becomes
// an empty result; PRs are kept when obtainable) and lets the overlay populate
// issues.
func actionableAfterGitHubEnumerate(cfg *config.Config, actionable *github.ActionableResult, err error, logger *slog.Logger) (*github.ActionableResult, bool) {
	if err == nil {
		return actionable, true
	}
	if !workSourceOverlayEnabled(cfg.Governor.WorkSource) {
		logger.Error("failed to enumerate actionable items", "error", err)
		return nil, false
	}
	logger.Warn("GitHub enumeration failed; continuing so the configured work source can still populate issues",
		"work_source", cfg.Governor.WorkSource.Type, "run_stages", cfg.Governor.WorkSource.RunStages,
		"wavefront", cfg.Governor.WorkSource.Wavefront.Enabled, "error", err)
	if actionable == nil {
		actionable = &github.ActionableResult{GeneratedAt: time.Now()}
	}
	// The GitHub share of this result is missing, not zero: every configured
	// repo is marked stale so the dashboard shows the gap as stale rather
	// than as an empty hive (a cold cache has no last-good to fall back on).
	markConfiguredReposStale(actionable, cfg.Project.Repos)
	return actionable, true
}

func runEvalCycle(
	ctx context.Context,
	cfg *config.Config,
	ghClient *github.Client,
	gov *governor.Governor,
	sched *scheduler.Scheduler,
	agentMgr crux.Runtime,
	dashSrv *dashboard.Server,
	notifier *notify.Notifier,
	beadStores map[string]*beads.Store,
	tokenCollector *tokens.Collector,
	metricsCollector *dashboard.MetricsCollector,
	nousState *dashboard.NousState,
	lastActionable *atomic.Pointer[github.ActionableResult],
	lastMergeVerdicts *atomic.Pointer[map[string]github.MergeVerdict],
	advisoryStore *advisory.Store,
	advisoryIssues map[string]int,
	restartedAgents []string,
	approvalDesk *toolapprove.Desk,
	source evalCycleSource,
	logger *slog.Logger,
) {
	// Governor eval-cycle span. When tracing is disabled (the default) this is
	// a no-op span with no allocation of note and no export — see pkg/tracing.
	ctx, span := tracing.StartSpan(ctx, "governor.eval_cycle",
		attribute.String("hive.id", cfg.HiveID),
		attribute.Int(tracing.AttrHiveACMMLevel, inferACMMLevel(cfg)))
	defer span.End()
	// GitHub calls this cycle makes are "hive:eval_cycle" in
	// /api/gh-rate-limits unless a step below names itself more narrowly.
	ctx = github.WithRESTCaller(ctx, "hive:eval_cycle")

	// A hive whose repos are all on another forge (#19494) enumerates through
	// pkg/forge and runs the rest of the cycle with no GitHub client, even if
	// one is configured: no GitHub API call can be about one of its repos. A
	// mixed hive keeps its GitHub client and serves its other repos from their
	// own forge (enumerateActionableForCycle, #19703).
	forgeOnly := cfg.AllReposOffGitHub()
	if forgeOnly {
		ghClient = nil
	}

	// A hive running without GitHub credentials (placeholder app_id, or a real
	// App whose key could not be read) has nothing to enumerate. Return before
	// the first API call rather than logging a misleading enumeration failure
	// once per eval interval — the dashboard banner already states the cause.
	if ghClient == nil && !forgeOnly {
		logger.Debug("skipping eval cycle: hive is running without GitHub credentials")
		return
	}

	budgetMode, _ := ghClient.APIBudgetMode()
	budgetDecision := decideEvalBudgetWork(budgetMode, cfg.Governor.OptionalSweepEveryNCycles, evalAPIBudgetCycle.Add(1))

	// A cached cycle (webhook or re-kick wake) plans from the stored
	// snapshot: no listing, and none of the enrichment or unstick sweeps
	// that walk every item — those belong to the reconcile pass. The first
	// cycle has no snapshot yet and enumerates regardless of source.
	cachedSnapshot := cachedSnapshotFor(source, lastActionable)
	if cachedSnapshot != nil || source == evalSourceCached {
		budgetDecision.SkipOptional = true
		budgetDecision.SkipUnstick = true
	}
	if cachedSnapshot == nil && source == evalSourceCached {
		logger.Info("eval cycle: cached snapshot absent or stale; enumerating")
	}
	// Deferred because the enumeration-failure fallback below also assigns
	// cachedSnapshot; the step name must be recorded for that path too.
	defer func() {
		if cachedSnapshot != nil {
			budgetDecision.SkippedSteps = append(budgetDecision.SkippedSteps, cachedSnapshotSkippedStep)
		}
		ghClient.RecordAPIBudgetSkippedSteps(budgetDecision.SkippedSteps)
	}()

	// Pause archived repos, and resume unarchived ones, before anything below
	// lists ActiveRepos. A cached wake lists nothing, so it keeps what the
	// last reconcile pass saw; so does a cycle with no API budget to spare.
	if ghClient != nil && cachedSnapshot == nil && source != evalSourceCached && budgetMode != github.APIBudgetCritical {
		syncArchivedRepos(github.WithRESTCaller(ctx, "hive:archived_repos"), cfg, ghArchivedRepos{ghClient}, logger)
	}

	// CI pressure signal (#22649), observe only: probed with the optional
	// steps so a conserving budget sheds its 2 list calls per repo.
	if ghClient != nil && !budgetDecision.SkipOptional {
		if pc := cfg.Governor.CIPressure(); pc.Mode != config.CIPressureModeOff {
			github.SetCIPressure(observeCIPressureWithOrgJobs(ctx, pc, cfg.ActiveRepos(), ghClient.ProbeCIPressure, ghClient.ProbeCIPressureOrgJobs, time.Now(), logger))
		}
	}

	// Re-ensure the pinned advisory issue whenever it is still unresolved, not
	// only while the App banner is up (#4167). The startup ensure can fail for
	// reasons that deliberately do NOT raise that banner — a rate limit, a 5xx,
	// a search-API blip — and the old gate meant such a hive kept an empty
	// advisoryIssues map for the rest of the process lifetime: every later
	// digest silently found no issue to post to, so the pinned comment froze at
	// whatever it last said. Retrying here is cheap (one search per eval cycle
	// only while unresolved, nothing once resolved) and is the difference
	// between a transient boot error and a permanently wedged digest.
	//
	// advisoryEnsureErr keeps this cycle's ensure failure so the post-path
	// error recorded below can name the CAUSE (e.g. Issues disabled on a fork,
	// #4329) instead of only the symptom.
	primaryRepoAtCycleStart := primaryAdvisoryRepo(cfg)
	_, hadPinnedAdvisoryIssueAtCycleStart := advisoryIssueNumber(advisoryIssues, primaryRepoAtCycleStart)
	advisoryEnsureDepsForCycle := advisoryEnsureDeps{setenv: os.Setenv}
	if ghClient != nil {
		advisoryEnsureDepsForCycle.ensure = ghClient.EnsureAdvisoryIssue
	}
	advisoryEnsureErr := error(nil)
	if !budgetDecision.SkipOptional {
		advisoryEnsureErr = ensurePinnedAdvisoryIssue(
			ctx, advisoryIssues, primaryRepoAtCycleStart, advisoryEnsureDepsForCycle, logger)
		// One advisory report per hive, in the primary repo (#18568), unless
		// the owner opted into a report in every repo (#18448,
		// governor.advisory.per_repo). Off, the list is empty and only stale
		// per-repo alerts are cleared; nothing is created outside the primary.
		var repoIssueAlerts advisoryRepoIssueAlerts
		if dashSrv != nil {
			repoIssueAlerts = dashSrv
		}
		var ensureSecondary func(ctx context.Context, repo string) (int, error)
		if ghClient != nil {
			ensureSecondary = ghClient.EnsureSecondaryAdvisoryIssue
		}
		ensureSecondaryAdvisoryIssues(ctx, advisoryIssues, advisoryPerRepoSecondaryRepos(cfg),
			ensureSecondary, advisoryRepoIssueGate, repoIssueAlerts, time.Now(), logger)
	}

	var actionable *github.ActionableResult
	// enumFallback marks a cycle planning from the last-good snapshot after a
	// failed enumeration. The snapshot is normally wholly stale (unless a
	// concurrent pass just published a fresh one, which is only extra
	// conservatism here), so the per-item
	// freshness guard cannot confirm anything; the claim ledger is then the
	// only protection against re-offering an already-claimed issue.
	enumFallback := false
	if cachedSnapshot != nil {
		actionable = cachedSnapshot
		logger.Info("eval cycle planning from cached snapshot",
			"snapshot_age", time.Since(actionable.GeneratedAt).Round(time.Second).String(),
			"issues", actionable.Issues.Count, "prs", actionable.PRs.Count, "hold", actionable.Hold.Total,
			"stale", actionable.Stale())
	} else {
		enumStarted := time.Now()
		enumCtx, enumSpan := tracing.StartSpan(ctx, "governor.enumerate_actionable")
		fresh, err := enumerateActionableForCycle(github.WithRESTCaller(enumCtx, "hive:enumerate_actionable"), cfg, ghClient, logger)
		enumSpan.End()
		if !cfg.AllReposOffGitHub() {
			dashSrv.ObserveGitHubEnumerate(err)
		}
		var ok bool
		actionable, ok = actionableAfterGitHubEnumerate(cfg, fresh, err, logger)
		if !ok {
			kept := keepLastGoodAfterFailedEnumerate(lastActionable, logger, enumStarted)
			if kept == nil {
				observeKickFreshnessBlackout(dashSrv, nil, true)
				return
			}
			if dashSrv != nil && kept.Stale() {
				dashSrv.MarkStatusStale(kept.StaleSince)
			}
			// The fresh attempt failed. Fall back to the same lean planning
			// path as a cached wake; never publish this copy as a new listing.
			cachedSnapshot = kept.Clone()
			actionable = cachedSnapshot
			budgetDecision.SkipOptional = true
			budgetDecision.SkipUnstick = true
			enumFallback = true
			ctx = github.WithIrreversibleGuard(ctx, ghClient.SnapshotFreshnessGuard(actionable, time.Now))
		}

		// If a non-default or additive work source is configured, overlay its
		// issues onto the actionable result. PRs always come from GitHub. A
		// cached cycle keeps the overlay the reconcile pass already applied.
		if cachedSnapshot == nil && workSourceOverlayEnabled(cfg.Governor.WorkSource) {
			var ws worksource.WorkSource
			actionable.Issues, ws = workSourceIssuesForConfiguredCycle(ctx, cfg, ghClient, actionable.Issues, logger)
			reportWorkSourceDisplayStats(dashSrv, ws)
		}
	}
	reconcileDeferredFixQueue(gov, cfg.Project.Org, actionable)
	if swarmRepo := dashSrv.ActiveSwarmRepo(); swarmRepo != "" {
		github.BoostActionableRepoPriority(actionable.Issues.Items, swarmRepo)
		logger.Info("swarm priority boost applied", "repo", swarmRepo)
	}

	// On a mixed hive (#19703) a PR on another forge gets no GitHub
	// enrichment; a GitHub-only hive enriches the slice as before.
	enrichGitHubPRs(cfg, actionable.PRs.Items, func(prs []github.PullRequest) { ghClient.EnrichCIStatus(ctx, prs) })
	// Approve workflow runs GitHub holds behind its approve-workflows gate
	// on trusted heads (hivecommons/hive#16603). An optional step: shed with
	// the other enrichment steps, while EnrichCIStatus keeps the gate and any
	// recorded permission refusal visible.
	if !budgetDecision.SkipOptional {
		enrichGitHubPRs(cfg, actionable.PRs.Items, func(prs []github.PullRequest) {
			ghClient.SweepWorkflowApprovals(ctx, prs, cfg.Governor.CI, workflowApprovalTrust(cfg, dashSrv))
		})
	}
	// Held PRs need CI status too, or a red held PR can never be repaired:
	// the hold label kept it out of PRs.Items, so nothing ever learned it was
	// red and no agent was ever told to fix it (hivecommons/hive#7438). This
	// enriches the held list ONLY for the repair path — held PRs still never
	// reach the merge sweep, escalation or the queue counts.
	if budgetMode != github.APIBudgetCritical {
		enrichGitHubPRs(cfg, actionable.PRs.Held, func(prs []github.PullRequest) { ghClient.EnrichCIStatus(ctx, prs) })
	}
	// A red layer of a GitHub native stack whose lower layer is red too
	// waits on that lower layer: one fix per stack, for the lowest red
	// layer (hivecommons/hive#22615).
	ghClient.DeferNativeStackLayers(actionable)
	// Stale drafts sit in the same dashboard PR column; they get the
	// review/link signals only — no mergeability or check-run fetches, a
	// draft is not a merge candidate (hivecommons/hive#8968).
	if !budgetDecision.SkipOptional {
		// Sidelined PRs (drafts, exempt labels) sit in the same column and
		// need their closing references to pair with the issue they fix
		// (hivecommons/hive#13421); one shared collector keeps the budget at
		// one query per repo for both.
		ghClient.EnrichReviewSignalsAndWorkPRs(ctx, actionable.PRs.StaleDrafts, actionable.WorkDetailsByRepo)
		// A closing reference whose issue is already closed (a superseded
		// PR's `Fixes #N`) has no open row to borrow a title from; fill it
		// once per issue, from a long-lived memo, so the activity monitor
		// never shows a bare "#N".
		// Only GitHub PRs: a mixed hive's forge PR names no GitHub issue
		// (hivecommons/hive#19709).
		ghPRs := githubPRView(cfg, actionable)
		ghClient.EnrichLinkedIssueTitles(ctx, actionable.WorkDetailsByRepo, ghPRs.PRs.Items, ghPRs.PRs.Held, ghPRs.PRs.StaleDrafts)
	}

	// Publish the closeness facts the saturated-CI admission gate ranks work
	// by (#22651). Reads the enrichment immediately above; no API call.
	if cfg.Governor.CIPressure().Mode != config.CIPressureModeOff {
		publishCIPressureCloseness(actionable, cfg.Project.Org, func(repo string, number int) bool {
			_, carried := ghClient.StackCarriedIn(repo, number)
			return carried
		})
	}

	// Publish the human-facing "what should I merge next?" digest. This reads
	// the PR set enumerated and CI-enriched immediately above, so it must stay
	// after those two calls: Mergeable and the failing-check names it sorts on
	// are populated by EnrichCIStatus, not by EnumerateActionable.
	if !budgetDecision.SkipOptional {
		for _, prs := range [][]github.PullRequest{actionable.PRs.Items, actionable.PRs.Held} {
			enrichGitHubPRs(cfg, prs, func(prs []github.PullRequest) {
				ghClient.PostReviewConversationBlockers(ctx, prs)
			})
		}
		// The digest is posted as a GitHub issue per repo: a mixed hive must
		// not open one on a same-named GitHub repo for a forge repo's PRs
		// (hivecommons/hive#19709).
		postRecommendationsForCycle(ctx, cfg, ghClient, githubPRView(cfg, actionable), logger)
	}

	// Fold this pass's CI state into the fix-loop staleness clock BEFORE any
	// consumer reads it, so the claim-suppression guard (#3), the merge watcher
	// (#2), and the stuck-PR reaper (#4) all key off a consistent, current
	// signal within the same tick. This only records first-seen-red times; the
	// distinct-SHA attempt counting still happens in runEscalationSweep below.
	recordRedStaleness(cfg, actionable)

	// Duplicate-PR guard: drop issues an open hive-authored PR already claims,
	// before the governor counts the queue or the scheduler builds kicks. A
	// restart storm otherwise re-offers the same issue on every fresh agent
	// start, and the agent — having no memory of the PR it just filed — files
	// another. Backed by a PVC ledger so it survives those restarts, and fails
	// closed (keeps the last known claims) when the GitHub API is unavailable.
	if !budgetDecision.SkipOptional {
		applyDuplicatePRGuard(github.WithRESTCaller(ctx, "hive:duplicate_pr_guard"), cfg, ghClient, actionable, logger)
		syncForgeIssueStages(ctx, cfg, ghClient, actionable, logger)
		syncForgePRStages(ctx, cfg, actionable, forgeStageGate(), logger)
		syncForgeVerdictGateRelease(ctx, cfg, actionable, forgeStageGate(), logger)
	}
	if enumFallback || (source == evalSourceCached && cachedSnapshot == nil) {
		// A cached wake whose snapshot was wholly stale enumerated fresh
		// (SkipOptional was forced by the cached source), so the full guard
		// above was skipped; the read-only claim filters still must run.
		// Read-only claim filters only (no GitHub or ledger writes): the
		// fallback snapshot is wholly stale and the per-item freshness guard
		// cannot confirm it, so the recorded claims are what stop an
		// already-claimed issue being re-offered.
		applyReadOnlyClaimGuards(cfg, actionable, logger)
	}
	buildStatus := func(state governor.State, listed *github.ActionableResult, agents map[string]*crux.Process, mergeVerdicts map[string]github.MergeVerdict) *dashboard.StatusPayload {
		return dashboard.BuildFrontendStatus(
			state,
			listed,
			agents,
			cfg,
			tokenCollector,
			gov,
			beadStores,
			ghClient,
			ctx,
			metricsCollector,
			dashboard.WithContributeHub(dashSrv.ContributeHub()),
			dashSrv.SupersessionStatusOption(),
			dashboard.WithMergeVerdicts(mergeVerdicts),
			dashboard.WithMergeLaneTakesAuthor(mergeLaneTakesAuthorFunc(cfg, ghClient)),
			dashboard.WithTrustedBotReviewAdvisory(trustedBotReviewAdvisoryFunc(cfg, ghClient)),
		)
	}
	// After a restart the board shows the previous process's listing. This
	// one is in and the claim filters have run, so it is served now instead
	// of minutes later when the cycle ends (hivecommons/hive#27873).
	if cachedSnapshot == nil {
		publishFirstListing(dashSrv, lastActionable, actionable, func(first *github.ActionableResult) {
			ghClient.StampRedMain(first, github.CachedPRChangedPaths, time.Now())
			ghClient.StampOpenHeldPRs(first)
			stampReviewQueue(cfg, first, logger)
		}, func(first *github.ActionableResult) *dashboard.StatusPayload {
			payload := buildStatus(gov.GetState(), first, agentMgr.AllStatuses(), nil)
			payload.AdvisoryDigest = dashSrv.GetAdvisoryDigest()
			attachReviewLinksForDashboard(payload, logger)
			return payload
		}, logger)
	}
	// Every cycle, cached ones included: heal issue stage records the
	// claim ledger says an open PR covers but the store still holds below
	// 040 (a claim release written over the cover between reconcile passes).
	reconcileLedgerCoverRecords(github.WithRESTCaller(ctx, "hive:ledger_cover"), cfg, ghClient, actionable, logger)

	// PR review queue (#9590): stamp each PR's rank, priority and reasons
	// onto the snapshot so last-actionable.json carries them next to
	// review_class. Additive only: Items and Held keep their order, and
	// nothing that gates work reads the stamp.
	// Red-main circuit breaker (#13630): stamp each red default branch and
	// the PRs that fix it before ranking, so those PRs rank first.
	ghClient.StampRedMain(actionable, github.CachedPRChangedPaths, time.Now())
	// Open-held-PR cap (#13645): recount each capped repo's open held hive
	// PRs for the hive-open-pr refusal and the kick.
	ghClient.StampOpenHeldPRs(actionable)
	reviewQueue := stampReviewQueue(cfg, actionable, logger)

	// Only the reconcile pass publishes the snapshot: a cached cycle works
	// on a copy, and storing it back would overwrite a webhook patch that
	// landed while the cycle ran.
	if cachedSnapshot == nil {
		publishEnumeratedSnapshot(lastActionable, actionable, logger)
		writeLastActionable(lastActionablePath, actionable)
	}
	publishStageSharedCIIncidents(actionable)
	publishStageBaseRedMemory(ghClient.BaseRedSnapshot())

	// Record enumerated issues into the lifecycle timeline so the dashboard's
	// lifecycle view has real data. Cheap and fully guarded: a nil dashboard or
	// nil store is a no-op (timeline.Store.Record is nil-safe), the loop is
	// bounded by maxTimelineEnumeratePerCycle, and the store dedupes by
	// (ref, kind) so this per-cycle sweep refreshes journeys instead of
	// flooding them (#5656).
	recordEnumeratedIssues(ctx, dashSrv, actionable)

	escalatedPRs := map[string]bool{}
	if !budgetDecision.SkipUnstick {
		escalatedPRs = runEscalationSweep(github.WithRESTCaller(ctx, "hive:escalation_sweep"), cfg, governorForge(cfg, ghClient, logger), actionable, notifier, dashSrv, logger)
		runDependencyBotConflictSweep(ctx, cfg, governorForge(cfg, ghClient, logger), ghClient, actionable, logger)
		// A PR held with every check green past the threshold is raised
		// once; a hold carrying the opt-in release label is released when
		// green. A plain hold is never removed. A hold whose title pins a
		// date that has passed is raised for reconciliation (#22014).
		runStaleHoldSweep(ctx, cfg, actionable, staleHoldSweepDeps{
			writer: governorForge(cfg, ghClient, logger),
			send:   staleHoldNotifierSend(notifier),
			rec:    dashSrv,
			store:  getStaleHoldStore(),
			dated:  getDatedHoldStore(),
		}, logger)
	}
	runWaitEscalationSweep(cfg, dashSrv, logger)

	intentVerdicts := writeIntentVerdicts(ctx, cfg, ghClient, actionable, beadStores, logger)
	reviewTargets := make([]review.PullRequest, 0, len(actionable.PRs.Items)+len(actionable.PRs.Held))
	for _, items := range [][]github.PullRequest{actionable.PRs.Items, actionable.PRs.Held} {
		for _, pr := range items {
			// The clanker-requested close policy is still deciding on this PR
			// (hivecommons/hive#23935): refresh no verdict until it lands.
			if reviewClankerBlocked(fullRepoName(pr.Repo, cfg.Project.Org), pr.Number, pr.Labels) {
				continue
			}
			// The login author and App authorship scope the fix cycle
			// cap to PRs the hive did not open (reviewFixAttemptsFor).
			reviewTargets = append(reviewTargets, review.PullRequest{Repo: fullRepoName(pr.Repo, cfg.Project.Org), Number: pr.Number, Author: pr.Author, AppAuthored: pr.AppAuthored})
		}
	}
	refreshReviewVerdictsForPRs(cfg, reviewTargets, logger)
	recordReviewOutcomes(ctx, cfg, reviewOutcomeStatesFor(cfg, ghClient), actionable, logger)
	requiredCheckSet, _ := cfg.AutoMerge.RequiredCheckSetForRepo("")

	// Hold guard (#5589): snapshot hold-gated PR heads, and when a hold lifts
	// on a branch that moved, block the merge lanes and force a fresh review.
	// Runs before writeMergeEligible so drifted PRs are excluded from the very
	// tick their hold lifted — no window for the sweep to race the re-hold.
	selfAuthorizationHoldEnabled := func(repo string) bool {
		level := cfg.ACMMLevelOrZero()
		if agentMgr != nil {
			level = agentMgr.GetACMMLevel()
		}
		return cfg.SelfAuthorizationHoldEnabledForRepoAtLevel(repo, level)
	}
	holdDriftPRs := enforceHoldGuard(github.WithRESTCaller(ctx, "hive:hold_guard"), cfg, ghClient, governorForge(cfg, ghClient, logger), actionable, logger, selfAuthorizationHoldEnabled)

	// The per-PR verdicts come back so the dashboard's PR pills can be
	// painted from the sweep's own classification rather than a looser
	// reading of GitHub's mergeable flag (hivecommons/hive#7478).
	mergeVerdicts := writeMergeEligible(ctx, actionable, actionable.Hold, cfg.Project.Org, escalatedPRs, cfg.Intent.Enforce, intentVerdicts, cfg.Review.RequireApproval, requiredCheckSet, holdDriftPRs, cfg, logger)
	if ctx.Err() != nil {
		// Shutdown began mid-pass (hivecommons/hive#24638): the verdicts are
		// partial and the rest of the cycle would only make more GitHub calls
		// for a process that is exiting. Leave the last complete set in place.
		logger.Info("eval cycle abandoned after merge-eligible pass: context done", "error", ctx.Err())
		return
	}
	// Before the verdicts are published: a stall the hive re-runs itself asks
	// nobody (hivecommons/hive#29015).
	if ghClient != nil {
		rerunStalledChecks(ctx, cfg, ghClient, actionable, mergeVerdicts, escalatedPRs, logger)
	}
	// Kept for the snapshots refreshDashboard rebuilds between eval cycles
	// (config reload, dashboard mutations, rescan), so a hand-merge PR's
	// your-turn marker does not vanish until the next cycle (#12378).
	if lastMergeVerdicts != nil {
		lastMergeVerdicts.Store(&mergeVerdicts)
	}
	// A green PR only a maintainer can merge reaches a person within 48h
	// (hivecommons/hive#21367).
	runMaintainerMergeSLA(readNeedsMaintainerMerge(mergeEligiblePath), getMaintainerMergeSLAStore(), staleHoldNotifierSend(notifier), time.Time{}, logger)

	// Review-bot threads (hivecommons/hive#7360): list every unresolved
	// external-review-bot thread on an open hive-authored PR into
	// review-threads.json, attributed to the agent that opened the PR the
	// same way ci-failing.json is, so the scheduler can route each PR back
	// to its author for a fix + in-thread replies before any new work.
	if !budgetDecision.SkipOptional {
		writeReviewThreads(ctx, ghClient, githubPRView(cfg, actionable), cfg.Project.Org, escalatedPRs, logger)
	}

	// PR follow-up session resume (hivecommons/hive#9583, default off): feed
	// CI failures, changes-requested reviews and new review-bot threads on a
	// PR this hive opened back into the CLI session that authored it, while
	// that session is still live. Anything it cannot resume stays on the
	// fix-before-new path above, unchanged.
	// Its comment reads and branch updates go through the GitHub client, so a
	// mixed hive hands it only the GitHub PRs (hivecommons/hive#19709).
	routePRFollowUps(github.WithRESTCaller(ctx, "hive:pr_follow_ups"), cfg, ghClient, githubPRView(cfg, actionable), escalatedPRs, agentMgr, logger)

	// Human review feedback on PRs the hive's agents opened (hivecommons/hive#19027):
	// kick the authoring agent to verify and answer it, whatever the PR's draft
	// state, hold labels or repo lane. Polling; no webhook needed.
	if !budgetDecision.SkipOptional {
		sweepReviewFeedback(ctx, cfg, ghClient, agentMgr, logger)
	}

	// Stuck-PR reaper (backstop): DELIVER a targeted FIX-BEFORE-NEW kick for any
	// hive-authored PR that is red on a required check AND stale (its red head
	// SHA unchanged past RedPRStaleAfter). writeMergeEligible already surfaces
	// every red PR into ci-failing.json (the CI_FAILING kick block), but relying
	// on the owner's next cadence kick to carry it meant a red PR could be
	// escalated as "6 automated fix re-dispatches" having been mentioned to
	// nobody (hivecommons/hive#9472); the reaper now kicks the owner — or the
	// fallback fixer when the owner is paused or unreachable — and charges the
	// re-engagement budget only for kicks that were accepted. Composes with the
	// merge watcher (#2): both go through the same per-red-SHA cap, so the same
	// PR is never double-dispatched within a red-SHA's budget.
	//
	// A head an agent triaged as transient infrastructure (hive-ci-transient
	// markers) is re-run once here instead: the reaper and the merge watcher
	// hold their fix kicks while that re-run is owed
	// (projectbluefin/common#1647).
	reapSkip := escalatedPRs
	if ghClient != nil {
		var audit func(string, int, string)
		if dashSrv != nil {
			audit = func(repo string, number int, detail string) {
				dashSrv.AuditLogRecord("system", "transient-ci-rerun", detail, "", repo, number)
			}
		}
		reran := rerunTransientTriagedPRs(ctx, cfg, ghClient, actionable, escalatedPRs, audit, logger)
		reapSkip = reaperSkipAfterRerun(escalatedPRs, reran)
		// A red PR whose failing checks are green on its base tip needs only
		// the base merged in (projectbluefin/actions#544); the reaper does
		// not also kick a fixer for a head the merge replaces.
		if !budgetDecision.SkipUnstick {
			var refreshAudit func(string, int, string)
			if dashSrv != nil {
				refreshAudit = func(repo string, number int, detail string) {
					dashSrv.AuditLogRecord("system", "stale-red-base-refresh", detail, "", repo, number)
				}
			}
			refreshed := refreshStaleRedBehindPRs(ctx, cfg, ghClient, actionable, refreshAudit, logger, time.Now())
			reapSkip = reaperSkipAfterRerun(reapSkip, refreshed)
			// A PR whose head predates a newly required check never runs
			// it (projectbluefin/testsuite#1245); only a new head does.
			// Those PRs are not red, so the reaper never sees them.
			var missingAudit func(string, int, string)
			if dashSrv != nil {
				missingAudit = func(repo string, number int, detail string) {
					dashSrv.AuditLogRecord("system", "missing-check-base-refresh", detail, "", repo, number)
				}
			}
			refreshMissingCheckBehindPRs(ctx, cfg, ghClient, actionable, missingAudit, logger, time.Now())
		}
	}
	reapStuckRedPRs(cfg, actionable, reapSkip, agentKicker{mgr: agentMgr},
		agentAvailability(cfg, agentMgr), logger)

	// Release sentinel (hivecommons/hive#9585), opt-in and default OFF: when
	// the current v<version> tag's CI fails, dispatch a bounded repair round
	// through the same kick path as the reaper above, or escalate to a human
	// when the failure is a setting no commit can fix. Never pushes a branch;
	// moves the tag to a merged fix PR only with retag_enabled (also opt-in).
	runReleaseSentinel(ctx, cfg, ghClient, agentKicker{mgr: agentMgr},
		agentAvailability(cfg, agentMgr), notifier, logger)

	// Upstream watch (hivecommons/hive#9967), opt-in and default OFF: at most
	// once per upstream_watch.interval, file a labelled fork issue for each
	// upstream merged PR or release that still applies to the fork. Opens
	// issues only, never PRs; the watermark and dedupe index live on the PVC.
	runUpstreamWatch(ctx, cfg, ghClient, logger)

	// Analysis fact-check (hivecommons/hive#19074), opt-in and default OFF:
	// an independent reviewer agent re-verifies the analysis and report PRs
	// the configured agents opened, the author revises, and the loop stops on
	// a pass, the round limit, or a person reviewing. Polling; no webhook.
	if !budgetDecision.SkipOptional {
		sweepAnalysisFactCheck(ctx, cfg, ghClient, agentMgr, logger)
	}

	// Draft-first (hivecommons/hive#22937), default OFF: mark the App's
	// draft-first drafts ready for review once their head has settled. The
	// snapshot lists none unless a draft_first repo opened one, so with the
	// setting off this does nothing. Not skipped under budget pressure: it
	// costs GitHub calls only for a draft that is due, and a skipped tick
	// would hold finished work back from review.
	if ghClient != nil {
		sweepDraftFirstReady(ctx, cfg, ghClient, actionable, logger, time.Now())
	}

	// Merge-hotspot advisor: at most hourly, score the files concurrent
	// PRs keep colliding on (from the merge train's own records) and file
	// one modularize issue per hotspot for the ci-maintainer lane through
	// the writeback gate. Skipped with the other optional sweeps when the
	// GitHub budget is tight.
	if !budgetDecision.SkipOptional {
		runHotspotAdvisor(ctx, cfg, ghClient, githubPRView(cfg, actionable), logger)
	}

	if !budgetDecision.SkipUnstick {
		enforceSHAHoldForCycle(ctx, cfg, ghClient, logger)
		runHardSuppressReconcile(github.WithRESTCaller(ctx, "hive:hard_suppress_reconcile"), cfg, ghClient, logger)
		runParkRecheck(github.WithRESTCaller(ctx, "hive:park_recheck"), cfg, ghClient, logger)
		// Stale gate-proposal surfacing (hivecommons/hive#24267, RFC #24265
		// item 2), opt-in via decisions.gate_proposal.stale_after (default
		// off): past the configured age a gate proposal parked with no
		// owner-only rationale and no implementing PR gets one note naming
		// the implement-or-decide choice. Never un-parks, labels or closes.
		runGateProposalStaleSweep(github.WithRESTCaller(ctx, "hive:gate_proposal_stale"), cfg, ghClient, logger)
		// Filed-for-help close release (hivecommons/hive#24307, RFC #24265),
		// opt-in via decisions.filed_for_help.release_on_close (default
		// off): a closed issue's filed-for-help marker is moot, so the sweep
		// strips it and posts one note; the PRs it held at stage/085 un-park
		// on their own next pass. Never un-parks a PR, labels or closes.
		runFiledForHelpCloseReleaseSweep(github.WithRESTCaller(ctx, "hive:filed_for_help_close_release"), cfg, ghClient, logger)
	}
	// Fix-loop stall detector (hivecommons/hive#24842), opt-in via
	// decisions.fix_loop.stall_after (default off): a red hive PR whose head
	// has not moved past the window gets a dashboard alert and one audit
	// event. Reads the snapshot only; no GitHub calls, so it runs every cycle.
	if dashSrv != nil {
		var stallKicker fixLoopStallKicker
		if agentMgr != nil {
			stallKicker = agentKicker{mgr: agentMgr}
		}
		runFixLoopStallDetectorWith(cfg, actionable, dashSrv, fixLoopStalls, stallKicker, time.Now(), logger)
	}

	// Refresh budget spend from lifetime token totals before Evaluate so
	// the kick gate sees current-window numbers. The banner itself is
	// level-triggered every cycle (#9612 follow-up): a collector summary may
	// not be available yet (right after a restart, before the first session
	// scan completes), and the one-shot Crossed edge that used to gate the
	// raise is lost on restart too, so gate ONLY the spend refresh on the
	// summary and re-derive the banner from whatever budget state the
	// governor currently holds (persisted spend if the summary is not in
	// yet, refreshed spend once it is) on every cycle.
	trans := gov.BudgetLevel()
	if tokenCollector != nil {
		if summary := tokenCollector.Summary(); summary != nil {
			var bobCoins, bobUSD float64
			if coinCfg, ok := cfg.Governor.Budget.CoinConfig(tokens.BackendBob); ok {
				// Estimate for bobshell 1.x sessions plus what 2.x recorded;
				// 2.x writes no sessions, so the two never overlap.
				bobCoins = coinCfg.TokensToCoins(tokensForBackend(summary, tokens.BackendBob)) + summary.TotalBobRecordedCoins()
				bobUSD = coinCfg.CoinsToUSD(bobCoins)
			}
			trans = gov.UpdateBudgetFromTotalsCoinsAndUSD(summary.TotalTokens, summary.ByAgent, summary.ByModel, bobCoins, bobUSD)
		}
	}
	applyBudgetAlerts(gov, trans, dashSrv, notifier)

	// Cause+fix banner for the never-kicked class (#5577): the dashboard's
	// not-producing warnings name the SYMPTOM (agent idle, zero tokens); this
	// names the cause — enabled agent, no cadence in any mode, never kicked —
	// and the fix. Computed from the spoke's own governor config, no hub
	// round-trip; self-clears the moment a cadence is set or any kick lands.
	applyNoCadenceAlert(gov, dashSrv)

	// Contributor-first lanes (agents.<name>.contributor_first): tell the
	// governor which roles a connected contributor relay is covering right
	// now, so it withholds those agents' kicks and the hive's own budget is
	// not spent on work a contributor is already doing.
	gov.SetContributorCoverage(contributorRoleCoverage(dashSrv, time.Now()))

	// Budget pace offload (#24945): report who could take a hive agent role
	// and log the pace recommendation when it changes. Advice only: nothing acts on it.
	gov.SetPaceOffloadRoster(paceOffloadRoster(dashSrv, time.Now()))
	gov.ObservePaceOffload()

	// Adjudicator self-tuning (#28822): tell the governor how many rows wait
	// in each adjudication-lane agent's lane, so the in-pod adjudicator's
	// cadence is due when something waits instead of waiting out an interval
	// set for quiet hours. The same scheduler read a kick's work list is
	// built from, so the two never disagree.
	gov.SetAdjudicatorLaneWaiting(adjudicatorLaneWaiting(cfg, sched))

	agentsDue := gov.EvaluateWithRepoDepths(
		actionable.Issues.Count,
		actionable.PRs.Count,
		actionable.Hold.Total,
		actionable.Issues.SLAViolations,
		governor.RepoDepthsFromActionable(actionable),
	)

	// The weaker sibling of the banner above (#7474): an agent SOME mode
	// schedules but the mode the fleet is now in does not — a reviewer with a
	// cadence only in surge goes silent the moment its own work drives the
	// backlog below the surge threshold, and every other signal calls it
	// healthy. Applied after Evaluate so it reads the mode this tick settled
	// on; self-clears when the mode changes back or the operator fills the
	// gap.
	applyModeUnscheduledAlert(gov, dashSrv)

	// Crash-restarted agents may get a "resume" kick ahead of their cadence
	// slot so work interrupted mid-task resumes promptly — but ONLY through
	// the governor's gate (#2573). Unconditionally kicking every restarted
	// agent meant a crash-looping CLI was kicked on every eval cycle,
	// burning backend tokens far faster than any configured cadence and
	// bypassing the budget gate; AllowResumeKick bounds resume kicks to one
	// per cadence interval and respects mode pauses and the budget.
	// Refused restarts are not silent: an interval-throttled agent sits at
	// an empty prompt until its slot, so raise a per-agent alert (with an OOM
	// hint when the cgroup killed the CLI). Every cycle, reconcile clears it
	// once it no longer describes a problem (#9612): kicked, paused/removed,
	// no longer expected to run, working again, or past its max age.
	var resumeHeld []spokealerts.ResumeKickHeldAgent
	agentsDue, resumeHeld = mergeResumeKicks(agentsDue, restartedAgents, gov.AllowResumeKickReason, logger)
	resumeKickHeldAlerts.Apply(dashSrv, resumeHeld, agentMgr.CrashOOMSuspected)
	resumeKickHeldAlerts.Reconcile(dashSrv, resumeKickHeldFacts(agentMgr, gov.ResumeKickVerdict))

	govState := gov.GetState()
	span.SetAttributes(
		attribute.String(tracing.AttrHiveGovernorMode, string(govState.Mode)),
		attribute.Int("hive.queue.issues", govState.QueueIssues),
		attribute.Int("hive.queue.prs", govState.QueuePRs),
		attribute.Int("hive.queue.hold", govState.QueueHold),
	)
	// cadence.Paused (cadence: "pause" in config) means "don't kick this agent
	// in this mode" — it does NOT force-pause the agent. Manual pause/resume
	// via the dashboard is always respected; the governor only controls kicks.

	// Filter out on-demand agents — they are only triggered explicitly
	// Operator-paused agents must consume NOTHING (#2573); see
	// filterKickableAgents for the full gate. This runs BEFORE the eval-cycle
	// log so "agents_due" names the agents that are actually about to be
	// kicked; anything gated out is reported in "agents_skipped" with its
	// reason rather than vanishing silently.
	agentsDue, agentsSkipped := partitionKickableAgents(agentsDue, cfg.Agents, config.OnDemandAgentsFromPacks(), agentMgr.IsPaused, func(name string) string {
		if st, err := agentMgr.GetStatusFast(name); err == nil && st != nil {
			return st.PausedTrigger
		}
		return ""
	})
	agentsDue, agentsSkipped = reviewerAutoscaler.withholdDrainingReviewers(agentsDue, agentsSkipped)
	agentsDue, agentsSkipped = scannerAutoscaler.withholdDrainingScanners(agentsDue, agentsSkipped)

	// PROVIDER SPEND REBUFF (#4294). When the inference gateway is refusing on a
	// money limit, every kick launched this cycle is a run that cannot buy a
	// single token — precisely the failure this addresses: a hive that kept
	// firing its cadence into a gateway rejecting 100% of requests all day,
	// silently, until the provider's spend window happened to roll over.
	//
	// The alert is raised HERE, before kick assembly, so an operator is told
	// even on a cycle where nothing happened to be due. The actual suppression
	// happens after every kick source has contributed — see below.
	providerBudgetCause, providerBudgetSince, providerBudgetLastRebuff, providerBudgetRebuffs := dashboard.InferenceBudgetExceeded()
	// Suppress only while the latch is FRESH. Withholding kicks also withholds
	// the inference calls that clear the latch, so a hive whose only kick source
	// is the governor cadence would never learn the provider's window reset and
	// would stay muted forever — the exact topology in the field report. Once
	// the last rebuff is older than the probe interval, this cycle's kicks go
	// through as a probe: still clipped re-freshens the stamp and suppression
	// resumes, served clears the latch outright.
	providerBudgetProbeInterval := cfg.Governor.ProviderBudget.EffectiveProbeInterval()
	providerBudgetLatched := providerBudgetCause != ""
	suppressKicks := governor.ProviderBudgetSuppresses(providerBudgetLatched,
		providerBudgetProbe.Freshest(providerBudgetLastRebuff), time.Now(), providerBudgetProbeInterval)
	budgetAlert := decideProviderBudgetAlert(providerBudgetLatched, suppressKicks,
		providerBudgetCause, providerBudgetSince, providerBudgetRebuffs, providerBudgetProbeInterval,
		func() string {
			return hub.QuotaExhaustedAgentReason(hub.QuotaExhaustedProcessCount(agentMgr.AllStatuses()))
		})
	if budgetAlert.Message != "" {
		dashSrv.AddSystemAlert(providerBudgetAlertID, "error", budgetAlert.Message)
	}
	if budgetAlert.Clear {
		dashSrv.ClearSystemAlert(providerBudgetAlertID)
	}
	if budgetAlert.Cause != "" {
		providerBudgetCause = budgetAlert.Cause
	}
	// Notify ONCE per latch, not once per cycle. The deduped banner above
	// already carries the ongoing state; a high-priority notification repeated
	// every eval cycle for as long as the provider stays clipped is a day of
	// pages saying the same thing. Keyed on the latch time, which recordRebuff
	// deliberately does not move forward, so a genuinely new clip after a
	// recovery notifies again. Matches applyBudgetAlerts, which notifies on the
	// crossing rather than on the condition.
	notifyProviderBudget := providerBudgetLatched && providerBudgetNotify.ShouldSend(providerBudgetSince)
	if !providerBudgetLatched {
		providerBudgetProbe.Reset()
		// The RECOVERY crossing: the latch a notification went out for has
		// cleared (a probe's inference call succeeded), so tell the operator
		// once that the hive resumed — the counterpart of the entering page,
		// without which the only signal of recovery is a banner quietly
		// vanishing. Every later healthy cycle is silent.
		if providerBudgetNotify.Reset() {
			logger.Info("provider spending limit lifted: agent kicks resumed")
			notifier.Send("Provider spending limit lifted",
				"the inference provider is serving again — agent kicks have resumed",
				notify.PriorityDefault)
		}
	}

	// ADDITIVE CEL routing: evaluate operator-defined CEL trigger rules
	// (cfg.Triggers, pkg/celtrigger) against the items enumerated this cycle and
	// UNION any matched, gated agents into agentsDue. This runs alongside — never
	// instead of — the label/governor selection above: unionAgents only ever adds
	// names, and celMatchedAgents enforces the same pause/budget/on-demand gates,
	// so a CEL match can neither remove a governor-selected agent nor bypass a
	// paused agent or exhausted budget. Fully guarded/cheap: with no `triggers:`
	// configured, celEngineFor returns nil and celMatchedAgents does zero work.
	if celEngine := celEngineFor(cfg, logger); celEngine != nil {
		celAgents := celMatchedAgentsOnce(celEngine, actionable, cfg, gov, agentMgr.IsPaused, logger, &globalCELSeen)
		if len(celAgents) > 0 {
			before := len(agentsDue)
			agentsDue = unionAgents(agentsDue, celAgents)
			if len(agentsDue) > before {
				logger.Info("celtrigger: unioned CEL-matched agents into due set",
					"added", agentsDue[before:], "cel_matched", celAgents)
			}
		}
	}

	// #4247/#4263 (parent #3845): apply the shared convergence admission at the
	// internal-kick dispatch boundary — AFTER governor policy evaluated the raw
	// queue, BEFORE the scheduler caches and renders issues. Gated by the
	// runtime convergence rollout mode, captured once per pass: with mode "off"
	// (the DEFAULT) this is entirely inert and kickActionable IS actionable;
	// "shadow" logs and records what would be withheld but still dispatches the
	// raw population; only "enforce" gates the scheduled/cached issue payloads
	// below. The raw actionable population stays authoritative for governor
	// policy, dashboard status, PR/review dispatch, escalation, and every path
	// not explicitly enrolled.
	kickActionable := applyConvergenceKickAdmission(cfg, dashSrv, actionable, notifier, logger)
	if cfg.AutoMerge.NativeMergeQueue.Enabled {
		go func() {
			if err := dashSrv.ReconcileNativeQueues(ctx); err != nil {
				logger.Warn("native queue observations incomplete", "error", err)
			}
		}()
	}
	if err := dashSrv.ReconcileIntegration(ctx); err != nil {
		logger.Warn("integration observations incomplete", "error", err)
	}
	if cfg.IntegrationOrchestration.Execution.Effective().Mode != config.IntegrationOff {
		go func() {
			if err := dashSrv.ReconcileIntegrationExecution(ctx); err != nil {
				logger.Warn("integration execution bounded reconciliation incomplete", "error", err)
			}
		}()
	}
	kickActionable = dashSrv.IntegrationKickAdmission(kickActionable)
	// A workflow-model state handed to an agent profile is that profile's
	// work, not the generic lanes' (cncf/techdocs#395): withhold it here,
	// before the cache every kick (manual ones included) is built from.
	kickActionable = withholdWorkflowOwnedForKicks(cfg, ghClient, kickActionable, logger)

	sched.SetLastActionable(kickActionable)
	// Shadow advisory engine (hivecommons/hive#18464 phase 1): default off,
	// and when on it only records a read-only session's advice on the same
	// items, in the background; nothing here waits on or acts on it.
	if cfg.AdvisoryEngineMode() != config.AdvisoryEngineModeOff && dashSrv != nil {
		observeAdvisoryEngine(ctx, cfg, ghClient, dashSrv, kickActionable, logger)
	}
	// The filter compacts agentsDue in place, so snapshot it first to report
	// the targets it withholds alongside the other skips below.
	dueBeforeDeferral := append([]string(nil), agentsDue...)
	agentsDue = sched.FilterFirstScanDeferredAgents(agentsDue)
	agentsSkipped = append(agentsSkipped, firstScanDeferredSkips(dueBeforeDeferral, agentsDue)...)
	reviewPlan := planReviewDispatchForCycle(ctx, cfg, actionable, agentMgr, beadStores, reviewPlannerReadsFor(cfg, ghClient, logger), dashSrv.ReviewFixerHeld, gov.AgentPausedByMode, logger)
	dismissCheckedChangeRequests(ctx, cfg, ghClient, githubPRView(cfg, actionable), logger)
	// Before the cadence kicks are built: a queue-mode reviewer's ${PR_LIST}
	// marks the heads the swarm has in flight, this cycle's kicks included,
	// so the two never review the same head side by side. Only live rows of
	// an active dispatch: with review dispatch off the planner leaves the
	// state unpruned, so nothing is marked.
	if contributorLaneReviewDispatched(cfg) {
		sched.SetReviewDispatchPending(reviewPlan.LiveReviews(cfg.Review.PendingReviewTTL(), time.Now().UTC()), review.EffectivePendingReviewTTL(cfg.Review.PendingReviewTTL()))
	} else {
		sched.SetReviewDispatchPending(nil, 0)
	}
	emitReviewHumanEscalations(reviewPlan)
	// Size the reviewer lane to what the planner just left waiting
	// (hivecommons/hive#14685). A replica added here takes kicks from the
	// next cycle on; a retire only lands once the reviewer is idle.
	reviewerAutoscaler.withAudit(dashSrv).Run(ctx, cfg, reviewPlan, agentMgr, gov, logger, time.Now())
	// Size the scanner lane to the unclaimed actionable backlog
	// (hivecommons/hive#21236), same controller and guard order as the
	// reviewer lane above.
	scannerAutoscaler.withAudit(dashSrv).RunScanner(ctx, cfg, actionable, agentMgr, gov, logger, time.Now())
	auditWithheldReviewFixes(reviewPlan, dashSrv, logger)
	if ghClient != nil {
		postReviewAcknowledgements(ctx, reviewAckPosterFor(cfg, ghClient, logger), reviewPlan, logger)
	}
	applyHumanDecisionLabels(ctx, cfg, ghClient, actionable, reviewPlan, logger)
	if ghClient != nil {
		applyReviewPriorityLabels(ctx, cfg, ghClient, githubReviewQueue(cfg, reviewQueue), logger)
		applyReviewVerdictLabels(ctx, cfg, ghClient, githubPRView(cfg, actionable), reviewPlan, logger)
		sweepClosedPRVerdictLabels(ctx, cfg, ghClient, time.Now(), logger)
	}
	messages, messageSkips := sched.BuildKickMessagesWithSkips(kickActionable, agentsDue, func() map[string]struct{} {
		return supervisorFaultSet(agentMgr.AllStatuses())
	})
	agentsSkipped = append(agentsSkipped, messageSkips...)
	if limit := cfg.Governor.MaxOpenHivePRs; limit > 0 {
		kept, withheld := gateKickMessagesForOpenPRBackpressure(messages, countOpenHivePRs(actionable), limit, openPRBackpressureExempt(cfg))
		if len(withheld) > 0 {
			logger.Warn("open hive PR backpressure: withholding agent kicks",
				"open_prs", countOpenHivePRs(actionable), "limit", limit, "withheld", withheld)
		}
		messages = kept
	}
	if kept, withheld := gateKickMessagesForCIPressure(messages, ciPressureSaturatedGate, openPRBackpressureExempt(cfg)); len(withheld) > 0 {
		logger.Warn("ci pressure saturated: withholding agent kicks", "withheld", withheld)
		messages = kept
	}
	// Report only assembled targets as due. An idle reviewer lane or
	// unchanged supervisor fault set dispatches nothing and records no
	// LastKick, so a change can make the target eligible next evaluation.
	assembledTargets := make([]string, 0, len(messages))
	for _, msg := range messages {
		assembledTargets = append(assembledTargets, config.CadenceTargetKey(msg.Agent, msg.Repo))
	}
	renderedAt := time.Now()
	logger.Info("governor eval complete",
		"mode", govState.Mode,
		"issues", govState.QueueIssues,
		"prs", govState.QueuePRs,
		"agents_due", assembledTargets,
		"agents_skipped", agentsSkipped,
	)

	reconcilePlannedFixQueue(gov, cfg.Project.Org, actionable, reviewPlan.FixKicks)
	reviewKickByMessage := map[string]review.DispatchKick{}
	reviewKickFiles := reviewFixChangedFiles(ctx, reviewPlannerReadsFor(cfg, ghClient, logger))
	for _, k := range append(reviewPlan.ReviewKicks, reviewPlan.FixKicks...) {
		if !gov.AgentEligibleForCELKick(k.Agent) || agentMgr.IsPaused(k.Agent) {
			logger.Info("review swarm kick suppressed by governor gate", "agent", k.Agent, "pr", k.PRRef)
			continue
		}
		// Advisory complexity delta for the head (hivecommons/hive#21516):
		// both the reviewer and the author kick show it. Never blocks a kick.
		k.Message = scheduler.PrimeComplexityDelta(k.Message, ghClient.ReviewComplexityDelta(k.Repo, k.Number, k.HeadSHA))
		// Knowledge scoped to the files the PR changes (hivecommons/hive#24804),
		// e.g. a repository's rule for checking calls against a real CLI.
		// The changed files are read only when knowledge priming is on.
		if reviewKickFiles != nil {
			pr := review.PullRequest{Repo: k.Repo, Number: k.Number, HeadSHA: k.HeadSHA}
			k.Message = sched.PrimeReviewKick(scheduler.KickMessage{Agent: k.Agent, Message: k.Message}, k.Repo, k.Number, func() ([]string, bool) {
				return reviewKickFiles(pr)
			}).Message
		}
		messages = append(messages, scheduler.KickMessage{Agent: k.Agent, Message: k.Message, IssueRefs: []string{k.PRRef}, HeadSHA: k.HeadSHA})
		reviewKickByMessage[k.Agent+"\x00"+k.Message] = k
	}
	// Workflow-model hand-offs (cncf/techdocs#395): each owned item is
	// claimed for the agent that fills its profile, then kicked once; the
	// durable record is written on delivery. They go ahead of the
	// governor kicks: a lane takes one kick per pass, and an agent kicked
	// every cycle would otherwise defer its hand-off forever.
	workflowKickByMessage := map[string]workflowDispatchKick{}
	var workflowMessages []scheduler.KickMessage
	for _, k := range planWorkflowDispatchKicks(ctx, cfg, ghClient, actionable, dashSrv.IssueClaims(), func(agent string) bool {
		return gov.AgentEligibleForCELKick(agent) && !agentMgr.IsPaused(agent)
	}, func(agent string) (workflowAgentTurn, bool) {
		st, err := agentMgr.GetStatusFast(agent)
		if err != nil {
			return workflowAgentTurn{}, false
		}
		return workflowAgentTurnFrom(st)
	}, logger) {
		k.Message = sched.PrimeWorkflowDispatch(k.Message, k.Dispatch)
		// Open-PRs provenance for workflow_only repos, with the exact text
		// that will be sent (after priming) and before the send.
		recordPlannedHandoffKick(workflowHandoffKicks, k, time.Now())
		workflowMessages = append(workflowMessages, k.Message)
		workflowKickByMessage[workflowDispatchKickKey(k.Message)] = k
	}
	messages = append(workflowMessages, messages...)
	// A fix kick (a maintainer's changes_requested / `/hive decision`, or
	// the swarm's) goes ahead of the governor kick for the same agent, or
	// the governor kick owns the agent and the fix kick times out every
	// cycle (hivecommons/hive#13100).
	for _, agent := range pendingKickAgentsFromMessages(messages) {
		if !governorKickFairness.GovernorFirst(agent) {
			continue
		}
		attrs := []any{"agent", agent, "displaced_cycles", governorKickFairness.Displaced(agent), "limit", governorKickDisplacementLimit}
		if governorKickFairness.WarnOnce(agent) {
			logger.Warn("governor kick displaced by fix kicks on consecutive cycles; governor kick goes first this cycle", attrs...)
		} else {
			logger.Debug("governor kick still goes first: waiting for the agent's lane", attrs...)
		}
	}
	messages = orderStarvedReviewKicksFirst(orderReviewFixKicksFirst(messages, reviewKickByMessage, governorKickFairness.GovernorFirst), reviewKickByMessage, reviewLaneFairness.ReviewFirst)
	// Freshness bound before a kick (#13375): a ref older than
	// github.DecisionFreshnessBound in a cache-served or last-good snapshot
	// is confirmed with one targeted GET; during a hive-wide stale snapshot
	// last-good refs can still be dispatched for agent-side verification.
	plannedKicks := len(messages)
	messages = freshenKickMessages(ctx, ghClient.SnapshotFreshnessGuard(actionable, time.Now), actionable, messages, logger)
	observeKickFreshnessBlackout(dashSrv, actionable, plannedKicks > 0 && len(messages) == 0)
	// #4294: drop EVERY assembled kick while the provider is refusing on a
	// spending limit. Placed after all three sources have contributed —
	// governor-due agents, the CEL union, and the review swarm — because gating
	// only `agentsDue` earlier would still let a CEL match or a review kick fire
	// into the same clipped key.
	//
	var kickFailoverProviderBackoffMsgs []scheduler.KickMessage
	if len(messages) > 0 {
		beforeBackoff := append([]scheduler.KickMessage(nil), messages...)
		backoffWithheld := make([]string, 0, len(messages))
		filtered := messages[:0]
		for _, msg := range messages {
			if remaining, class, line, ok := agentMgr.ProviderErrorBackoffRemaining(msg.Agent); ok {
				logger.Warn(kickFailoverReasonProviderBackoff,
					"agent", msg.Agent,
					"class", class,
					"retry_in", remaining.Round(time.Second),
					"error", line)
				backoffWithheld = append(backoffWithheld, msg.Agent)
				kickOutcomeBackoffWithheld(kickOutcomesFor(cfg, logger), msg.Agent, class, remaining, time.Now())
				gov.RecordKickFailure(msg.Agent, fmt.Errorf("provider inference backoff (%s): %s", class, line), time.Now())
				continue
			}
			filtered = append(filtered, msg)
		}
		messages = filtered
		kickFailoverProviderBackoffMsgs = kickFailoverQuotaOffers(beforeBackoff, messages, backoffWithheld)
	}

	// Suppression is total rather than per-agent because the limit is on the
	// KEY: no agent can succeed while it is clipped. It self-heals — the first
	// inference call that succeeds after the provider's window resets clears the
	// signal — so there is no timer to tune and no operator action required.
	//
	// Deliberately does NOT force-pause agents. Operator pause state is a human
	// decision (#2573) and must not be forged by an automatic signal that will
	// clear itself; withholding kicks achieves the saving without leaving paused
	// agents behind for a human to un-pause by hand.
	//
	// Probe cycle: when the last rebuff has gone stale, ONE kick is
	// deliberately allowed through to find out whether the provider is
	// serving again. Its inference calls are what clear the latch (on a
	// 2xx) or re-freshen it (on another rebuff) — nothing else can. Only
	// one: the question is "is the window still clipped", and every kick
	// beyond the first spends a run to learn the same answer. Releasing it
	// re-arms suppression immediately, so the cycles while the probe's run
	// is still in flight withhold again rather than leaking more kicks.
	kickGate, kickFailoverProviderBudgetMsgs := gateProviderBudgetKickFailover(messages, suppressKicks, providerBudgetLatched)
	releaseProviderBudgetProbe := kickGate.ReleaseProbe
	if suppressKicks && len(messages) > 0 {
		logger.Warn("provider spending limit: withholding agent kicks",
			"withheld", kickGate.Withheld, "rebuffs", providerBudgetRebuffs, "since", providerBudgetSince,
			"next_probe_in", (providerBudgetProbeInterval - time.Since(providerBudgetProbe.Freshest(providerBudgetLastRebuff))).Truncate(time.Second))
	} else if releaseProviderBudgetProbe {
		if len(kickGate.Withheld) > 0 {
			logger.Warn("provider spending limit: withholding all but the probe kick",
				"withheld", kickGate.Withheld, "rebuffs", providerBudgetRebuffs, "since", providerBudgetSince)
		}
		logger.Info("provider spending limit: releasing a single probe kick",
			"probe_agent", kickGate.Kept[0].Agent, "rebuffs", providerBudgetRebuffs, "since", providerBudgetSince,
			"last_rebuff", providerBudgetLastRebuff, "probe_interval", providerBudgetProbeInterval)
	}
	messages = kickGate.Kept
	// PER-AGENT PROVIDER QUOTA HOLD (#18112). The spend gate above only sees
	// agents behind the hive's inference gateway; an agent whose own provider
	// refuses it for quota (Copilot's "monthly quota") is held here, per
	// agent, from the QuotaExhausted flag every backend reports. Review-swarm
	// kicks are in this list too, so a held reviewer gets no review work.
	quotaProbeNow := map[string]bool{}
	var kickFailoverQuotaMsgs []scheduler.KickMessage
	{
		kept, quotaWithheld, quotaProbes := agentQuotaHold.gate(messages, agentMgr.AllStatuses(), time.Now(), providerBudgetProbeInterval)
		if len(quotaWithheld) > 0 || len(quotaProbes) > 0 {
			logger.Warn(kickFailoverReasonQuota,
				"withheld", quotaWithheld, "probe", quotaProbes, "probe_interval", providerBudgetProbeInterval)
		}
		for _, agent := range quotaProbes {
			quotaProbeNow[agent] = true
		}
		// Kick failover (#29406): snapshot the messages the hold dropped,
		// before kept replaces messages, so their work can be offered to
		// standby clankers of each lane's role after the status publish
		// below — a failing native agent must not withhold work from
		// clankers-as-hive-agents. The offer itself is gated per lane
		// (agents.<lane>.standby.kick_failover) inside the dashboard.
		kickFailoverQuotaMsgs = kickFailoverQuotaOffers(messages, kept, quotaWithheld)
		messages = kept
	}
	// Self-upgrade drain (#11876): a hub-instructed upgrade is waiting for
	// in-flight kicks to end, so starting new turns would only feed the
	// restart. Withheld kicks stay due and go out from the new process.
	if target, draining := selfUpgradeDrain.Active(selfUpgradeDrainNow()); draining && len(messages) > 0 {
		logger.Info("self-upgrade drain: withholding new agent kicks",
			"target", target, "withheld", pendingKickAgentsFromMessages(messages))
		messages = nil
	}
	govState.PendingKicks = pendingKickAgentsFromMessages(messages)
	gov.SetPendingKicks(govState.PendingKicks)
	if notifyProviderBudget {
		notifier.Send("Provider spending limit reached", providerBudgetCause, notify.PriorityHigh)
	}

	if actionable.Issues.SLAViolations > 0 {
		toNotify, capped := selectSLABreachNotifications(actionable.Issues.Items)
		for _, issue := range toNotify {
			notifier.Send(
				"SLA 2x breach",
				fmt.Sprintf("%s age %dm: %s\n%s", actionableIssueRef(issue), issue.AgeMinutes, issue.Title, issue.URL),
				notify.PriorityHigh,
			)
		}
		if capped {
			logger.Info("SLA notification cap reached, skipping remaining", "remaining", actionable.Issues.SLAViolations-len(toNotify))
		}
	}

	// Scan agent panes for login-required patterns and pause + notify if detected
	loginscan.Scan(ctx, cfg, agentMgr, notifier, dashSrv, logger, loginSightings)
	// Agents whose Claude credential the provider rejected on a live check
	// (#18732) are waiting for an operator sign-in, not a restart: keep the
	// dashboard banner level with the runtime's BackendAuth marks.
	dashSrv.ReconcileClaudeLoginRevokedAlert(agentMgr.AllStatuses())
	reconcileClaudeSharedLoginUnsavedAlert(dashSrv, agentMgr)

	// Epoch captured before reading agent/governor state so a mutation that
	// lands mid-build (restart-count/budget reset) drops this snapshot instead
	// of letting it revert the mutation on the dashboard (#4348).
	buildEpoch := dashSrv.BeginStatusSnapshot()
	agentStatuses := agentMgr.AllStatuses()

	statusPayload := buildStatus(govState, actionable, agentStatuses, mergeVerdicts)
	// Green on a PR pill means "the sweep would merge this now" — the
	// verdict writeMergeEligible reached for this same actionable set a
	// few lines up, not a re-derivation from mergeable_state (#7478).
	dashboard.AttachMergeVerdicts(statusPayload, mergeVerdicts)
	// A PR pill also carries the hive's OWN review on that PR, so the queue
	// view shows where the hive has already spoken. Read from the durable
	// ledger, so this costs no GitHub call per PR; a missing or unreadable
	// ledger simply means no review pills this cycle.
	attachReviewLinksForDashboard(statusPayload, logger)
	// Ingest any JSONL findings agents wrote and persist them as beads.
	if advisoryStore != nil {
		findings, err := advisoryStore.ReadNewFindings()
		if err != nil {
			logger.Warn("failed to read advisory findings", "error", err)
		} else if len(findings) > 0 {
			// The canary gate's decisions live behind a seam (#7232); only the
			// effects — audit entry, critical bead — are supplied here.
			var scanCanary func(agent, reportText, source string) (ioscan.CanaryLeak, bool)
			if cfg.Ioscan.IsEnabled() && cfg.Ioscan.CanariesEnabled() {
				scanCanary = ioscan.DefaultCanaries.Scan
			}
			safeFindings := gateAdvisoryFindings(findings, advisoryIngestDeps{
				scanCanary: scanCanary,
				failClosed: cfg.Ioscan.FailClosed(),
				auditLog:   dashSrv.AuditLog,
				recordLeakBead: func(leak ioscan.CanaryLeak) {
					if store, ok := beadStores[leak.Agent]; ok && store != nil {
						if b, berr := store.Create(canaryLeakBeadTitlePrefix+leak.Source, beads.TypeAdvisory, beads.PriorityCritical, leak.Agent, ""); berr == nil {
							_ = store.MarkHiveFiled(b.ID)
							_ = store.SetMetadata(b.ID, "rule", ioscan.CanaryLeakRule)
							_ = store.SetMetadata(b.ID, "source", leak.Source)
						}
					}
				},
			}, logger)
			if persisted := advisory.PersistAsBeads(safeFindings, beadStores); persisted > 0 {
				logger.Info("advisory findings persisted as beads", "count", persisted)
			}
		}
	}

	// Reload bead stores from disk before building the digest. Agents write
	// beads via the bd CLI which persists directly to disk, so the in-memory
	// stores can become stale between eval cycles. Reload failures are deduped
	// (WARN once per distinct error, then DEBUG) — see beads_reload.go (#5505).
	reloadBeadStores(beadStores, logger)
	// #18493: release topic claims whose PR merged or closed, and follow a
	// claimed PR's renamed head branch.
	syncTopicClaims(beadStores, actionable, logger)
	// #20441: the supervisor's fault beads are written here, from the same
	// buildAgentStatus hive-status faults reads, and before the digest so it
	// shows them this cycle.
	if agentMgr != nil {
		syncSupervisorFaultBeads(agentMgr.AllStatuses(), beadStores, time.Now(), logger)
	}

	// Daemon-side plan ingest (hivecommons/hive#25156): turn any architect plan
	// file for a pending epic into children BEFORE the label trigger decides
	// whether to re-kick, so a plan written this cycle is never re-requested.
	// It reads local files and writes beads only, so it is not behind the
	// plan-from-label config or approval desk: the epic was already requested.
	if planning.PlanningAllowedAtLevel(inferACMMLevel(cfg)) {
		ingestArchitectPlans(beadStores, dashSrv, logger)
	}

	// Phase 4 Part B: `plan`/`epic` label trigger. An actionable issue carrying a
	// plan label auto-mints an epic and requests decomposition — the same flow as
	// the dashboard "Plan this issue" click, but triggered by the label. It runs
	// AFTER the store reload so FindByExternalRef sees current state (idempotent:
	// no duplicate epic if one already exists). Cheap, synchronous, adds NO
	// goroutine, and drives the architect only via SendKick (never the launch
	// path). Gated by config/ACMM so low-maturity hives stay advisory-only.
	if acmmLvl := inferACMMLevel(cfg); planning.PlanningAllowedAtLevel(acmmLvl) &&
		approvalDeskAllowsLegacyOperation(ctx, approvalDesk, cfg, toolapprove.KindPlanFromLabel, "plan-from-label", planning.ArchitectAgentName, logger) {
		planFromLabeledIssues(actionable, beadStores, agentMgr, gov, dashSrv, logger, cfg, acmmLvl)
	}

	// Plan-child governor sweep (hivecommons/hive#24362): route approved,
	// agent-suitable plan children out of the architect's store into an eligible
	// worker's store so that worker's `bd ready` can claim them, and re-gate
	// copies whose origin plan left "approved". Runs after the label trigger so
	// a plan auto-approved this cycle can route in the same tick.
	runPlanChildRoutingSweep(cfg, beadStores, agentMgr, dashSrv, logger, time.Now().UTC())

	// The finished evaluation is on the board, and its kicks go out, before
	// the advisory digest is built: pinning the digest reads GitHub once per
	// finding, which held both back for minutes (hivecommons/hive#27873). The
	// last digest stays on the status until SetAdvisoryDigest replaces it.
	if d := dashSrv.GetAdvisoryDigest(); d != nil {
		statusPayload.AdvisoryDigest = d
	}
	statusPublished := dashSrv.UpdateStatusIfFresh(statusPayload, buildEpoch)

	// Kick failover (#29406, #29504): every provider-withheld kick offers its
	// work to standby clankers of its lane's role. Offered here, after the
	// publish, so the admission queue the offer matches the kick's refs against
	// is this cycle's enumeration — the same freshness the standby auto-dispatch
	// just served. A lane without the switch is silent; the hub's own log names
	// every other refusal. A released provider-budget probe is not in these
	// batches: it still belongs to the native lane.
	withheldNativeKicks := make([]scheduler.KickMessage, 0, len(kickFailoverProviderBackoffMsgs)+len(kickFailoverProviderBudgetMsgs)+len(kickFailoverQuotaMsgs))
	withheldNativeKicks = append(withheldNativeKicks, kickFailoverProviderBackoffMsgs...)
	withheldNativeKicks = append(withheldNativeKicks, kickFailoverProviderBudgetMsgs...)
	withheldNativeKicks = append(withheldNativeKicks, kickFailoverQuotaMsgs...)
	reviewPlan = releaseWithheldNativeWork(cfg, reviewPlan, withheldNativeKicks, reviewKickByMessage, logger)
	offerKickFailoverWork(dashSrv, kickFailoverProviderBackoffMsgs, kickFailoverReasonProviderBackoff)
	offerKickFailoverWork(dashSrv, kickFailoverProviderBudgetMsgs, kickFailoverReasonProviderBudget)
	offerKickFailoverWork(dashSrv, kickFailoverQuotaMsgs, kickFailoverReasonQuota)

	// Advisory digest: build from beads (the source of truth).
	primaryRepo := primaryAdvisoryRepo(cfg)
	issueNum, hasPinnedAdvisoryIssue := advisoryIssueNumber(advisoryIssues, primaryRepo)
	hasExistingPinnedIssueForEmptyDigest := hasPinnedAdvisoryIssue &&
		primaryRepo == primaryRepoAtCycleStart &&
		hadPinnedAdvisoryIssueAtCycleStart
	// #23732: the digest's GitHub reads and its post are paced network I/O;
	// both run after kick dispatch so a due kick is not held behind them.
	advisoryDigestPass := func() {
		if !shouldBuildAdvisoryDigest(beadStores, ghClient, hasExistingPinnedIssueForEmptyDigest) {
			return
		}
		// Mark findings no agent has re-reported inside the staleness window
		// BEFORE the digest is built, so stale evidence is captioned. Silence is
		// not proof a finding healed: an agent run can be partial, truncated, or
		// non-deterministic, so absence cannot move an item to Recently Resolved.
		advCfg := cfg.Governor.Advisory
		if advCfg.StalenessDays > 0 {
			if marked := advisory.MarkStaleAdvisoryBeads(beadStores, time.Duration(advCfg.StalenessDays)*24*time.Hour); len(marked) > 0 {
				logger.Info("marked advisory findings not re-reported within the staleness window",
					"count", len(marked), "staleness_days", advCfg.StalenessDays, "titles", strings.Join(marked, "; "))
			}
		}
		// Repo entries may be org-qualified ("org/repo"); the digest linkifier
		// needs the bare repo name alongside the org.
		org, repoName := cfg.Project.Org, primaryRepo
		if parts := strings.SplitN(primaryRepo, "/", 2); len(parts) == 2 {
			org, repoName = parts[0], parts[1]
		}

		// #3704: pin the digest to ONE repo commit. Resolve the target repo's
		// latest commit ONCE here (invariants 1 & 3), cite it in the rendered
		// comment (invariant 2, via the footer FormatDigestMarkdown emits when
		// AnalyzedSnapshot is set), and verify each finding's file path against
		// that exact commit so a since-removed path (e.g. "docs/install.md") is
		// flagged as outdated rather than cited as live. Best-effort: if the SHA
		// cannot be resolved, fall back to the previous unpinned behavior rather
		// than skip the digest.
		//
		// This is resolved BEFORE the digest is built because the top-N cap
		// consumes it: ranking cannot prefer a live finding over a since-removed
		// one unless it knows which is which at ranking time (#2364).
		digestOpts := advisory.DigestOptions{
			MaxFindings: advCfg.MaxFindings,
			ShowAll:     advCfg.ShowAll,
		}
		if ghClient != nil {
			pinDigestSnapshot(ctx, &digestOpts, org, repoName, primaryRepo, cfg.Policies.Branch, digestSnapshotDeps{
				defaultBranch: func(ctx context.Context, owner, repo string) (string, error) {
					r, _, err := ghClient.GetRepo(ctx, owner, repo)
					if err != nil {
						return "", err
					}
					return r.GetDefaultBranch(), nil
				},
				latestCommit:  ghClient.LatestCommitHash,
				pathExists:    ghClient.PathExistsAtRef,
				issueClosedAt: ghClient.IssueClosedAt,
			}, logger)
		}
		digest := advisory.BuildDigestFromBeads(beadStores, string(govState.Mode), digestOpts)
		enrichAdvisoryLinkedWork(ctx, ghClient, digest, org, repoName, logger)
		if advisoryStore != nil {
			advisoryStore.SetLatestDigest(digest)
		}
		dashSrv.SetAdvisoryDigest(digest)
		// The post carries the advice computed when the status was published;
		// a snapshot a mutation dropped has none, so the next cycle posts.
		if !statusPublished {
			return
		}
		hiveAdvice := statusPayload.HiveAdvice

		// Post whenever there is something CURRENT to say: open findings,
		// recently resolved ones, or an empty evaluation for a hive that already
		// has a pinned advisory issue. The resolved and empty cases matter for
		// freshness: otherwise the pinned comment and AdvisoryLastPostedAt
		// freeze after the last finding disappears, and the hub reports a stale
		// advisory loop even though the agents are running cleanly.
		//
		// advisoryPostDue additionally paces the GitHub write to the
		// operator's governor.advisory.update_interval_s (#4820); 0/unset
		// keeps this exact per-cycle cadence. cfg is read live each cycle —
		// the same pattern as the staleness/max-findings knobs above — so a
		// dashboard edit applies from the next cycle without a restart. The
		// digest itself and the dashboard state above still refresh every
		// cycle; only the comment write is throttled. Note the #4821
		// write-through counts consecutive unchanged post ATTEMPTS, so its
		// forced full rewrite stretches with this interval (60 attempts ×
		// interval) — acceptable, since it only heals out-of-band comment
		// edits, and documented in the settings tooltip.
		// governor.advisory.target routes the comment write: GitHub (default,
		// the unchanged path below) or a designated Linear issue. For the
		// Linear route the configured issue plays the pinned issue's role in
		// the empty-digest freshness rule, so a clean Linear-sourced hive
		// keeps refreshing its comment exactly as a GitHub one does.
		advisoryTarget, advisoryLinearIssue, advisoryRouteErr := resolveAdvisoryDigestRoute(cfg)
		hasDigestHome := hasExistingPinnedIssueForEmptyDigest ||
			(advisoryTarget == config.AdvisoryTargetLinear && advisoryRouteErr == nil)
		if shouldPostAdvisoryDigest(digest, ghClient, hasDigestHome) &&
			advisoryPostDue(advCfg, primaryRepo, time.Now(), logger) {
			bySeverity, agentNames := summarizeDigestForLog(digest)
			logger.Info("advisory digest built",
				"total_findings", digest.TotalCount,
				"critical", bySeverity["critical"],
				"high", bySeverity["high"],
				"medium", bySeverity["medium"],
				"low", bySeverity["low"],
				"agents", agentNames,
				"resolved_count", len(digest.RecentlyResolved),
			)
			if digest.TotalCount == 0 && len(digest.RecentlyResolved) == 0 {
				logger.Info("advisory digest empty — posting freshness marker",
					"repo", primaryRepo, "issue", issueNum)
			}

			buildInfo, instrInfo := advisoryBuildFooter(cfg)
			md := advisory.FormatDigestMarkdown(digest, advisory.DigestOptions{
				MaxFindings:  digestOpts.MaxFindings,
				ShowAll:      digestOpts.ShowAll,
				Org:          org,
				ShowEmpty:    digest.TotalCount == 0 && len(digest.RecentlyResolved) == 0,
				PrimaryRepo:  repoName,
				Advice:       hiveAdvice,
				DashboardURL: advisoryDashboardOrigin(cfg),
				Build:        buildInfo,
				Instructions: instrInfo,
			})
			// The routing/classification decisions live in
			// publishAdvisoryDigest (#7232); only the effects are wired here.
			// The App is the sole advisory-digest writer (#1927): a user-token
			// failure must never drive the App banner, so every banner hook
			// below is fed exclusively by the App's own error.
			// digest_min_interval is read live like the other advisory knobs
			// (#17435): a dashboard edit applies from the next cycle.
			ghClient.SetAdvisoryDigestMinInterval(advCfg.EffectiveDigestMinInterval())
			publishAdvisoryDigest(ctx, md, digest, advisoryPublishRoute{
				target:         advisoryTarget,
				linearIssue:    advisoryLinearIssue,
				routeErr:       advisoryRouteErr,
				primaryRepo:    primaryRepo,
				issueNum:       issueNum,
				hasPinnedIssue: hasPinnedAdvisoryIssue,
				ensureErr:      advisoryEnsureErr,
				// #20226: a Forgejo-only hive has no GitHub issue to post to.
				primaryNotOnGitHub: !cfg.RepoOnGitHub(primaryRepo),
			}, advisoryPublishDeps{
				postGitHub: ghClient.PostAdvisoryDigest,
				postLinear: func(ctx context.Context, linearIssue, md string) error {
					return postAdvisoryDigestToLinear(ctx, cfg, linearIssue, md)
				},
				recordError: dashSrv.RecordAdvisoryError,
				recordPosted: func(findings, overflow int) {
					dashSrv.RecordAdvisoryPost(findings)
					recordAdvisoryPostSuccess(primaryRepo, time.Now())
					dashSrv.RecordAdvisoryOverflow(overflow)
				},
				onWriteForbidden: func(ctx context.Context) {
					// App is installed (we found the issue) but a real WRITE
					// was forbidden. #2353: attribute this honestly — surface
					// a DISTINCT write-forbidden state naming the likeliest
					// cause instead of faking a permission gap the diagnosis
					// just disproved.
					msg, state := classifyGitHubAppWriteForbidden(ctx, ghClient.AppAuth(), cfg.Project.Org, primaryRepo)
					dashSrv.SetGitHubAppRequired(true)
					dashSrv.SetGitHubAppPermIssue(msg)
					dashSrv.SetGitHubAppState(state.String())
					logger.Warn("GitHub App write failed — cannot write issue comments",
						"repo", primaryRepo, "state", state.String(),
						"operator_actionable", state.OperatorActionable(), "detail", msg)
				},
				onRepoMoved: func(ctx context.Context, moved *github.RepoMovedError) {
					// #11791: the write was refused because the repository
					// now lives under another owner. The installation is
					// healthy, so the generic write-forbidden remedy would
					// misdirect the operator; name the move instead.
					dashSrv.SetGitHubAppRequired(true)
					dashSrv.SetGitHubAppPermIssue(moved.Error())
					dashSrv.SetGitHubAppState(github.AppStateRepoMoved.String())
					logger.Warn("GitHub App write failed — repository transferred to another owner",
						"configured", moved.Configured, "current", moved.Current)
				},
				recordRepoPaused: func(repo string) {
					recordAdvisoryPostSuccess(repo, time.Now())
				},
				recordWriteForbidden: func(repo string) {
					backoff := advCfg.PostRetryBackoff()
					recordAdvisoryPostForbidden(repo, time.Now(), backoff)
					if backoff > 0 {
						logger.Warn("advisory digest write forbidden — pausing post attempts",
							"repo", repo, "retry_after", backoff.String(),
							"knob", "governor.advisory.post_retry_backoff_s")
					}
				},
				onAuthFailure: func(ctx context.Context) {
					// Same verdict function as boot and Re-check, so a healthy
					// or unclassifiable probe cannot raise the banner here.
					raise, msg, state := classifyGitHubAppFailure(ctx, ghClient.AppAuth(), cfg.Project.Org, logger)
					if !raise {
						return
					}
					dashSrv.SetGitHubAppRequired(true)
					if msg != "" {
						dashSrv.SetGitHubAppPermIssue(msg)
					}
					dashSrv.SetGitHubAppState(state.String())
					logger.Warn("GitHub App authentication failed posting advisory digest",
						"repo", primaryRepo, "state", state.String(),
						"operator_actionable", state.OperatorActionable())
				},
				onWriteProven: func(ctx context.Context) {
					// A successful write proves the app is installed AND has
					// write access — clear BOTH the perm issue and the
					// app-required flag, or the "Not Installed" banner sticks
					// forever despite tokens working.
					dashSrv.SetGitHubAppPermIssue("")
					dashSrv.SetGitHubAppRequired(false)
					dashSrv.ClearPendingGitHubAppInstall()
					// The same proof retires stale ACCESS findings (#2575).
					if healed := advisory.CloseHealedAppAuthFindings(beadStores); len(healed) > 0 {
						logger.Info("closed healed GitHub App access findings after successful App digest post",
							"count", len(healed), "titles", strings.Join(healed, "; "))
					}
					// Repo-ACCESS findings need their own proof: a digest post
					// only proves issues:WRITE, so verify with a real
					// advisor-scoped Contents read, memoized per repo.
					readVerified := map[string]bool{}
					canRead := func(ownerRepo string) bool {
						target := ownerRepo
						if target == "" {
							target = primaryRepo
						}
						owner, name := cfg.Project.Org, target
						if i := strings.LastIndex(target, "/"); i > 0 {
							owner, name = target[:i], target[i+1:]
						}
						if owner == "" || name == "" {
							return false
						}
						key := owner + "/" + name
						if v, ok := readVerified[key]; ok {
							return v
						}
						appAuth := ghClient.AppAuth()
						if appAuth == nil {
							// Static-token client: no advisor-tier token can be
							// minted, so leave the finding open.
							return false
						}
						err := appAuth.VerifyRepoRead(ctx, owner, name)
						if err != nil {
							logger.Info("repo-access finding left open: advisor read probe failed",
								"repo", key, "error", err)
						}
						readVerified[key] = err == nil
						return readVerified[key]
					}
					if healed := advisory.CloseHealedRepoAccessFindings(beadStores, canRead); len(healed) > 0 {
						logger.Info("closed healed repo-access findings after verified advisory read path",
							"count", len(healed), "titles", strings.Join(healed, "; "))
					}
				},
			}, logger)
			// Opt-in (#18448): the same digest goes to each other repo's own
			// report, paced per repo by the post gate. Off, the list is empty.
			if advisoryTarget == config.AdvisoryTargetGitHub {
				postAdvisoryDigestToSecondaryRepos(ctx, md, advisoryIssues, advisoryPerRepoSecondaryRepos(cfg), advisoryRepoIssueGate, advisorySecondaryPostDeps{
					post:   ghClient.PostAdvisoryDigest,
					isOpen: ghClient.AdvisoryIssueOpen,
					due: func(repo string) bool {
						return advisoryPostDue(advCfg, repo, time.Now(), logger)
					},
					recordSuccess: func(repo string) {
						recordAdvisoryPostSuccess(repo, time.Now())
					},
					recordForbidden: func(repo string) {
						recordAdvisoryPostForbidden(repo, time.Now(), advCfg.PostRetryBackoff())
					},
				}, time.Now(), logger)
			}
		}
	}

	// Kick dispatch lives after the first dashboard publish. SendKick can block on
	// a degraded or login-walled CLI; /api/status and S8 auto-dispatch must still
	// observe the completed governor enumeration before that wait starts (#8659).
	// Kick dispatch lives behind a seam (#7232): the skip rules and the
	// single-probe rule are the decisions worth testing, and they were
	// previously unreachable without a tmux session and a live governor.
	var deliveredReviewKicks []review.DispatchKick
	var deliveredKicks []scheduler.KickMessage
	fixQueue := reviewFixKickQueue{governor: gov, org: cfg.Project.Org, kicks: reviewKickByMessage}
	if len(messages) > 0 {
		// #22337: drop a message identical to one the no-progress ledger
		// parked. This is the enforcement point: the agent stays due, so a
		// message whose prompt or head HAS changed still goes out and
		// resumes the lane.
		messages = filterKickNoProgress(gov, messages, logger)
	}
	if len(messages) > 0 {
		// governor.kick wraps the whole dispatch pass; each delivered kick
		// still gets its own agent.kick child via startKickSpan below.
		kickCtx, kickPassSpan := tracing.StartSpan(ctx, "governor.kick",
			attribute.Int("hive.kicks.assembled", len(messages)))
		ctx := kickCtx
		dispatchStartedAt := time.Now()
		logger.Info("kick dispatch starting",
			"messages", len(messages),
			"agents", pendingKickAgentsFromMessages(messages),
			"since_render_s", time.Since(renderedAt).Round(time.Second).String())
		dispatchAgentKicks(messages, releaseProviderBudgetProbe, kickDispatchDeps{
			backoffRemaining: agentMgr.ProviderErrorBackoffRemaining,
			kickID:           newKickID,
			sendKick: fixKickReservingSender(reviewKickByMessage, dashSrv.ReserveResidentFix, kickOutcomeSender(kickOutcomesFor(cfg, logger), func(agentName, message, kickID string) error {
				return sendKickWithTraceContext(crux.ContextWithKickID(ctx, kickID), agentMgr, agentName, message, crux.GovernorCadenceKickSource)
			}, func(agent, message string) bool {
				_, ok := workflowKickByMessage[workflowDispatchKickKey(scheduler.KickMessage{Agent: agent, Message: message})]
				return ok
			}), logger),
			startStoppedAgent: func(agentName string) error {
				if !agentMgr.GovernorMayStart(agentName) {
					return nil
				}
				agentMgr.MarkStartupLaunchQueued([]string{agentName})
				if err := agentMgr.Start(ctx, agentName); err != nil {
					if stoppedAgentStartErrorIsBenign(err) {
						logger.Info("stopped agent start raced with existing launch before governor kick", "agent", agentName, "error", err)
						return nil
					}
					return fmt.Errorf("start stopped agent: %w", err)
				}
				logger.Info("started stopped agent before governor kick", "agent", agentName)
				return nil
			},
			startKickSpan: func(agentName, kickID string) func(error) {
				agentCfg := cfg.Agents[agentName]
				// The kick id (#28931) joins this span to the delivery leg's
				// agent.send_kick span and the audit records for the same kick.
				attrs := tracing.AgentKickAttributes(
					agentName,
					agentCfg.Backend,
					agentCfg.Model,
					agentCfg.Role,
					string(govState.Mode),
					inferACMMLevel(cfg),
				)
				if kickID != "" {
					attrs = append(attrs, attribute.String(crux.AttrHiveKickID, kickID))
				}
				_, kickSpan := tracing.StartSpan(ctx, "agent.kick", attrs...)
				return func(err error) {
					if err != nil {
						kickSpan.RecordError(err)
					}
					kickSpan.End()
				}
			},
			onReviewDelivered: func(msg scheduler.KickMessage) {
				fixQueue.Delivered(msg)
				if k, ok := reviewKickByMessage[msg.Agent+"\x00"+msg.Message]; ok {
					deliveredReviewKicks = append(deliveredReviewKicks, k)
					persistReviewDispatchStateInProgress(reviewPlan, deliveredReviewKicks, logger)
				}
			},
			onDeferred: func(msg scheduler.KickMessage) {
				if k, ok := workflowKickByMessage[workflowDispatchKickKey(msg)]; ok {
					releaseWorkflowDispatch(k)
				}
				fixQueue.Deferred(msg)
			},
			onFailed: func(msg scheduler.KickMessage, err error) {
				if k, ok := workflowKickByMessage[workflowDispatchKickKey(msg)]; ok {
					releaseWorkflowDispatch(k)
				}
				gov.RecordKickFailure(msg.Agent, err, time.Now())
				if k, ok := reviewKickByMessage[reviewKickKey(msg)]; ok {
					logUndeliveredReviewKick(logger, dashSrv, k, err)
				}
				reviewPlan = releaseWithheldNativeWork(cfg, reviewPlan, []scheduler.KickMessage{msg}, reviewKickByMessage, logger)
				// Kick failover (#29406): the native agent could not take
				// this kick (down — crash-looping, needs-login, stopped — or
				// the send itself failed), so its work is offered to standby
				// clankers of the lane's role instead of dying with the
				// delivery — unless the lane is merely occupied, which
				// kick_failover_note.go keeps out. Gated per lane inside the
				// dashboard; a healthy lane never reaches this effect.
				offerFailedKickWork(dashSrv, msg, err)
			},
			onDelivered: func(msg scheduler.KickMessage, kickID string, deliveredAt time.Time) {
				deliveredKicks = append(deliveredKicks, msg)
				if quotaProbeNow[msg.Agent] {
					// The only kick a held agent can receive is its probe;
					// stamp it on delivery so a failed or deferred probe
					// is retried next cycle (#18112).
					agentQuotaHold.MarkProbeDelivered(msg.Agent, deliveredAt)
				}
				gov.RecordKickWithKey(msg.Agent, msg.Repo,
					kickoutcome.Key{PromptHash: kickoutcome.PromptHash(msg.Message), HeadSHA: msg.HeadSHA},
					msg.IssueRefs, deliveredAt)
				sched.RecordSupervisorKick(msg, deliveredAt)
				scheduler.RecordReviewerLaneKick(msg, deliveredAt)
				// A routed fixer rebase attempt's deadline starts when a
				// kick carrying it reaches the fixer, not when it was routed.
				recordRebaseAttemptDeliveries(msg.Agent, msg.Message, deliveredAt, logger)
				auditDetail := "trigger=governor-eval"
				if kickID != "" {
					// The kick id (#28931) makes the audit record greppable
					// against the kick's spans and log line.
					auditDetail += " kick_id=" + kickID
				}
				dashSrv.AuditLog("governor", "kick", auditDetail, msg.Agent)
				if k, ok := workflowKickByMessage[workflowDispatchKickKey(msg)]; ok {
					recordWorkflowDispatchDelivered(cfg, k, deliveredAt, logger)
					dashSrv.AuditLog("governor", "workflow-dispatch", "item="+k.Entry.Ref+" profile="+k.Entry.Profile+" state="+k.Entry.State, msg.Agent)
				}

				// Record issue-scoped kicks into the lifecycle timeline. Cheap,
				// guarded, and nil-safe (Record no-ops on a nil dashboard/store).
				recordKick(ctx, dashSrv, msg.Agent, msg.IssueRefs...)
				// A review-swarm kick (review or fix) names a pull request,
				// not an issue: its IssueRefs is the PR ref. Listing it in
				// the issue-claims ledger made the author's next comment on
				// its own PR an issue "start signal", so the PR was claimed
				// as an issue and staged stage/030-pr-in-progress — an
				// issue-only stage — until the PR sweep healed it.
				reviewKick, isReview := reviewKickByMessage[msg.Agent+"\x00"+msg.Message]
				if !isReview {
					// #8380/#10527: list these issues for the kicked agent so
					// contributors and other agents back off while the kick is
					// live; the claim itself is recorded on the agent's first
					// start signal (recordAgentStart), not here.
					recordAgentKickListings(dashSrv, cfg.Project.Org, msg.Agent, msg.IssueRefs, deliveredAt, logger)
				}

				// #12128: record which issue/PR/head SHA this kick was launched
				// for, so /api/launch-cost can place the turn's spend. Review
				// kicks carry the PR head; governor kicks carry the issue refs.
				if tokenCollector != nil {
					tokenCollector.RecordLaunch(launchRecordForKick(msg, reviewKick, isReview, time.Now()))
				}

				// Log token state at time of kick for cost attribution
				if tokenCollector != nil {
					if summary := tokenCollector.Summary(); summary != nil {
						agentTokens := summary.ByAgent[msg.Agent]
						logger.Info("kick token snapshot",
							"agent", msg.Agent,
							"agent_tokens", agentTokens,
							"total_tokens", summary.TotalTokens,
							"total_sessions", summary.SessionCount,
						)
					}
				}
			},
			markProbeReleased: providerBudgetProbe.MarkReleased,
			now:               time.Now,
		}, logger)
		kickPassSpan.SetAttributes(attribute.Int("hive.kicks.review_delivered", len(deliveredReviewKicks)))
		kickPassSpan.End()
		logger.Info("kick dispatch complete",
			"delivered", len(deliveredKicks),
			"dispatch_s", time.Since(dispatchStartedAt).Round(time.Second).String(),
			"since_render_s", time.Since(renderedAt).Round(time.Second).String())
	}
	// #23732: the advisory digest runs after dispatch (see advisoryDigestPass
	// above); it must not sit between kick assembly and delivery.
	advisoryDigestPass()
	observeKickLanes(messages, deliveredKicks, reviewKickByMessage)
	persistReviewDispatchState(reviewPlan, deliveredReviewKicks, logger)

	// A review gate holding green heads on a subsystem that cannot clear them
	// must file the hive's own issue rather than sit mute.
	appendReviewStallSelfReports(cfg, actionable, reviewPlan, statusPayload, dashSrv)
	publishFleetReportsWith(ctx, logger, dashSrv, statusPayload.FleetReport, newSelfReportPublishDeps(cfg, ghClient, dashSrv))

	if agentStats := dashboard.CollectAgentStats(statusPayload); len(agentStats) > 0 {
		gov.AttachAgentStats(agentStats)
	}

	if repoSnaps := dashboard.CollectRepoSnapshots(statusPayload); len(repoSnaps) > 0 {
		gov.AttachRepoSnapshots(repoSnaps)
	}

	if nousState != nil {
		var tokenSummary *tokens.AggregateSummary
		if tokenCollector != nil {
			tokenSummary = tokenCollector.Summary()
		}
		if err := nousState.RecordSnapshot(govState, actionable, agentsDue, agentMgr.AllStatuses(), tokenSummary); err != nil {
			logger.Warn("failed to record nous snapshot", "error", err)
		}
		runNousObservations(ctx, logger, newNousObservationDeps(cfg, nousState))
	}
}
