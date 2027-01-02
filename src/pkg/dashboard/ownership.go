package dashboard

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/classify"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The "your turn" decision (hivecommons/hive#11507, part A #11565): for every
// open issue and pull request on a watched repository the server decides,
// once per status refresh, whether the item waits on a person, which kind of
// action resolves it (the verb), why (the reason code and a one-line reason),
// and its place in the inbox. Consumers read the stored decision and never
// re-derive it from labels or bands.

const (
	OwnershipVerbInspect = "INSPECT"
	OwnershipVerbDecide  = "DECIDE"
	OwnershipVerbSteer   = "STEER"
	OwnershipVerbSpec    = "SPEC"
	OwnershipVerbReview  = "REVIEW"
	OwnershipVerbTriage  = "TRIAGE"
	OwnershipVerbAdmit   = "ADMIT"
	OwnershipVerbClose   = "CLOSE"
)

// ownershipVerbOrder is the inbox's group order; CLOSE always sorts last.
var ownershipVerbOrder = []string{
	OwnershipVerbInspect,
	OwnershipVerbDecide,
	OwnershipVerbSteer,
	OwnershipVerbSpec,
	OwnershipVerbReview,
	OwnershipVerbTriage,
	OwnershipVerbAdmit,
	OwnershipVerbClose,
}

const (
	OwnershipReasonSentinelFlagged             = "sentinel_flagged"
	OwnershipReasonParkedNeedsHuman            = "parked_needs_human"
	OwnershipReasonParkedNeedsDirection        = "parked_needs_direction"
	OwnershipReasonParkedNeedsDecision         = "parked_needs_decision"
	OwnershipReasonParkedNeedsSpec             = "parked_needs_spec"
	OwnershipReasonUntrustedReporter           = "untrusted_reporter"
	OwnershipReasonReporterConfirmationStale   = "reporter_confirmation_stale"
	OwnershipReasonVerifiedDone                = "verified_done"
	OwnershipReasonAgentFiledUnacknowledged    = "agent_filed_unacknowledged"
	OwnershipReasonLevelGateHold               = "level_gate_hold"
	OwnershipReasonOutreachHold                = "outreach_hold"
	OwnershipReasonPolicyHold                  = "policy_hold"
	OwnershipReasonHoldSourceUnknown           = "hold_source_unknown"
	OwnershipReasonHivePRNeedsHuman            = "hive_pr_needs_human"
	OwnershipReasonAdjudicatorWaitElapsed      = "adjudicator_wait_elapsed"
	OwnershipReasonReviewerUnavailable         = "reviewer_unavailable"
	OwnershipReasonSupersededRecommendedClose  = "superseded_recommended_close"
	OwnershipReasonSupersededExtraFilesReview  = "superseded_extra_files_review"
	OwnershipReasonAdjudicatorRecommendedClose = "adjudicator_recommended_close"
	OwnershipReasonAdjudicatorReescalated      = "adjudicator_reescalated"
	OwnershipReasonAdjudicatorHandedOff        = "adjudicator_handed_off"
	OwnershipReasonPersonPRNeedsHuman          = "person_pr_needs_human"
	OwnershipReasonReviewRequiresHuman         = "review_requires_human"
	OwnershipReasonStaleSafetyNet              = "stale_safety_net"
	// The issue filter (project.issue_filter.require_labels) keeps these off
	// every agent queue, so only a maintainer adding a required label lets
	// them move: a decided issue, and an agent's finding where agents
	// self-authorize (no TRIAGE row covers it).
	OwnershipReasonDecidedNotAdmitted      = "decided_not_admitted"
	OwnershipReasonAgentFindingNotAdmitted = "agent_finding_not_admitted"
	OwnershipReasonPersonIssueNotAdmitted  = "person_issue_not_admitted"
	// OwnershipReasonCitedLinesGone: an agent finding the issue filter
	// refuses whose cited lines are gone from the default branch
	// (RepoWorkIssue.CitedLinesGone).
	OwnershipReasonCitedLinesGone = "cited_lines_gone"
	// OwnershipReasonOpenForDiscussion: an untrusted reporter's issue the
	// stage engine marks a design proposal (stage/018-open-for-discussion).
	// What it needs first is a maintainer's call, not admission.
	OwnershipReasonOpenForDiscussion = "open_for_discussion"
	// OwnershipReasonHiveCapabilityGap: a delegated decision cannot be carried
	// out because the hive lacks a required capability (workflows permission,
	// adoption disabled, etc.). This is a health item, not human work.
	OwnershipReasonHiveCapabilityGap = "hive_capability_gap"
	// OwnershipReasonForkRehomeTakeover: a fork PR the hive once declined to
	// re-home, whose fork now allows maintainer edits, so the hive's own
	// supersede carries the change instead of a person. It waits on the hive,
	// never on a decision.
	OwnershipReasonForkRehomeTakeover = "fork_rehome_takeover"
	// OwnershipReasonIssueChurn: the ONE admission ladder withholds this
	// actionable issue from every agent because several pull requests
	// already merged or closed on it (#7995) — what is left is a
	// maintainer's call, not scanner work (hivecommons/hive#26501).
	OwnershipReasonIssueChurn = "issue_churn"
)

// ownershipReasonVerbs is the fixed reason-code set with the one verb each
// code is produced with.
var ownershipReasonVerbs = map[string]string{
	OwnershipReasonSentinelFlagged:             OwnershipVerbInspect,
	OwnershipReasonParkedNeedsHuman:            OwnershipVerbReview,
	OwnershipReasonParkedNeedsDirection:        OwnershipVerbSteer,
	OwnershipReasonParkedNeedsDecision:         OwnershipVerbDecide,
	OwnershipReasonParkedNeedsSpec:             OwnershipVerbSpec,
	OwnershipReasonUntrustedReporter:           OwnershipVerbAdmit,
	OwnershipReasonReporterConfirmationStale:   OwnershipVerbClose,
	OwnershipReasonVerifiedDone:                OwnershipVerbClose,
	OwnershipReasonAgentFiledUnacknowledged:    OwnershipVerbTriage,
	OwnershipReasonLevelGateHold:               OwnershipVerbReview,
	OwnershipReasonOutreachHold:                OwnershipVerbReview,
	OwnershipReasonPolicyHold:                  OwnershipVerbReview,
	OwnershipReasonHoldSourceUnknown:           OwnershipVerbReview,
	OwnershipReasonHivePRNeedsHuman:            OwnershipVerbReview,
	OwnershipReasonAdjudicatorWaitElapsed:      OwnershipVerbReview,
	OwnershipReasonReviewerUnavailable:         OwnershipVerbReview,
	OwnershipReasonAdjudicatorRecommendedClose: OwnershipVerbClose,
	OwnershipReasonSupersededRecommendedClose:  OwnershipVerbClose,
	OwnershipReasonSupersededExtraFilesReview:  OwnershipVerbReview,
	OwnershipReasonAdjudicatorReescalated:      OwnershipVerbReview,
	OwnershipReasonAdjudicatorHandedOff:        OwnershipVerbReview,
	OwnershipReasonPersonPRNeedsHuman:          OwnershipVerbReview,
	OwnershipReasonReviewRequiresHuman:         OwnershipVerbReview,
	OwnershipReasonStaleSafetyNet:              OwnershipVerbReview,
	OwnershipReasonDecidedNotAdmitted:          OwnershipVerbAdmit,
	OwnershipReasonAgentFindingNotAdmitted:     OwnershipVerbAdmit,
	OwnershipReasonPersonIssueNotAdmitted:      OwnershipVerbAdmit,
	OwnershipReasonCitedLinesGone:              OwnershipVerbClose,
	OwnershipReasonOpenForDiscussion:           OwnershipVerbDecide,
	OwnershipReasonHiveCapabilityGap:           OwnershipVerbReview,
	OwnershipReasonIssueChurn:                  OwnershipVerbDecide,
}

// OwnershipActionReleaseHold is the dashboard's existing release-hold action.
// It is offered only when the level gate is a hold's only source.
const OwnershipActionReleaseHold = "release_hold"

// OwnershipActionRelease is the hub-owned typed-release action. ReleaseTag
// and ReleaseTarget carry the exact proposal the server already trusted.
const OwnershipActionRelease = "release"

const (
	// ownershipLanePRMinLevel is the lowest ACMM level at which a hive pull
	// request is covered by the safety net (no agent opens PRs at L1–L2).
	// Issues use their routed lane's real push rights instead.
	ownershipLanePRMinLevel = 3
	// ownershipAdjudicatorMinLevel is the lowest hive-wide ACMM level with an
	// adjudicator lane (L5/L6 packs).
	ownershipAdjudicatorMinLevel = 5
	// ownershipAdjudicatorWait is how long a hive needs-human PR waits for the
	// adjudicator before it becomes your turn.
	ownershipAdjudicatorWait = askpolicy.DefaultAdjudicatorWait

	ownershipReviewerRole = "reviewer"
)

const (
	ownershipLabelLikelyDone           = "hive/likely-done"
	ownershipLabelVerifiedOpen         = "hive/verified-open"
	ownershipLabelAlreadyDone          = "hive/already-done"
	ownershipLabelCoveredByPR          = "hive/covered-by-pr"
	ownershipLabelApprovedDirection    = "approved-direction"
	ownershipLabelReporterConfirmation = "needs-reporter-confirmation"
	ownershipLabelNeedsHuman           = config.DefaultNeedsHumanLabel
	ownershipLabelReviewerPassed       = escalation.ReviewerPassedLabel
	// ownershipLabelReviewerRecommendClose mirrors
	// scheduler.ReviewerRecommendCloseLabel; pkg/dashboard does not import the
	// scheduler.
	ownershipLabelReviewerRecommendClose = "reviewer-recommend-close"
	// ownershipLabelReviewerHandoff mirrors scheduler.ReviewerHandoffLabel:
	// the adjudicator's HAND-OFF verdict, a maintainer-only next step.
	ownershipLabelReviewerHandoff = "reviewer-handoff"
)

