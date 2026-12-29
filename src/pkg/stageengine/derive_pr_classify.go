package stageengine

import (
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/cistatus"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

type stageDetail = prstage.Detail
type stageObservation = prstage.Observation
type stageVerdict = prstage.Verdict
type ContributorLaneVerdict = prstage.ReviewVerdict

const (
	stageReasonOptionalCheckFailing        = prstage.StageReasonOptionalCheckFailing
	stageRankNone                          = prstage.RankNone
	stageRankRole                          = prstage.RankRole
	stageRankAdmission                     = prstage.RankAdmission
	stageRankOwned                         = prstage.RankOwned
	ReviewGateOutcomeAwaiting              = prstage.ReviewGateOutcomeAwaiting
	ReviewGateOutcomeChangesRequested      = prstage.ReviewGateOutcomeChangesRequested
	ReviewGateOutcomeNoBundle              = prstage.ReviewGateOutcomeNoBundle
	autoMergeReasonBehindBudgetExhausted   = prstage.AutoMergeReasonBehindBudgetExhausted
	autoMergeReasonForkNotEditable         = prstage.AutoMergeReasonForkNotEditable
	autoMergeReasonForkWorkflowUpdate      = prstage.AutoMergeReasonForkWorkflowUpdate
	autoMergeReasonHumanChangesRequested   = prstage.AutoMergeReasonHumanChangesRequested
	autoMergeReasonHumanMergePath          = prstage.AutoMergeReasonHumanMergePath
	autoMergeReasonHumanMergePathEvidence  = prstage.AutoMergeReasonHumanMergePathEvidence
	autoMergeReasonSensitivePathDecision   = prstage.AutoMergeReasonSensitivePathDecision
	autoMergeReasonSensitivePathEvidence   = prstage.AutoMergeReasonSensitivePathEvidence
	autoMergeReasonSentinelDecision        = prstage.AutoMergeReasonSentinelDecision
	autoMergeReasonAdoptersDecision        = prstage.AutoMergeReasonAdoptersDecision
	autoMergeReasonHumanMergeRequired      = prstage.AutoMergeReasonHumanMergeRequired
	autoMergeReasonIntentEvidence          = prstage.AutoMergeReasonIntentEvidence
	autoMergeReasonIntentUnauthorized      = prstage.AutoMergeReasonIntentUnauthorized
	autoMergeReasonMergeQueueRequired      = prstage.AutoMergeReasonMergeQueueRequired
	autoMergeReasonMergeRefusedMethod      = prstage.AutoMergeReasonMergeRefusedMethod
	autoMergeReasonMergeRefusedReview      = prstage.AutoMergeReasonMergeRefusedReview
	autoMergeReasonNoAppBotLogin           = prstage.AutoMergeReasonNoAppBotLogin
	autoMergeReasonReviewGatePrefix        = prstage.AutoMergeReasonReviewGatePrefix
	autoMergeReasonWorkflowPermission      = prstage.AutoMergeReasonWorkflowPermission
	contributorLaneReasonAppAuthored       = prstage.ContributorLaneReasonAppAuthored
	contributorLaneReasonAuthorAssociation = prstage.ContributorLaneReasonAuthorAssociation
	contributorLaneReasonChangesRequested  = prstage.ContributorLaneReasonChangesRequested
	contributorLaneReasonClaimAuthor       = prstage.ContributorLaneReasonClaimAuthor
	contributorLaneReasonClaimOtherHive    = prstage.ContributorLaneReasonClaimOtherHive
	contributorLaneReasonClaimTier         = prstage.ContributorLaneReasonClaimTier
	contributorLaneReasonClaimUnverified   = prstage.ContributorLaneReasonClaimUnverified
	contributorLaneReasonFilesEvidence     = prstage.ContributorLaneReasonFilesEvidence
	contributorLaneReasonNoAppBotLogin     = prstage.ContributorLaneReasonNoAppBotLogin
	contributorLaneReasonNoAuthor          = prstage.ContributorLaneReasonNoAuthor
	contributorLaneReasonNoClaim           = prstage.ContributorLaneReasonNoClaim
	contributorLaneReasonNoLinkedIssue     = prstage.ContributorLaneReasonNoLinkedIssue
	contributorLaneReasonNoReviewer        = prstage.ContributorLaneReasonNoReviewer
	contributorLaneReasonNoVerdict         = prstage.ContributorLaneReasonNoVerdict
	contributorLaneReasonReviewOff         = prstage.ContributorLaneReasonReviewOff
	contributorLaneReasonReporterTrustHold = prstage.ContributorLaneReasonReporterTrustHold
	contributorLaneReasonSentinelBlocked   = prstage.ContributorLaneReasonSentinelBlocked
	contributorLaneReasonSoaking           = prstage.ContributorLaneReasonSoaking
	contributorLaneReasonTestsRemoved      = prstage.ContributorLaneReasonTestsRemoved
	contributorLaneReasonWorkflowPath      = prstage.ContributorLaneReasonWorkflowPath
	stageLaneContributor                   = prstage.StageLaneContributor
	stageLaneSelf                          = prstage.StageLaneSelf
	trustedAuthorReasonAppAuthored         = prstage.TrustedAuthorReasonAppAuthored
	stageLaneTrusted                       = prstage.StageLaneTrusted
	stageReasonBaseBranchRed               = prstage.StageReasonBaseBranchRed
	stageReasonForkGuard                   = prstage.StageReasonForkGuard
	stageReasonSharedCIIncident            = prstage.StageReasonSharedCIIncident
	trustedBotLaneSkipReason               = prstage.TrustedBotLaneSkipReason
	promotionLaneSkipReason                = prstage.PromotionLaneSkipReason
	workflowApprovalRequiredPrefix         = prstage.WorkflowApprovalRequiredPrefix
	requiredCheckNeverReportedPrefix       = prstage.RequiredCheckNeverReportedPrefix
	requiredCheckSkippedPrefix             = prstage.RequiredCheckSkippedPrefix
	stageReasonUnauthorizedPrefix          = prstage.StageReasonUnauthorizedPrefix
)

func normalizeContributorLaneVerdict(v ContributorLaneVerdict) ContributorLaneVerdict {
	return prstage.NormalizeReviewVerdict(v)
}

// CIReasonKind classifies a commitGreenForPR reason.
type CIReasonKind int

const (
	CIReasonNone CIReasonKind = iota
	CIReasonPending
	CIReasonRed
)

// String is the stable name persisted in Record.ActivityDigest
// (/data/stage-labels.json); it must not follow the iota, or an upgrade
// that renumbers the enum would read every PR as active and reset its
// quiet clock.
func (k CIReasonKind) String() string {
	switch k {
	case CIReasonPending:
		return "pending"
	case CIReasonRed:
		return "red"
	}
	return "none"
}

func ClassifyCIReason(reason string) CIReasonKind {
	switch {
	case reason == "":
		return CIReasonNone
	case strings.HasPrefix(reason, prstage.AutoMergeReasonMergeRefusedRequiredCheck):
		// GitHub refused the enqueue for a failing required check, which
		// the lane's own CI read passed: not the lane's CI state, whatever
		// the check's name ends in ("e2e-pending" read as pending).
		return CIReasonNone
	case cistatus.ReasonIsPending(reason), reason == "ci-unverified", reason == "check-pending",
		strings.HasPrefix(reason, "required-check-pending:"), CiReasonInconclusive(reason),
		prstage.CIAwarenessReasonPending(reason), reason == StageReasonCheckCancelledRerun, reason == prstage.StageReasonCIRerunRunning:
		return CIReasonPending
	case strings.HasPrefix(reason, "required-check-failing:"), strings.HasPrefix(reason, "check-failing:"),
		strings.HasPrefix(reason, "status-"), strings.HasPrefix(reason, "check-"), reason == "check-runs",
		strings.HasPrefix(reason, stageReasonBaseBranchRed):
		return CIReasonRed
	}
	return CIReasonNone
}

// CiReasonInconclusive matches a check that finished without a verdict
// (neutral, skipped). commitGreenForPR never blocks on these, but should a
// reason ever carry one it is "not red": the PR is waiting, not failing.
func CiReasonInconclusive(reason string) bool {
	for _, c := range []string{"neutral", "skipped"} {
		if strings.HasSuffix(reason, "-"+c) {
			return true
		}
	}
	return false
}

// StageReasonVerdictRequiresHuman is StageVerdictReason for requires_human.
const StageReasonVerdictRequiresHuman = "reviewer-verdict:requires_human"

// StageReasonCheckCancelledRerun is the recorded reason for an approved,
// otherwise-ready PR whose only blocker was a required check GitHub
// concluded `cancelled` or `stale` and the hub re-ran through the Actions
// API (hivecommons/forager#145). It classifies as CI pending, so the board
// reads the PR as progressing at 060 instead of sending it to a fixer.
const StageReasonCheckCancelledRerun = "check-cancelled:rerun"

const StageReasonDecisionRequested = "contributor-lane:decision-requested"

// StageReasonDecisionAnswered is the fixing reason when a trusted human's
// `/hive decision <instruction>` answered the decision-requested /
// requires_human verdict on the head: 085 cleared because the person spoke,
// and the author agent is pushing the fix (hivecommons/hive#14679).
const StageReasonDecisionAnswered = "contributor-lane:decision-answered"

// NormalizeStageDetail normalizes the reviewer verdict and folds a decision
// answer it carries into the detail's human approver / change requester, so
// every derivation — lane tracker, startup reconcile, dashboard — reads the
// answered question the same way whichever lane noted it.
func NormalizeStageDetail(d stageDetail) stageDetail {
	if d.VerdictKnown {
		d.Verdict = normalizeContributorLaneVerdict(d.Verdict)
		if v := d.Verdict; v.DecisionAnswered && v.DecisionAnsweredBy != "" && v.DecisionAnsweredHead != "" {
			switch v.DecisionDirective {
			case prstage.DecisionDirectiveApprove:
				if d.HumanApprover == "" || d.HumanApprovalHead != v.DecisionAnsweredHead {
					d.HumanApprover, d.HumanApprovalHead = v.DecisionAnsweredBy, v.DecisionAnsweredHead
				}
			default:
				if d.HumanChangeRequester == "" || d.HumanChangeRequestHead != v.DecisionAnsweredHead {
					d.HumanChangeRequester, d.HumanChangeRequestHead = v.DecisionAnsweredBy, v.DecisionAnsweredHead
				}
			}
		}
	}
	return d
}

// DecisionAnswered reports whether a recorded human decision stands against
// head and the reviewer verdict on that head asked for one.
func DecisionAnswered(d stageDetail, head string) bool {
	d = NormalizeStageDetail(d)
	v := d.Verdict
	return d.VerdictKnown && v.DecisionAnswered && strings.TrimSpace(v.DecisionAnsweredHead) == strings.TrimSpace(head) && VerdictNeedsHuman(d)
}

// StageVerdictReason is the recorded reason when the reviewer verdict, not
// the lane's skip reason, decided the stage.
func StageVerdictReason(d stageDetail) string {
	d = NormalizeStageDetail(d)
	if d.Verdict.DecisionRequested {
		return StageReasonDecisionRequested
	}
	return "reviewer-verdict:" + strings.ToLower(strings.TrimSpace(d.Verdict.Verdict))
}

// VerdictBlocks reports whether a known reviewer verdict asks for changes.
func VerdictBlocks(d stageDetail) bool {
	d = NormalizeStageDetail(d)
	if !d.VerdictKnown || d.Verdict.Approved {
		return false
	}
	v := strings.ToLower(strings.TrimSpace(d.Verdict.Verdict))
	return v == "changes_requested" || v == "reject" || v == "rejected" || v == "request_changes"
}

// VerdictNeedsHuman reports whether a known reviewer verdict defers the PR to
// a human rather than approving or asking for changes. Only requires_human
// qualifies: it is the one such verdict hive-review can emit
// (approve / changes_requested / requires_human / reject), and the 085 reason
// documented for operators is reviewer-verdict:requires_human.
func VerdictNeedsHuman(d stageDetail) bool {
	d = NormalizeStageDetail(d)
	if !d.VerdictKnown || d.Verdict.Approved {
		return false
	}
	if d.Verdict.DecisionRequested {
		return true
	}
	return strings.ToLower(strings.TrimSpace(d.Verdict.Verdict)) == "requires_human"
}

func TrustedHumanApprovedRequiresHuman(d stageDetail, head string) bool {
	return VerdictNeedsHuman(d) && TrustedHumanApprovedHead(d, head)
}

// TrustedHumanApprovedHead reports whether a trusted human's approval stands
// against head whatever the swarm's verdict on that head says: an APPROVED
// review on the head, or a `/hive decision approve` recorded for it, folded
// into Detail.HumanApprover / HumanApprovalHead. Such an approval releases a
// requires_human question (TrustedHumanApprovedRequiresHuman) and, since
// hivecommons/hive#22430, the swarm's reject / changes_requested on the same
// head too: the person read the objection and accepted the head, so the PR
// follows the merge path (the maintainer decision on #22430, option A). A
// newer head drops the override.
func TrustedHumanApprovedHead(d stageDetail, head string) bool {
	d = NormalizeStageDetail(d)
	return strings.TrimSpace(d.HumanApprover) != "" && strings.TrimSpace(d.HumanApprovalHead) != "" && strings.TrimSpace(d.HumanApprovalHead) == strings.TrimSpace(head)
}

// verdictBlocksHead is VerdictBlocks for o's head once a trusted human's
// approval of that head is honoured (TrustedHumanApprovedHead): the approval
// overrides the blocking verdict, so the head reads as cleared toward the
// merge path instead of parking in fixing (hivecommons/hive#22430).
func verdictBlocksHead(o stageObservation) bool {
	return VerdictBlocks(o.Detail) && !TrustedHumanApprovedHead(o.Detail, o.HeadSHA)
}

// headReviewApproved reports whether o's head reads as review-approved: the
// swarm approved it, or a trusted human's approval stands on a head the
// swarm rejected or asked changes of and overrides that verdict there
// (hivecommons/hive#22430). A requires_human question a person answered is
// not this: its stage contract stays the one the goldens record.
func headReviewApproved(o stageObservation) bool {
	if o.Detail.VerdictKnown && o.Detail.Verdict.Approved && !VerdictBlocks(o.Detail) {
		return true
	}
	return VerdictBlocks(o.Detail) && TrustedHumanApprovedHead(o.Detail, o.HeadSHA)
}

// TrustedHumanChangeRequested reports whether a trusted human's change
// request — a CHANGES_REQUESTED review or a `/hive decision <text>` given
// at 085 — stands against head. It answers the swarm's requires_human /
// decision-requested verdict on that head: the person has spoken, so the
// PR belongs in fixing with the instruction, not parked on the question
// it already answered (hivecommons/hive#14679, seen on #14628).
func TrustedHumanChangeRequested(d stageDetail, head string) bool {
	d = NormalizeStageDetail(d)
	return strings.TrimSpace(d.HumanChangeRequester) != "" && strings.TrimSpace(d.HumanChangeRequestHead) != "" && strings.TrimSpace(d.HumanChangeRequestHead) == strings.TrimSpace(head)
}

// HumanChangeRequestStage is the fixing opinion a standing human change
// request on the head carries: owned rank, reason human-changes-requested,
// whatever the reviewer verdict on that head says.
func HumanChangeRequestStage(o stageObservation) (stageVerdict, bool) {
	d := NormalizeStageDetail(o.Detail)
	if !TrustedHumanChangeRequested(d, o.HeadSHA) {
		return stageVerdict{}, false
	}
	reason := autoMergeReasonHumanChangesRequested
	if DecisionAnswered(d, o.HeadSHA) && d.Verdict.DecisionDirective != prstage.DecisionDirectiveApprove {
		reason = StageReasonDecisionAnswered
	}
	return stageVerdict{Stage: FixingStage(o), Rank: stageRankOwned, Reason: reason}, true
}

func WithHumanApprovalReason(v stageVerdict, reason string) stageVerdict {
	if reason != "" && v.Rank != stageRankNone && !v.Terminal && v.Reason == "" {
		v.Reason = reason
	}
	return v
}

func StageHumanApprovalReason(d stageDetail, head string) string {
	if !TrustedHumanApprovedRequiresHuman(d, head) {
		return ""
	}
	return StageReasonVerdictRequiresHuman + ":human-approved@" + strings.TrimSpace(d.HumanApprover)
}

// stageHandoffReasons are reasons that mean "not this lane's PR".
var stageHandoffReasons = map[string]bool{
	"not-app-authored": true, trustedBotLaneSkipReason: true, promotionLaneSkipReason: true,
	trustedAuthorReasonAppAuthored: true, prstage.TrustedAuthorReasonLeftToContributor: true, contributorLaneReasonAppAuthored: true, contributorLaneReasonNoAuthor: true, "missing-head-sha": true,
	"fetch-pr": true, "fetch-pr-recheck": true, prstage.StageReasonWorkflowModel: true,
	// A merge to the destination was in flight, so the lane did not look at
	// the PR. Read as an owned base-refresh stage it overwrote the stage the
	// other sweep wrote one pass earlier, every pass
	// (projectbluefin/utah-packages#869 080↔085, #873 080↔090).
	prstage.StageReasonBaseRefreshMergeGuard: true,
}

// stageAdmissionReasons are reasons that mean "this lane cannot vouch for
// the author": the trusted-author lane's role check and the contributor
// lane's registry/claim admission. They yield a WEAK opinion
// (stageRankRole / stageRankAdmission): another lane that admits the author
// owns the stage. The opinion is normally a 090 candidate, which is dropped
// altogether when the resolved tier is trusted (hivecommons/hive#12403 was
// flipped to 090 by the trusted-author lane's role check whenever the
// contributor lane — which admitted the author from the registry — had no
// classified opinion). When the reviewer verdict for the head is already
// requires_human the weak opinion is 085 instead, and that one is kept
// whatever the tier: a person owes a decision, not a merge click
// (hivecommons/hive#13115).
var stageAdmissionReasons = map[string]int{
	"untrusted-author-role":      stageRankRole,
	contributorLaneReasonNoClaim: stageRankAdmission, contributorLaneReasonClaimAuthor: stageRankAdmission,
	contributorLaneReasonClaimOtherHive: stageRankAdmission, contributorLaneReasonNoLinkedIssue: stageRankAdmission,
	contributorLaneReasonClaimTier: stageRankAdmission, contributorLaneReasonClaimUnverified: stageRankAdmission,
	contributorLaneReasonAuthorAssociation: stageRankAdmission,
}

// stageNeedsHumanReasons are reasons that mean the hive will not merge this
// PR unattended whoever the author is: a person owes a DECISION (stage
// 085), not merely a merge click.
var stageNeedsHumanReasons = map[string]bool{
	contributorLaneReasonWorkflowPath: true, contributorLaneReasonTestsRemoved: true,
	contributorLaneReasonNoReviewer: true, contributorLaneReasonReviewOff: true,
	contributorLaneReasonReporterTrustHold: true,
	contributorLaneReasonNoAppBotLogin:     true, contributorLaneReasonFilesEvidence: true,
	autoMergeReasonHumanMergePath: true, autoMergeReasonHumanMergePathEvidence: true,
	// A credential, keystore, auth or secret path, or a sentinel alert,
	// waits for a person's decision on the head (auto_merge.decision_gate).
	autoMergeReasonSensitivePathDecision: true, autoMergeReasonSensitivePathEvidence: true,
	autoMergeReasonSentinelDecision: true, autoMergeReasonAdoptersDecision: true,
	autoMergeReasonIntentUnauthorized: true, autoMergeReasonIntentEvidence: true,
	autoMergeReasonWorkflowPermission: true, autoMergeReasonForkWorkflowUpdate: true,
	// GitHub shows an older commit than the branch has. No retry cures it:
	// a person closes and reopens the pull request.
	prstage.AutoMergeReasonHeadOutOfSync: true,
	"approval-desk-withheld":             true, "author-permission-missing": true, "fork-non-member": true,
	"label:needs-human": true, "exempt-label": true,
	autoMergeReasonNoAppBotLogin: true, "self-authorization-hold-released": true,
	// GitHub refused the merge for a reason no retry cures: branch
	// protection wants a person's approving review, or the repository has
	// the chosen merge method switched off. The merge is not imminent, and
	// a person has to act (approve, change the setting, or merge by hand).
	autoMergeReasonMergeRefusedReview: true, autoMergeReasonMergeRefusedMethod: true,
	// The native queue's merge method would squash away a mixed-authorship
	// PR's signed commits: the same decision as a disabled merge method. It
	// is matched here, before the native-merge-queue prefix keeps the rest
	// at 100.
	prstage.AutoMergeReasonNativeQueueMethod: true,
	// The merge queue failed the same head on the same base tip again and
	// the hive retries it only on a slow backoff: a person looks at the
	// failing merge-group check meanwhile. Also matched before the prefix.
	prstage.AutoMergeReasonNativeQueueRejectedRepeatedly: true,
	// GitHub requires every review conversation resolved, and a thread the
	// hive may not resolve itself is still open: a person's call.
	prstage.AutoMergeReasonUnresolvedReviewThreads: true,
	// The engine's last-word merge gate refuses a PR stacked on another
	// author's PR branch on every pass (automerge_person_pr_base.go). No
	// retry cures it: a person merges it by hand, retargets it, or labels
	// the base PR merge-method/merge.
	"person-pr-base": true,
}

// stageHeldGateReasons are the lane reasons that are gates, not stages
// (owner rule, hivecommons/hive#17327): an open sentinel alert or a
// hold-class label stops the merge for as long as it stands, but says
// nothing about how far the head has come. The stage is the head's real
// progress — CI running or red, a reviewer's question, or 090 once the
// head is green and reviewed — and the gate rides it as a pill; the
// Merge queue column reads "held", never "queued", because the lane
// refuses the merge on the label itself (automerge_sweep_trusted,
// automerge_contributor_lane), not on the stage number.
//
// `blocked` (label:blocked) is the same kind of gate: the PR waits on the
// pull requests its Depends-on lines name, or on a person's own reason,
// and its stage is still the head's progress.
var stageHeldGateReasons = map[string]bool{
	"held": true, "label:hold": true, "label:blocked": true, "sentinel": true, contributorLaneReasonSentinelBlocked: true,
}

// stageMergeQueueReasons are reasons reached only after every gate passed,
// soak included: the merge is imminent or waiting on GitHub. The soaking
// reason itself is 095 pre-merge-soak (ClassifyStage). The one exception is
// behind-update-budget-exhausted, which a lane can answer before its gates
// ran: ClassifyStage consults the head's facts first (BehindBudgetNotReadyStage).
var stageMergeQueueReasons = map[string]bool{
	"head-changed-since-eval": true, "merge-failed": true, "merge-not-applied": true,
	"required-checks-expected": true, "behind": true, "updated-branch": true, "update-branch": true,
	autoMergeReasonBehindBudgetExhausted: true, autoMergeReasonMergeQueueRequired: true,
	// The hive resolved its own threads after a conversation refusal, or
	// is retrying one nothing explained; the same head merges or enqueues
	// on a later pass.
	prstage.AutoMergeReasonReviewThreadsResolved: true, prstage.AutoMergeReasonReviewThreadsPending: true,
}

// MergeQueueReason reports whether a lane reason means the head is at the
// merge queue (100): the merge was attempted or is waiting on the queue, a
// branch update, or a release hold — the head itself is ready.
func MergeQueueReason(reason string) bool {
	return stageMergeQueueReasons[reason] || strings.HasPrefix(reason, prstage.AutoMergeReasonNativeQueuePrefix) || strings.HasPrefix(reason, prstage.AutoMergeReasonTrainPRPrefix) || strings.HasPrefix(reason, "release-hold")
}

// stageFixingReasons are reasons an agent (or the author) must fix the head.
var stageFixingReasons = map[string]bool{
	"changes-requested": true, autoMergeReasonHumanChangesRequested: true, StageReasonDecisionAnswered: true, contributorLaneReasonChangesRequested: true, stagelabels.LaneReasonChangesRequested: true, "conflicting": true, "not-mergeable": true,
	"label:needs-rebase": true, autoMergeReasonForkNotEditable: true,
	prstage.ContributorLaneReasonNoDCO: true,
}

// FixingStage is the rework stage for the lane: a hive agent reworks its
// own (self-authored lane) PR at 070, while a contributor's PR (trusted-
// author or contributor lane) is handed back to its author with the
// diagnosis — 072 for a clanker, 071 for a human. Before the author kind
// is known (ResolveStage runs on raw observations) a non-self PR reads as
// 071; the apply pass re-derives once stageAuthorKind has run.
func FixingStage(o stageObservation) stagelabels.Stage {
	return stagelabels.FixingStageFor(o.Lane == stageLaneSelf, o.AuthorKind)
}

// conflictingHeadReasons are the lane reasons that say a head does not merge
// cleanly with its base: the conflict vocabulary the stage reasons, the
// rework lanes (reworkReasonsConflicting) and the human route
// (automerge's humanConflictReasons) all share. Exact tokens only — a reason
// that merely contains "conflict" is not evidence the head is dirty.
var conflictingHeadReasons = map[string]bool{
	stagelabels.LaneReasonConflicting: true,
	"not-mergeable":                   true,
	"label:needs-rebase":              true,
}

// ConflictingHead reports an observation whose head conflicts with its base
// branch: the lane's own reason says so, the reason a route left behind says
// so, or the PR wears prow's needs-rebase label. It is the one defect the
// pending decision must not withhold: a conflicting head cannot merge
// whatever the person decides, so the rebase is owed now and the decision
// only gates the merge (hivecommons/hive#26482). Both the stage reason and
// the lane reason are read: by the time the route ran, Reason may carry the
// reviewer verdict's decision token while LaneReason still holds the lane's
// conflict finding.
func ConflictingHead(o stageObservation) bool {
	return conflictingHeadReasons[strings.ToLower(strings.TrimSpace(o.Reason))] ||
		conflictingHeadReasons[strings.ToLower(strings.TrimSpace(o.LaneReason))] ||
		HasLabelFold(o.Labels, "needs-rebase")
}

// forkWorkflowUpdateToAuthor reports whether the 085 park ClassifyStage
// gives a fork-workflow-update head goes back to the PR's author instead.
// GitHub refused the App's update-branch on a fork head because the base
// changed .github/workflows/ files, and the App is not installed on the
// fork; the author's own push to that branch is not refused. Only an agent
// (clanker) author has a relay the contributor nudge can reach: on
// projectbluefin/utah-packages#1294 the relay merged the base into its fork
// branch and the PR recovered with no person, while #1296 and #1298 sat at
// 085 with nothing sent to their authors.
//
// It is deliberately narrow: the one case where the branch update is all
// that is owed. The head's verdict is known and approves it (or a trusted
// person approved a requires_human on this head), nothing on the head is
// red or guarded, the pass read the head's checks green (pass.HeadChecksGreen:
// known, some reported, none red, pending or missing, DCO not failing), and
// nothing else shows a person something: no sentinel alert, hold-class
// label, needs-human, posted decision question or change request. A kind
// known only from the contributor registry does not count, since a failed
// read would flip the PR. A pass that lost the verdict keeps a 072 the same
// head already has (forkWorkflowUpdateHeldAtAuthor). Every other head keeps
// today's 085 hand-off, which the human route then places by the head's
// evidence (an unknown verdict on a head not yet at 072, pending or
// changes_requested, a red check, a fork guard).
func forkWorkflowUpdateToAuthor(o stageObservation, pass *PRPassFacts) bool {
	if o.Reason != autoMergeReasonForkWorkflowUpdate || o.AuthorKind != authorkind.Clanker || o.Lane == stageLaneSelf || o.Merged {
		return false
	}
	if pass == nil || !pass.HeadChecksGreen || pass.SentinelAlert || pass.AuthorKindByRegistry {
		return false
	}
	if len(o.ForkGuardChecks) > 0 || o.Detail.RedCheck(o.HeadSHA) != "" {
		return false
	}
	if len(stagelabels.Holds(o.Labels)) > 0 || HasLabelFold(o.Labels, NeedsHumanLabel) {
		return false
	}
	d := NormalizeStageDetail(o.Detail)
	if TrustedHumanChangeRequested(d, o.HeadSHA) {
		return false
	}
	if !d.VerdictKnown {
		return forkWorkflowUpdateHeldAtAuthor(o, pass)
	}
	if d.Verdict.DecisionRequested {
		return false
	}
	return (d.Verdict.Approved && !VerdictBlocks(d)) || TrustedHumanApprovedRequiresHuman(d, o.HeadSHA)
}

// forkWorkflowUpdateHeldAtAuthor reports whether a pass that lost the
// head's verdict (a split drain: the lane noted it, another driver drained
// the note) keeps the agent's 072. Only the verdict is missing, and the
// record says this very head was already sent back for the update: the
// stage the pass started from is 072 under fork-workflow-update, and the
// owed clock is set for this head. Such a PR never reached 072 before the
// agent route existed, so keeping 072 costs nothing, while the hand-off
// would flip the label 072, 085, 072 on the next full pass. A new head,
// or any other input that says no, takes the hand-off as before.
func forkWorkflowUpdateHeldAtAuthor(o stageObservation, pass *PRPassFacts) bool {
	if pass == nil || pass.Prior == nil {
		return false
	}
	head := strings.TrimSpace(o.HeadSHA)
	p := pass.Prior
	return head != "" && p.Stage == stagelabels.ReturnedToContributor && p.Reason == autoMergeReasonForkWorkflowUpdate && p.AuthorUpdateOwedHead == head
}

// SplitByAuthorKind applies the author kind to an opinion ResolveStage
// formed before it was known (the lanes record no kind; stageAuthorKind
// runs after). An author-blocked 07x opinion takes the kind's repair stage
// (070 / 071 / 072). A fork-workflow-update 085 park whose branch update is
// all an agent author owes (forkWorkflowUpdateToAuthor) goes to its fixing
// stage (072) under that reason; pass (nil reads as empty) carries what the
// pass read beside the kind. A contributor's draft has no stage until the
// takeover clock runs out on it (pass.DraftTakeover); then it reads 072, where
// the adoption acts. Every other opinion is returned unchanged.
func SplitByAuthorKind(verdict stageVerdict, obs stageObservation, pass *PRPassFacts) stageVerdict {
	if verdict.Stage == stagelabels.NeedsAuthor || verdict.Stage == stagelabels.ReturnedToContributor {
		verdict.Stage = FixingStage(obs)
		return verdict
	}
	if !verdict.Terminal && verdict.Stage == stagelabels.None && obs.Reason == "draft" && pass != nil && pass.DraftTakeover {
		return stageVerdict{Stage: stagelabels.ReturnedToContributor, Rank: stageRankOwned, Reason: stagelabels.LaneReasonDraftIdle}
	}
	if verdict.Terminal || verdict.Stage != stagelabels.NeedsDecision || verdict.Reason != "" || !forkWorkflowUpdateToAuthor(obs, pass) {
		return verdict
	}
	return stageVerdict{Stage: FixingStage(obs), Rank: stageRankOwned, Reason: autoMergeReasonForkWorkflowUpdate}
}

// AuthorUpdateOwed reports whether the resolved opinion is
// SplitByAuthorKind's 072 for an agent's fork-workflow-update: the branch
// update the App could not push is the author's to push. The 072 of any
// other path (a needs-rebase label, a change request) carries another or no
// reason and is not this.
func AuthorUpdateOwed(verdict stageVerdict) bool {
	return !verdict.Terminal && verdict.Stage == stagelabels.ReturnedToContributor && verdict.Reason == autoMergeReasonForkWorkflowUpdate
}

// AuthorUpdateLapsedStage is the opinion once the branch update an agent
// author owed (AuthorUpdateOwed) went unpushed for the 072 dwell spent at
// 072 on the same head: the 085 hand-off a fork-workflow-update has on any
// other PR. The human route places it by the head's evidence, as it does
// that hand-off (usually 085 with the entry comment naming the update).
func AuthorUpdateLapsedStage() stageVerdict {
	return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true}
}

