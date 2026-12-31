package github

import (
	"context"
	"fmt"
	"github.com/hivecommons/hive/pkg/modelfamily"
	"log/slog"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/runtrailer"
)

// AttributionTrailerPrefix opens the visible trailer line. Neutral wording,
// stable and greppable, also the marker AppendTrailer uses to avoid stacking
// a second trailer onto a retried request. It is a plain-ASCII "-- " because
// em-dashes are never allowed in text hive writes.
const AttributionTrailerPrefix = "-- hive:"

// LegacyAttributionTrailerPrefix is the em-dash spelling of the trailer that
// hive wrote before the plain-ASCII rule. Readers must keep recognising it:
// thousands of PRs and issues already carry it. Writers never emit it.
const LegacyAttributionTrailerPrefix = "\u2014 hive:"

// trailerPrefixes lists every spelling a reader must accept, current first.
var trailerPrefixes = []string{AttributionTrailerPrefix, LegacyAttributionTrailerPrefix}

// HasAttributionTrailerPrefix reports whether s starts with either spelling of
// the trailer prefix, and which one.
func HasAttributionTrailerPrefix(s string) (string, bool) {
	for _, p := range trailerPrefixes {
		if strings.HasPrefix(s, p) {
			return p, true
		}
	}
	return "", false
}