// Non-actionable issue buckets recorded by enumeration (github.RepoWorkIssue).
const (
	repoWorkBucketFiltered       = "filtered"
	repoWorkBucketReporterTriage = "reporter_triage"
	repoWorkBucketClaimedByPR    = "claimed_by_pr"
	// repoWorkBucketClaimed / repoWorkBucketInProgress mirror pkg/github's
	// unexported workBucketClaimed / inProgressWorkBucket, the buckets a
	// live claim records; the Overview card mirrors the same strings.
	repoWorkBucketClaimed    = "claimed"
	repoWorkBucketInProgress = "in_progress"
	// Standing meta issues stay open on purpose; they are counted in the
	// overview breakdown but are not pipeline work.
	repoWorkBucketHiveAdvisory        = "hive_advisory"
	repoWorkBucketDependencyDashboard = "dependency_dashboard"
	// repoWorkBucketCarried is a PR-only bucket: a PR an open stack PR
	// carries, or a native-stack layer waiting on a lower red layer
	// (hivecommons/hive#22615).
	repoWorkBucketCarried = "carried"
)

// Ownership is the server's your-turn decision for one issue or pull
// request. YourTurn, Verb and ReasonCode are the item's ownership identity;
// Reason and Action are display only. InboxRank is the item's 1-based
// position in the "Your turn" inbox across every repository in the
// snapshot, and is zero when the item is not your turn.
//
// WaitingElsewhere marks a not-your-turn item that is gated on someone other
// than the operator: a hold whose sources include a person or the dashboard's
// pause, a hive needs-human PR still within the adjudicator wait, a pending
// reporter confirmation, an issue an open PR covers, a blocked issue with
// an open GitHub blocked-by link, or a stalled 070 hive PR whose red is
// deferred to an open shared-CI incident or to external CI
// (ownership_hive_fix_stalled.go). The Overview equation
// and charts read it; it is never set on a your-turn item and is not part of
// the ownership identity. Reason may say what it waits on and until when
// (the adjudicator wait does; hivecommons/hive#13183).
type Ownership struct {
	YourTurn         bool   `json:"your_turn"`
	Verb             string `json:"verb,omitempty"`
	ReasonCode       string `json:"reason_code,omitempty"`
	Reason           string `json:"reason,omitempty"`
	Action           string `json:"action,omitempty"`
	ReleaseTag       string `json:"release_tag,omitempty"`
	ReleaseTarget    string `json:"release_target,omitempty"`
	InboxRank        int    `json:"inbox_rank,omitempty"`
	WaitingElsewhere bool   `json:"waiting_elsewhere,omitempty"`
	// Link points at the dashboard section that acts on the item (a run or
	// the approval desk; hivecommons/hive#12380). Display only.
	Link string `json:"link,omitempty"`
	// LabelDriven marks a your-turn issue on a repo whose un-park sweep
	// refuses `/hive approve` and `/hive decision` (label-driven triage
	// without label approval); the menu offers the triage labels instead.
	// It is not part of the ownership identity.
	LabelDriven bool `json:"label_driven,omitempty"`
}

func notYourTurn() Ownership { return Ownership{} }

// notYourTurnWithReason is a not-your-turn decision with a display reason.
func notYourTurnWithReason(reasonCode, reason string) Ownership {
	return Ownership{ReasonCode: reasonCode, Reason: reason}
}

// waitingElsewhere is the not-your-turn decision for an item gated on someone
// other than the operator.
func waitingElsewhere() Ownership { return Ownership{WaitingElsewhere: true} }

// waitingElsewhereFor is waitingElsewhere with a display reason.
func waitingElsewhereFor(reason string) Ownership {
	return Ownership{WaitingElsewhere: true, Reason: reason}
}

// waitingElsewhereCode is waitingElsewhere with a reason code, for a wait
// the row alone cannot place: the overview card reads the code from the
// stored decision instead of recomputing the cause (the hand-merge blocks
// do the same), so it never lands on wait:unmatched.
func waitingElsewhereCode(reasonCode, reason string) Ownership {
	return Ownership{WaitingElsewhere: true, ReasonCode: reasonCode, Reason: reason}
}

// adjudicatorWaitReason says who a hive needs-human PR within the adjudicator
// wait is waiting on and when it becomes your turn. A zero escalation time
// (not yet recorded) names the adjudicator only.
func adjudicatorWaitReason(escalatedAt time.Time) string {
	if escalatedAt.IsZero() {
		return adjudicatorWaitPhrase
	}
	return fmt.Sprintf(adjudicatorWaitPhrase+" (escalated %s); your turn at %s if it doesn't act",
		escalatedAt.UTC().Format(ownershipClockFormat), escalatedAt.Add(ownershipAdjudicatorWait).UTC().Format(ownershipClockFormat))
}

// adjudicatorWaitPhrase opens every reason adjudicatorWaitReason returns;
// adjudicatorWaiting reads it back, as reviewDeciderWaiting does for a named
// person's wait.
const adjudicatorWaitPhrase = "Waiting for the adjudicator"

// adjudicatorWaiting reports a pull request the adjudicator still has: nobody
// is asked until it answers or its time runs out.
func adjudicatorWaiting(o *Ownership) bool {
	return o != nil && o.WaitingElsewhere && !o.YourTurn && strings.HasPrefix(o.Reason, adjudicatorWaitPhrase)
}

// ownershipClockFormat renders a UTC clock time the way the issue reports
// write them, e.g. 14:32Z.
const ownershipClockFormat = "15:04Z"

// adjudicatorHandoffReason is the reason text of the adjudicator's HAND-OFF
// verdict. The verdict comment's first line is the maintainer's next step.
// Hive never removes reviewer labels, so the maintainer removes
// reviewer-handoff with needs-human; otherwise the verdict label outlives the
// step it asked for and a later re-escalation repeats this reason (#13183).
const adjudicatorHandoffReason = "The adjudicator handed this pull request to you — do the step in its \"Next step for a maintainer\" comment, then remove the reviewer-handoff and needs-human labels"

func yourTurn(code, reason string) Ownership {
	return Ownership{YourTurn: true, Verb: ownershipReasonVerbs[code], ReasonCode: code, Reason: reason}
}

// ownershipParking is one hard-suppress bucket and the labels that place an
// issue in it (owners can rename them; the bucket decides).
type ownershipParking struct {
	bucket string
	labels []string
}

// ownershipEnv carries everything the decision reads besides the item. It is
// built once per status refresh; every func field may be nil.
type ownershipEnv struct {
	now           time.Time
	hiveLevel     int
	staleDays     int
	sentinelLabel string
	parking       []ownershipParking

	// supersededPR reads the same audit recommendations as the Review Queue.
	supersededPR          func(repo string, number int) (github.ReviewQueueSuperseded, bool)
	repoLevel             func(repo string) int
	selfAuthorizationHold func(repo string) bool
	// adoptedPushRefused names why the hive cannot push a PR's branch
	// (adopted_push.go); nil or "" lets a recorded answer read as the
	// hive fixing it.
	adoptedPushRefused func(pr github.PullRequest) string
	// forkTakeoverInReach reports a fork PR the hive once declined to
	// re-home and can now supersede itself (forkTakeoverInReachFor). Nil (or
	// false) keeps the PR a person's, exactly as before.
	forkTakeoverInReach func(pr github.PullRequest) bool
	// isOwner is the hive's explicit owner check (dashboard.isOwnerLogin).
	// Nil treats nobody as an owner, so the owner exemptions stay off until
	// the dashboard installs it.
	isOwner func(login string) bool
	// abandonedPR reads the stage store's abandoned flag for a contributor
	// PR (ownership_abandoned.go): the reason text and whether it is set.
	abandonedPR func(pr github.PullRequest) (string, bool)
	// prParkReason reads the stage store's reason for a PR it has at
	// stage/085-needs-decision, "" otherwise (prParkReasonFor). Nil reads
	// none, and an 085 PR keeps its parking decision.
	prParkReason func(pr github.PullRequest) string
	// prMergeGateReason reads the stage store's reason for a PR it has at
	// stage/080-awaiting-merge-admission on its current head, "" otherwise
	// (prMergeGateReasonFor). Nil reads none.
	prMergeGateReason func(pr github.PullRequest) string
	// stageReason reads the stage store's current reason for a PR at any
	// stage (stageReasonFor), "" when none; it feeds the one human-need rule
	// (human_need.go). stageApprover reads the head's accepted approver login
	// (stageApproverFor, hivecommons/hive#28611).
	stageReason, stageApprover func(pr github.PullRequest) string
	// fixerLane reports whether an enabled fixer lane serves the repository,
	// so a red check has a machine owner.
	fixerLane             func(repo string) bool
	reviewerLaneAvailable func(repo string) bool
	escalatedAt           func(repo string, number int) time.Time
	// laneCanOpenPR reports whether the running agent serving a routed lane
	// may open pull requests in repo: its launched mode pushes and its default
	// mode at the repository's effective level pushes, as processing's
	// prRepoPolicyGate requires.
	laneCanOpenPR func(lane, repo string) bool
	// leased reports an unexpired contribute task lease on repo#number.
	leased func(repo string, number int) bool
	// routeLane classifies an issue whose Lane is not yet set (the scheduler
	// writes it as a side effect of building kicks). Nil leaves it empty.
	routeLane func(issue github.Issue) string
	// reviewVerdicts are the review swarm's verdict artifact entries
	// (review.LoadArtifact), the record /api/review/pipeline reads.
	reviewVerdicts []review.Aggregate
	// operatorWaits are the runs and approval-desk items waiting on the
	// operator (ownership_runs.go). Nil adds none.
	operatorWaits *operatorWaits
	// reviewSwarm is the rest of what the review pipeline reads.
	reviewSwarm reviewSwarmState
	// unparkCommandsRefused reports a repo whose sweep refuses the `/hive`
	// un-park commands (labelDrivenRefusesUnparkCommands). Nil means none.
	unparkCommandsRefused func(repo string) bool
	// releaseOnApprove reports whether typed release actions are enabled for
	// the repository. Nil keeps the dashboard action absent.
	releaseOnApprove func(repo string) bool
	// mergeLaneTakesAuthor reports whether a Hive merge lane admits PRs by
	// author in repo (automerge.Engine.MergeLaneTakesAuthor); nil turns the
	// hand-merge rule off.
	mergeLaneTakesAuthor func(repo, author string) bool
	// trustedBotReviewAdvisory reports whether the merge sweeps read the
	// review verdict as advisory for a PR by author in repo (a trusted bot
	// while auto_merge.trusted_bot_skip_review is on). Nil means never.
	trustedBotReviewAdvisory func(repo, author string) bool
	// admitLabels are project.issue_filter.require_labels: the labels that
	// let an issue the filter refuses onto the agent queues.
	admitLabels []string
	// triageAcceptLabels are the reporter-trust gate's admission labels
	// (reporterTriageAcceptLabels). Nil reads the default.
	triageAcceptLabels []string
	// workers are the agents busy on an item this refresh, read from the
	// snapshot's agents the way the Overview card and the Activity monitor
	// read them (stageTrackerWorkersFromStatus). Nil reads as none.
	workers map[string]stageTrackerWorker
	// requiredChecksDeclared reports whether auto_merge.required_checks
	// names a non-empty set for repo, the set the merge classifier tells
	// non-required checks apart by. Nil reads as declared.
	requiredChecksDeclared func(repo string) bool
	// stuckDelegatedDecision reports whether an item has a stuck delegated
	// decision due to a hive capability gap (workflows permission missing,
	// adoption disabled, etc.). If true, the item is a health item, not
	// human work. The string is the plain-language reason.
	stuckDelegatedDecision func(repo string, number int) (string, bool)
	// issueWithheld is the ONE admission ladder's refusal reason for an
	// issue (contribute_offerability.go), "" when the ladder offers it.
	// Nil reads none, so an issue the queue withholds keeps its recorded
	// decision (hivecommons/hive#26501).
	issueWithheld func(repo string, number int) string
}