// authorRedCheck names the red non-required check on the head that sends
// the PR to its author's repair stage, or "" when none does. A person's or
// a contributor's PR goes back with the check named (hivecommons/hive#12538):
// its author sees the red rollup and may fix it. The hive's own PR does
// not: the check is outside the base branch's resolved required set (the CI
// gate records RedChecks only when it read that set), the lane merges past
// it, and the hive's fixer has nothing it must repair, so 070 only parked
// the PR as fix-stalled on the owner while its review or merge was due
// (hivecommons/hive#23223, Danathar/akmods#394: an advisory mutation run
// that timed out). The head takes the stage the rest of its evidence gives.
func authorRedCheck(o stageObservation) string {
	if FixingStage(o) == stagelabels.Fixing {
		return ""
	}
	return o.Detail.RedCheck(o.HeadSHA)
}

// oneRuleLiftedParkStage derives the two heads the one decision rule does not
// park on a person, under decisions.one_rule.mode: enforce
// (hivecommons/hive#27747). A linked issue's open decision is asked on the
// issue, so the PR waits like a deferred one (050, or 060 once approved) with
// the issue named in the reason; a linked issue's hold stays a person's. A
// head the merge queue keeps rejecting is CI-red work. Neither stage lets a
// lane merge: the linked-issue gate and the queue rejection mark still refuse.
func oneRuleLiftedParkStage(o stageObservation) (stageVerdict, bool) {
	if !o.OneRuleEnforced {
		return stageVerdict{}, false
	}
	if o.Reason == prstage.AutoMergeReasonNativeQueueRejectedRepeatedly {
		return stageVerdict{Stage: FixingStage(o), Rank: stageRankOwned, Reason: o.Reason}, true
	}
	if kind, _, _, ok := prstage.ParseLinkedIssueReason(o.Reason); !ok || kind != prstage.LinkedIssueReasonNeedsDecisionPrefix {
		return stageVerdict{}, false
	}
	// The PR's own evidence still comes first: the issue's question does not
	// answer the reviewer's, nor release a hold on the PR.
	if verdictBlocksHead(o) {
		return stageVerdict{Stage: FixingStage(o), Rank: stageRankOwned, Reason: StageVerdictReason(o.Detail)}, true
	}
	if v, ok := RequiresHumanStage(o, stageRankOwned); ok {
		return v, true
	}
	if d := o.Detail; d.VerdictKnown && d.Verdict.DecisionRequested && (strings.TrimSpace(d.HumanApprover) == "" || strings.TrimSpace(d.HumanApprovalHead) != strings.TrimSpace(o.HeadSHA)) {
		return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true, Reason: StageVerdictReason(d)}, true
	}
	if o.Detail.SentinelAlert || len(stagelabels.Holds(o.Labels)) > 0 {
		return stageVerdict{}, false
	}
	if v, ok := ForkGuardStage(o); ok {
		return v, true
	}
	if name := authorRedCheck(o); name != "" {
		return stageVerdict{Stage: FixingStage(o), Rank: stageRankOwned, Reason: stageReasonOptionalCheckFailing + name}, true
	}
	stage := stagelabels.ReviewPending
	if headReviewApproved(o) || StageHumanApprovalReason(o.Detail, o.HeadSHA) != "" {
		stage = stagelabels.Reviewed
	}
	return stageVerdict{Stage: stage, Rank: stageRankOwned, Reason: o.Reason}, true
}