// Audit action names for creation events, following the audit log's
// snake_case action convention (cf. "config_governor_health").
const (
	// AuditActionAgentPRCreated is the audit action recorded when the
	// PR-request watcher opens a PR on an agent's behalf.
	AuditActionAgentPRCreated = "agent_pr_created"
	// AuditActionAgentIssueCreated is the audit action recorded when the
	// issue-request watcher creates an issue on an agent's behalf.
	AuditActionAgentIssueCreated = "agent_issue_created"
	// AuditActionAgentCommentCreated is the audit action recorded when the
	// issue-request watcher posts an issue/PR comment on an agent's behalf.
	AuditActionAgentCommentCreated = "agent_comment_created"
	// AuditActionAgentIssueRejectedDuplicate is the audit action recorded when
	// the issue-request watcher REFUSES a create because a maintainer recently
	// closed an agent-filed issue with the same file-reference set as
	// not-planned/duplicate (#6463). Audited so the suppression is visible to
	// operators — a silent gate would be indistinguishable from a lost finding.
	AuditActionAgentIssueRejectedDuplicate = "agent_issue_rejected_duplicate"
	// AuditActionAgentIssuePriorArtRefused is the audit action recorded when
	// the issue-request watcher REFUSES a create under the prior-art filing
	// verdict (hivecommons/hive#13879): either the request matches existing
	// work at or above the gate threshold, or a medium match lacks the
	// required "Gap vs existing" section. The detail names the match so the
	// refusal is visible to operators, not just in the agent's bead store.
	AuditActionAgentIssuePriorArtRefused = "agent_issue_prior_art_refused"
	// AuditActionAgentIssueEmptyAdvisoryRefused: the relay refused an
	// issue-create whose body is a dedupe checklist with nothing actionable
	// in it (hivecommons/hive#15381).
	AuditActionAgentIssueEmptyAdvisoryRefused = "agent_issue_empty_advisory_refused"
	// AuditActionAgentIssueWritingIncomplete: with
	// issues.write_for_floor_tier on, the relay filed a new agent-written
	// work item that lacks a part of the writing checklist (file
	// references, tests, out of scope) and added a note naming them. The
	// issue is always filed; detail names the recent contributor models it
	// was written for and the missing parts. The value keeps its first
	// name, like the setting's key, so audit filters set on it keep working.
	AuditActionAgentIssueWritingIncomplete = "agent_issue_floor_tier_incomplete"
	// AuditActionAgentIssueRepeatBreakdownRefused: the relay refused a child
	// issue for a parent whose earlier breakdown still has open children
	// (hivecommons/hive#21062).
	AuditActionAgentIssueRepeatBreakdownRefused = "agent_issue_repeat_breakdown_refused"
	// AuditActionAgentIssueFolded: the issue-request watcher folded an agent
	// finding into an open twin as a <!-- hive-finding-folded --> comment
	// instead of filing it (hivecommons/hive#24287). Target is the twin;
	// detail carries folded_title (quoted) and reason (subject, file_set or
	// component:<path>). Recorded alongside agent_issue_created
	// consolidated=true, and only when this request wrote the fold: a
	// re-file that a marked human-filed twin absorbs silently records nothing.
	AuditActionAgentIssueFolded = "agent_issue_folded"
	// AuditActionConsolidatorBundleGrouped: dispatch-time work bundling
	// (pkg/scheduler/workbundle.go) grouped a root's children into one work
	// package, or late children joined a held one (hivecommons/hive#25157).
	// Detail carries decision (grouped or joined), children, event_key and
	// reason; repo/number name the root.
	AuditActionConsolidatorBundleGrouped = "consolidator_bundle_grouped"
	// AuditActionConsolidatorBundleSkipped: dispatch-time work bundling kept a
	// family's children separate (root blocked, or a separate directive on
	// the root). Same detail shape as AuditActionConsolidatorBundleGrouped.
	AuditActionConsolidatorBundleSkipped = "consolidator_bundle_skipped"
	// AuditActionConsolidatorStackCarried: stack recognition
	// (workbundle_stack.go) first saw an open PR carried by an open stack PR.
	// Target is the carried PR; detail carries carrier, via and event_key.
	AuditActionConsolidatorStackCarried = "consolidator_stack_carried"
	// AuditActionConsolidatorStackReleased: stack recognition no longer sees
	// a PR it recorded as carried as carried by that stack PR.
	AuditActionConsolidatorStackReleased = "consolidator_stack_released"
	// AuditActionHiveIssueCreated is the audit action recorded when the hive
	// itself creates an issue (advisory issue, ACMM-gap issue).
	AuditActionHiveIssueCreated = "hive_issue_created"
	// AuditActionHiveIssueReused is the audit action recorded when the hive's
	// ACMM-gap filing reuses a matching open issue instead of creating one —
	// a GitHub consolidate-open match or a Linear FindOpenIssue match
	// (hivecommons/hive#25074). It is deliberately NOT
	// AuditActionHiveIssueCreated: the hive did not create the issue, and the
	// issue-created throughput counts must not count a reuse.
	AuditActionHiveIssueReused = "hive_issue_reused"
	// AuditActionPRMerged is the audit action recorded when the hive merges a
	// PR as the App bot over REST (MergePR). It closes the create→merge loop on
	// the dashboard audit log: issue created → PR created → PR merged. Detail
	// carries path= naming which hive path merged it (see PRAuditPath*).
	AuditActionPRMerged = "pr_merged"
	// AuditActionPromotionDecision records one auto_merge.promotions
	// decision on a branch-promotion pull request (promotion.go): the
	// sentinel's content exemption, the promotion lane's merge, or its
	// refusal because the live tree check failed right before the merge.
	// Detail carries decision=, head=, source=, source_sha= and tree=.
	AuditActionPromotionDecision = "promotion_decision"
	// AuditActionReleaseCreated is the audit action recorded when an eligible
	// owner approval makes the hub create a GitHub release.
	AuditActionReleaseCreated = "release_created"
	// AuditActionWorkflowLabelRemoved records a workflow model's stale
	// label deleted from a repository on unbind/rebind
	// (hivecommons/hive#17620).
	AuditActionWorkflowLabelRemoved = "workflow_label_removed"
	// AuditActionPRClosed is the audit action recorded when the hive closes a
	// PR WITHOUT merging it: the issue-request watcher's close relay targeting
	// a pull request number. It is the "closed without merging" half of the
	// PR throughput counts; agent_issue_closed stays issues-only. Detail
	// carries path= (see PRAuditPath*).
	AuditActionPRClosed = "pr_closed"
	// AuditActionAdvisoryCommented is the audit action recorded when the hive
	// FIRST posts the advisory digest comment on the advisory issue. The digest
	// is refreshed (EditComment) roughly once a minute; those updates are NOT
	// audited — only the initial creation, a once-per-issue event.
	AuditActionAdvisoryCommented = "advisory_commented"
	// AuditActionPRAttributionReconciled is the audit action recorded when the
	// hub appends a missing attribution trailer to an ALREADY-EXISTING PR
	// (ReconcilePRAttribution). It is deliberately NOT AuditActionAgentPRCreated:
	// the hive did not create these PRs — a contributor's relay did, under the
	// contributor's own identity — and the audit log's create→merge loop (issue
	// created → PR created → PR merged) would otherwise count every reconciled
	// contributor PR as a hive PR creation that never happened. The relay path
	// calls it only for a PR the hub verified on GitHub (the task's repo, the
	// contributor's login or the hive's App), so a contributor cannot cause an
	// entry for someone else's PR; the backend and model are the relay's own
	// report. Who wrote the PR is AuditActionPRAuthorRecorded.
	AuditActionPRAttributionReconciled = "pr_attribution_reconciled"
	// AuditActionIssueClaimed is recorded when an agent claims an issue — the
	// issue-request watcher applies a `hive/claimed-by-<agent>` label (App bots
	// cannot be GitHub assignees, so ownership is signaled by a namespaced label
	// rather than an assignee). It is a countable "this agent took work" signal
	// on the activity trail.
	AuditActionIssueClaimed = "agent_issue_claimed"
	// AuditActionAgentLabelApplied is recorded when the issue-request watcher
	// adds or removes labels on an agent's behalf (kind "label", #9587). The
	// detail carries the labels added and removed; hive-controlled labels are
	// refused by the relay and never reach this entry. It is distinct from
	// hive_label_applied, which is the hive labeling on its own initiative.
	AuditActionAgentLabelApplied = "agent_label_applied"
	// AuditActionAgentIssueDecisionResolved is recorded when the issue relay
	// downgrades a Hive-authored non-risk engineering decision request from
	// stage/085 parking to the ordinary actionable path.
	AuditActionAgentIssueDecisionResolved = "agent_issue_decision_resolved"
	// AuditActionGateProposalStaleNoted is recorded when the stale
	// gate-proposal sweep posts or refreshes its note on a gate proposal
	// parked past decisions.gate_proposal.stale_after with no owner-only
	// rationale and no implementing pull request (hivecommons/hive#24267).
	// The detail carries outcome (created/updated) and parked_since; nothing
	// is recorded when the note was skipped, unchanged or held by the
	// write-back gate.
	AuditActionGateProposalStaleNoted = "gate_proposal_stale_noted"
	// AuditActionFiledForHelpCloseReleased is recorded when the
	// filed-for-help close-release sweep strips a `hive:filed-for-help`
	// marker from an issue that has closed (hivecommons/hive#24307), so the
	// gates that read the marker live stop parking the PRs it held at
	// stage/085. The detail carries the filer the marker named; nothing is
	// recorded when the marker was absent, the issue was open again, or the
	// write-back gate held the release.
	AuditActionFiledForHelpCloseReleased = "filed_for_help_close_released"
	// AuditActionAgentReviewRequested is recorded when the issue-request
	// watcher asks users and/or teams to review a PR on an agent's behalf
	// (kind "request_review", #9587). The detail carries who was asked.
	AuditActionAgentReviewRequested = "agent_review_requested"
	// AuditActionAgentPREdited is recorded when the issue-request watcher
	// replaces the title and/or body of a hive-authored PR on an agent's
	// behalf (kind "edit_pr", #19399). The detail names the fields edited,
	// not their text.
	AuditActionAgentPREdited = "agent_pr_edited"
	// AuditActionAgentBranchPushed is recorded when the push-branch-request
	// watcher pushes an agent's local branch to GitHub on its behalf (op
	// push_branch, #9587). The detail carries the branch and the pushed
	// commit; a branch push has no issue or PR number, so the typed target
	// is zero.
	AuditActionAgentBranchPushed = "agent_branch_pushed"
	// AuditActionIssueClosed is recorded when the issue-request watcher closes
	// an issue on an agent's behalf after the reporter-confirmation gate passes
	// or an explicit override reason has been posted.
	AuditActionIssueClosed = "agent_issue_closed"
	// AuditActionPRReviewed is recorded when the hive submits a PR review as the
	// App bot: the review-request watcher on an agent's behalf, or the governor's
	// own auto-merge APPROVE (QueuePRAutoMerge). Detail carries state=
	// (approved|changes_requested|commented). This makes reviews a first-class
	// audited activity instead of an invisible agent-CLI write.
	AuditActionPRReviewed = "agent_pr_reviewed"
	// AuditActionRecommendationRecorded is recorded when the review-request
	// watcher records an adjudicator's recommendation through the dashboard's
	// relay (event "recommendation", hivecommons/hive#28818). The
	// recommendation writes nothing to the forge; the entry is the audit
	// trail for the record that lands in the adjudication store, the same
	// discipline record_verdict's agent_pr_reviewed entry follows. Detail
	// carries recommendation=, the value stored (needs-owner when the fact
	// check refused an approval).
	AuditActionRecommendationRecorded = "agent_recommendation_recorded"
	// AuditActionPRReviewObserved records a review someone other than the
	// hive submitted (a person, or another bot), observed by the merged-PR
	// settle scan once the PR merged or closed (hivecommons/hive#16116). It is
	// not a hive write: it feeds the human/other columns of the throughput
	// card's Reviewed row. Recorded at the review's submitted_at; detail
	// carries repo=, number=, review_id= (the de-duplication key), actor= and
	// actor_class= (human|other_automation).
	AuditActionPRReviewObserved = "pr_review_observed"
	// AuditActionSentinelBlockedApproval records an approval/LGTM path refused
	// because the configured sentinel alert label is present.
	AuditActionSentinelBlockedApproval = "sentinel-blocked-approval"
	// AuditActionPRReviewDismissed records the hive dismissing the App's own
	// standing CHANGES_REQUESTED review on a repo that set review_event:
	// request_changes (hivecommons/hive#20137). The review relay records it
	// when a later non-blocking verdict on a newer head cleared it (detail:
	// review_id=, head=); the automerge sweep records it when a trusted
	// person approved the current head (detail: review_id=, head=, approver=).
	AuditActionPRReviewDismissed = "pr_review_dismissed"
	// AuditActionReviewLabelGateRefused records a hive-review relay request
	// refused because the PR carries none of review.require_labels.
	AuditActionReviewLabelGateRefused = "review_label_gate_refused"
	// AuditActionReviewModelFallback is recorded when an adversarial reviewer
	// pool has no independent candidate and the configured fallback is used.
	AuditActionReviewModelFallback = "review_model_fallback"
	// AuditActionMergeRequestRefused records a merge-request relay request
	// the lane policy refused (MergeRequestPolicyGate): the agent that
	// asked, the PR and the gate it failed.
	AuditActionMergeRequestRefused = "merge_request_refused"
)