func (e ownershipEnv) laneCanOpenPRFor(lane, repo string) bool {
	return lane != "" && e.laneCanOpenPR != nil && e.laneCanOpenPR(lane, repo)
}

func (e ownershipEnv) leasedFor(repo string, number int) bool {
	return number > 0 && e.leased != nil && e.leased(repo, number)
}

// withheldReasonFor is the admission ladder's refusal reason for repo#number,
// "" when the ladder offers it or no ladder was installed.
func (e ownershipEnv) withheldReasonFor(repo string, number int) string {
	if e.issueWithheld == nil || number <= 0 {
		return ""
	}
	return e.issueWithheld(repo, number)
}

func (e ownershipEnv) levelFor(repo string) int {
	if e.repoLevel != nil {
		if level := e.repoLevel(repo); level > 0 {
			return level
		}
	}
	return e.hiveLevel
}

func (e ownershipEnv) selfAuthorizationHoldFor(repo string) bool {
	if e.selfAuthorizationHold == nil {
		return e.hiveLevel < config.MaxACMMLevel
	}
	return e.selfAuthorizationHold(repo)
}

// admitPhrase names what admits an issue the filter refuses.
func (e ownershipEnv) admitPhrase() string {
	var named []string
	for _, l := range e.admitLabels {
		if l = strings.TrimSpace(l); l != "" {
			named = append(named, "`"+l+"`")
		}
	}
	if len(named) == 0 {
		return "add an admission label to admit it"
	}
	return "add " + strings.Join(named, " or ") + " to admit it"
}

func (e ownershipEnv) releaseOnApproveFor(repo string) bool {
	return e.releaseOnApprove != nil && e.releaseOnApprove(repo)
}

func withReleaseAction(decision Ownership, step *github.IssueOwnerStep, enabled bool) Ownership {
	if !enabled || step == nil || step.Kind != "release" {
		return decision
	}
	if !decision.YourTurn || decision.ReasonCode != OwnershipReasonParkedNeedsDecision {
		return decision
	}
	decision.Action = OwnershipActionRelease
	decision.ReleaseTag = step.Tag
	decision.ReleaseTarget = step.Target
	return decision
}

func (e ownershipEnv) reviewerLaneAvailableFor(repo string) bool {
	return e.reviewerLaneAvailable != nil && e.reviewerLaneAvailable(repo)
}

func (e ownershipEnv) escalatedAtFor(repo string, number int) time.Time {
	if e.escalatedAt == nil {
		return time.Time{}
	}
	return e.escalatedAt(repo, number)
}

func (e ownershipEnv) staleDaysOrDefault() int {
	if e.staleDays <= 0 {
		return defaultStaleDays
	}
	return e.staleDays
}

func (e ownershipEnv) stale(createdAt, updatedAt time.Time) bool {
	return issueStale(createdAt, updatedAt, e.staleDaysOrDefault(), e.now)
}

// untouchedDays is the whole number of days since the item's last activity.
func (e ownershipEnv) untouchedDays(createdAt, updatedAt time.Time) int {
	activity := ownershipActivity(createdAt, updatedAt)
	if activity.IsZero() || e.now.Before(activity) {
		return 0
	}
	return int(e.now.Sub(activity) / (hoursPerDay * time.Hour))
}

// parkingBucket returns the hard-suppress bucket (its canonical label) the
// labels place an issue in, checked in the order needs_human,
// needs_direction, needs_decision, needs_spec.
func (e ownershipEnv) parkingBucket(labels []string) string {
	parking := e.parking
	if len(parking) == 0 {
		parking = defaultOwnershipParking()
	}
	set := labelSet(labels)
	for _, p := range parking {
		if hasAnyLabel(set, p.labels) {
			return p.bucket
		}
	}
	return ""
}

func defaultOwnershipParking() []ownershipParking {
	return ownershipParkingFor(config.HardSuppressLabelsConfig{})
}

func ownershipParkingFor(h config.HardSuppressLabelsConfig) []ownershipParking {
	return []ownershipParking{
		{bucket: config.DefaultNeedsHumanLabel, labels: h.EffectiveNeedsHuman()},
		{bucket: config.DefaultNeedsDirectionLabel, labels: h.EffectiveNeedsDirection()},
		// The retired `needs-decision` spelling stays a decision-bucket park
		// until the issue stage reconciler has migrated it (hivecommons/hive#12683).
		// stage/085-needs-decision is the PR parking stage and, on an issue, the
		// pre-045 spelling the migration swaps for stage/045.
		{bucket: config.DefaultNeedsDecisionLabel, labels: append(h.EffectiveNeedsDecision(), config.LegacyNeedsDecisionLabel, config.PRNeedsDecisionStageLabel)},
		{bucket: config.DefaultNeedsSpecLabel, labels: h.EffectiveNeedsSpec()},
	}
}

// isParkingBucket reports whether bucket names one of the four hard-suppress
// buckets (by canonical label).
func isParkingBucket(bucket string) bool {
	switch bucket {
	case config.DefaultNeedsHumanLabel, config.DefaultNeedsDirectionLabel, config.DefaultNeedsDecisionLabel, config.DefaultNeedsSpecLabel:
		return true
	}
	return false
}

// repoWorkIssueParkingBucket returns the parking bucket enumeration recorded
// on a non-actionable issue, or "" when it is not parked.
func repoWorkIssueParkingBucket(item github.RepoWorkIssue) string {
	if item.Bucket != repoWorkBucketFiltered {
		return ""
	}
	// Enumerations recorded before hivecommons/hive#12683 name the decision
	// bucket by its retired spelling.
	if item.Reason == config.LegacyNeedsDecisionLabel {
		return config.DefaultNeedsDecisionLabel
	}
	if isParkingBucket(item.Reason) {
		return item.Reason
	}
	return ""
}

func parkedOwnership(bucket string) Ownership {
	switch bucket {
	case config.DefaultNeedsHumanLabel:
		return yourTurn(OwnershipReasonParkedNeedsHuman, "Parked for human review")
	case config.DefaultNeedsDirectionLabel:
		return yourTurn(OwnershipReasonParkedNeedsDirection, "Parked until a maintainer gives direction")
	case config.DefaultNeedsDecisionLabel:
		return yourTurn(OwnershipReasonParkedNeedsDecision, "Parked until a maintainer decides")
	case config.DefaultNeedsSpecLabel:
		return yourTurn(OwnershipReasonParkedNeedsSpec, "Parked until it has a spec")
	}
	return notYourTurn()
}

func ownershipActivity(createdAt, updatedAt time.Time) time.Time {
	if !updatedAt.IsZero() {
		return updatedAt
	}
	return createdAt
}

// holdSourcesHide reports whether a hold with these sources belongs to a
// person (their own parking) or to the dashboard's pause: never your turn.
func holdSourcesHide(sources []string) bool {
	for _, source := range sources {
		if source == github.HoldSourcePerson || source == github.HoldSourceDashboardPause {
			return true
		}
	}
	return false
}

// issueDecisionGateOnly distinguishes a decision request from a person's
// separate hold. A dashboard pause always remains a hands-off signal.
func issueDecisionGateOnly(labels, sources []string) bool {
	person, decision := false, false
	for _, source := range sources {
		if source == github.HoldSourceDashboardPause {
			return false
		}
		if source == github.HoldSourcePerson {
			person = true
		}
	}
	for _, label := range labels {
		name := strings.ToLower(strings.TrimSpace(label))
		if strings.EqualFold(name, github.DecisionNeededLabelName()) ||
			strings.EqualFold(name, github.DefaultDecisionNeededLabel) {
			decision = true
		} else if github.HasHoldLabel([]string{label}) || stagelabels.IsDoNotMerge(name) {
			return false
		}
	}
	return person && decision
}

// holdSourcesOwnership maps a held pull request's hold sources to ownership
// ("Hold sources" in #11507). No sources reads as `unknown`: the detection
// lists `unknown` for a hold label nothing explains, so an empty list means
// they were lost on the way, never a policy with no name ("Held by Hive
// policy ()").
func holdSourcesOwnership(sources []string) Ownership {
	if holdSourcesHide(sources) {
		return notYourTurn()
	}
	unique := uniqueLowerLabels(sources)
	if len(unique) == 0 {
		unique = []string{github.HoldSourceUnknown}
	}
	if len(unique) == 1 {
		switch unique[0] {
		case github.HoldSourceLevelGate:
			out := yourTurn(OwnershipReasonLevelGateHold, "Held by the ACMM level gate — review it, then release the hold")
			out.Action = OwnershipActionReleaseHold
			return out
		case github.HoldSourceOutreach:
			return yourTurn(OwnershipReasonOutreachHold, "Held by the outreach lane for human review")
		}
	}
	for _, source := range unique {
		if source == github.HoldSourceUnknown {
			return yourTurn(OwnershipReasonHoldSourceUnknown, "Held, and the hold's source is unknown — review it")
		}
	}
	return yourTurn(OwnershipReasonPolicyHold, "Held by Hive policy ("+strings.Join(unique, ", ")+") for human review")
}