// ClassifyStage maps one lane observation to a stage opinion. Reason
// strings are the lane constants; see the maps above for the groups.
func ClassifyStage(o stageObservation) stageVerdict {
	o.Detail = NormalizeStageDetail(o.Detail)
	reason := o.Reason
	fixing := FixingStage(o)
	humanApprovalReason := StageHumanApprovalReason(o.Detail, o.HeadSHA)
	if o.Merged && reason == "" {
		return stageVerdict{Terminal: true, Rank: stageRankOwned}
	}
	if strings.HasPrefix(reason, prstage.FiledForHelpReasonPrefix) {
		return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true, Reason: reason}
	}
	if reason != "closed" && reason != "gone" && reason != "label-removed" && HasLabelFold(o.Labels, prstage.SupersessionPendingLabel) && HasLabelFold(o.Labels, NeedsHumanLabel) && !HasLabelFold(o.Labels, "hive/keep-open") {
		return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true, Reason: prstage.ReasonSupersessionPending}
	}
	if reason == prstage.StageReasonBaseRefreshMergeGuard {
		// The lane could not take the destination-merge lock, so it never
		// looked at the PR. Lanes return that refusal with its error; read
		// through the errored branch below, an approved head became a weak
		// 080 that replaced a standing 085 on the same red head and seated
		// it at a merge train's front (projectbluefin/utah-packages#917).
		return stageVerdict{}
	}
	if reason == prstage.StageReasonMergeableUnknown {
		// GitHub had not computed the merge yet, so the lane stopped before
		// admission, review or CI: no opinion, and the stage stands. Read
		// as an approved head with nothing left for its author it was a
		// weak 080 that replaced a standing 090 (no linked issue), 072
		// (conflict) or 095 on an unchanged head for one pass
		// (projectbluefin/utah-packages#1222).
		return stageVerdict{}
	}
	if v, ok := HeldWorkflowRunsStage(o); ok {
		return v
	}
	if o.Err {
		// The lane tripped before deciding. If every author-side gate is
		// already satisfied the PR is waiting on the hive, not the author.
		if v, ok := SharedCIDeferredStage(o); ok {
			return v
		}
		if v, ok := BaseBranchRedStage(o); ok {
			return v
		}
		if v, ok := ForkGuardStage(o); ok {
			return v
		}
		if name := authorRedCheck(o); name != "" {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned, Reason: stageReasonOptionalCheckFailing + name}
		}
		if AuthorSideDone(o) {
			return stageVerdict{Stage: stagelabels.AwaitingMergeAdmission, Rank: stageRankRole}
		}
		return stageVerdict{}
	}
	switch reason {
	case "closed", "gone", "label-removed":
		return stageVerdict{Terminal: true, Rank: stageRankOwned}
	case "draft":
		// Not in the pipeline yet: no stage, but clear a stale one.
		return stageVerdict{Stage: stagelabels.None, Rank: stageRankOwned}
	}
	if stageHandoffReasons[reason] {
		return stageVerdict{}
	}
	if strings.HasPrefix(reason, "base-refresh:") {
		// Preparation/queued is not ready-to-merge or a merge train seat.
		return stageVerdict{Stage: stagelabels.ReviewPending, Rank: stageRankOwned, Reason: reason}
	}
	if train, ok := prstage.ParseMergeTrain(reason); ok {
		// The merge train parked this PR behind an overlapping front
		// (hivecommons/hive#15117): a hive-side wait at the merge gate,
		// never a human stage — unless the train gave up rebasing it.
		if train.State == prstage.MergeTrainStateRebaseExhausted {
			return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true}
		}
		if train.State == prstage.MergeTrainStateClaimConflict {
			// Another lane's open PR claims the same issue and nobody has
			// decided which lands (hivecommons/hive#15810): a person's
			// call, so 085 — not a turn in the queue.
			return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true}
		}
		if train.State == prstage.MergeTrainStateDuplicateOf {
			// Two open PRs fix one issue and the queue kept the other
			// (hivecommons/hive#15469): this one goes back to its author
			// — 072 for a relay contributor, 071 for a person, 070 for
			// the App's own — as superseded, never "waiting its turn".
			return stageVerdict{Stage: fixing, Rank: stageRankOwned}
		}
		// Items that have not passed the review or CI is not green should
		// not be (a) ready for merge, (b) in a merge train
		// (hivecommons/hive#15825): the train seats only heads the lane
		// found green and reviewed, and a seat never outranks what this
		// head's own evidence says.
		if verdictBlocksHead(o) {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned, Reason: StageVerdictReason(o.Detail)}
		}
		if name := authorRedCheck(o); name != "" {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned, Reason: stageReasonOptionalCheckFailing + name}
		}
		if train.State == prstage.MergeTrainStateRebasing {
			// The hive is rebasing it: the head it pushes has no CI and no
			// verdicts yet, so it is being fixed (070), not merge-queued.
			return stageVerdict{Stage: stagelabels.Fixing, Rank: stageRankOwned}
		}
		return WithHumanApprovalReason(stageVerdict{Stage: stagelabels.AwaitingMergeAdmission, Rank: stageRankOwned}, humanApprovalReason)
	}
	if rank := stageAdmissionReasons[reason]; rank != stageRankNone {
		if HasLabelFold(o.Labels, "needs-rebase") {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned}
		}
		if v, ok := HumanChangeRequestStage(o); ok {
			return v
		}
		if v, ok := RequiresHumanStage(o, rank); ok {
			// The reviewer already asked for a person: a 090 candidate would
			// be dropped for the non-approve verdict and fall to 050, where
			// the quiet dwell stalls it (hivecommons/hive#13115). The opinion
			// stays as weak as the admission reason that carries it, so a
			// lane that evaluated the head (conflict, red check) still owns.
			return v
		}
		// Trust is the only thing this lane holds against the PR: a 090
		// candidate, refined by ApplyStageLabels against the head's evidence.
		return WithHumanApprovalReason(stageVerdict{Stage: stagelabels.ReadyForHumanMerge, Rank: rank, Human: true}, humanApprovalReason)
	}
	if strings.HasPrefix(reason, workflowApprovalRequiredPrefix) {
		return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true}
	}
	if strings.HasPrefix(reason, requiredCheckNeverReportedPrefix) {
		// The configured required check does not exist on this repo and no
		// other check vouches for the head: the human gate names the check
		// instead of a bare "needs a person".
		return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true}
	}
	if strings.HasPrefix(reason, requiredCheckSkippedPrefix) {
		// The job that produces a required check was skipped on this head,
		// so the check never reports: polling, a re-run or a label cannot
		// move it, and the PR waits on a person (hivecommons/hive#22898).
		return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true}
	}
	if strings.HasPrefix(reason, stageReasonUnauthorizedPrefix) {
		// The App lacks the permission the next step needs; only a person
		// can take it (hivecommons/hive#14589). The reason keeps the step.
		return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true}
	}
	if reason == autoMergeReasonHumanMergeRequired {
		// A breaking-change title or a needs-owner-merge label
		// (hivecommons/hive#15442): no decision is owed, only the owner's
		// merge click, so the PR parks at 090 with the manual-merge rule
		// once the head is green. Owned, so the trusted tier cannot drop it
		// (ResolveStage keeps only owned 090 opinions for trusted authors).
		if HasLabelFold(o.Labels, "needs-rebase") {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned}
		}
		if v, ok := HumanChangeRequestStage(o); ok {
			return v
		}
		return WithHumanApprovalReason(stageVerdict{Stage: stagelabels.ReadyForHumanMerge, Rank: stageRankOwned, Human: true}, humanApprovalReason)
	}
	if stageHeldGateReasons[reason] {
		if HasLabelFold(o.Labels, "needs-rebase") {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned}
		}
		if v, ok := HumanChangeRequestStage(o); ok {
			// A trusted maintainer answered the gate on this head and asked
			// for changes: the author acts next (hivecommons/hive#15159).
			return v
		}
		if v, ok := RequiresHumanStage(o, stageRankOwned); ok {
			return v
		}
		if verdictBlocksHead(o) {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned, Reason: StageVerdictReason(o.Detail)}
		}
		if name := authorRedCheck(o); name != "" {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned, Reason: stageReasonOptionalCheckFailing + name}
		}
		// A 090 candidate: passDecision refines it through RouteHuman
		// against the head's evidence (pending CI → 060, no verdict → 050)
		// and rides the gate on the result as a pill, never as the stage.
		return WithHumanApprovalReason(stageVerdict{Stage: stagelabels.ReadyForHumanMerge, Rank: stageRankOwned, Human: true}, humanApprovalReason)
	}
	if reason == "repo-auto-merge-disabled" {
		// Auto-merge is off for the repo (hivecommons/hive#17565): nothing
		// will merge the head, so its stage comes from the head's own
		// evidence and is never 080, 095 or 100. Approved and green parks
		// at 090 under the lane reason, the "auto-merge off" human merge.
		if HasLabelFold(o.Labels, "needs-rebase") {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned}
		}
		if v, ok := HumanChangeRequestStage(o); ok {
			return v
		}
		if verdictBlocksHead(o) {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned, Reason: StageVerdictReason(o.Detail)}
		}
		if v, ok := RequiresHumanStage(o, stageRankOwned); ok {
			return v
		}
		if d := o.Detail; d.VerdictKnown && d.Verdict.DecisionRequested && (strings.TrimSpace(d.HumanApprover) == "" || strings.TrimSpace(d.HumanApprovalHead) != strings.TrimSpace(o.HeadSHA)) {
			// An approve verdict that still asks a question is not ready
			// for a merge click: the person owes the decision first.
			return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true, Reason: StageVerdictReason(d)}
		}
		if v, ok := SharedCIDeferredStage(o); ok {
			return v
		}
		if v, ok := BaseBranchRedStage(o); ok {
			return v
		}
		if v, ok := ForkGuardStage(o); ok {
			return v
		}
		if name := authorRedCheck(o); name != "" {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned, Reason: stageReasonOptionalCheckFailing + name}
		}
		if o.Detail.SentinelAlert || len(stagelabels.Holds(o.Labels)) > 0 {
			return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true}
		}
		// The trusted-bot lane rewrites a blocking verdict to "advisory"
		// (auto_merge.trusted_bot_skip_review): the review is done and no
		// one will push for it, so the head is not waiting for a verdict.
		advisory := o.Detail.VerdictKnown && strings.EqualFold(strings.TrimSpace(o.Detail.Verdict.Verdict), "advisory")
		if !AuthorSideDone(o) && !advisory && humanApprovalReason == "" {
			return stageVerdict{Stage: stagelabels.ReviewPending, Rank: stageRankOwned}
		}
		return WithHumanApprovalReason(stageVerdict{Stage: stagelabels.ReadyForHumanMerge, Rank: stageRankOwned, Human: true}, humanApprovalReason)
	}
	// An open issue the PR closes is held or parked on a person:
	// removing the issue's label releases the PR on the next sweep. A
	// change request left on an older commit waits on its reviewer's
	// re-review, never on the author who pushed past it. An enqueue GitHub
	// refused for a required check that failed on the head waits on a
	// person too: the App cannot re-run the check, so a person re-runs it
	// or pushes a fix.
	// An empty PR the hive did not open: the lanes skip it on every pass
	// (automerge_empty_diff.go) and the hive closes only its own, so a
	// person closes it or gives direction.
	emptyDiffNotOurs := reason == "empty-diff" && o.Lane != stageLaneSelf
	_, reReview := prstage.ParseReReviewRequested(reason)
	_, checkRefused := prstage.ParseMergeRefusedRequiredCheck(reason)
	if _, _, _, linked := prstage.ParseLinkedIssueReason(reason); linked || reReview || checkRefused ||
		strings.HasPrefix(reason, "excluded-label:") || strings.HasPrefix(reason, prstage.MergeHoldReasonPrefix) || stageNeedsHumanReasons[reason] || emptyDiffNotOurs {
		if HasLabelFold(o.Labels, "needs-rebase") {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned}
		}
		if v, ok := HumanChangeRequestStage(o); ok {
			// The "needs a human" the lane parked on — a sentinel alert, a
			// workflow-path fence, a hold — is answered for this head: a
			// trusted maintainer reviewed it and asked for changes, so the
			// author acts next. Without this the sentinel-blocked
			// contributor lane re-derived 085 over the owner's 072 every
			// sweep (hivecommons/hive#15159); a new head re-asks.
			return v
		}
		if v, ok := oneRuleLiftedParkStage(o); ok {
			return v
		}
		return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true}
	}
	if v, ok := HumanChangeRequestStage(o); ok {
		// The person answered the question on this head: fixing with the
		// instruction, ahead of the decision-requested verdict below.
		return v
	}
	if o.Detail.VerdictKnown && o.Detail.Verdict.DecisionRequested {
		// A posted decision question outranks mergeability: no fixer is kicked
		// for a decision-requested head, and red CI is moot if the answer is
		// to close it (hivecommons/hive#14607). A conflict is the exception
		// (hivecommons/hive#26482): the head cannot merge whatever the person
		// decides, so the rebase is owed now — the question still gates the
		// merge through the lanes' review gate — and the PR returns to 085
		// once a clean head asks again. Skipping the park is not enough: a
		// conflict spelled only by the label (the lane's own reason still
		// says check-pending) would fall through to the requires-human
		// branch below and park at 085 anyway, so the fixing stage is
		// returned here.
		if ConflictingHead(o) {
			return stageVerdict{Stage: fixing, Rank: stageRankOwned}
		}
		if v, ok := RequiresHumanStage(o, stageRankOwned); ok {
			return v
		}
	}
	// A closing keyword that would close the wrong thing on merge
	// (closing-contradiction:#N, closing-keyword-targets-pr:#N) is the
	// author's to reword, like any other fixing reason (hivecommons/hive#15025).
	_, _, closingLink := prstage.ParseClosingLinkReason(reason)
	if stageFixingReasons[reason] || closingLink || strings.HasPrefix(reason, "label:") && strings.Contains(reason, "rebase") {
		return stageVerdict{Stage: fixing, Rank: stageRankOwned}
	}
	if verdictBlocksHead(o) {
		// The swarm asked for changes at this head; the lane's own reason
		// (CI pending, no-verdict, …) is not what the author has to act on.
		return stageVerdict{Stage: fixing, Rank: stageRankOwned, Reason: StageVerdictReason(o.Detail)}
	}
	if v, ok := RequiresHumanStage(o, stageRankOwned); ok {
		// The reviewer DID answer — requires_human / needs-decision — but
		// the lane folds every non-approve verdict into non-mergeable reasons
		// such as no-verdict or pending CI. Hand it to a person instead of
		// leaving it in review-pending while the reviewer skips it as already
		// reviewed (hive #12417/#12438).
		return v
	}
	if v, ok := SharedCIDeferredStage(o); ok {
		// The red is the shared incident's, not the head's.
		return v
	}
	if v, ok := BaseBranchRedStage(o); ok {
		// The red is the base branch's, not the head's.
		return v
	}
	if v, ok := ForkGuardStage(o); ok {
		// The red is the fork guard's: only a maintainer can clear it.
		return v
	}
	if ClassifyCIReason(reason) == CIReasonRed {
		// A red required check is the lane's own diagnosis; it outranks a
		// red optional one in the recorded reason.
		return stageVerdict{Stage: fixing, Rank: stageRankOwned}
	}
	if strings.HasPrefix(reason, contributorLaneReasonSoaking) {
		// The lane admitted the head and is sitting out the soak window:
		// 095, not 100 — the merge has not been attempted yet.
		return WithHumanApprovalReason(stageVerdict{Stage: stagelabels.PreMergeSoak, Rank: stageRankOwned}, humanApprovalReason)
	}
	if reason == autoMergeReasonBehindBudgetExhausted {
		// The lane answers the spent update budget as soon as GitHub reports
		// the head behind, before it reads CI or the review gate: the
		// reason alone does not say the head is ready (hivecommons/hive#26262).
		if v, ok := BehindBudgetNotReadyStage(o, fixing); ok {
			return v
		}
	}
	if MergeQueueReason(reason) {
		return WithHumanApprovalReason(stageVerdict{Stage: stagelabels.MergeQueue, Rank: stageRankOwned}, humanApprovalReason)
	}
	// Check for optional red only after soak and queue: once the lane
	// admits the head, the same head should not be sent back for rework.
	if name := authorRedCheck(o); name != "" {
		return stageVerdict{Stage: fixing, Rank: stageRankOwned, Reason: stageReasonOptionalCheckFailing + name}
	}
	if v, ok := VerifiedChangesRequestedStage(o); ok {
		// A verified review bundle that is complete for this head and asks
		// for changes is a decision, not a wait: the author owes a fix
		// whatever the lane's reason or the artifact's lagging aggregate
		// says (hivecommons/hive#25460). It is consulted before the
		// review-pending outcomes below so a complete changes-requested
		// bundle can never leave the head at 050.
		return v
	}
	if reason == contributorLaneReasonNoVerdict {
		v := stageVerdict{Stage: stagelabels.ReviewPending, Rank: stageRankOwned}
		if o.Detail.VerdictKnown && o.Detail.Verdict.ReviewPaused {
			v.Reason = stagelabels.ReviewersPausedReason
		}
		return v
	}
	if v, ok := ReviewGateStage(reason, fixing); ok {
		return v
	}
	if ClassifyCIReason(reason) == CIReasonPending {
		if headReviewApproved(o) {
			return stageVerdict{Stage: stagelabels.Reviewed, Rank: stageRankOwned}
		}
		return stageVerdict{Stage: stagelabels.ReviewPending, Rank: stageRankOwned}
	}
	if AuthorSideDone(o) {
		// Green CI and an approve verdict, yet the lane stopped for a reason
		// no stage claims: admission is pending on the hive's side.
		return WithHumanApprovalReason(stageVerdict{Stage: stagelabels.AwaitingMergeAdmission, Rank: stageRankRole}, humanApprovalReason)
	}
	return stageVerdict{}
}