// PR audit path values: the "path=" detail field on pr_merged and pr_closed
// entries names which hive code path performed the merge or close, so the
// dashboard can split merges the hive decided on alone from merges a person
// asked for. Existing consumers parse detail as key=value pairs and ignore
// keys they do not know, so the field is additive.
const (
	// PRAuditPathSweep marks a merge the self-authored auto-merge sweep
	// decided on by itself (no human queued it).
	PRAuditPathSweep = "sweep"
	// PRAuditPathQueue marks a merge the auto-merge sweep carried out for a PR
	// a person queued (the auto-merge label / dashboard queue).
	PRAuditPathQueue = "queue"
	// PRAuditPathRelay marks a merge or close performed by a request relay:
	// MergePR from the hive-merge relay, or a PR close from the issue-request
	// watcher.
	PRAuditPathRelay = "relay"
	// PRAuditPathForge marks a merge the forge adapter (pkg/forge's GitHub
	// Merge) carried out through MergePRVia, so forge-driven merges are not
	// counted as relay merges.
	PRAuditPathForge = "forge"
	// PRAuditPathDashboard marks a merge an operator asked for from the
	// dashboard's activity monitor ("Merge PR…" on a
	// Ready-for-human-merge row, hivecommons/hive#15078): the hive's App
	// performs it, the audit line names the person.
	PRAuditPathDashboard = "dashboard"
)

// System "agent" names recorded for creations no single coding agent
// performed. They occupy the same trailer/audit field as real agent names, so
// they must never collide with a configured agent name pattern in practice.
const (
	// AttributionAgentGovernor marks creations the governor/startup path makes
	// itself (e.g. the pinned advisory issue).
	AttributionAgentGovernor = "governor"
	// AttributionAgentDashboard marks creations triggered by an operator
	// action in the dashboard (e.g. ACMM-gap issues).
	AttributionAgentDashboard = "dashboard"
)

// backend ids / tool names used by the attribution mapping. These mirror the
// backend_binary() table in config/backends.conf — keep the two in sync.
const (
	backendBob     = "bob"      // IBM bobshell CLI; the binary is `bob`
	backendLiteLLM = "litellm"  // Claude Code pointed at a LiteLLM proxy
	backendCopilot = "copilot"  // GitHub Copilot CLI
	toolBobshell   = "bobshell" // display name for the bob binary's version
	binaryClaude   = "claude"
	// bobAutoModel mirrors the dashboard's cli_models.go bobAutoModel: bob
	// exposes no model catalog and always self-selects, so "auto" is the
	// honest requested-model value. Discovering bob's INTERNAL routing (which
	// model actually served the session) is a known follow-up, deliberately
	// out of scope here.
	bobAutoModel = "auto"
	// copilotAutoModel mirrors the dashboard's cli_models.go copilotAutoModel:
	// `copilot --model auto` is Copilot Fusion (Auto), where the CLI picks the
	// concrete model per task. The trailer renders it as "auto(cli)" so a
	// reader can tell the CLI resolved the model rather than the value being a
	// placeholder (#23915).
	copilotAutoModel = "auto"
	// copilotCLIResolvedSuffix marks a model the CLI resolves itself, e.g.
	// "auto(cli)".
	copilotCLIResolvedSuffix = "(cli)"
	// fusionTierUnknown is the recorded value for a Copilot Fusion run whose
	// tier the relay could not read, so a missing tier never reads as
	// "standard" (#23915).
	fusionTierUnknown = "unknown"
)

// renderRequestedModel renders the model descriptor for the trailer. Copilot
// Fusion (Auto) is the one case where a bare "auto" reads like a defect: the
// CLI chose the concrete model, so the trailer says so explicitly (#23915).
// Every other value passes through unchanged.
func renderRequestedModel(backend, model string) string {
	m := strings.TrimSpace(model)
	if backend == backendCopilot && strings.EqualFold(m, copilotAutoModel) {
		return copilotAutoModel + copilotCLIResolvedSuffix
	}
	return m
}

// isCopilotFusionRun reports whether the invocation is Copilot Fusion (Auto),
// where the model identity includes the Fusion tier (#23915). A model already
// rendered with the CLI-resolved suffix is still Fusion.
func isCopilotFusionRun(backend, model string) bool {
	if backend != backendCopilot {
		return false
	}
	m := strings.ToLower(strings.TrimSpace(model))
	m = strings.TrimSuffix(m, copilotCLIResolvedSuffix)
	return m == copilotAutoModel
}

// fusionTierFor renders the fusion_tier value: the tier a relay reported, or
// an explicit "unknown" for a Fusion run whose tier it could not read. Empty
// for a non-Fusion run, which omits the key entirely.
func fusionTierFor(backend, model, tier string) string {
	if t := strings.TrimSpace(tier); t != "" {
		return t
	}
	if isCopilotFusionRun(backend, model) {
		return fusionTierUnknown
	}
	return ""
}