// issueOwnershipInput is one issue row of the status snapshot: an actionable
// issue, a held issue, or a non-actionable record with its enumeration
// bucket and reason.
type issueOwnershipInput struct {
	repo         string
	number       int
	labels       []string
	acknowledged bool
	// authorIsHuman is the enumeration's reporter classification
	// (RepoWorkIssue.AuthorIsHuman) for a non-actionable row.
	authorIsHuman bool
	// author is the issue's author login (RepoWorkIssue.Author) for a
	// non-actionable row.
	author string
	// latestPersonComment is RepoWorkIssue.LatestPersonComment: the newest
	// comment by a person, read for reporter_triage rows only.
	latestPersonComment *github.IssuePersonComment
	// openLinkedPR is set when the issue has an open (unmerged) linked PR or
	// open PR claim context.
	openLinkedPR bool
	// openBlockers are the issue's open GitHub blocked-by links
	// (Issue.OpenBlockers).
	openBlockers []string
	// decisionBlocker names an open issue this parked issue is blocked by
	// that is itself parked on a decision ("#511", or "owner/repo#511" in
	// another repo), from the enumeration row's OpenBlockers; "" when none.
	decisionBlocker string
	// hiveClosingPR is an open pull request authored by this hive's App
	// whose GitHub closing references name a parked (non-actionable)
	// issue, from hiveClosingPRFor; 0 when there is none.
	hiveClosingPR int
	// closingPR is an open or held pull request by any author whose GitHub
	// closing references name a non-actionable issue, from
	// openClosingPRFor; 0 when there is none. Only the issue filter's
	// refusal (9b) reads it.
	closingPR int
	createdAt time.Time
	updatedAt time.Time

	// citedLinesGone is RepoWorkIssue.CitedLinesGone for a non-actionable
	// row.
	citedLinesGone string

	// lane is the lane the classifier routed the issue to.
	lane string
	// withheldReason is the ONE admission ladder's refusal reason for the
	// issue ("" when the ladder offers it): the stage labels can still read
	// 010-actionable while the queue refuses every agent, and the reason
	// says whose move it really is (hivecommons/hive#26501).
	withheldReason string
	// liveClaim is true while the issue carries an unexpired ClaimedBy claim.
	liveClaim bool
	// reporterGate is true when the human-filed-bug reporter-confirmation
	// gate applies to the issue.
	reporterGate bool

	actionable  bool
	held        bool
	holdSources []string
	// holdWaitKind, holdWaitReason and holdWaitRecheck carry the wait a
	// held issue's blocked_wait hold rests on (hivecommons/hive#29179):
	// an owner's action, an outside event or a date. Empty on every other
	// hold.
	holdWaitKind    string
	holdWaitReason  string
	holdWaitRecheck time.Time
	// band is the IssueBand band for actionable and held rows.
	band string
	// bucket and bucketReason are the enumeration's record for a
	// non-actionable row.
	bucket       string
	bucketReason string
}

// issueHasOpenLinkedPR reports whether an actionable issue carries an open
// linked PR or an open PR claim context (the duplicate-PR guard's
// weak/stale claims keep the issue actionable but still covered).
func issueHasOpenLinkedPR(issue github.Issue) bool {
	for _, link := range issue.LinkedPRs {
		if !link.Merged && strings.EqualFold(strings.TrimSpace(link.State), "open") {
			return true
		}
	}
	return issue.ClaimContext != nil && !issue.ClaimContext.MergedPR
}

// decideIssueOwnership applies the precedence rules of #11507 to an issue;
// the first matching rule decides, then the safety net applies to items that
// came out not your turn.
func decideIssueOwnership(in issueOwnershipInput, env ownershipEnv) Ownership {
	labels := labelSet(in.labels)
	// (1) a person's hold or the dashboard's pause.
	decisionGate := in.held && issueDecisionGateOnly(in.labels, in.holdSources)
	if in.held && holdSourcesHide(in.holdSources) && !decisionGate {
		return waitingElsewhere()
	}
	// (1b) a hold the hive put on for a wait a blocked report named
	// (hivecommons/hive#29179): an owner's action is the owner's turn, with
	// the action; a date or an outside event waits, and the hive looks
	// again on its date.
	if in.held && in.holdWaitKind != "" {
		if o, ok := heldWaitOwnership(in); ok {
			return o
		}
	}
	// (2) sentinel-flagged.
	if env.sentinelLabel != "" && labels[strings.ToLower(env.sentinelLabel)] {
		return yourTurn(OwnershipReasonSentinelFlagged, "Flagged by the sentinel — inspect it")
	}
	// (3) supersession applies to pull requests only; see decidePROwnership.
	// (4) covered by an open PR: the PR closes it on merge. Someone else's
	// move, and the safety net does not cover it.
	if in.bucket == repoWorkBucketClaimedByPR || in.openLinkedPR {
		return waitingElsewhere()
	}
	// (5) parking buckets.
	var parking string
	if !in.actionable && !in.held {
		// The enumeration recorded one bucket per issue by label order;
		// the ordered label check decides the verb, and the recorded
		// bucket is the fallback when the labels no longer say.
		parking = repoWorkIssueParkingBucket(github.RepoWorkIssue{Bucket: in.bucket, Reason: in.bucketReason})
		if parking != "" {
			if ordered := env.parkingBucket(in.labels); ordered != "" {
				parking = ordered
			}
		}
	} else {
		parking = env.parkingBucket(in.labels)
	}
	if decisionGate {
		parking = config.DefaultNeedsDecisionLabel
	}
	if parking != "" {
		// A decision park that an open hive PR closes waits on that PR:
		// the PR is the answer, and merging it closes the issue. Owner
		// asks from an outside author's "Closes #N" stay your turn.
		// Danathar/openaudible-autoupdate#177 sat in the inbox for its
		// options A/B/C while hive PR #176 ("Closes #177") was open and
		// green, until a maintainer posted a decision.
		if parking == config.DefaultNeedsDecisionLabel && in.hiveClosingPR > 0 {
			return waitingElsewhereFor(fmt.Sprintf("Waits on hive PR #%d, which closes it", in.hiveClosingPR))
		}
		// A decision park blocked by another open issue defers to that
		// issue's decision: one owner ask, not two. Danathar/tududi#512 (the
		// v2.0.0-rc.1 tag, parked "Answer on #511; the same choice applies
		// here") sat in the inbox beside #511 itself.
		// Only a blocker that is itself a decision park counts: a
		// decision blocked by ordinary work is still the owner's to make.
		if parking == config.DefaultNeedsDecisionLabel && in.decisionBlocker != "" {
			return waitingElsewhereFor("Waits on the decision on " + in.decisionBlocker)
		}
		// If a delegated decision is stuck due to a hive capability gap
		// (workflows permission missing, adoption disabled, etc.), this is a
		// health item, not human work. Do not count it as your turn. The
		// return carries its reason code so the card can place it.
		if parking == config.DefaultNeedsDecisionLabel && env.stuckDelegatedDecision != nil {
			if reason, stuck := env.stuckDelegatedDecision(in.repo, in.number); stuck {
				return waitingElsewhereCode(OwnershipReasonHiveCapabilityGap, fmt.Sprintf("Hive cannot act: %s", reason))
			}
		}
		return parkedOwnership(parking)
	}
	// (5b) an owner-action block is the owner's turn (#26500): the blocked-on
	// marker's kind=owner-action names a step only a person can take.
	if o, ok := blockedOwnerActionOwnership(in); ok {
		return o
	}
	// (6) untrusted reporter awaiting an admission label. Display only:
	// the bucket keeps the issue off every agent queue whatever this says.
	// (6a) a design proposal (stage/018) waits on a maintainer's call
	// first; a decision (approved-direction) leaves the admission.
	// (6b) a maintainer's comment that is still the newest from a person
	// waits on whoever it asked (projectbluefin/server#655 and #679 sat
	// in Admit after a maintainer had asked others for a fix or a design
	// decision). The Overview card derives its waiting cause from the same helpers.
	// (6c) first: the labels already carry a triage-accept label the
	// enumeration has not re-read yet; the hive re-evaluates the issue on
	// its next pass (hivecommons/hive#22591).
	if in.bucket == repoWorkBucketReporterTriage {
		if reporterTriageAccepted(in.labels, env.triageAcceptLabels) {
			return waitingElsewhereFor(ownershipReasonTriageAccepted)
		}
		if reporterTriageOpenForDiscussion(labels) {
			return yourTurn(OwnershipReasonOpenForDiscussion, "Design proposal open for discussion: decide or close")
		}
		if reason := maintainerReplyWaitReason(labels, in.author, in.latestPersonComment, env.staleDaysOrDefault(), env.now); reason != "" {
			return waitingElsewhereFor(reason)
		}
		return yourTurn(OwnershipReasonUntrustedReporter, "Reporter is not trusted — add an admission label to let agents work on it")
	}
	// (7) awaiting the reporter's confirmation: the label or bucket, or a
	// likely-done issue the reporter-confirmation gate applies to.
	// hive/verified-open cancels likely-done: the agent found the work not
	// finished, so nothing awaits the reporter's confirmation.
	if labels[ownershipLabelReporterConfirmation] || (in.bucket == repoWorkBucketFiltered && in.bucketReason == ownershipLabelReporterConfirmation) ||
		(in.reporterGate && ownershipLikelyDone(labels)) {
		if env.stale(in.createdAt, in.updatedAt) {
			return yourTurn(OwnershipReasonReporterConfirmationStale, fmt.Sprintf("Reporter has not confirmed for %d days — close it", env.untouchedDays(in.createdAt, in.updatedAt)))
		}
		return waitingElsewhere()
	}
	// (8) verified done but not closed.
	if ownershipVerifiedDone(in, labels, env) {
		return yourTurn(OwnershipReasonVerifiedDone, "Hive verified this is done but could not close it")
	}
	// (8b) an agent finding whose cited lines are gone from the default
	// branch describes code main no longer has: close it rather than
	// acknowledge or admit it (projectbluefin/testsuite#1085).
	if in.citedLinesGone != "" {
		return yourTurn(OwnershipReasonCitedLinesGone, "The cited lines no longer match main ("+in.citedLinesGone+") — close it, or admit it if the finding still holds")
	}
	// (9) agent-filed and unacknowledged while acknowledgment is required.
	if role := issueAgentRole(in.labels); role != "" && !in.acknowledged && !labels[ownershipLabelApprovedDirection] && env.selfAuthorizationHoldFor(in.repo) {
		return yourTurn(OwnershipReasonAgentFiledUnacknowledged, "Filed by agent "+role+" — acknowledge it or close it")
	}
	// (9b) refused by the issue filter: no lane will ever see it, so a
	// decided issue (`/hive decision` and `/hive approve` apply
	// approved-direction, not the filter's label), an agent's finding or a
	// person's issue waits on a maintainer admitting it. Only the filter's
	// own refusal counts: holds, exempt, tracking, blocked, park and
	// reporter-confirmation rows and standing dashboards carry other
	// buckets or reasons (client.go fetchIssues decides those first). projectbluefin/testsuite#1091 was
	// approved at 20:31Z on 11-05; the un-park reply said "still outside the
	// agent queue", and no inbox listed it.
	if in.bucket == repoWorkBucketFiltered && in.bucketReason == github.IssueFilterReason {
		// An open pull request that closes the issue on merge already does
		// the work admitting it would queue: the issue waits on that PR,
		// as rule (4) has an actionable issue with an open linked PR wait.
		// The issue filter's rows carry no LinkedPRs, so the closing
		// reference is read from the repo's open PRs. projectbluefin/actions#733
		// (sec-check) asked for triage/accepted while sec-check's own PR
		// #734, which closes it on merge, was open.
		if in.closingPR > 0 {
			return waitingElsewhereFor(fmt.Sprintf("Waits on PR #%d, which closes it", in.closingPR))
		}
		if labels[ownershipLabelApprovedDirection] {
			return yourTurn(OwnershipReasonDecidedNotAdmitted, "Decided, but the issue filter keeps it off the agent queue — "+env.admitPhrase())
		}
		if role := issueAgentRole(in.labels); role != "" {
			return yourTurn(OwnershipReasonAgentFindingNotAdmitted, "Filed by agent "+role+"; the issue filter keeps it off the agent queue — "+env.admitPhrase()+", or close it if it no longer applies")
		}
		// A person's issue nobody has decided: the filter only ever lets it
		// in by a maintainer's label. A bot's (not a standing dashboard,
		// which never reaches this bucket) stays outside.
		if in.authorIsHuman {
			return yourTurn(OwnershipReasonPersonIssueNotAdmitted, "A person filed this; the issue filter keeps it off the agent queue — "+env.admitPhrase()+" so the hive works it, or close it")
		}
	}
	// (9c) withheld for issue churn (#7995): the admission ladder refuses
	// every agent on this actionable issue because several pull requests
	// already merged or closed on it, so what is left is a maintainer's
	// call — close it, or hand it back to agents. Counting it as the
	// hive's read the row as scanner work no scanner will ever take
	// (hivecommons/hive#26501: crux#216 sat "Actionable, not your turn"
	// while only Close was offered, and closing was wrong — work was left).
	if in.withheldReason == contributorAdmissionReasonIssueChurn {
		return yourTurn(OwnershipReasonIssueChurn, "Several PRs merged or closed on it — close it if it is done, or give it back to agents")
	}
	// (11) otherwise not your turn; the safety net may still apply.
	if issueSafetyNetCovers(in, labels, env) && env.stale(in.createdAt, in.updatedAt) {
		return safetyNetOwnership(env.untouchedDays(in.createdAt, in.updatedAt))
	}
	return notYourTurn()
}