// BehindBudgetNotReadyStage is the opinion for a head the lane answered
// with behind-update-budget-exhausted while the record's own review or CI
// facts say it is not ready. The lanes return that reason as soon as GitHub
// reports the head behind and the update budget is spent, before CI and the
// review gate are read, so it is not one of the "every gate passed" reasons
// unless the head's facts agree (hivecommons/hive#26262). A GitHub change
// request that binds the head (standingChangeRequestOnHead) is the
// author's rework stage. A red non-required check on the head is the
// author's rework stage under that check, except on the hive's own PR,
// whose lane merges past it (authorRedCheck, hivecommons/hive#23223). A
// complete changes-requested review bundle is the author's rework stage,
// and a configured review that has not approved the head (nor a trusted
// human for it) is 050 review-pending. A head with none of these facts
// against it keeps the merge queue: approved, green and behind past the
// budget is still 100. The red-check and bundle steps run in the order
// ClassifyStage's main flow uses, so the same facts give the same lane
// reason on either path.
func BehindBudgetNotReadyStage(o stageObservation, fixing stagelabels.Stage) (stageVerdict, bool) {
	d := NormalizeStageDetail(o.Detail)
	if standingChangeRequestOnHead(d.StandingChangeRequests, o.HeadSHA) {
		return stageVerdict{Stage: fixing, Rank: stageRankOwned, Reason: autoMergeReasonHumanChangesRequested}, true
	}
	if name := authorRedCheck(o); name != "" {
		return stageVerdict{Stage: fixing, Rank: stageRankOwned, Reason: stageReasonOptionalCheckFailing + name}, true
	}
	if v, ok := VerifiedChangesRequestedStage(o); ok {
		return v, true
	}
	if !d.VerdictKnown || !d.Verdict.Configured || d.Verdict.ReviewOff || headReviewApproved(o) || TrustedHumanApprovedHead(d, o.HeadSHA) {
		return stageVerdict{}, false
	}
	if strings.EqualFold(strings.TrimSpace(d.Verdict.Verdict), "advisory") {
		// The trusted-bot lane's advisory review is done; no verdict is owed.
		return stageVerdict{}, false
	}
	v := stageVerdict{Stage: stagelabels.ReviewPending, Rank: stageRankOwned}
	if d.Verdict.ReviewPaused {
		v.Reason = stagelabels.ReviewersPausedReason
	}
	return v, true
}