// InvocationMeta is the launch-time metadata the hive knows about what it
// invoked. Fields left empty are OMITTED from the trailer and audit detail —
// the trail records what the hive actually knows, never a guess. It must only
// ever carry launch descriptors: no tokens, keys, or prompt content.
type InvocationMeta struct {
	// Agent is the hive agent name, or a system flow name (see
	// AttributionAgentGovernor / AttributionAgentDashboard).
	Agent string
	// Backend is the CLI backend the hive invoked (claude, copilot, bob, …),
	// including any runtime override in effect at launch.
	Backend string
	// Model is the model REQUESTED at launch. For backends that self-select
	// (bob), this is honestly "auto" — see RequestedModel.
	Model string
	// Effort is the reasoning effort (e.g. "low", "medium", "high", "minimal")
	// requested at launch for backends that support it. Omitted when empty.
	Effort string
	// FusionTier is the effective Copilot Fusion tier (e.g. "high", "max")
	// a relay reported for a Fusion (model=auto) run (hivecommons/hive#23915),
	// rendered as "fusion_tier=<v>". Fusion has no reasoning effort, so the
	// tier is never written into Effort. A Fusion run whose relay reported no
	// tier renders "fusion_tier=unknown" rather than omitting the key, so an
	// unread tier never looks like a standard run. Non-Fusion runs omit the
	// key (additive), leaving their signatures unchanged.
	FusionTier string
	// AdvisorModel is the SECOND model that reviewed the work — omp's
	// --advisor today (hivecommons/hive#7760) — rendered as "advisor=<model>".
	// Omitted when the launch had no reviewer; a single-model backend's trailer
	// is byte-identical to before this field existed.
	AdvisorModel string
	// AdvisorEffort is the advisor's reasoning effort, rendered as
	// "advisor_effort=<v>". Omitted when empty.
	AdvisorEffort string
	// Prewalk* are omp prewalk's planner and executor, each with its effort
	// (hivecommons/hive#21253), rendered as "prewalk_planner=<model>",
	// "prewalk_planner_effort=<v>", "prewalk_executor=<model>" and
	// "prewalk_executor_effort=<v>". Omitted when empty (additive keys).
	PrewalkPlannerModel   string
	PrewalkPlannerEffort  string
	PrewalkExecutorModel  string
	PrewalkExecutorEffort string
	// Orchestrator* are the planner and executor (each with its effort) an
	// agy Orchestrator run used (hivecommons/hive#23583). The Orchestrator id
	// in Model does not name them: agy keeps them in its saved settings.
	// Rendered as "orchestrator_planner=<model>",
	// "orchestrator_planner_effort=<v>", "orchestrator_executor=<model>" and
	// "orchestrator_executor_effort=<v>"; omitted when empty (additive keys).
	// Unlike the prewalk keys, a literal "unknown" is a recorded value: the
	// run was an Orchestrator run whose pair could not be read.
	OrchestratorPlannerModel   string
	OrchestratorPlannerEffort  string
	OrchestratorExecutorModel  string
	OrchestratorExecutorEffort string
	// Tool is the display name for the version field (e.g. "bobshell"); the
	// trailer renders it as "<tool>=<version>".
	Tool string
	// ToolVersion is the CLI version as reported by `<binary> --version`.
	ToolVersion string
	// Session is a session/run identifier when the launch path has one.
	// Currently unset: the spoke's tmux session name is just the agent name,
	// so recording it would add no information. The field exists so a real
	// per-run id can flow through without a format change.
	Session string
	// RequestedBy is the GitHub login of the human who opened the issue this
	// artifact answers (#7208), rendered as "@login" so the opener is credited
	// and notified. Empty when the rationale issues were all hive-filed or
	// could not be read: the trail records who ASKED, never guesses.
	RequestedBy string
	// StandbyLane/StandbyTier mark donated standby work. They are launch
	// descriptors like the fields above: the lane whose paused queue donated the
	// item and the contributor configuration tier that qualified at dispatch.
	StandbyLane string
	StandbyTier string
	// HiveVersion is the build version of the hive that opened the artifact
	// (the string `hive --version` reports), rendered as
	// "hive_version=<version>" so a reporter can tell which hive build wrote
	// a PR or issue (hivecommons/hive#22516). Omitted when empty (additive
	// key). The key is not "hive=" because the origin marker already uses
	// that for the hive's identity.
	HiveVersion string
}

// pairs returns the known metadata as ordered key/value pairs, omitting
// unknown (empty) fields.
func (m InvocationMeta) pairs() []string {
	var kv []string
	add := func(k, v string) {
		if v = strings.TrimSpace(v); v != "" {
			kv = append(kv, k, v)
		}
	}
	add("agent", m.Agent)
	add("backend", m.Backend)
	add("model", renderRequestedModel(m.Backend, m.Model))
	add("fusion_tier", fusionTierFor(m.Backend, m.Model, m.FusionTier))
	add("effort", m.Effort)
	add("advisor", m.AdvisorModel)
	add("advisor_effort", m.AdvisorEffort)
	add("prewalk_planner", m.PrewalkPlannerModel)
	add("prewalk_planner_effort", m.PrewalkPlannerEffort)
	add("prewalk_executor", m.PrewalkExecutorModel)
	add("prewalk_executor_effort", m.PrewalkExecutorEffort)
	add("orchestrator_planner", m.OrchestratorPlannerModel)
	add("orchestrator_planner_effort", m.OrchestratorPlannerEffort)
	add("orchestrator_executor", m.OrchestratorExecutorModel)
	add("orchestrator_executor_effort", m.OrchestratorExecutorEffort)
	if ver := strings.TrimSpace(m.ToolVersion); ver != "" {
		tool := strings.TrimSpace(m.Tool)
		if tool == "" {
			tool = "tool"
		}
		kv = append(kv, tool, ver)
	}
	add("session", m.Session)
	if login := strings.TrimPrefix(strings.TrimSpace(m.RequestedBy), "@"); login != "" {
		kv = append(kv, "requested_by", "@"+login)
	}
	add("standby_lane", m.StandbyLane)
	add("standby_tier", m.StandbyTier)
	add("hive_version", m.HiveVersion)
	return kv
}

// Trailer renders the one-line visible trailer, e.g.:
//
//	-- hive: agent=quality backend=bob model=auto bobshell=1.0.6 session=abc123
//
// Unknown fields are omitted; all-unknown metadata renders "" (no trailer at
// all rather than a bare prefix).
func (m InvocationMeta) Trailer() string {
	kv := m.pairs()
	if len(kv) == 0 {
		return ""
	}
	parts := make([]string, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		parts = append(parts, kv[i]+"="+kv[i+1])
	}
	return AttributionTrailerPrefix + " " + strings.Join(parts, " ")
}

// AuditDetail renders the audit-entry detail string in the audit log's
// "k=v, k=v" convention (see dashboard auditDetail): the artifact coordinates
// first (extra pairs, e.g. "repo", "org/x", "number", "12", "url", …), then
// the invocation metadata.
func (m InvocationMeta) AuditDetail(extra ...string) string {
	kv := append([]string{}, extra...)
	for _, v := range m.pairs() {
		// A relay reports its own model and version text; a comma in one
		// would read back as another pair.
		kv = append(kv, strings.ReplaceAll(v, ",", ";"))
	}
	parts := make([]string, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		parts = append(parts, kv[i]+"="+kv[i+1])
	}
	return strings.Join(parts, ", ")
}