// ownershipLabelOpenForDiscussion is stage/018-open-for-discussion, the
// stage engine's unclaimed proposal / design issue.
var ownershipLabelOpenForDiscussion = strings.ToLower(stagelabels.OpenForDiscussion.Label())

// ownershipMaintainerAssociations are the GitHub author associations whose
// comment on an untrusted reporter's issue is a maintainer's reply.
var ownershipMaintainerAssociations = map[string]bool{"OWNER": true, "MEMBER": true, "COLLABORATOR": true}

// ownershipCommentDateFormat renders a comment's day, e.g. Nov 16 (UTC);
// ownershipCommentDateYearFormat adds the year when it is not the current
// one, e.g. Nov 16, 2025.
const (
	ownershipCommentDateFormat     = "Jan 2"
	ownershipCommentDateYearFormat = "Jan 2, 2006"
)

// reporterTriageOpenForDiscussion is rule (6a) for a reporter_triage row: a
// design proposal (stage/018-open-for-discussion) nobody has decided yet
// (no approved-direction).
func reporterTriageOpenForDiscussion(labels map[string]bool) bool {
	return labels[ownershipLabelOpenForDiscussion] && !labels[ownershipLabelApprovedDirection]
}

// maintainerReplyWaitReason is rule (6b): the waiting reason of an untrusted
// reporter's issue whose newest comment by a person is a maintainer's
// (OWNER, MEMBER or COLLABORATOR) who did not file it, and "" otherwise. It
// is "" for a design proposal rule (6a) decides, once a decision is recorded
// (approved-direction: admission is what is left), and once the comment is
// older than the stale period (staleDays at now): an unanswered ask goes
// back to Admit rather than parking the issue for good. With exactly one
// login left among the comment's mentions once the issue's author and the
// commenter are dropped, it waits on that login; otherwise on a reply. A
// newer comment by anyone else, the reporter included, makes it "" again:
// the newest person comment is then not the maintainer's. Logins are
// written without "@" so the card never mentions anyone.
func maintainerReplyWaitReason(labels map[string]bool, author string, c *github.IssuePersonComment, staleDays int, now time.Time) string {
	if reporterTriageOpenForDiscussion(labels) || labels[ownershipLabelApprovedDirection] {
		return ""
	}
	if c == nil || c.Login == "" || !ownershipMaintainerAssociations[strings.ToUpper(c.AuthorAssociation)] {
		return ""
	}
	if author != "" && strings.EqualFold(c.Login, author) {
		return ""
	}
	if issueStale(c.CreatedAt, c.CreatedAt, staleDays, now) {
		return ""
	}
	var asked []string
	for _, login := range c.Mentions {
		if login == "" || strings.EqualFold(login, author) || strings.EqualFold(login, c.Login) {
			continue
		}
		asked = append(asked, login)
	}
	day := c.CreatedAt.UTC().Format(ownershipCommentDateFormat)
	if c.CreatedAt.UTC().Year() != now.UTC().Year() {
		day = c.CreatedAt.UTC().Format(ownershipCommentDateYearFormat)
	}
	if len(asked) == 1 {
		return "Waits on " + asked[0] + ": maintainer " + c.Login + " asked on " + day
	}
	return "Maintainer " + c.Login + " replied on " + day + "; waiting on a reply"
}

// ownershipLikelyDone is the effective hive/likely-done: the label without
// hive/verified-open, the agent's verdict that the referenced PR did not
// finish the issue and which overrides likely-done.
func ownershipLikelyDone(labels map[string]bool) bool {
	return labels[ownershipLabelLikelyDone] && !labels[ownershipLabelVerifiedOpen]
}

func ownershipVerifiedDone(in issueOwnershipInput, labels map[string]bool, env ownershipEnv) bool {
	if labels[ownershipLabelAlreadyDone] {
		return true
	}
	if ownershipLikelyDone(labels) && (in.held || !in.actionable || !env.laneCanOpenPRFor(in.lane, in.repo)) {
		return true
	}
	return labels[ownershipLabelCoveredByPR] && !in.openLinkedPR
}

// issueSafetyNetCovers reports whether the safety net applies to an issue: an
// unheld actionable issue in the Unclaimed or Claimed band, or an actionable
// hive/likely-done issue (hive/verified-open cancels likely-done), whose
// routed lane may open PRs and which no lane has claimed (label, live claim or
// unexpired task lease). An epic or tracking issue stays open on purpose and is
// never covered (#21679).
func issueSafetyNetCovers(in issueOwnershipInput, labels map[string]bool, env ownershipEnv) bool {
	if !in.actionable || in.held || !env.laneCanOpenPRFor(in.lane, in.repo) {
		return false
	}
	if labels["epic"] || labels["tracking"] || labels["tracker"] {
		return false
	}
	if issueClaimed(in.labels) || in.liveClaim || env.leasedFor(in.repo, in.number) {
		return false
	}
	return in.band == "ready" || in.band == "in-progress" || ownershipLikelyDone(labels)
}

func safetyNetOwnership(days int) Ownership {
	return yourTurn(OwnershipReasonStaleSafetyNet, fmt.Sprintf("untouched for %d days", days))
}

// prDecisionGateOnly reports a pull request whose only hold label is the
// hive's decision-needed gate (#21667), whatever source the hold was read as.
// A dashboard pause always remains a hands-off signal, and so does prow's
// do-not-merge(/*), which HasHoldLabel does not match by name.
func prDecisionGateOnly(labels, sources []string) bool {
	for _, source := range sources {
		if source == github.HoldSourceDashboardPause {
			return false
		}
	}
	decision := false
	for _, label := range labels {
		name := strings.TrimSpace(label)
		lower := strings.ToLower(name)
		if strings.EqualFold(name, github.DecisionNeededLabelName()) || strings.EqualFold(name, github.DefaultDecisionNeededLabel) {
			decision = true
		} else if stagelabels.IsDoNotMerge(lower) || github.HasHoldLabel([]string{name}) {
			return false
		}
	}
	return decision
}