// standingChangeRequestOnHead reports whether any standing change request
// binds head. StandingChangeRequests holds requests standing on any
// commit. A request left on an older commit the author has pushed past
// waits on its reviewer's re-review (re-review-requested), never on the
// author, so it does not count here. A request with no commit, or a head
// that is not known, binds, which keeps the author's turn. This is the
// part of the automerge lanes' changeRequestBindsHead that needs no GitHub
// read: the stage pass cannot walk base merges, so a request on a commit
// that only base merges follow does not bind here.
func standingChangeRequestOnHead(reqs []prstage.ChangeRequestRef, head string) bool {
	head = strings.TrimSpace(head)
	for _, r := range reqs {
		if c := strings.TrimSpace(r.CommitID); c == "" || head == "" || c == head {
			return true
		}
	}
	return false
}

// ReviewGateStage is the opinion for a trusted-author head the enforcing
// review gate holds ("review-gate:<outcome>"): no bundle yet or awaiting
// the swarm's approval is 060 review-pending; a swarm changes_requested is
// the author's rework stage. Without it the PR carried no stage at all
// until the verdict was noted — the OWNERS PRs of 2026-10-20 sat unlabelled
// through the whole review wait.
func ReviewGateStage(reason string, fixing stagelabels.Stage) (stageVerdict, bool) {
	if !strings.HasPrefix(reason, autoMergeReasonReviewGatePrefix) {
		return stageVerdict{}, false
	}
	outcome := strings.TrimPrefix(reason, autoMergeReasonReviewGatePrefix)
	switch {
	case outcome == ReviewGateOutcomeNoBundle, outcome == ReviewGateOutcomeAwaiting, outcome == prstage.ReviewGateOutcomeDispatchDisabled:
		return stageVerdict{Stage: stagelabels.ReviewPending, Rank: stageRankOwned}, true
	case strings.HasPrefix(outcome, ReviewGateOutcomeChangesRequested):
		return stageVerdict{Stage: fixing, Rank: stageRankOwned, Reason: stagelabels.LaneReasonChangesRequested}, true
	}
	return stageVerdict{}, false
}