// Run trailer keys (hivecommons/hive#8310). An implementation PR opened for a
// long-running run carries `Hive-Run: <run key>` and `Hive-Plan: <plan ref>`
// as git-style trailer lines in its body, so downstream consumers can find the
// run and the approved plan the PR claims to implement.
const (
	RunTrailerKey  = runtrailer.KeyRun + ":"
	PlanTrailerKey = runtrailer.KeyPlan + ":"
)

// AppendRunTrailers appends the long-running run identity trailers expected on
// implementation PRs. The operation is idempotent so watcher retries do not
// stack duplicate metadata.
func AppendRunTrailers(body, runKey, planRef string) string {
	runKey = strings.TrimSpace(runKey)
	planRef = strings.TrimSpace(planRef)
	if runKey == "" && planRef == "" {
		return body
	}
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	hasRun, hasPlan := false, false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, RunTrailerKey) {
			hasRun = true
		}
		if strings.HasPrefix(line, PlanTrailerKey) {
			hasPlan = true
		}
	}
	trailers := []string{}
	if runKey != "" && !hasRun {
		trailers = append(trailers, RunTrailerKey+" "+runKey)
	}
	if planRef != "" && !hasPlan {
		trailers = append(trailers, PlanTrailerKey+" "+planRef)
	}
	if len(trailers) == 0 {
		return body
	}
	body = strings.TrimRight(body, "\n")
	if body == "" {
		return strings.Join(trailers, "\n")
	}
	return body + "\n\n" + strings.Join(trailers, "\n")
}

// ParseRunTrailers extracts the run key and plan ref from a PR body. Each is
// the trimmed remainder of the first matching trailer line; a body without the
// line yields "". The reader is deliberately line-anchored and case-sensitive,
// matching the writer, so prose that mentions "Hive-Run" is never mistaken for
// a trailer.
func ParseRunTrailers(body string) (runKey, planRef string) {
	trailers := runtrailer.Parse(body, runtrailer.FirstWins)
	return trailers[runtrailer.KeyRun], trailers[runtrailer.KeyPlan]
}

// AppendTrailer makes the visible trailer the last non-blank line of body,
// blank-line separated, and leaves exactly one trailer in it. A stale or
// duplicated trailer (one the agent wrote itself, or one left above a later
// footer) is removed first; every other line is kept. Applying it twice, or to
// a body that already ends with the current trailer, changes nothing, so a
// request the watcher retries after a partial failure does not stack trailers.
// No-op when the trailer is empty. A body that only mentions `— hive:` in its
// text still gets the line (only lines that start with the prefix count).
func AppendTrailer(body string, m InvocationMeta) string {
	t := m.Trailer()
	if t == "" {
		return body
	}
	if last, i := attributionLastNonBlank(body); i >= 0 && trailerSameContent(last, t) && countTrailerLines(body) == 1 {
		return body
	}
	body = strings.TrimRight(stripTrailerLines(body), "\n")
	if body == "" {
		return t
	}
	return body + "\n\n" + t
}

// StampAgentComment returns body, an agent-authored comment or review reply
// that reached the forge through the proxy, with the `-- hive:` trailer for
// agent. The trailer goes above the gh-wrapper identity footer when there is
// one (the footer must stay the terminal block), otherwise at the end. A
// trailer the agent wrote itself is replaced by the real one, applying it
// twice changes nothing, and an empty body or a disabled trailer passes
// through untouched.
func (c *Client) StampAgentComment(agent, body string) string {
	if strings.TrimSpace(body) == "" || strings.TrimSpace(agent) == "" || !c.attributionTrailerOn() {
		return body
	}
	meta := c.attributionMeta(agent)
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	loc := attributionIdentityFooter.FindStringIndex(normalized)
	if loc == nil {
		return AppendTrailer(body, meta)
	}
	head, footer := strings.TrimRight(normalized[:loc[0]], "\n"), normalized[loc[0]:]
	if strings.TrimSpace(head) == "" {
		return body
	}
	return AppendTrailer(head, meta) + "\n" + footer
}

// stampedReply is a hive-authored reply with the trailer of agent, honoring
// the dashboard toggle.
func (c *Client) stampedReply(body, agent string) string {
	if !c.attributionTrailerOn() {
		return body
	}
	return AppendTrailer(body, c.attributionMeta(agent))
}

// HasAttributionLine reports whether body has a line that starts with the
// `-- hive:` prefix (or its legacy em-dash spelling): the signature line
// itself, read the way the repos' monthly agent audit reads it (a line whose
// first characters are the prefix). A body that only mentions `-- hive:` in its text has none. Danathar/arch-bootc#473
// and Danathar/atomic-image-builder#640 and #678 described that audit, so
// their text named the prefix; AppendTrailer, which tested for the prefix
// anywhere, took that for a signature and opened them unsigned, and the audit
// then failed on them.
func HasAttributionLine(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		if _, ok := HasAttributionTrailerPrefix(strings.TrimSuffix(line, "\r")); ok {
			return true
		}
	}
	return false
}

// trailerSameContent reports whether line is the trailer t, in either prefix
// spelling.
func trailerSameContent(line, t string) bool {
	line = strings.TrimSpace(line)
	for _, p := range trailerPrefixes {
		if strings.HasPrefix(line, p) {
			return strings.TrimPrefix(line, p) == strings.TrimPrefix(t, AttributionTrailerPrefix)
		}
	}
	return false
}

func attributionLastNonBlank(body string) (string, int) {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return lines[i], i
		}
	}
	return "", -1
}

// trailerLineIndexes lists the lines outside code fences that are a trailer.
func trailerLineIndexes(lines []string) map[int]bool {
	out := map[int]bool{}
	fence := false
	for i, l := range lines {
		tl := strings.TrimSpace(l)
		if strings.HasPrefix(tl, "```") || strings.HasPrefix(tl, "~~~") {
			fence = !fence
			continue
		}
		if fence {
			continue
		}
		if _, ok := HasAttributionTrailerPrefix(tl); ok {
			out[i] = true
		}
	}
	return out
}