// decidePROwnership applies the precedence rules of #11507 to a pull request.
func decidePROwnership(pr github.PullRequest, held bool, env ownershipEnv) Ownership {
	labels := labelSet(pr.Labels)
	var sources []string
	decisionGate := held && prDecisionGateOnly(pr.Labels, pr.HoldSources)
	if held {
		sources = pr.HoldSources
		// (1) a person's hold or the dashboard's pause.
		if holdSourcesHide(sources) && !decisionGate {
			return waitingElsewhere()
		}
	}
	// (2) sentinel-flagged.
	if env.sentinelLabel != "" && labels[strings.ToLower(env.sentinelLabel)] {
		return yourTurn(OwnershipReasonSentinelFlagged, "Flagged by the sentinel — inspect it before it merges")
	}
	// (3) superseded by a merged PR: a concrete close/keep-open decision, ahead
	// of generic review holds. Explicit human holds and sentinel warnings win.
	if env.supersededPR != nil && !labels[github.SupersessionKeepOpenLabel] {
		if info, ok := env.supersededPR(pr.Repo, pr.Number); ok {
			out := yourTurn(OwnershipReasonSupersededRecommendedClose, fmt.Sprintf("Superseded by %s#%d — close as superseded or keep open", info.CloserRepo, info.CloserPR))
			if info.Reason == github.ReviewQueueSupersededExtraFilesReason {
				// The PR still carries files the merged PR did not touch: the
				// sweep recommends keeping it open (hivecommons/hive#14176).
				out = yourTurn(OwnershipReasonSupersededExtraFilesReview, fmt.Sprintf("%s#%d closed its issue, but this PR adds files it did not (%s) — review the extra change (keep open recommended)", info.CloserRepo, info.CloserPR, supersededExtraFilesSummary(info.ExtraFiles)))
			}
			out.Link = "#section-review-queue-section"
			return out
		}
	}
	// (10) a held PR is decided by its hold sources and nothing later.
	if held {
		if decisionGate {
			// If a delegated decision is stuck due to a hive capability gap,
			// this is a health item, not human work. The return carries its
			// reason code so the card can place it.
			if env.stuckDelegatedDecision != nil {
				if reason, stuck := env.stuckDelegatedDecision(pr.Repo, pr.Number); stuck {
					return waitingElsewhereCode(OwnershipReasonHiveCapabilityGap, fmt.Sprintf("Hive cannot act: %s", reason))
				}
			}
			return parkedOwnership(config.DefaultNeedsDecisionLabel)
		}
		return holdSourcesOwnership(sources)
	}
	hive := prAgentRole(pr) != ""
	// (3b) a contributor PR the idle clock flagged abandoned
	// (governor.labels.stage.abandon_after): its own "close or take over"
	// group, so it does not drown among live decisions. A hold wins (a
	// person is already deciding), and the hive's own PRs never carry it.
	if !hive && env.abandonedPR != nil {
		if text, ok := env.abandonedPR(pr); ok {
			return yourTurn(OwnershipReasonAbandonedRecommendedClose, text)
		}
	}
	// The adjudicator lane reads the repository's own level, not the hive's
	// (hivecommons/hive#28677): a repository held below the lane's minimum
	// keeps its needs-human queue for people, exactly as it would if the
	// whole hive ran at that level.
	adjudicated := env.levelFor(pr.Repo) >= ownershipAdjudicatorMinLevel
	if hive && adjudicated && labels[ownershipLabelReviewerRecommendClose] {
		return yourTurn(OwnershipReasonAdjudicatorRecommendedClose, "The adjudicator recommended closing this pull request")
	}
	withinAdjudicatorWait := false
	var escalatedAt time.Time
	if labels[ownershipLabelNeedsHuman] {
		switch {
		case !hive:
			// A fork PR the hive once declined to re-home is no longer a
			// person's once its fork allows maintainer edits and every guard
			// the tracker can see is clear, the head's review verdict and
			// fork-guarded checks included: the hive's own supersede carries
			// the change (hivecommons/hive#25366). The needs-human label the
			// park set is lifted by that sweep; the row says it waits on the
			// hive instead of counting as a decision nobody has left to make.
			if env.forkTakeoverInReach != nil && !env.forkTakeoverRefusedOnHead(pr) && env.forkTakeoverInReach(pr) {
				return waitingElsewhereCode(OwnershipReasonForkRehomeTakeover, forkRehomeTakeoverWaitReason)
			}
			return yourTurn(OwnershipReasonPersonPRNeedsHuman, "Needs human review")
		case !adjudicated:
			return yourTurn(OwnershipReasonHivePRNeedsHuman, "Hive escalated this pull request for human review")
		case labels[ownershipLabelReviewerPassed]:
			return yourTurn(OwnershipReasonAdjudicatorReescalated, "Re-escalated after the adjudicator's pass")
		case labels[ownershipLabelReviewerHandoff]:
			return yourTurn(OwnershipReasonAdjudicatorHandedOff, adjudicatorHandoffReason)
		case !env.reviewerLaneAvailableFor(pr.Repo):
			return yourTurn(OwnershipReasonReviewerUnavailable, "No adjudicator is available to review this escalation")
		}
		escalatedAt = env.escalatedAtFor(pr.Repo, pr.Number)
		if !escalatedAt.IsZero() && env.now.Sub(escalatedAt) >= ownershipAdjudicatorWait {
			// The adjudicator may have posted something; only a verdict
			// label is a verdict Hive can read (#13183).
			return yourTurn(OwnershipReasonAdjudicatorWaitElapsed, fmt.Sprintf("Escalated over %d hours ago and no verdict Hive recognises was recorded", int(ownershipAdjudicatorWait/time.Hour)))
		}
		withinAdjudicatorWait = true
	}
	// A PR the review pipeline holds for a person, for any author: no label
	// records it unless review.human_decision_label is set (#12329, #12377).
	if o, ok := env.reviewHoldOwnership(pr, withinAdjudicatorWait); ok {
		return o
	}
	// Another bot's PR the review returned for changes: the hive withheld
	// the fix because that bot owns the branch, so only a person moves it.
	if !hive {
		if o, ok := env.botPRReviewChangesOwnership(pr); ok {
			return o
		}
	}
	// (11) otherwise not your turn; the safety net covers non-draft, unheld
	// hive PRs at L3 and above that no lane has claimed.
	if hive && !pr.Draft && env.levelFor(pr.Repo) >= ownershipLanePRMinLevel && !prClaimed(pr, env) && env.stale(pr.CreatedAt, pr.UpdatedAt) {
		return safetyNetOwnership(env.untouchedDays(pr.CreatedAt, pr.UpdatedAt))
	}
	if withinAdjudicatorWait {
		return waitingElsewhereFor(adjudicatorWaitReason(escalatedAt))
	}
	return notYourTurn()
}

// prClaimed reports whether a lane holds a claim on a pull request: a claim
// label, or an unexpired task lease on the PR or on an issue it claims.
func prClaimed(pr github.PullRequest, env ownershipEnv) bool {
	if issueClaimed(pr.Labels) || env.leasedFor(pr.Repo, pr.Number) {
		return true
	}
	for _, linked := range pr.LinkedIssues {
		if env.leasedFor(nonEmpty(linked.Repo, pr.Repo), linked.Number) {
			return true
		}
	}
	return false
}

const (
	ownershipKindIssue = "issue"
	ownershipKindPR    = "pr"
)

func ownershipKey(kind string, number int) string {
	return kind + "#" + strconv.Itoa(number)
}

// ownershipFor returns the stored decision for a row, or nil when the
// snapshot carries none.
func ownershipFor(decisions map[string]Ownership, kind string, number int) *Ownership {
	if decisions == nil || number <= 0 {
		return nil
	}
	decision, ok := decisions[ownershipKey(kind, number)]
	if !ok {
		return nil
	}
	return &decision
}

// decisionParkKeys maps the lowercased "repo#N" key of every parked issue in
// the snapshot whose park is a decision (needs_decision) to its open
// blockers' keys, lowercased.
func decisionParkKeys(repos []FrontendRepo, env ownershipEnv) map[string][]string {
	keys := map[string][]string{}
	for _, repo := range repos {
		repoName := overviewRepoName(repo)
		for _, raw := range repo.NonActionableIssues {
			item, ok := repoWorkIssueRow(raw)
			if !ok || env.parkingBucket(item.Labels) != config.DefaultNeedsDecisionLabel {
				continue
			}
			blockers := make([]string, 0, len(item.OpenBlockers))
			for _, b := range item.OpenBlockers {
				blockers = append(blockers, strings.ToLower(b))
			}
			keys[strings.ToLower(nonEmpty(item.Repo, repoName)+"#"+strconv.Itoa(item.Number))] = blockers
		}
	}
	return keys
}

// decisionBlockerFor returns the first of self's blockers that is a decision
// park and does not, through decision parks it is blocked by in turn, wait
// on self: asks that wait on each other would otherwise all leave the inbox
// and none would be asked (hive reviewer on hivecommons/hive#16694). It is
// shown as "#N" in repoName and "owner/repo#N" elsewhere, or "".
func decisionBlockerFor(self string, blockers []string, decisionParks map[string][]string, repoName string) string {
	self = strings.ToLower(self)
	for _, key := range blockers {
		lower := strings.ToLower(key)
		if _, ok := decisionParks[lower]; !ok || decisionParkReaches(lower, self, decisionParks) {
			continue
		}
		if repo, num, ok := strings.Cut(key, "#"); ok && strings.EqualFold(repo, repoName) {
			return "#" + num
		}
		return key
	}
	return ""
}