// VerifiedChangesRequestedStage is the fixing opinion for a head whose
// verified review evidence bundle is complete (every configured perspective
// posted for it) and whose own aggregate asks for changes. It is a decision,
// not a pending wait: the author owes a fix, so the stage engine advances to
// the head's fixing stage (070 for the hive's own PR, 071/072 for a person's
// or a contributor's) with the same changes-requested reason the review-gate
// path records, instead of leaving the item at 050 under
// review-gate:awaiting-review-approval (hivecommons/hive#25460).
//
// The advance is head-gated: VerifiedBundleHead must equal the observation's
// head, so a new head drops it until its own bundle is complete. It yields to
// a person's decision (a requires_human / decision-requested verdict keeps
// its 085 routing) and to a trusted human's approval of the head, which
// outranks the swarm's change request as it does everywhere else.
func VerifiedChangesRequestedStage(o stageObservation) (stageVerdict, bool) {
	d := NormalizeStageDetail(o.Detail)
	v := d.Verdict
	head := strings.TrimSpace(o.HeadSHA)
	if !d.VerdictKnown || !v.VerifiedBundleComplete || head == "" ||
		!strings.EqualFold(strings.TrimSpace(v.VerifiedBundleHead), head) {
		return stageVerdict{}, false
	}
	if strings.ToLower(strings.TrimSpace(v.VerifiedBundleVerdict)) != "changes_requested" {
		return stageVerdict{}, false
	}
	if VerdictNeedsHuman(d) || TrustedHumanApprovedHead(d, head) {
		return stageVerdict{}, false
	}
	if DecisionAnswered(d, head) && d.Verdict.DecisionDirective == prstage.DecisionDirectiveApprove {
		return stageVerdict{}, false
	}
	return stageVerdict{Stage: FixingStage(o), Rank: stageRankOwned, Reason: stagelabels.LaneReasonChangesRequested}, true
}

// RequiresHumanStage is the 085 opinion for a head whose reviewer verdict
// is requires_human / needs-decision and that no trusted human has approved
// since; rank is the strength the caller's reason carries.
func RequiresHumanStage(o stageObservation, rank int) (stageVerdict, bool) {
	o.Detail = NormalizeStageDetail(o.Detail)
	if !VerdictNeedsHuman(o.Detail) || TrustedHumanApprovedRequiresHuman(o.Detail, o.HeadSHA) || TrustedHumanChangeRequested(o.Detail, o.HeadSHA) {
		return stageVerdict{}, false
	}
	return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: rank, Human: true, Reason: StageVerdictReason(o.Detail)}, true
}