func countTrailerLines(body string) int {
	return len(trailerLineIndexes(strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")))
}

// stripTrailerLines drops every trailer line outside code fences.
func stripTrailerLines(body string) string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	drop := trailerLineIndexes(lines)
	if len(drop) == 0 {
		return body
	}
	kept := make([]string, 0, len(lines))
	for i, l := range lines {
		if !drop[i] {
			kept = append(kept, l)
		}
	}
	return strings.Join(kept, "\n")
}

// HasAttributionTrailer reports whether body carries the visible `-- hive:`
// trailer, i.e. whether the artifact was hive-mediated: opened through the
// PR-request watcher, stamped by ReconcilePRAttribution, or opened by a
// contributor relay running on a person's own credentials (whose PRs GitHub
// shows under that person's login, not a bot's). It is the same test
// isHiveFiledIssue applies before closing an issue, and the one
// CollectReviewThreads applies before routing a review-bot thread
// (hivecommons/hive#7638). Author login alone cannot make this call: a relay
// PR has a human author, and a human's hand-written PR has the same one.
func HasAttributionTrailer(body string) bool {
	return strings.Contains(body, AttributionTrailerPrefix) || strings.Contains(body, LegacyAttributionTrailerPrefix)
}

// identityFooterLinePattern is the `🐝 **Hive Agent**: …` line of
// bin/gh-wrapper.sh's _identity_footer, shared by the terminal-block regex
// and the per-line check ParseAttributionTrailer applies to a footer that is
// no longer last.
const identityFooterLinePattern = "(?:🐝 )?\\*\\*Hive Agent\\*\\*:(?: `[^`\\n]+`)?(?: \\| \\*\\*Instance:\\*\\* `[^`\\n]+`)? \\| \\*\\*SHA:\\*\\* `[^`\\n]+`"

// attributionIdentityFooter matches only the terminal block emitted by
// bin/gh-wrapper.sh's _identity_footer, not arbitrary trailing Markdown. The
// footer may end with the origin marker (`<!-- hive:origin … -->`, #12539).
var attributionIdentityFooter = regexp.MustCompile("\\n[ \\t]*---[ \\t]*\\n" + identityFooterLinePattern + "[ \\t]*(?:\\n[ \\t]*<!-- " + OriginMarkerName + "[^>]*-->)?[ \\t\\n]*$")

// attributionIdentityFooterLine is identityFooterLinePattern as a whole line.
var attributionIdentityFooterLine = regexp.MustCompile("^" + identityFooterLinePattern + "[ \\t]*$")

// attributionFooterRefLine matches a closing or reference keyword line that
// tools and the hive itself write below the trailer: `Refs #489`, `Closes
// #1000`, `Fixes owner/repo#12, #13`, `Part of #7`, optionally followed by a
// note after a dash, colon or parenthesis (`Refs #503 - remaining: lockdev`).
// It is anchored to the whole line, so prose that merely starts with "Fixes"
// is not a footer line.
var attributionFooterRefLine = func() *regexp.Regexp {
	keyword := `(?:` + strings.Join(closingKeywords, "|") + `|refs?|part\s+of)`
	ref := `(?:(?:[\w.-]+/[\w.-]+)?#\d+|https://github\.com/[\w.-]+/[\w.-]+/(?:issues|pull)/\d+)`
	gap := `(?:\s*:\s*|\s+)`
	sep := `(?:\s*,\s*(?:and\s+)?|\s+and\s+|\s+)`
	note := `(?:[.;]|\s*(?:-|\x{2013}|\x{2014}|:|\().*)?`
	return regexp.MustCompile(`(?i)^` + keyword + gap + ref + `(?:` + sep + `(?:` + keyword + gap + `)?` + ref + `)*` + note + `$`)
}()

// isAttributionFooterLine reports whether line (already trimmed) is one of
// the lines that may follow the trailer without hiding it: a closing or
// reference keyword line, a single-line HTML comment (the hive's own
// `<!-- hive:issue-link-fixed -->` and similar markers), or a
// `🤖 Generated with …` line coding tools append.
func isAttributionFooterLine(line string) bool {
	if strings.HasPrefix(line, "<!--") && strings.Index(line, "-->") == len(line)-len("-->") {
		return true
	}
	if strings.HasPrefix(line, "🤖 Generated with ") {
		return true
	}
	return attributionFooterRefLine.MatchString(line)
}

// OriginFooterNote reports whether body is an agent's free-text note whose
// only machine marker is the identity footer's `<!-- hive:origin … -->`
// (hivecommons/hive#17067): the footer is present and carries the origin
// marker, and no other `<!-- hive…` marker (a verification, blocker or
// status marker) claims the comment for a dedicated path. note is the body
// with the footer removed and trimmed; a body that is nothing but the
// footer is not a note.
func OriginFooterNote(body string) (note string, ok bool) {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	loc := attributionIdentityFooter.FindStringIndex(body)
	if loc == nil {
		return "", false
	}
	footer := body[loc[0]:loc[1]]
	if !strings.Contains(footer, "<!-- "+OriginMarkerName) {
		return "", false
	}
	rest := body[:loc[0]]
	if strings.Count(body, "<!-- hive") != 1 {
		return "", false
	}
	note = strings.TrimSpace(rest)
	if note == "" {
		return "", false
	}
	return note, true
}

// attributionTrailerLine finds body's own trailer: the last `— hive:` line
// with nothing after it but blank lines, footer lines
// (isAttributionFooterLine) and one Hive identity footer. It returns the
// trimmed trailer and its index among body's "\n"-separated lines, or ("",
// -1) when any other line follows the last trailer or there is none. Line
// indices are those of the CRLF-normalized body, which has the same lines.
func attributionTrailerLine(body string) (string, int) {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	footerSeen := false
	if loc := attributionIdentityFooter.FindStringIndex(body); loc != nil {
		body = body[:loc[0]]
		footerSeen = true
	}
	lines := strings.Split(body, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || isAttributionFooterLine(line) {
			continue
		}
		// The identity footer is no longer last when a line was appended
		// below it (`Fixes #N` added to a contributor PR). One footer, with
		// its `---` rule directly above, is skipped like the terminal one.
		if !footerSeen && i > 0 && strings.TrimSpace(lines[i-1]) == "---" && attributionIdentityFooterLine.MatchString(lines[i]) {
			footerSeen = true
			i--
			continue
		}
		if _, ok := HasAttributionTrailerPrefix(line); ok {
			return line, i
		}
		break
	}
	return "", -1
}

// ParseAttributionTrailer extracts the launch metadata from the final visible
// `— hive:` line in a PR body. Only footer lines may follow it: Hive's
// identity footer, closing/reference keyword lines, single-line HTML
// comments and a `🤖 Generated with …` line (attributionTrailerLine). Mentions
// of the template earlier in the body, or a trailer followed by any other
// line, are deliberately ignored so docs and quoted examples do not count as
// agent PRs.
func ParseAttributionTrailer(body string) (InvocationMeta, bool) {
	trailer, _ := attributionTrailerLine(body)
	if trailer == "" {
		return InvocationMeta{}, false
	}
	meta := InvocationMeta{}
	prefix, _ := HasAttributionTrailerPrefix(trailer)
	fields := strings.Fields(strings.TrimSpace(strings.TrimPrefix(trailer, prefix)))
	for _, field := range fields {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		value = NormalizeAttributionValue(value)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "agent":
			meta.Agent = value
		case "backend":
			meta.Backend = value
		case "model":
			meta.Model = value
		case "effort":
			meta.Effort = value
		case "fusion_tier":
			meta.FusionTier = value
		case "advisor":
			meta.AdvisorModel = NormalizeAttributionModel(value)
		case "advisor_effort":
			meta.AdvisorEffort = value
		case "prewalk_planner":
			meta.PrewalkPlannerModel = NormalizeAttributionModel(value)
		case "prewalk_planner_effort":
			meta.PrewalkPlannerEffort = value
		case "prewalk_executor":
			meta.PrewalkExecutorModel = NormalizeAttributionModel(value)
		case "prewalk_executor_effort":
			meta.PrewalkExecutorEffort = value
		case "orchestrator_planner":
			meta.OrchestratorPlannerModel = NormalizeAttributionModel(value)
		case "orchestrator_planner_effort":
			meta.OrchestratorPlannerEffort = value
		case "orchestrator_executor":
			meta.OrchestratorExecutorModel = NormalizeAttributionModel(value)
		case "orchestrator_executor_effort":
			meta.OrchestratorExecutorEffort = value
		case "hive_version":
			// Version strings are case-sensitive and not normalized like
			// model names: keep the raw field value.
			_, raw, _ := strings.Cut(field, "=")
			meta.HiveVersion = strings.TrimSpace(raw)
		case "session", "requested_by", "standby_lane", "standby_tier":
			// Known non-tool metadata keys; leave Tool/ToolVersion untouched.
		default:
			// Harness / tool version pair rendered as "<tool>=<version>"
			// (e.g. "claude=2.1.337", "codex=0.5.2", "tool=2.1.0").
			_, raw, _ := strings.Cut(field, "=")
			raw = strings.TrimSpace(raw)
			if toolVersionPattern.MatchString(raw) {
				meta.Tool = strings.ToLower(strings.TrimSpace(key))
				meta.ToolVersion = raw
			}
		}
	}
	meta.Agent = NormalizeAttributionValue(meta.Agent)
	meta.Backend = NormalizeAttributionValue(meta.Backend)
	meta.Model = NormalizeAttributionModel(meta.Model)
	// A Copilot Fusion trailer says "auto(cli)" so the CLI-resolved provenance
	// is explicit (#23915); the requested model it records is still "auto".
	if meta.Backend == backendCopilot && meta.Model == copilotAutoModel+copilotCLIResolvedSuffix {
		meta.Model = copilotAutoModel
	}
	if meta.Agent == "unknown" {
		meta.Agent = ""
	}
	if meta.Backend == "unknown" {
		meta.Backend = ""
	}
	// effort= is optional (only effort-capable backends write it); an absent
	// or placeholder value stays "" rather than "unknown".
	if meta.Effort == "unknown" {
		meta.Effort = ""
	}
	// advisor/prewalk keys are additive: a trailer written before they existed
	// parses with them empty, which means legacy/unknown, never "solo". Only
	// placeholder values are cleared. The orchestrator_* keys are not in this
	// loop on purpose: their "unknown" means an Orchestrator run whose pair
	// could not be read, which stats and review independence must tell apart
	// from a trailer that never had the keys.
	for _, p := range []*string{
		&meta.AdvisorModel, &meta.AdvisorEffort,
		&meta.PrewalkPlannerModel, &meta.PrewalkPlannerEffort,
		&meta.PrewalkExecutorModel, &meta.PrewalkExecutorEffort,
	} {
		if *p == "unknown" {
			*p = ""
		}
	}
	return meta, true
}