// decisionParkReaches reports whether following decision-park blockers from
// "from" arrives at "to".
func decisionParkReaches(from, to string, decisionParks map[string][]string) bool {
	seen := map[string]bool{}
	stack := []string{from}
	for len(stack) > 0 {
		key := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if key == to {
			return true
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		stack = append(stack, decisionParks[key]...)
	}
	return false
}

// decideRepoOwnership decides every issue and pull request row of the
// snapshot's repositories, stores the decisions on each repository, and
// assigns inbox ranks across all of them.
func decideRepoOwnership(repos []FrontendRepo, cfg config.DashboardIssueBandsConfig, env ownershipEnv) {
	type ranked struct {
		repo     int
		key      string
		verb     int
		activity time.Time
		repoName string
		number   int
		kind     string
	}
	var inbox []ranked
	decisionParks := decisionParkKeys(repos, env)
	for i := range repos {
		repo := &repos[i]
		repoName := overviewRepoName(*repo)
		decisions := map[string]Ownership{}
		activity := map[string]time.Time{}
		urls := map[string]string{}
		record := func(kind string, number int, url string, decision Ownership, created, updated time.Time) {
			if number <= 0 {
				return
			}
			key := ownershipKey(kind, number)
			decisions[key] = env.operatorWaits.apply(kind, repoName, number, decision)
			urls[key] = url
			activity[key] = ownershipActivity(created, updated)
		}
		issueRows := func(items []any, held bool) {
			for _, raw := range items {
				issue, ok := frontendIssue(raw)
				if !ok {
					continue
				}
				issue.Repo = nonEmpty(issue.Repo, repoName)
				var sources []string
				var waitKind, waitReason string
				var waitRecheck time.Time
				switch v := raw.(type) {
				case github.HoldItem:
					sources, waitKind, waitReason, waitRecheck = v.HoldSources, v.HoldWaitKind, v.HoldWaitReason, v.HoldWaitRecheck
				case *github.HoldItem:
					if v != nil {
						sources, waitKind, waitReason, waitRecheck = v.HoldSources, v.HoldWaitKind, v.HoldWaitReason, v.HoldWaitRecheck
					}
				}
				lane := issue.Lane
				if lane == "" && !held && env.routeLane != nil {
					lane = env.routeLane(issue)
				}
				_, liveClaim := issue.LiveClaim(env.now)
				in := issueOwnershipInput{
					repo:   issue.Repo,
					number: issue.Number,
					labels: issue.Labels,
					// The stage label is the hive's own verdict that an open PR
					// covers the issue (stage/040-covered-by-pr), and it is the
					// fact the scanner lane refuses an offer under. A row that
					// carries it is someone else's move even when this payload
					// entry has no linked PR or claim context beside it: without
					// it Actionable-now counted work no scanner could take
					// (hivecommons/pluk#601, #611).
					acknowledged:    issue.HumanAcknowledged,
					openLinkedPR:    issueHasOpenLinkedPR(issue) || issueStageCovered(issue.Labels),
					openBlockers:    issue.OpenBlockers(),
					withheldReason:  env.withheldReasonFor(nonEmpty(issue.Repo, repoName), issue.Number),
					createdAt:       issue.CreatedAt,
					updatedAt:       issue.UpdatedAt,
					lane:            lane,
					liveClaim:       liveClaim,
					reporterGate:    issue.ReporterConfirmationGate,
					actionable:      !held,
					held:            held,
					holdSources:     sources,
					holdWaitKind:    waitKind,
					holdWaitReason:  waitReason,
					holdWaitRecheck: waitRecheck,
					band:            IssueBand(issue, held, cfg, env.now, env.selfAuthorizationHoldFor).Band,
				}
				decision := withReleaseAction(decideIssueOwnershipGated(in, env), issue.OwnerStep, env.releaseOnApproveFor(issue.Repo))
				record(ownershipKindIssue, issue.Number, issue.URL, decision, issue.CreatedAt, issue.UpdatedAt)
			}
		}
		issueRows(repo.ActionableIssues, false)
		issueRows(repo.HeldIssues, true)
		for _, raw := range repo.NonActionableIssues {
			item, ok := repoWorkIssueRow(raw)
			if !ok {
				continue
			}
			in := issueOwnershipInput{
				repo:            nonEmpty(item.Repo, repoName),
				number:          item.Number,
				labels:          item.Labels,
				acknowledged:    item.HumanAcknowledged,
				createdAt:       item.CreatedAt,
				updatedAt:       item.UpdatedAt,
				reporterGate:    item.ReporterConfirmationGate,
				authorIsHuman:   item.AuthorIsHuman,
				author:          item.Author,
				bucket:          item.Bucket,
				bucketReason:    item.Reason,
				citedLinesGone:  item.CitedLinesGone,
				decisionBlocker: decisionBlockerFor(nonEmpty(item.Repo, repoName)+"#"+strconv.Itoa(item.Number), item.OpenBlockers, decisionParks, repoName),
			}
			if in.bucket == repoWorkBucketReporterTriage {
				in.latestPersonComment = item.LatestPersonComment
			}
			in.hiveClosingPR = hiveClosingPRFor(*repo, repoName, item.Number)
			if in.bucket == repoWorkBucketFiltered && in.bucketReason == github.IssueFilterReason {
				in.closingPR = openClosingPRFor(*repo, repoName, item.Number)
			}
			decision := withReleaseAction(decideIssueOwnershipGated(in, env), item.OwnerStep, env.releaseOnApproveFor(in.repo))
			record(ownershipKindIssue, item.Number, item.URL, decision, item.CreatedAt, item.UpdatedAt)
		}
		prRows := func(items []any, held bool) {
			for _, raw := range items {
				entry, ok := frontendPullRequest(raw)
				if !ok {
					continue
				}
				pr := entry.pr
				pr.Repo = nonEmpty(pr.Repo, repoName)
				decision := decidePROwnershipGated(pr, entry.verdict, held, cfg, env)
				// The one human-need rule (human_need.go): a machine wait in
				// flight is not the operator's work. The decision keeps its
				// reason code and text, so the row's caption and reason stay.
				// A held PR is never downgraded: its stage reason is frozen
				// from before the hold, and the hold itself is a person's ask.
				if !held {
					decision = transientWaitDecision(decision, env.humanNeedFactsForPR(pr))
				}
				// Policy refusals block the PR. Missing an opt-in label is
				// expected on people's PRs, so keep their recorded-stage decision.
				if entry.wire.SuppressedStage != "" && !suppressedByOptInOnly(entry.wire.SuppressedStageReason) {
					decision = notYourTurnWithReason("writeback_suppressed", "Stage label suppressed by write-back gate: "+entry.wire.SuppressedStageReason)
				} else {
					decision = withSuppressedStageNote(decision, entry.wire.SuppressedStage)
				}
				record(ownershipKindPR, pr.Number, pr.URL, decision, pr.CreatedAt, pr.UpdatedAt)
			}
		}
		prRows(repo.OpenPrs, false)
		prRows(repo.HeldPrs, true)

		for key, decision := range decisions {
			if !decision.YourTurn {
				continue
			}
			kind, num, _ := strings.Cut(key, "#")
			number, _ := strconv.Atoi(num)
			inbox = append(inbox, ranked{repo: i, key: key, verb: bandRank(ownershipVerbOrder, decision.Verb), activity: activity[key], repoName: repoName, number: number, kind: kind})
		}
		markLabelDrivenReplies(decisions, repoName, env)
		repo.Ownership = decisions
		repo.ownershipURLs = urls
		repo.ACMMLevel = env.levelFor(repoName)
	}
	// Grouped by verb; within a group least-recently-active first, ties
	// broken by repository name and then item number.
	sort.Slice(inbox, func(a, b int) bool {
		x, y := inbox[a], inbox[b]
		if x.verb != y.verb {
			return x.verb < y.verb
		}
		if !x.activity.Equal(y.activity) {
			return x.activity.Before(y.activity)
		}
		if x.repoName != y.repoName {
			return x.repoName < y.repoName
		}
		if x.number != y.number {
			return x.number < y.number
		}
		return x.kind < y.kind
	})
	for rank, entry := range inbox {
		decision := repos[entry.repo].Ownership[entry.key]
		decision.InboxRank = rank + 1
		repos[entry.repo].Ownership[entry.key] = decision
	}
}

func repoWorkIssueRow(raw any) (github.RepoWorkIssue, bool) {
	switch v := raw.(type) {
	case github.RepoWorkIssue:
		return v, true
	case *github.RepoWorkIssue:
		if v == nil {
			return github.RepoWorkIssue{}, false
		}
		return *v, true
	}
	return github.RepoWorkIssue{}, false
}

// newOwnershipEnv resolves the decision's inputs from configuration and the
// agent runtime once per status refresh.
func newOwnershipEnv(cfg *config.Config, agentStatuses map[string]*crux.Process, currentMode string, now time.Time, hub *ContributeWSHub) ownershipEnv {
	env := ownershipEnv{now: now, hiveLevel: 1}
	org := ""
	if cfg != nil {
		org = cfg.Project.Org
	}
	env.reviewSwarm.org = org
	env.reviewSwarm.answer = decisionAnswerLookup(org)
	env.adoptedPushRefused = adoptedPushRefusalFor(org)
	env.abandonedPR = abandonedPRFor(org, now)
	env.prParkReason = prParkReasonFor(org)
	env.prMergeGateReason = prMergeGateReasonFor(org)
	env.stageReason, env.stageApprover = stageReasonFor(org), stageApproverFor(org)
	env.fixerLane = func(repo string) bool { return fixerLaneAvailable(cfg, agentStatuses, currentMode, repo) }
	if leased := hub.leasedWorkItems(now, org); len(leased) > 0 {
		env.leased = func(repo string, number int) bool { return leased[leaseItemKey(org, repo, number)] }
	}
	if cfg == nil {
		env.laneCanOpenPR = laneCanOpenPRAt(env, agentStatuses)
		return env
	}
	env.hiveLevel = detectACMMLevel(cfg)
	env.staleDays = cfg.Dashboard.IssueBands.StaleDays
	env.sentinelLabel = cfg.Sentinel.LabelOrDefault()
	env.parking = ownershipParkingFor(cfg.Project.IssueFilter.HardSuppressLabels)
	env.repoLevel = cfg.EffectiveACMMLevelForRepo
	env.selfAuthorizationHold = func(repo string) bool { return selfAuthorizationHoldActive(cfg, repo) }
	env.reviewerLaneAvailable = func(repo string) bool {
		return reviewerLaneAvailable(cfg, agentStatuses, currentMode, repo)
	}
	env.unparkCommandsRefused = func(repo string) bool { return labelDrivenRefusesUnparkCommands(cfg, repo) }
	env.releaseOnApprove = cfg.RepoReleaseOnApprove
	env.admitLabels = cfg.Project.IssueFilter.RequireLabelsForNotice()
	env.triageAcceptLabels = reporterTriageAcceptLabels(cfg)
	env.requiredChecksDeclared = func(repo string) bool {
		set, ok := cfg.AutoMerge.RequiredCheckSetForRepo(repo)
		return ok && len(set) > 0
	}
	env.reviewSwarm.selfLogins, env.reviewSwarm.ownerLogins = reviewDeciderLoginsFor(cfg)
	env.isOwner = ownerLoginMatcher(env.reviewSwarm.ownerLogins)
	env.laneCanOpenPR = laneCanOpenPRAt(env, agentStatuses)
	return env
}

// laneCanOpenPRAt builds the lane push-rights check: the lane's agent is
// running in a mode that pushes, and its default mode at the repository's
// effective level (which a repository policy can only lower) pushes too.
func laneCanOpenPRAt(env ownershipEnv, agentStatuses map[string]*crux.Process) func(lane, repo string) bool {
	return func(lane, repo string) bool {
		name := strings.ToLower(strings.TrimSpace(lane))
		proc, ok := agentStatuses[name]
		return ok && proc != nil && proc.State == crux.StateRunning && proc.LaunchedMode.CanPush() &&
			crux.DefaultAgentMode(name, env.levelFor(repo)).CanPush()
	}
}

// selfAuthorizationHoldActive resolves the self-authorization hold as
// processing does: at the ACMM level in force for the repository, which a
// repository policy can only lower (hivecommons/hive#28676), honouring the
// repository's own hold override.
func selfAuthorizationHoldActive(cfg *config.Config, repo string) bool {
	if cfg == nil {
		return true
	}
	return cfg.SelfAuthorizationHoldEnabledForRepoAtLevel(repo, cfg.ACMMLevelOrZero())
}

// fixerLaneAvailable reports whether an agent lane that will actually run is
// a fixer for repo: the configured review fixer, one of its fallbacks, or the
// default fixer lane. It is the "a fixer lane exists" fact the one human-need
// rule (human_need.go) reads for a red check, so it applies the same gates as
// its neighbour reviewerLaneAvailable: enabled and unpaused in configuration,
// served for repo, not paused at runtime, and neither paused by cadence nor
// unscheduled in the current mode. A lane the governor will not kick is not a
// machine owner for a red check, and counting one would hide a person's need.
func fixerLaneAvailable(cfg *config.Config, agentStatuses map[string]*crux.Process, currentMode, repo string) bool {
	if cfg == nil {
		return false
	}
	names := append([]string{cfg.Review.FixerAgent}, cfg.Review.EffectiveFixerFallbackAgents()...)
	names = append(names, review.DefaultFixerAgent)
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		for agentName, agentCfg := range cfg.Agents {
			if !strings.EqualFold(agentName, name) || !agentCfg.Enabled || agentCfg.Paused {
				continue
			}
			if !cfg.AgentServesRepo(agentName, repo) {
				continue
			}
			if proc, ok := agentStatuses[agentName]; ok && proc != nil && proc.Paused {
				continue
			}
			// An explicit pause/off cadence in the current mode means the
			// governor never kicks the agent (the status builder's
			// offByCadence).
			if cadence := cfg.CadenceValueForMode(agentName, currentMode); cadence != "" && cadence.IsPaused() && !agentCfg.OnDemand {
				continue
			}
			if unscheduled, _ := agentUnscheduledInMode(cfg, agentName, currentMode, agentCfg.Enabled, agentCfg.OnDemand, agentCfg.UsesGovernorKick()); unscheduled {
				continue
			}
			return true
		}
	}
	return false
}