// PreserveNormalizedFixingStage canonicalizes a raw human opinion using the
// current review's remediation evidence. The previous record is deliberately
// irrelevant: requiring a prior 070 made identical evidence select 070 or 085
// depending on which sweep last wrote the record (#16880). Keep the parameters
// for callers sharing the legacy pass API, but never use stage history as review
// evidence. Explicit decisions and risk escalations remain human-owned through
// NormalizeReviewVerdict.
func PreserveNormalizedFixingStage(_ stagelabels.Record, _ bool, obs stageObservation, verdict stageVerdict) (stageVerdict, bool) {
	if verdict.Stage != stagelabels.NeedsDecision || verdict.Reason != StageReasonVerdictRequiresHuman {
		return stageVerdict{}, false
	}
	if !obs.Detail.VerdictKnown {
		return stageVerdict{}, false
	}
	raw := strings.ToLower(strings.TrimSpace(obs.Detail.Verdict.Verdict))
	normalized := strings.ToLower(strings.TrimSpace(normalizeContributorLaneVerdict(obs.Detail.Verdict).Verdict))
	if raw != "requires_human" || normalized != "changes_requested" {
		return stageVerdict{}, false
	}
	return stageVerdict{Stage: FixingStage(obs), Rank: stageRankOwned, Reason: stagelabels.LaneReasonChangesRequested}, true
}

// PreserveStageOnStaleDecisionAnswer keeps a PR parked at 085 when the only
// thing pulling it back to its fixing stage is a trusted human's answered
// decision on a head that has not moved since, and no fixer will act on
// that answer (fixerExcluded: exhausted, no enabled fixer, …). Without it
// the flip to 070 reset the record's dwell and stripped stage/stalled
// ("removed:[stage/stalled] reason:contributor-lane:decision-answered" on
// hive's own #15308, hivecommons/hive#15744) while nobody was fixing.
func PreserveStageOnStaleDecisionAnswer(prev stagelabels.Record, hadPrev bool, obs stageObservation, verdict stageVerdict, fixerExcluded bool) (stageVerdict, bool) {
	if !hadPrev || !fixerExcluded || prev.Stage != stagelabels.NeedsDecision {
		return stageVerdict{}, false
	}
	if verdict.Terminal || verdict.Stage != FixingStage(obs) || verdict.Reason != StageReasonDecisionAnswered {
		return stageVerdict{}, false
	}
	if prev.ActivityHead == "" || obs.HeadSHA == "" || prev.ActivityHead != obs.HeadSHA {
		return stageVerdict{}, false
	}
	return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Reason: prev.Reason}, true
}

// PreserveNeedsDecisionOnSameHead keeps a PR parked at 085 when it was placed
// on 085 for this head with a recorded decision question, until a human
// reply, a new push, or an explicit /hive command. Checks re-running on the
// same head (e.g. triggered by the hive's own label write) are not new
// information (#16974). A head that conflicts with its base is not
// preserved: the park is released, because the rebase is owed whatever the
// person decides (hivecommons/hive#26482).
func PreserveNeedsDecisionOnSameHead(prev stagelabels.Record, hadPrev bool, obs stageObservation, verdict stageVerdict) (stageVerdict, bool) {
	if !hadPrev || prev.Stage != stagelabels.NeedsDecision || verdict.Terminal {
		return stageVerdict{}, false
	}
	head := strings.TrimSpace(obs.HeadSHA)
	if head == "" {
		return stageVerdict{}, false
	}
	if prev.ActivityHead == "" || !strings.EqualFold(prev.ActivityHead, head) {
		return stageVerdict{}, false
	}
	if ConflictingHead(obs) {
		// The head conflicts with its base: the rebase is owed whatever the
		// person decides, because a conflicting PR cannot merge either way,
		// so the park does not withhold it (hivecommons/hive#26482). The
		// question stays open — the lanes' review gate still waits for the
		// answer — and a clean head re-parks at 085 when its own verdict asks
		// again.
		return stageVerdict{}, false
	}
	d := NormalizeStageDetail(obs.Detail)
	if TrustedHumanApprovedRequiresHuman(d, head) || TrustedHumanChangeRequested(d, head) ||
		(d.VerdictKnown && d.Verdict.DecisionAnswered && strings.EqualFold(strings.TrimSpace(d.Verdict.DecisionAnsweredHead), head)) {
		return stageVerdict{}, false
	}
	// An explicit `/hive decision approve` (admission) on this head is the
	// human's answer: it releases the hold without waiting for the merge.
	if prev.AdmittedHead != "" && strings.EqualFold(strings.TrimSpace(prev.AdmittedHead), head) {
		return stageVerdict{}, false
	}
	if _, ok := prstage.ParseReReviewRequested(prev.Reason); ok &&
		verdict.Stage == stagelabels.Reviewed &&
		ClassifyCIReason(obs.Reason) == CIReasonPending &&
		!TrustedHumanApprovedHead(d, head) {
		// The PR waits on a reviewer's re-review, and all this pass learnt is
		// that a check is running again, usually because the hive's own label
		// write restarted it. The reviewer still owes the re-review, so the
		// ask stays up (hivecommons/hive#25639).
		return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true, Reason: prev.Reason}, true
	}
	if UnclearableBlockerReason(prev.Reason) {
		// A fork guard or a step the App is not permitted to take: neither
		// the author nor the hive can clear it, so a pass that routes the
		// unchanged head by another reason (the red guarded check, the
		// author's trust tier) has learnt nothing new. Without this each
		// pass applied its own stage and the PR flipped between 060, 072
		// and 085 (hivecommons/hive#21584).
		// A maintainer's approval of this head releases it even when the
		// reviewer verdict never asked for a human.
		approved := strings.TrimSpace(d.HumanApprover) != "" && strings.EqualFold(strings.TrimSpace(d.HumanApprovalHead), head)
		if approved || ciRerunParkLifted(prev.Reason, obs, verdict) || unguardedRedCheck(prev.Reason, obs, verdict) || !unclearableBlockerStands(obs, verdict) {
			return stageVerdict{}, false
		}
		return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true, Reason: prev.Reason}, true
	}
	var hasQuestion bool
	if d.VerdictKnown {
		// A re-review of the same head that came back approve or
		// changes_requested is new information: nothing asks for a
		// decision any more, so the raw verdict must win (090/070).
		if !VerdictNeedsHuman(d) {
			return stageVerdict{}, false
		}
		hasQuestion = d.Verdict.DecisionRequested || strings.TrimSpace(d.Verdict.DecisionQuestion) != ""
	} else {
		// No verdict for this head yet (e.g. the check re-ran because of
		// the hive's own label write): the recorded question still stands.
		hasQuestion = prev.Reason == StageReasonDecisionRequested
	}
	if !hasQuestion {
		return stageVerdict{}, false
	}
	reason := prev.Reason
	if reason == "" {
		reason = StageReasonDecisionRequested
	}
	return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true, Reason: reason}, true
}

// UnclearableBlockerReason reports whether a recorded 085 reason is a
// blocker neither the author nor the hive can clear on the same head: a
// fork guard (`fork-guard:<checks>`) or a step the App is not permitted to
// take (`unauthorized:<step>`). Only a new head or a maintainer clears it.
func UnclearableBlockerReason(reason string) bool {
	return strings.HasPrefix(reason, stageReasonForkGuard) || strings.HasPrefix(reason, stageReasonUnauthorizedPrefix)
}

// unguardedRedCheck reports whether a fork-guard park's head now shows a
// red check the recorded reason does not name, in the lane or verdict reason
// or among the head's red optional checks. The author may be able to fix
// that one, so the park must not hide it. A red reason that names no check
// ("status-failure") says nothing either way.
func unguardedRedCheck(parked string, obs stageObservation, verdict stageVerdict) bool {
	list, ok := strings.CutPrefix(parked, stageReasonForkGuard)
	if !ok {
		return false
	}
	var red []string
	for _, reason := range []string{obs.Reason, verdict.Reason} {
		for _, prefix := range []string{"required-check-failing:", "check-failing:", stageReasonOptionalCheckFailing} {
			if name, named := strings.CutPrefix(reason, prefix); named {
				red = append(red, name)
			}
		}
	}
	if obs.Detail.RedCheck(obs.HeadSHA) != "" {
		red = append(red, obs.Detail.RedChecks...)
	}
	// Matched between separators rather than split: matrix check names
	// ("build (linux, arm64)") contain commas themselves.
	return slices.ContainsFunc(red, func(name string) bool {
		return !strings.Contains(","+list+",", ","+name+",")
	})
}

// unclearableBlockerStands reports whether verdict, derived for the same
// head a fork guard or unauthorized step parked at 085, still leaves that
// blocker in place. The blocker is gone when the head went green (the
// maintainer approved or reran the guarded run); a rework the author owns
// for anything but red CI (a changes_requested verdict, a conflict, a
// missing sign-off) and a different 085 cause are new information and stand.
func unclearableBlockerStands(obs stageObservation, verdict stageVerdict) bool {
	switch verdict.Stage {
	case stagelabels.None, stagelabels.AwaitingMergeAdmission, stagelabels.ReadyForHumanMerge, stagelabels.PreMergeSoak, stagelabels.MergeQueue:
		return false
	}
	reason := verdict.Reason
	if reason == "" {
		reason = obs.Reason
	}
	if verdict.Stage == stagelabels.NeedsDecision {
		return UnclearableBlockerReason(reason)
	}
	if stagelabels.AuthorBlocked(verdict.Stage) {
		return ClassifyCIReason(reason) == CIReasonRed || strings.HasPrefix(reason, stageReasonOptionalCheckFailing)
	}
	return true
}

// AuthorSideDone reports whether the PR has nothing left for its author to
// do: the reviewer verdict for this head is approve and the lane's reason
// is not a CI state.
func AuthorSideDone(o stageObservation) bool {
	return headReviewApproved(o) && ClassifyCIReason(o.Reason) == CIReasonNone
}

func HasLabelFold(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(strings.TrimSpace(l), want) {
			return true
		}
	}
	return false
}