// NormalizeAttributionValue canonicalizes footer values for durable dashboard
// cache fields: lowercase, strip quotes/backticks, and drop bracketed suffixes
// such as "model[preview]".
func NormalizeAttributionValue(value string) string {
	return modelfamily.Normalize(value)
}

func NormalizeAttributionModel(model string) string {
	return modelfamily.Normalize(model)
}

// ModelFamily is modelfamily.Family: the normalized vendor prefix.
func ModelFamily(model string) string {
	return modelfamily.Family(model)
}

// RequestedModel normalizes the model recorded in the trail: bob has no model
// catalog and always self-selects, so an empty model on the bob backend is
// honestly "auto" rather than unknown. Every other backend passes through
// unchanged (empty stays empty and is omitted, never guessed).
func RequestedModel(backend, model string) string {
	if backend == backendBob && strings.TrimSpace(model) == "" {
		return bobAutoModel
	}
	return model
}

// toolVersionTimeout bounds the one-shot `<binary> --version` probe so a hung
// CLI can never stall the PR-open path.
const toolVersionTimeout = 5 * time.Second

// toolVersionPattern extracts the version token (e.g. "1.0.6") from CLI
// --version output, which varies in shape across backends.
var toolVersionPattern = regexp.MustCompile(`\d+\.\d+(\.\d+)?`)

// toolVersionCache caches binary → version ("" = probe failed) per process.
// CLIs change only via image rebuild or an in-place upgrade followed by an
// agent relaunch; either way the next hive restart refreshes the cache.
var toolVersionCache sync.Map

// backendToolBinary maps a backend id to its (display tool name, binary).
// Mirrors backend_binary() in config/backends.conf — keep the two in sync.
// Unknown/inference backends map to themselves; a missing binary simply
// resolves to no version, which the trailer omits.
func backendToolBinary(backend string) (tool, binary string) {
	switch backend {
	case backendBob:
		return toolBobshell, backendBob
	case backendLiteLLM:
		// litellm agents run the Claude CLI pointed at a LiteLLM proxy.
		return binaryClaude, binaryClaude
	case "":
		return "", ""
	default:
		return backend, backend
	}
}

// ResolveToolVersion best-effort resolves the CLI version for a backend by
// running `<binary> --version` once per process (cached). Returns ("", "")
// when unknown; callers omit the field rather than guessing.
func ResolveToolVersion(backend string) (tool, version string) {
	tool, binary := backendToolBinary(backend)
	if binary == "" {
		return "", ""
	}
	if v, ok := toolVersionCache.Load(binary); ok {
		return tool, v.(string)
	}
	ctx, cancel := context.WithTimeout(context.Background(), toolVersionTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, binary, "--version").CombinedOutput()
	if err == nil {
		version = toolVersionPattern.FindString(string(out))
	}
	toolVersionCache.Store(binary, version)
	return tool, version
}

// AttributionHooks are the seams main() wires so this package can stamp and
// record creations without importing the agent or dashboard packages (both
// import this one). Each hook is optional and becomes available at a
// different point during startup — see the Set* methods.
type AttributionHooks struct {
	// Resolve returns launch metadata for a named agent (effective backend/
	// model from the agent manager plus tool version). nil → metadata beyond
	// the agent name is simply unknown and omitted.
	Resolve func(agent string) InvocationMeta
	// TrailerEnabled gates ONLY the visible trailer. nil → enabled (the
	// config default is ON). Read per-creation so a dashboard toggle takes
	// effect immediately, no restart.
	TrailerEnabled func() bool
	// Audit records the audit entry (action, detail, agent) — wired to the
	// dashboard audit log (audit.jsonl + ring). It is called for EVERY
	// mediated creation regardless of the trailer toggle. nil → the creation
	// is still recorded in the hive log via slog so the trail never fully
	// disappears (only the pre-dashboard startup window can hit this).
	Audit func(action, detail, agent string)
	// AuditRecord is the typed form of Audit (#9587): the same entry, plus
	// first-class Repo and Target fields. When set it is called INSTEAD of
	// Audit, so a sink wired to both never double-records.
	AuditRecord func(AuditRecord)
}