// reviewerLaneAvailable reports whether an agent that runs the reviewer lane
// (role reviewer, no kick_template — the adjudicator in the L5/L6 packs)
// serves repo and is neither paused nor unscheduled in the current mode. The
// ADVISORY reviewer, which has a kick_template, does not count.
func reviewerLaneAvailable(cfg *config.Config, agentStatuses map[string]*crux.Process, currentMode, repo string) bool {
	if cfg == nil {
		return false
	}
	for name, agentCfg := range cfg.Agents {
		if !agentCfg.Enabled || !strings.EqualFold(strings.TrimSpace(agentCfg.Role), ownershipReviewerRole) || strings.TrimSpace(agentCfg.KickTemplate) != "" {
			continue
		}
		if !cfg.AgentServesRepo(name, repo) {
			continue
		}
		if agentCfg.Paused {
			continue
		}
		if proc, ok := agentStatuses[name]; ok && proc != nil && proc.Paused {
			continue
		}
		// An explicit pause/off cadence in the current mode means the
		// governor never kicks the agent (the status builder's offByCadence).
		if cadence := cfg.CadenceValueForMode(name, currentMode); cadence != "" && cadence.IsPaused() && !agentCfg.OnDemand {
			continue
		}
		if unscheduled, _ := agentUnscheduledInMode(cfg, name, currentMode, agentCfg.Enabled, agentCfg.OnDemand, agentCfg.UsesGovernorKick()); unscheduled {
			continue
		}
		return true
	}
	return false
}

// ownershipStatePath is Hive's local record for the your-turn decision: the
// first status refresh that saw each hive PR with needs-human, so the
// adjudicator wait survives a restart when the escalation ledger has no
// label-applied time for the PR.
var ownershipStatePath = "/data/ownership-state.json"

// ownershipEscalationLedgerPath is the escalation ledger the escalation sweep
// writes; read only.
var ownershipEscalationLedgerPath = escalation.DefaultLedgerPath

var ownershipStateMu sync.Mutex

type ownershipState struct {
	EscalationFirstSeen map[string]time.Time `json:"escalation_first_seen,omitempty"`
	// Identities is each item's last ownership identity; SeededRepos is the
	// set of repositories whose identities have been stored by a refresh
	// that had complete data for them.
	Identities  map[string]ownershipIdentity `json:"identities,omitempty"`
	SeededRepos map[string]bool              `json:"seeded_repos,omitempty"`
}

func loadOwnershipState(path string) ownershipState {
	state := ownershipState{}
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &state)
	}
	if state.EscalationFirstSeen == nil {
		state.EscalationFirstSeen = map[string]time.Time{}
	}
	return state
}

func saveOwnershipState(path string, state ownershipState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// recordEscalationFirstSeen updates the local record of when each hive
// needs-human PR was first seen, and returns the escalation time lookup: the
// ledger's label-applied time when it has one, else the first-seen time. It
// runs only in the status refresh, never in a request handler. levelFor, when
// not nil, names the ACMM level in force for a repository: a PR in a
// repository held below the adjudicator's minimum level is not recorded
// (hivecommons/hive#28677) — the adjudicator wait never runs for it, so its
// first-seen time is a clock nobody reads, and recording it would only pin a
// stale timestamp if the repository is later raised.
func recordEscalationFirstSeen(repos []FrontendRepo, now time.Time, levelFor ...func(repo string) int) func(repo string, number int) time.Time {
	var level func(repo string) int
	if len(levelFor) > 0 {
		level = levelFor[0]
	}
	ownershipStateMu.Lock()
	defer ownershipStateMu.Unlock()
	state := loadOwnershipState(ownershipStatePath)
	seen := map[string]bool{}
	complete := map[string]bool{}
	changed := false
	for _, repo := range repos {
		repoName := overviewRepoName(repo)
		if ownershipRowsComplete(repo) {
			complete[repo.Full] = true
			complete[repo.Name] = true
		}
		if level != nil && level(nonEmpty(repo.Full, repoName)) < ownershipAdjudicatorMinLevel {
			// No PR of this repository is recorded, but `complete` still
			// marks it, so a stale first-seen entry from before the repository
			// was lowered is pruned below.
			continue
		}
		for _, raw := range repo.OpenPrs {
			entry, ok := frontendPullRequest(raw)
			if !ok || prAgentRole(entry.pr) == "" || !labelSet(entry.pr.Labels)[ownershipLabelNeedsHuman] {
				continue
			}
			key := escalation.Key(nonEmpty(entry.pr.Repo, repoName), entry.pr.Number)
			seen[key] = true
			if _, ok := state.EscalationFirstSeen[key]; !ok {
				state.EscalationFirstSeen[key] = now
				changed = true
			}
		}
	}
	for key := range state.EscalationFirstSeen {
		i := strings.LastIndex(key, "#")
		if seen[key] || i < 0 || !complete[key[:i]] {
			continue
		}
		delete(state.EscalationFirstSeen, key)
		changed = true
	}
	if changed {
		if err := saveOwnershipState(ownershipStatePath, state); err != nil {
			slog.Warn("could not save ownership state", "path", ownershipStatePath, "error", err)
		}
	}
	firstSeen := state.EscalationFirstSeen
	ledger := escalation.Load(ownershipEscalationLedgerPath)
	return func(repo string, number int) time.Time {
		if at, ok := ledger.LabelAppliedAt(repo, number); ok {
			return at
		}
		return firstSeen[escalation.Key(repo, number)]
	}
}

// applyOwnershipDecisions computes the your-turn decision for every row of a
// freshly built snapshot, using the snapshot's generated time as now.
func applyOwnershipDecisions(cfg *config.Config, repos []FrontendRepo, agentStatuses map[string]*crux.Process, currentMode string, now time.Time, hub *ContributeWSHub, adjust ...func(*ownershipEnv)) {
	env := newOwnershipEnv(cfg, agentStatuses, currentMode, now, hub)
	for _, fn := range adjust {
		fn(&env)
	}
	// The ONE admission ladder's refusals, so the your-turn decision reads
	// the same classification the ready-work queue, the role-work lanes and
	// the tracker's withheld pass do: an issue the queue withholds for an
	// ask only a maintainer can answer is that maintainer's turn, not
	// scanner work (hivecommons/hive#26501). Skipped on a snapshot with no
	// actionable issue — the ladder has nothing to classify.
	if hub != nil && reposHaveActionableIssues(repos) {
		// The ownership decision asks for the refusals only; the paused map
		// (an operator hold, a settlement after a push) is the tracker's
		// caption business, so the lane claim store is not read here.
		refusals, _ := admissionWithheldRefusals(hub, repos, now, nil)
		env.issueWithheld = func(repo string, number int) string {
			if w, ok := withheldRefusalAt(refusals, repo, number); ok {
				return w.Reason
			}
			return ""
		}
	}
	env.routeLane = classify.KeywordLane
	env.loadReviewSwarm()
	if env.hiveLevel >= ownershipAdjudicatorMinLevel {
		// The record itself skips repositories held below the adjudicator's
		// minimum level (hivecommons/hive#28677): their PRs are a person's.
		env.escalatedAt = recordEscalationFirstSeen(repos, now, env.levelFor)
	}
	bandsCfg := config.DashboardIssueBandsConfig{}
	if cfg != nil {
		bandsCfg = cfg.Dashboard.IssueBands
	}
	org := ""
	if cfg != nil {
		org = cfg.Project.Org
	}
	env.operatorWaits = collectOperatorWaits(hub, org)
	decideRepoOwnership(repos, bandsCfg, env)
	recordOwnershipTransitions(repos, now)
}

// checkStuckDelegatedDecision checks if an item has a stuck delegated
// decision due to a hive capability gap (workflows permission missing,
// adoption disabled, etc.). Returns the plain-language reason and true if stuck.
func checkStuckDelegatedDecision(s *Server, repo string, number int) (string, bool) {
	actions := s.operatorActions().List(repo, number)
	for i := len(actions) - 1; i >= 0; i-- {
		if actions[i].Action != operatorActionLetHiveDecide {
			continue
		}
		// Check for stuck outcomes: no-effect (decision made but not taken effect)
		// or blocked (capability gap).
		switch actions[i].Outcome {
		case operatorActionOutcomeNoEffect:
			if actions[i].Detail != "" {
				return actions[i].Detail, true
			}
			return "delegated decision has not taken effect", true
		case operatorActionOutcomeBlocked:
			if actions[i].Detail != "" {
				return actions[i].Detail, true
			}
			return "delegated decision blocked by hive capability gap", true
		}
		// Only check the most recent let-hive-decide action
		break
	}
	return "", false
}