// ResolveStage picks the owning opinion among a PR's lane observations
// (already sorted by lane precedence) and the role tier to show.
func ResolveStage(list []stageObservation) (stageVerdict, stagelabels.Role, stageObservation) {
	var best stageVerdict
	var bestObs stageObservation
	role := stagelabels.RoleNone
	// weakLabelRole is the tier the PR already carries as seen by lanes
	// with no owning opinion this pass.
	weakLabelRole := stagelabels.RoleNone
	// unevaluated: a lane stopped before it evaluated the head, because
	// GitHub's mergeable_state was still "unknown" or because another sweep
	// held the destination-merge lock (ClassifyStage).
	unevaluated := false
	var unevaluatedObs stageObservation
	for _, o := range list {
		if o.Reason == prstage.StageReasonMergeableUnknown || o.Reason == prstage.StageReasonBaseRefreshMergeGuard {
			unevaluated, unevaluatedObs = true, o
		}
		v := ClassifyStage(o)
		if v.Rank > best.Rank {
			best, bestObs = v, o
		}
		if o.AuthorKind == authorkind.Hive || HasLabelFold(o.Labels, "author/hive") {
			role = role.Merge(stagelabels.RoleTrusted)
		}
		if v.Rank < stageRankOwned {
			weakLabelRole = weakLabelRole.Merge(stagelabels.RoleOf(o.Labels))
		}
		// The most specific tier wins: the contributor lane knows
		// registry/claim tiers the trusted-author lane cannot see, so a
		// trusted-author "trusted" is kept but its absence is refined.
		role = role.Merge(o.Detail.Role)
	}
	// A lane that merely cannot vouch for the author (untrusted: no profile,
	// no claim) has nothing to say against the tier another lane wrote on
	// the PR earlier — a maintainer stays role/trusted when only the
	// contributor lane looked this pass. A KNOWN tier a lane read from the
	// registry this pass is different evidence and is kept: it outranks the
	// label a previous pass wrote, so a registry change (promotion or
	// demotion) reaches the PR on the next sweep instead of the stale
	// role/<tier> sticking (hivecommons/hive #14822 vs #14947).
	if role == stagelabels.RoleNone || role == stagelabels.RoleUntrusted {
		role = role.Merge(weakLabelRole)
	}
	// No lane reported a tier this pass (the contributor lane's deep
	// evaluation does not run every cycle): keep the tier the PR already
	// carries instead of dropping it, which flapped role/trusted (#13637).
	if role == stagelabels.RoleNone {
		for _, o := range list {
			role = role.Merge(stagelabels.RoleOf(o.Labels))
		}
	}
	if best.Rank < stageRankOwned {
		switch {
		case role == stagelabels.RoleNone:
			role = stagelabels.RoleUntrusted
		case best.Stage == stagelabels.ReadyForHumanMerge && role == stagelabels.RoleTrusted:
			// Some lane admits this author; a lane that cannot vouch for
			// them has nothing to say about the stage. Leave it as is. A
			// weak 085 (requires_human verdict, #13115) is deliberately
			// kept: the decision is owed whoever the author is (except on a
			// pass that did not evaluate the head, below, where it waits one pass).
			best = stageVerdict{}
		}
		if unevaluated {
			// The lane that evaluates the head said nothing this pass, so
			// another lane's weak opinion (the trusted-author lane's
			// untrusted-author-role 090 candidate) does not replace the
			// stage that lane set: a conflicting PR at 072 would read 090
			// for one pass and go back. An owned opinion still applies.
			best = stageVerdict{}
		}
	}
	if best.Rank == stageRankNone {
		bestObs = list[0]
		if unevaluated {
			// Abstain under the reason that held the stage, not the first
			// lane's (the dashboard's simulate view shows it).
			bestObs = unevaluatedObs
		}
	}
	return best, role, bestObs
}

// BaseBranchRedReason formats the recorded reason for checks.
func BaseBranchRedReason(checks []string) string {
	return stageReasonBaseBranchRed + strings.Join(checks, ",")
}

// BaseBranchRedStage keeps a red PR whose every failure is the base
// branch's out of the repair stages, exactly as SharedCIDeferredStage does
// for an open incident: CI still pending (050, or 060 with an approve
// verdict), with the checks named in the recorded reason. It only applies
// when the lane's red is CI; changes requested and conflicts stay
// author-facing.
func BaseBranchRedStage(o stageObservation) (stageVerdict, bool) {
	if len(o.BaseRedChecks) == 0 {
		return stageVerdict{}, false
	}
	if ClassifyCIReason(o.Reason) != CIReasonRed && o.Detail.RedCheck(o.HeadSHA) == "" {
		return stageVerdict{}, false
	}
	stage := stagelabels.ReviewPending
	if o.Detail.VerdictKnown && o.Detail.Verdict.Approved {
		stage = stagelabels.Reviewed
	}
	return stageVerdict{Stage: stage, Rank: stageRankOwned, Reason: BaseBranchRedReason(o.BaseRedChecks)}, true
}

// ForkGuardReason formats the recorded reason for checks.
func ForkGuardReason(checks []string) string {
	return stageReasonForkGuard + strings.Join(checks, ",")
}

// ForkGuardStage parks a red fork PR whose every failing check refuses it
// only because it is from a fork (a fork-publication or fork-secrets guard)
// at 085 for a maintainer, with the checks named in the recorded reason:
// neither its author nor an in-place adoption can turn such a check green,
// both push to the same fork branch (hivecommons/hive#14273). Like
// BaseBranchRedStage it only applies when the lane's red is CI, and only
// when every red optional check on the head is one of the guard's.
func ForkGuardStage(o stageObservation) (stageVerdict, bool) {
	if len(o.ForkGuardChecks) == 0 {
		return stageVerdict{}, false
	}
	if ClassifyCIReason(o.Reason) != CIReasonRed && o.Detail.RedCheck(o.HeadSHA) == "" {
		return stageVerdict{}, false
	}
	if o.Detail.RedCheck(o.HeadSHA) != "" {
		for _, name := range o.Detail.RedChecks {
			if !slices.Contains(o.ForkGuardChecks, name) {
				return stageVerdict{}, false
			}
		}
	}
	return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true, Reason: ForkGuardReason(o.ForkGuardChecks)}, true
}

// SharedCIDeferredStage keeps a red PR whose failure is the shared incident's
// out of the repair stages: it reads as CI still pending (050, or 060 with an
// approve verdict), with the incident named in the recorded reason. It only
// applies when the lane's red is CI (a required check, or a red optional
// check on the head); changes requested and conflicts stay author-facing.
func SharedCIDeferredStage(o stageObservation) (stageVerdict, bool) {
	if o.SharedCIIncident <= 0 {
		return stageVerdict{}, false
	}
	if ClassifyCIReason(o.Reason) != CIReasonRed && o.Detail.RedCheck(o.HeadSHA) == "" {
		return stageVerdict{}, false
	}
	stage := stagelabels.ReviewPending
	if o.Detail.VerdictKnown && o.Detail.Verdict.Approved {
		stage = stagelabels.Reviewed
	}
	return stageVerdict{Stage: stage, Rank: stageRankOwned, Reason: stageReasonSharedCIIncident + strconv.Itoa(o.SharedCIIncident)}, true
}

// HeldWorkflowRunsStage parks a PR whose head has workflow runs GitHub holds
// behind its approve-workflows gate, and that the hive did not approve, at
// 085 for a maintainer, with the runs named in the recorded reason. Until a
// person clicks "Approve and run" no required check reports, so whatever the
// lane said next (author association, no linked issue, waiting for a
// verdict) is not what the PR waits on (projectbluefin/server#686,
// projectbluefin/documentation#1709). A closed, merged or draft PR keeps its
// own stage, a lane that handed the PR off keeps its silence, a lane that
// already names the gate (its own workflow-approval-required:<ctx> after
// posting /ok-to-test, or unauthorized:<step>) keeps its more specific
// reason, and a held or sentinel-flagged PR keeps the person's gate it
// already has (the approval sweep never approves runs on those).
func HeldWorkflowRunsStage(o stageObservation) (stageVerdict, bool) {
	if len(o.HeldWorkflowRuns) == 0 || o.Merged || stageHandoffReasons[o.Reason] {
		return stageVerdict{}, false
	}
	if strings.HasPrefix(o.Reason, workflowApprovalRequiredPrefix) || strings.HasPrefix(o.Reason, stageReasonUnauthorizedPrefix) {
		return stageVerdict{}, false
	}
	switch o.Reason {
	case "closed", "gone", "label-removed", "draft":
		return stageVerdict{}, false
	}
	if o.Detail.SentinelAlert || len(stagelabels.Holds(o.Labels)) > 0 {
		return stageVerdict{}, false
	}
	return stageVerdict{Stage: stagelabels.NeedsDecision, Rank: stageRankOwned, Human: true, Reason: prstage.WorkflowRunsHeldReason(o.HeldWorkflowRuns)}, true
}

// RecoveryUnauthorizedOwnsStage reports whether an exact-head CI recovery
// permission refusal (PRPassFacts.RecoveryUnauthorized; today the shared-CI
// rerun 403, hivecommons/hive#16277) becomes the PR's stage and reason. It
// does only when CI is what holds the PR (a red or pending check, a shared-CI
// or base-branch-red deferral, a red optional check) and no review gate
// stands: then re-running the jobs is the person's one step, and the PR is
// not sent to source fixing for an infrastructure failure. When the reviewer
// requested changes or asked for a decision, or the PR is already parked at
// 085 for something else, that is the blocker; showing "re-run CI" over it
// hid it (projectbluefin/utah#1313 read as re-run-blocked over a changes
// request, utah-packages#1013 over a withheld security approval). The
// refusal still posts its hive:unauthorized label and comment either way.
func RecoveryUnauthorizedOwnsStage(verdict stageVerdict, reason string, d stageDetail) bool {
	if verdict.Terminal || verdict.Stage == stagelabels.None || verdict.Stage == stagelabels.NeedsDecision {
		return false
	}
	d = NormalizeStageDetail(d)
	if VerdictBlocks(d) || VerdictNeedsHuman(d) {
		return false
	}
	if ClassifyCIReason(reason) != CIReasonNone {
		return true
	}
	for _, prefix := range []string{stageReasonSharedCIIncident, stageReasonBaseBranchRed, stageReasonOptionalCheckFailing} {
		if strings.HasPrefix(reason, prefix) {
			return true
		}
	}
	return false
}