// SetAttributionHooks installs the initial hook set. Safe to call before the
// watcher starts; individual hooks can be added later via SetAttribution
// Resolver / SetAttributionAudit as their dependencies come up.
func (c *Client) SetAttributionHooks(h AttributionHooks) {
	if c == nil {
		return
	}
	c.attribMu.Lock()
	defer c.attribMu.Unlock()
	c.attribution = h
}

// SetAttributionResolver installs the per-agent metadata resolver (available
// once the agent manager exists).
func (c *Client) SetAttributionResolver(fn func(agent string) InvocationMeta) {
	if c == nil {
		return
	}
	c.attribMu.Lock()
	defer c.attribMu.Unlock()
	c.attribution.Resolve = fn
}

// SetAttributionAudit installs the audit sink (available once the dashboard
// server exists).
func (c *Client) SetAttributionAudit(fn func(action, detail, agent string)) {
	if c == nil {
		return
	}
	c.attribMu.Lock()
	defer c.attribMu.Unlock()
	c.attribution.Audit = fn
}

// SetAttributionAuditRecord installs the typed audit sink (#9587). It takes
// precedence over the untyped SetAttributionAudit sink.
func (c *Client) SetAttributionAuditRecord(fn func(AuditRecord)) {
	if c == nil {
		return
	}
	c.attribMu.Lock()
	defer c.attribMu.Unlock()
	c.attribution.AuditRecord = fn
}

// attributionMeta resolves launch metadata for an agent name, degrading to
// name-only metadata when no resolver is wired.
func (c *Client) attributionMeta(agent string) InvocationMeta {
	if c == nil {
		return InvocationMeta{Agent: agent}
	}
	c.attribMu.RLock()
	resolve := c.attribution.Resolve
	c.attribMu.RUnlock()
	if resolve == nil {
		return InvocationMeta{Agent: agent}
	}
	m := resolve(agent)
	if m.Agent == "" {
		m.Agent = agent
	}
	return m
}

// AttributionMeta is the launch metadata recorded for agent's writes.
func (c *Client) AttributionMeta(agent string) InvocationMeta { return c.attributionMeta(agent) }

// attributionTrailerOn reports whether the visible trailer should be stamped.
// Default ON when no hook is wired, matching the config default.
func (c *Client) attributionTrailerOn() bool {
	if c == nil {
		return true
	}
	c.attribMu.RLock()
	enabled := c.attribution.TrailerEnabled
	c.attribMu.RUnlock()
	if enabled == nil {
		return true
	}
	return enabled()
}

// recordCreationAudit writes the unconditional audit entry for a mediated
// creation. With no sink wired yet (pre-dashboard startup window) it falls
// back to the hive log so the event is still recorded somewhere durable.
//
// It derives the typed repo/target from the "repo" and "number" pairs in extra.
// Write sites pass them explicitly through recordWriteAudit instead (#9587
// phase 2); this form stays for callers that still build pairs.
func (c *Client) recordCreationAudit(action string, m InvocationMeta, extra ...string) {
	if c == nil {
		return
	}
	// Credential material is masked before the entry reaches ANY sink (#9587):
	// details carry agent-supplied values, and the audit log is durable.
	c.deliverAuditRecord(auditRecordFor(action, m, extra...))
}

// deliverAuditRecord hands one already-redacted record to the audit sink: the
// typed sink when wired, else the legacy untyped sink, else the hive log. Every
// audited GitHub write funnels through here, so the precedence (and the
// never-double-record rule) lives in exactly one place.
func (c *Client) deliverAuditRecord(rec AuditRecord) {
	if c == nil {
		return
	}
	c.attribMu.RLock()
	auditRecord := c.attribution.AuditRecord
	audit := c.attribution.Audit
	c.attribMu.RUnlock()
	if auditRecord != nil {
		auditRecord(rec)
		return
	}
	if audit != nil {
		audit(rec.Action, rec.Detail, rec.Agent)
		return
	}
	if c.logger == nil {
		return // no sink and no logger (e.g. a bare test client) — nothing to do
	}
	c.logger.Info("attribution audit (no audit sink wired yet)",
		slog.String("action", rec.Action), slog.String("detail", rec.Detail), slog.String("agent", rec.Agent),
		slog.String("repo", rec.Repo), slog.Int("target", rec.Target))
}

// ReconcilePRAttribution ensures the PR at prURL carries an attribution trailer
// matching meta, appending one via the GitHub API if missing. It is idempotent:
// if the body already contains the trailer prefix, it no-ops without editing.
//
// The audit entry is written ONLY when an edit actually lands. That differs from
// the CREATION path (pr_request_watcher), which audits unconditionally, and the
// difference is deliberate: there, a PR is created whether or not the visible
// trailer is enabled, so there is always a real event to record. Here, a
// disabled toggle / an already-trailered body / a failed API call all mean the
// hive did NOTHING, and recording "reconciled=true" for those would put events
// in the audit log that never happened.
func (c *Client) ReconcilePRAttribution(ctx context.Context, prURL string, meta InvocationMeta) error {
	if c == nil || c.client == nil {
		return ErrNoGitHubClient
	}
	ref, err := ParsePRURL(prURL)
	if err != nil {
		return fmt.Errorf("reconcile attribution: invalid PR URL %q: %w", prURL, err)
	}

	if !c.attributionTrailerOn() {
		return nil
	}

	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:attribution"), ref.Owner, ref.Repo, ref.Number)
	if err != nil {
		return fmt.Errorf("reconcile attribution: get PR %s#%d: %w", ref.FullName(), ref.Number, err)
	}
	if pr == nil {
		return fmt.Errorf("reconcile attribution: PR %s#%d not found", ref.FullName(), ref.Number)
	}

	body := pr.GetBody()
	newBody := AppendTrailer(body, meta)
	if newBody == body {
		// Already has trailer, or meta is empty: nothing to do.
		return nil
	}

	_, _, err = c.client.PullRequests.Edit(ctx, ref.Owner, ref.Repo, ref.Number, &gh.PullRequest{
		Body: gh.Ptr(newBody),
	})
	if err != nil {
		return fmt.Errorf("reconcile attribution: edit PR %s#%d: %w", ref.FullName(), ref.Number, err)
	}
	c.recordWriteAudit(AuditActionPRAttributionReconciled, meta,
		WriteTarget{Repo: ref.FullName(), Number: ref.Number},
		"url", prURL,
		"reconciled", "true",
	)
	c.logger.Info("ReconcilePRAttribution: appended attribution trailer to PR",
		slog.String("repo", ref.FullName()),
		slog.Int("number", ref.Number),
		slog.String("trailer", meta.Trailer()),
	)
	return nil
}
