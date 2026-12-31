package stagelabels

// Routing of "a human must act" (hivecommons/hive#12528). A lane that
// cannot merge a PR itself used to park it at one stage, 090-needs-human,
// and the maintainer's question — "should I click merge?" — was answered
// by reading the swarm verdict, CI, DCO, the sentinel label, the soak timer
// and the hold modifiers by hand. The stage now answers it:
//
//   - 071 needs-author / 072 returned-to-contributor (070 fixing for a hive
//     PR; FixingStageFor picks by author kind): the head is not
//     mergeable on its merits — verdict changes_requested, red checks, DCO
//     missing, conflicts. The author acts.
//   - 050 review-pending: no verdict for this head yet (or the head was just
//     pushed and nothing has reported). Nobody acts; wait.
//   - 085 needs-decision: a person must decide something other than the
//     merge — a needs-decision / needs-human label, a reviewer's
//     requires_human verdict, or a lane rule that is human-only for a
//     non-trust reason.
//   - 060 reviewed: approve verdict, but checks or the soak are still
//     running. Wait.
//   - 090 ready-for-human-merge: everything the hive would need is in place
//     and only trust/tier/role stops it. The maintainer's /lgtm /approve is
//     the whole remaining job.
//
// Sentinel alerts and hold-class labels ride the progress stage as gates
// (Route.Gates). A hold additionally prevents 090: once the head would be
// ready, it parks at 085 until a maintainer removes the label.
//
// RouteHuman is a pure function of Evidence so every rule is testable.

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
)

// VerdictState is the reviewer swarm's verdict for the CURRENT head.
type VerdictState int

const (
	// VerdictPending: no verdict for this head yet (or only for an older head).
	VerdictPending VerdictState = iota
	VerdictApproved
	VerdictChangesRequested
	// VerdictUnavailable: no reviewer is configured, so no verdict will
	// come; unreviewed code is a human decision, not a human merge.
	VerdictUnavailable
	// VerdictRequiresHuman: the swarm answered requires_human for this head.
	// A person owes a decision (085), not a review wait (050).
	VerdictRequiresHuman
	// VerdictAdvisory: the swarm reviewed this head and its verdict would
	// hold the PR, but the lane treats it as advisory
	// (auto_merge.trusted_bot_skip_review). The review is done; it neither
	// blocks the head nor asks a person a question.
	VerdictAdvisory
)

// ReviewersPausedReason does not infer a pause's cause from configuration:
// only live login-detector provenance can establish an expired sign-in.
const ReviewersPausedReason = "the reviewer agents are paused; review resumes after an operator resumes them or, if Claude sign-in expired, signs the hive back in"

// DCOState is what the DCO context said about the head.
type DCOState int

const (
	// DCOUnknown: the head carries no DCO context (the repo may not run
	// one). It neither blocks nor is claimed as "yes".
	DCOUnknown DCOState = iota
	DCOYes
	DCONo
)

// CheckSummary is the CI picture for the head with tide and the other
// merge-metadata contexts already excluded.
type CheckSummary struct {
	// Total counts gating checks observed on the head; Green those that
	// completed without failing; Pending those still running or queued.
	Total, Green, Pending int
	// Red names every failing gating check, in a stable order.
	Red []string
	// Failed names the check runs in Red that completed failure or
	// timed_out (hgithub.CommitChecksSummary.Failed).
	Failed []string
	// Missing names the required checks with nothing reported on the head.
	// They are not green: GitHub refuses the merge until they report, and a
	// PR whose workflows never triggered waits on them for good
	// (projectbluefin/utah#1074 read "4/4 checks green, ready for a human
	// merge" with `contract` and `build_main` never run).
	Missing []string
	// Known is false when the head could not be read (API error): CI is
	// then a pending gate, never a pass.
	Known bool
}

// HumanCause is why the lane handed the PR to a human.
type HumanCause int

const (
	// CauseTrust: the lane cannot vouch for the author (tier below
	// require_tiers, no claim / registry profile, no trusted-author role).
	// Everything else may be fine — this is the 090 candidate.
	CauseTrust HumanCause = iota
	// CauseDecision: a human-only lane rule unrelated to trust (hold /
	// excluded label, sentinel, workflow-path edits, tests removed, no
	// reviewer, reporter-trust hold, human-merge path, …).
	CauseDecision
)

// Evidence is everything RouteHuman decides from.
type Evidence struct {
	// Head is the current head SHA (rendered short in comments).
	Head string
	// ApprovedAsIsBy is the trusted merger whose approval answered the
	// review's changes request on Head after the author's written reply
	// (an author-replied park): Verdict reads approved, and the summary
	// says the review asked for changes and who approved it as is.
	ApprovedAsIsBy string
	// HeadFresh is true when nothing has reported on the head yet: it was
	// just pushed, or its runs wait for approval. Without a verdict for the
	// head the hive withholds an opinion (050); with one it is the
	// reviewer's answer, and an approved head waits at 060 for its checks.
	HeadFresh bool
	// DecisionParked is true when the PR wears both `needs-human` and the
	// 085 needs-decision stage label: an agent or a person parked it for a
	// person's decision. The park stands until a person removes
	// `needs-human` or answers; a pending reviewer verdict does not turn it
	// back into 050 (hivecommons/hive#23096).
	DecisionParked bool
	// WorkflowRunsHeld means GitHub is waiting for a maintainer to approve
	// workflow runs on this head. The missing CI or reviewer verdict cannot
	// turn that decision into a review wait.
	WorkflowRunsHeld bool
	Verdict          VerdictState
	ReviewPaused     bool
	Checks           CheckSummary
	DCO              DCOState
	// Sentinel is true when the sentinel alert label is on the PR.
	Sentinel bool
	// Conflict is true when the head does not merge cleanly (lane reason,
	// needs-rebase label).
	Conflict bool
	// Soak is the lane's soak window (0 = none); SoakElapsed how long the
	// head has been fully green.
	Soak, SoakElapsed time.Duration
	// Holds lists the decision-class modifier labels present, lower-cased
	// (see HoldLabels).
	Holds []string
	// Hold is who set the `hold` label and why, when the pass could read
	// it (hivecommons/hive#15020); the 085 reason then names them instead
	// of the bare "the `hold` label is set".
	Hold *HoldProvenance
	// Blocked is the gate clause for a `blocked` label on the PR — "blocked
	// on owner/repo#N" when the blocked sweep read the pull request it waits
	// on, else "the `blocked` label is set" — and "" without the label. It
	// rides the route like a hold: every merge lane refuses the PR on it.
	Blocked string
	// Cause is why the lane handed off; CauseTrust is the only one that can
	// end at 090.
	Cause HumanCause
	// CauseReason is the lane's reason string, rendered when Cause is a
	// decision the comment has to name.
	CauseReason string
	// MergeRefused is true when Cause is a refused merge or enqueue of Head,
	// at the lane's merge step, for something a person has to do: GitHub
	// wants an approving review, does not allow the merge method, or wants
	// the review conversations resolved, or the hive did not enqueue because
	// the merge queue's method would squash a mixed-authorship PR's signed
	// commits (CauseReason names the rule). A lane reaches its merge step
	// only after its own CI gate passed on Head, in the pass that reports
	// the refusal (a remembered refusal included), and that gate stops on
	// every red check it holds a merge for (the required ones, once the
	// base's required set is known). A check in Checks.Red is then one the
	// lane does not gate on: it merges past it once the person's part is
	// done. Such a check stays in Summary, so the person asked to act sees
	// it, and is never the author's fixing reason. A fork guard among them
	// keeps its own 085 ask (a maintainer must run it), which the person
	// approving the merge can answer. A conflict, a missing DCO sign-off or
	// a change request still sends the head to its author.
	//
	// The gate is only as exact as the required set it read. Where the hive
	// could not read the base's required checks, or gated on the configured
	// auto_merge.required_checks list in their place, a check GitHub
	// requires may still be red past the gate, and GitHub's refusal may then
	// be named review-required: on the merge-queue path any UNPROCESSABLE
	// refusal while reviewDecision reads REVIEW_REQUIRED or
	// CHANGES_REQUESTED is, and on the direct path the review wording can
	// match a 405 that names a failing check too. The red check stays in
	// Summary, and GitHub keeps refusing the merge for it after the
	// person's step.
	MergeRefused bool
	// ApprovalOverOptionalRed is true when the head waits for an owner's
	// approval of a workflow change (ManualMerge with
	// ApprovalReleasesFence: the workflow-path fence an approval releases)
	// and every red check on it is one the base's required set does not
	// hold — the set was read and none of the red checks is required, so
	// the required ones are green. The owner asked to approve the head is
	// the one who can weigh such a red check (it often cannot pass before
	// the merge), so it stays in Summary for them to see and is never the
	// author's fixing reason: the 085 ask must not hide behind a repair
	// stage nobody works (hivecommons/hive#29149). A red check the
	// required set holds, or a set that could not be read, still sends the
	// head to its author. The route weighs the flag only under the fence
	// it names, so a flag without the fence silences nothing.
	ApprovalOverOptionalRed bool
	// DecisionQuestion is the maintainer-facing question from the reviewer
	// verdict/comment, when the swarm explicitly deferred a product call.
	DecisionQuestion string
	// DecisionFinding is what the review found that makes the question a
	// person's — printed so the comment and tracker say WHY, not just that
	// a decision is owed (hivecommons/hive, owner rule 2026-10-29).
	DecisionFinding string
	// HumanSummaries are reviewer summaries for requires_human verdicts that
	// did not carry a structured decision question.
	HumanSummaries []string
	// ReviewAsks are what the review asked for on Head when Verdict is
	// VerdictChangesRequested, one rendered line each: the verdict's
	// in-scope findings, else the blocking reviewers' summaries. They ride
	// the fixing route (Route.ReviewAsks) so the author's nudge can list
	// them when the lane stopped before it read the verdict. They never
	// choose the stage or its reasons.
	ReviewAsks []string
	// SelfAuthored selects 070 fixing for the "author must act" outcome;
	// otherwise AuthorKind picks 072 (clanker) or 071 (human / unknown).
	SelfAuthored bool
	AuthorKind   authorkind.Kind
	// ManualMerge is true when the lane's rule leaves no unattended way to
	// merge this head (a fenced file edited, tests removed, a human-merge
	// path touched): a review approval or `/hive approve` does
	// not override it, only a person merging does (hivecommons/hive#13087).
	ManualMerge bool
	// ApprovalReleasesFence is true when the manual-merge reason is the
	// contributor lane's CI workflow-path fence and a trusted merger's
	// GitHub Approve review on Head releases it, so the hive merges the PR
	// itself once the other gates clear (hivecommons/hive#14664): ManualMerge
	// stays true until that approval, but the 085 actions must ask for the
	// approval rather than say no approval helps.
	ApprovalReleasesFence bool
	// ApprovalReleasesPathHold is true when the manual-merge reason is a
	// human-merge path on a repository listed in
	// auto_merge.human_merge_owner_approval: a trusted merger's explicit
	// approval of Head releases the hive's hold and the hive merges the PR
	// once the other gates clear, so the 085 actions ask for that approval.
	ApprovalReleasesPathHold bool
	// CauseAwaitsApproval is true when CauseReason is that fence awaiting
	// the owner's approval. Once HumanApprover is set the approval has
	// released it, so the 085 note stops listing it: a lane stopped at a
	// fork-guard check kept "awaiting owner approval" beside the approval
	// itself (projectbluefin/utah-packages#1181).
	CauseAwaitsApproval bool
	// ForkGuard names the red checks that refuse the PR only because it is
	// from a fork (a fork-publication or fork-secrets guard). They are not
	// the author's to fix: only a maintainer can clear them, so they route
	// to 085 instead of the fixing stage (hivecommons/hive#14273).
	ForkGuard []string
	// HeldChecks names the red checks that are red only because the PR wears
	// needs-human: native-queue-policy refuses a held PR before it reads any
	// evidence, so its red says nothing about the code and no push can turn
	// it green. They are not the author's to fix (hivecommons/hive#26180).
	HeldChecks []string
	// HumanApprover is the trusted merger whose GitHub APPROVED review sits
	// on exactly Head ("" when none). It is the human decision on a
	// requires_human verdict and on a manual-merge lane rule: the person
	// read the reviewer's objection and ruled the head lands as-is.
	HumanApprover string
	// HumanChangeRequester is the trusted maintainer whose CHANGES_REQUESTED
	// review (or `/hive decision <text>`) stands on exactly Head ("" when
	// none). A person has reviewed this head and asked for a fix: that
	// answers every "needs a human" park on it — the sentinel alert, a
	// workflow-path fence, a hold — so the PR is the author's to act on
	// (071 / 072 / 070), not 085 (hivecommons/hive#15159: a clanker PR
	// with the owner's changes-requested review kept re-deriving
	// "Sentinel alert · needs human" over the operator's 072).
	HumanChangeRequester string
	// ManualMergeRule is true when CauseReason names a lane rule no
	// approval can override — the hive never merges the head unattended
	// (a fenced-file edit, removed tests, a human-merge path). With
	// HumanApprover set and nothing else outstanding the PR is at 090:
	// the only step left is the merge click, not an open-ended decision.
	ManualMergeRule bool
	// LaneReason is the lane's raw reason token behind CauseReason
	// ("contributor-lane:workflow-path"); the 090 route for an approved
	// manual-merge rule records it suffixed with the approver.
	LaneReason string
	// HiveSuperseder is true for the hive App's own superseding copy of
	// another PR ("Supersedes #N") under the owner's rule that such a PR
	// auto-merges with no operator decision: a reviewer's requires_human
	// is the fixer's, never 085. HiveSupersederHardStop is the one
	// exception that does park it (a HiveSupersederHardStop* token, ""
	// when none): the sentinel's unacknowledged finding, or an emergent
	// problem with the PR itself.
	HiveSuperseder         bool
	HiveSupersederHardStop string
	// BehindBase names the base branch when GitHub reports the head
	// "behind" it ("" otherwise). GitHub says "behind" only when the base
	// requires up-to-date branches, so GitHub will not merge this head until
	// the base is merged in: the 090 comment names it instead of calling trust
	// the only blocker (projectbluefin/common#1619). It never changes the
	// stage: the trust decision is still the person's to make.
	BehindBase string
	// HeadDirty is true when GitHub reports mergeable_state `dirty` for
	// exactly Head: the head conflicts with its base, so neither the hive
	// nor a person's merge click can land it. Conflict is what routes the
	// PR to its author; HeadDirty only keeps a dirty head from being
	// called ready (060 / 090) when nothing else sent it back. A decision
	// still owed is asked first only when no layer spelled the conflict
	// (Conflict routes to fixing before the decide block, hivecommons/hive#26482).
	HeadDirty bool
	// TrustedAuthorMerges is true when the trusted-author lane admitted
	// this head's author and its review gate does not enforce
	// (governor.review_gate.mode is shadow or off): a requires_human
	// verdict does not stop that lane, so it merges the head once the
	// checks are green. The 085 comment then says so, and names
	// TrustedAuthorHoldLabel (the first auto_merge.trusted_authors
	// exclude label; "hold" when empty) as what stops the merge, instead
	// of saying the lane will not merge it (hivecommons/hive#19421).
	TrustedAuthorMerges    bool
	TrustedAuthorHoldLabel string
}

// Hard-stop tokens for a hive-authored superseding PR: the only reasons
// such a PR parks at 085 (owner refinement: "the only exception would be if
// this is sentinel or some other emergent problem with the pr"). Recorded
// as the 085 lane reason under LaneReasonHiveSupersederHardStopPrefix so
// the tracker pill and the delegated plan can name the reason.
const (
	HiveSupersederHardStopSentinel         = "sentinel-unacknowledged"
	HiveSupersederHardStopHold             = "hold"
	HiveSupersederHardStopFixExhausted     = "fix-attempts-exhausted"
	HiveSupersederHardStopCIRed            = "ci-red-after-fixes"
	HiveSupersederHardStopConflict         = "base-conflict-unresolved"
	LaneReasonHiveSupersederHardStopPrefix = "hive-superseder-hard-stop:"
	// LaneReasonHiveSupersederFix is the fixing-stage reason when the
	// reviewer's requires_human on a hive superseding PR goes to the fixer.
	LaneReasonHiveSupersederFix = "hive-superseder:fixer"
	// HiveSupersederAutoMergeCaption is the tracker / plan wording for a
	// hive superseding PR that is not parked.
	HiveSupersederAutoMergeCaption = "hive-authored superseding PR — auto-merging once CI/review are clean"
)

// HiveSupersederHardStopProse renders a hard-stop token for the 085
// comment and tracker ("" for an unknown token).
func HiveSupersederHardStopProse(token string) string {
	switch strings.TrimSpace(token) {
	case HiveSupersederHardStopSentinel:
		return "the sentinel has an open finding on this PR that nobody has acknowledged"
	case HiveSupersederHardStopHold:
		return "a hold is set on this PR"
	case HiveSupersederHardStopFixExhausted:
		return "the fixer used all its attempts on the reviewer's findings"
	case HiveSupersederHardStopCIRed:
		return "CI is still red after the fixer's attempts"
	case HiveSupersederHardStopConflict:
		return "the head conflicts with the base and the hive could not resolve it"
	}
	return ""
}

// HiveSupersederHardStopReason splits a 085 lane reason into its hard-stop
// token ("" when the reason is not one).
func HiveSupersederHardStopReason(reason string) string {
	token, ok := strings.CutPrefix(strings.TrimSpace(reason), LaneReasonHiveSupersederHardStopPrefix)
	if !ok {
		return ""
	}
	return token
}

// HumanApprovedReasonSuffix joins a lane reason to the trusted merger who
// approved the head: "contributor-lane:workflow-path:human-approved@octocat".
const HumanApprovedReasonSuffix = ":human-approved@"

// HumanApprovedReason splits a reason carrying HumanApprovedReasonSuffix
// into the bare lane reason and the approver's login ("" when none).
func HumanApprovedReason(reason string) (base, approver string) {
	reason = strings.TrimSpace(reason)
	i := strings.LastIndex(reason, HumanApprovedReasonSuffix)
	if i < 0 {
		return reason, ""
	}
	return reason[:i], strings.TrimSpace(reason[i+len(HumanApprovedReasonSuffix):])
}

// DecisionHoldLabels are the modifier labels that gate a human hand-off: the hive
// never merges while one is set. They ride earlier stages as pills and prevent
// a ready head from reaching 090. `do-not-merge/*` matches by prefix.
// `needs-decision` is retired (hivecommons/hive#12683; nothing writes it)
// and stays here only so a PR still carrying it keeps its decision routing
// until the label is gone.
// `ready-for-review` is the hive's human-merge hand-off gate; unlike a
// hold, it does not mean a decision is owed before a human can review.
// `decision-needed` is the hive's decision gate (hivecommons/hive#18468).
var DecisionHoldLabels = []string{"hold", "do-not-merge", "needs-decision", "ready-for-review", "decision-needed"}

// HoldLabels is the former name of DecisionHoldLabels.
//
// Deprecated: use DecisionHoldLabels for the decision-routing set, or
// MergeHoldLabels for the labels that hold a merge (hivecommons/hive#28607).
var HoldLabels = DecisionHoldLabels

// Holds filters labels down to the decision-class modifiers, lower-cased.
func Holds(labels []string) []string {
	var out []string
	for _, l := range labels {
		l = strings.ToLower(strings.TrimSpace(l))
		for _, h := range DecisionHoldLabels {
			if l == h || strings.HasPrefix(l, h+"/") {
				out = append(out, l)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// Route is RouteHuman's answer.
type Route struct {
	Stage Stage
	// Actions names the actual release steps supplied by the merge lane
	// (hivecommons/hive#13087).
	Actions []string
	// ManualMerge means this lane has no unattended way past its rule.
	ManualMerge bool
	// ActionsHeading replaces the "How to release it" heading over Actions
	// when the list is a choice between outcomes, not release steps.
	ActionsHeading string
	// Reasons explains the stage: what the author must fix (072/070), what
	// a person must decide (085), what is still running (060). Empty for a
	// trust-blocked 090; an approved manual-merge 090 names the rule and
	// the approver.
	Reasons []string
	// LaneReason is a reason in the lanes' vocabulary for the 072/070 case
	// ("check-failing:<name>", "conflicting", …) so the contributor nudge
	// and the stall note read as if the lane had said it. Empty otherwise.
	LaneReason string
	// Summary is the one-line evidence digest for comments:
	// "verdict approved @abc1234, 55/55 checks green, DCO yes, soak 2h elapsed".
	Summary string
	// Head, SelfAuthored, Verdict, Holds, Sentinel and ManualMerge carry the
	// evidence DecisionComment needs to name the concrete action that clears
	// an 085 park (hivecommons/hive#13041, hivecommons/hive#13087).
	Head         string
	SelfAuthored bool
	Verdict      VerdictState
	Holds        []string
	Sentinel     bool
	// ApprovalReleasesFence is Evidence.ApprovalReleasesFence: the
	// manual-merge reason is a workflow-path fence an approval releases.
	ApprovalReleasesFence bool
	// ApprovalReleasesPathHold is Evidence.ApprovalReleasesPathHold: the
	// 085 actions ask for the approval that releases the human-merge-path
	// hold.
	ApprovalReleasesPathHold bool
	// HumanApprover is the trusted merger whose approval on Head settled
	// the requires_human verdict / manual-merge rule ("" when none).
	HumanApprover string
	// Hold carries the `hold` provenance into the 085 comment so it can
	// name who set the hold and offer release / keep (hivecommons/hive#15020).
	Hold *HoldProvenance
	// BehindBase is Evidence.BehindBase on a trust-blocked 090: the 090
	// comment then says the branch must be brought up to date as well.
	BehindBase string
	// HumanMergeWhy is the one-sentence reason a person merges a 090 that
	// is not waiting on the author's trust — auto-merge is off for the
	// repo, the repo refuses the merge method, … — in the words the
	// dashboard shows (prstage.HumanMergeReasonWords). It replaces the
	// "Blocked only by `role/…`" clause, which named the wrong blocker
	// (projectbluefin/website#1036). Empty for a trust-blocked 090.
	HumanMergeWhy string
	// NoProw: the repository shows none of Prow's plugin labels, so the
	// 090 comment's closing line asks for a GitHub approve and merge
	// instead of `/lgtm` `/approve`, which nothing there answers
	// (projectbluefin/actions#757). False keeps the Prow wording.
	NoProw bool
	// Gates names the hard merge stops that ride the route as pills
	// without choosing its stage: an open sentinel alert, a hold-class
	// label (owner rule, hivecommons/hive#17327). The stage is the head's
	// real progress; the hive never merges the head while a gate stands,
	// and the dashboard's Merge queue cell reads "Held · …" for it.
	Gates []string
	// ReviewAsks is Evidence.ReviewAsks on a fixing route decided on a
	// changes_requested verdict: what the review asked for, for the
	// author's nudge. Empty on every other route.
	ReviewAsks []string
	// TrustedAuthorMerges is set on a requires_human 085 that the
	// trusted-author lane merges anyway (Evidence.TrustedAuthorMerges, with nothing else
	// listed that stops it): the comment or the author's note says the PR
	// will still merge and that the TrustedAuthorHoldLabel label stops it.
	TrustedAuthorMerges    bool
	TrustedAuthorHoldLabel string
}

// Lane-vocabulary reasons RouteHuman emits for the fixing stages.
const (
	LaneReasonChangesRequested = "reviewer-verdict:changes_requested"
	// LaneReasonHumanChangesRequested is a trusted maintainer's standing
	// change request on the head (prstage.AutoMergeReasonHumanChangesRequested
	// aliases this constant; prstage imports this package).
	LaneReasonHumanChangesRequested  = "human-changes-requested"
	LaneReasonDCOMissing             = "dco-missing"
	LaneReasonHiveSignoffAttribution = "hive-signoff-attribution"
	LaneReasonConflicting            = "conflicting"
	// LaneReasonDraftIdle is the 072 reason of a contributor's draft nothing
	// moved for the takeover wait, so the hive takes it over
	// (hivecommons/hive#27329).
	LaneReasonDraftIdle = "draft-idle"
	// mergeConflictReason is the route reason for a conflicting head; the
	// contributor nudge matches its "merge conflict" prefix.
	mergeConflictReason = "merge conflict with the base branch"
	// LaneReasonReviewerQuestion was the 071 reason when the reviewer's
	// requires_human verdict landed on a PR a person pushed themselves
	// (hivecommons/hive#15202). That verdict now routes to the maintainer's
	// decision (085) whoever pushed the PR (hivecommons/hive#20750), so no
	// route emits it; it stays so records stored with it still read.
	LaneReasonReviewerQuestion = "reviewer-verdict:requires_human"
	laneReasonCheckFailing     = "check-failing:"
	// LaneReasonForkGuardPrefix is the 085 reason, with the checks after
	// it comma-separated, when the decision the route asks for is a fork
	// guard's (prstage.StageReasonForkGuard aliases this constant; prstage
	// imports this package). RouteHuman records it whatever lane reason
	// handed the PR over, so a lane that stopped at a gate before its CI
	// step records the guard too (projectbluefin/utah-packages#1258).
	LaneReasonForkGuardPrefix    = "fork-guard:"
	LaneReasonFiledForHelpPrefix = "filed-for-help:"
	// LaneReasonSupersededByMerge is the ledger reason when the hive closes
	// its own PR because a merged PR superseded it (the issue it was for is
	// closed, or the merged PR declares it) instead of parking it at 085 on
	// a reviewer's requires_human (hivecommons/hive#15208).
	LaneReasonSupersededByMerge = "superseded-by-merge"
	// LaneReasonAlreadyLanded is the ledger reason when the hive closes its
	// own PR because the reviewer's verdict on the head says the change is
	// already on the base and the closer proved it (hivecommons/hive#15647);
	// AlreadyLandedReason appends the landing PR (":#N") when known.
	LaneReasonAlreadyLanded = "self-authored:already-landed"
	// LaneReasonAdoptionStalledPrefix opens the 085 reason for an adopted
	// PR (074) whose head sat past the stage dwell with nothing the hive
	// could push; the suffix is the lane reason it was stuck on
	// ("adoption-stalled:reviewer-verdict:changes_requested").
	LaneReasonAdoptionStalledPrefix = "adoption-stalled:"
	// LaneReasonRebaseFailedTwice is the 085 reason for the hive's copy of
	// an adopted PR (hive/adopt-<n>) that opened conflicting and stayed
	// dirty after the fixer's rebase-resolve episode used both attempts
	// (hivecommons/hive#15104 guard); the same suffix under
	// LaneReasonAdoptionStalledPrefix parks a still-open original.
	LaneReasonRebaseFailedTwice = "rebase-failed-twice"
	// LaneReasonFixerExhaustedPrefix opens the 085 reason for a hive-authored
	// PR whose fix dispatcher refused to kick another fix because the
	// re-engagement cap is spent ("fixer-exhausted:6"); the suffix is the
	// attempt count (hivecommons/hive#15744). Before this the PR sat at 070
	// reading "Fixing" with nobody on it (#15308, 13h).
	LaneReasonFixerExhaustedPrefix = "fixer-exhausted:"
	// LaneReasonBotAuthorFinding is the 085 reason for a PR another bot
	// opened and regenerates (a workflow's promotion or release PR, a
	// dependency bump) when the reviewer asked for changes on its head.
	// Nobody can make the change on that branch: the hive does not push to
	// it and the bot rewrites it, so the finding goes to a maintainer
	// instead of back to the "author" (071).
	LaneReasonBotAuthorFinding = "bot-author:finding"
	// LaneReasonAuthorRepliedAfterNudge is the 085 reason for a contributor
	// PR sent back for the review's requested changes whose automatic
	// adoption came due while its author had replied on the PR after the
	// nudge (a comment, a review or a review-thread comment), with no new
	// commit: the author answered the review in writing, and adoption
	// cannot be undone, so a maintainer decides (merge as is, give
	// direction, or adopt it now) instead of the hive taking the PR over.
	// AuthorRepliedReason adds LaneReasonAuthorRepliedPersonChangesSuffix
	// when a person's change request also stood on the head.
	LaneReasonAuthorRepliedAfterNudge = "author-replied-after-nudge"
	// LaneReasonAuthorRepliedPersonChangesSuffix marks the author-replied
	// park of a head a person also requested changes on: an approval does
	// not clear that review, so merging as is is not on offer.
	LaneReasonAuthorRepliedPersonChangesSuffix = ":person-changes-requested"
	// LaneReasonBotAuthorOptionalRedPrefix opens the 085 reason for a PR
	// another bot opened and regenerates (a dependency bump, a workflow's
	// promotion PR) that a lane handed to a person to merge, whose only
	// blocker is a failed check the base branch does not require
	// ("bot-author:optional-red:e2e"); the suffix is the first such check.
	// The merge-request relay refuses a PR with any failed check and the
	// hive does not push to that bot's branch, so a person decides instead of
	// the PR sitting at 070/071 with nobody fixing it
	// (BotAuthorOptionalRedRoute).
	LaneReasonBotAuthorOptionalRedPrefix = "bot-author:optional-red:"
	// LaneReasonReauthoringPrefix opens the 070 reason for a hive-authored
	// PR whose fixer gave up and which the hive is re-authoring itself
	// ("re-authoring:16265"): the suffix is the issue a fresh PR is being
	// opened for; this PR is closed as superseded. The hive re-authors
	// once per issue; a second exhaustion parks at 085 without the option.
	LaneReasonReauthoringPrefix = "re-authoring:"
	// LabelReauthored is the durable once-per-issue marker the automatic
	// re-author leaves on the ISSUE: a later hive PR for the same issue
	// whose fixer is exhausted again is parked for a person instead of
	// being re-authored a second time.
	LabelReauthored = "hive/re-authored"
)

// ReauthoringReason renders the 070 reason for a hive PR being re-authored
// for issue.
func ReauthoringReason(issue int) string {
	return LaneReasonReauthoringPrefix + strconv.Itoa(issue)
}

// ParseReauthoring reads the issue number out of a re-authoring reason;
// ok is false for any other reason.
func ParseReauthoring(reason string) (issue int, ok bool) {
	reason = strings.TrimSpace(reason)
	if !strings.HasPrefix(reason, LaneReasonReauthoringPrefix) {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(reason, LaneReasonReauthoringPrefix))
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// FixerExhaustedReason renders the 085 reason for a PR whose fixer gave up
// after attempts tries.
func FixerExhaustedReason(attempts int) string {
	return LaneReasonFixerExhaustedPrefix + strconv.Itoa(attempts)
}

// ParseFixerExhausted reads the attempt count out of a fixer-exhausted
// reason; ok is false for any other reason.
func ParseFixerExhausted(reason string) (attempts int, ok bool) {
	reason = strings.TrimSpace(reason)
	if !strings.HasPrefix(reason, LaneReasonFixerExhaustedPrefix) {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(reason, LaneReasonFixerExhaustedPrefix))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// decisionConsequenceReason is the 085 bullet for a lane rule that names no
// specific cause; EntryCause leaves it out of the dedup digest.
const decisionConsequenceReason = "the automerge lane will not merge this unattended"

// trustedAuthorMergesReason replaces decisionConsequenceReason on a
// requires_human 085 the trusted-author lane merges anyway
// (Evidence.TrustedAuthorMerges): that lane holds on the verdict only when
// its review gate enforces.
const trustedAuthorMergesReason = "the trusted-author lane will merge this head once its checks are green, even with the reviewer's question open: its review gate does not enforce (`governor.review_gate.mode` is not `enforce`)"

// TrustedAuthorHoldLabelOr is label, or "hold" when it is empty: the label
// that keeps the trusted-author lane from merging a PR.
func TrustedAuthorHoldLabelOr(label string) string {
	if label = strings.TrimSpace(label); label != "" {
		return label
	}
	return "hold"
}

// WithTrustedAuthorMerges marks r, a requires_human 085 route built without
// Evidence (the same-head re-park), as one the trusted-author lane merges
// anyway: it gets the bullet and wording RouteHuman gives such a head. A
// route with an approver, a manual-merge rule or a hold-class label is
// returned as it is; the caller rules out a sentinel alert and `blocked`.
func WithTrustedAuthorMerges(r Route, holdLabel string) Route {
	if r.Stage != NeedsDecision || r.Verdict != VerdictRequiresHuman || strings.TrimSpace(r.HumanApprover) != "" || r.ManualMerge || len(r.Holds) > 0 || r.Sentinel || len(r.Gates) > 0 {
		return r
	}
	if !slices.Contains(r.Reasons, trustedAuthorMergesReason) {
		r.Reasons = append(slices.Clone(r.Reasons), trustedAuthorMergesReason)
	}
	r.TrustedAuthorMerges, r.TrustedAuthorHoldLabel = true, TrustedAuthorHoldLabelOr(holdLabel)
	return r
}

// RequiresHumanReasons are the 085 reasons for a reviewer `requires_human`
// verdict on head: the verdict itself, the finding behind it, and the
// reviewer's question (else its human-facing summaries).
func RequiresHumanReasons(head, finding, question string, summaries []string) []string {
	reasons := []string{"the reviewer swarm returned `requires_human` @" + ShortSHA(head)}
	if f := strings.TrimSpace(finding); f != "" {
		reasons = append(reasons, "the review found: "+f)
	}
	if q := strings.TrimSpace(question); q != "" {
		if decisionQuestionPlaceholderMention(q) {
			q += " _(the reviewer named no specific person; repository approvers/owners, this is yours)_"
		}
		reasons = append(reasons, "reviewer question: "+q)
	} else {
		for _, summary := range summaries {
			if s := strings.TrimSpace(summary); s != "" {
				reasons = append(reasons, "reviewer summary: "+s)
			}
		}
	}
	return reasons
}

// DecisionReasonUnnamed is the 085 entry comment's reason when the route
// reached it with none: the note always names a cause, never an empty list
// (projectbluefin/fsdk-containers#553).
const DecisionReasonUnnamed = "the reviewer asked for a human decision"

// DecisionParkedReason is the 085 reason for a PR parked for a person's
// decision (Evidence.DecisionParked) that names no other cause.
const DecisionParkedReason = "a person was asked to decide on this PR (`needs-human` with `stage/085-needs-decision`); it waits for their answer"

// RouteHuman decides which stage a lane's "a human must act" resolves to.
func RouteHuman(e Evidence) Route {
	return withGates(e, routeProgress(e))
}

// GateReasons names the hard merge stops on the head that are gates, not
// stages (hivecommons/hive#17327): an open sentinel alert and each
// hold-class label, then the `blocked` label (Evidence.Blocked). A hive
// superseding PR whose sentinel finding a person acknowledged (no hard stop)
// carries no sentinel gate.
func GateReasons(e Evidence) []string {
	var gates []string
	if e.Sentinel && !(e.HiveSuperseder && strings.TrimSpace(e.HiveSupersederHardStop) == "") {
		gates = append(gates, "a sentinel alert is open on this PR")
	}
	for _, h := range e.Holds {
		if e.Hold.Clause() != "" && strings.EqualFold(h, e.Hold.LabelOrHold()) {
			gates = append(gates, e.Hold.Clause())
			continue
		}
		gates = append(gates, "the `"+h+"` label is set")
	}
	if b := strings.TrimSpace(e.Blocked); b != "" {
		gates = append(gates, b)
	}
	return gates
}

// withGates rides the sentinel / hold gates on the progress route: they
// are appended to Reasons so the entry comment and the decision popover
// still say why the hive will not merge, and recorded in Gates so the
// dashboard can draw the held pill. A hive superseding PR's own hard stop
// already names them in its 085 route.
func withGates(e Evidence, r Route) Route {
	if e.HiveSuperseder && strings.TrimSpace(e.HiveSupersederHardStop) != "" {
		return r
	}
	gates := GateReasons(e)
	if len(gates) == 0 {
		return r
	}
	r.Gates = gates
	if r.Hold == nil {
		r.Hold = e.Hold
	}
	if r.Stage == NeedsAuthor || r.Stage == ReturnedToContributor || r.Stage == Fixing {
		// The author's instruction is the whole 07x reason; the gate is a
		// person's to lift and rides the route as Gates alone.
		return r
	}
	for _, g := range gates {
		if !slices.Contains(r.Reasons, g) {
			r.Reasons = append(r.Reasons, g)
		}
	}
	return r
}

// routeProgress is RouteHuman without the gates: the stage the head's own
// evidence supports (verdict, checks, DCO, conflict, lane rule, trust).
func routeProgress(e Evidence) Route {
	fixing := FixingStageFor(e.SelfAuthored, e.AuthorKind)
	summary := summarize(e)
	if strings.HasPrefix(e.LaneReason, LaneReasonFiledForHelpPrefix) {
		return Route{Stage: NeedsDecision, LaneReason: e.LaneReason, Reasons: []string{e.CauseReason}, Head: e.Head, Summary: summary}
	}
	var fix []string
	var laneReason string
	note := func(reason, lane string) {
		fix = append(fix, reason)
		if laneReason == "" {
			laneReason = lane
		}
	}
	if requester := strings.TrimPrefix(strings.TrimSpace(e.HumanChangeRequester), "@"); requester != "" {
		// A person reviewed this head and asked for changes: the sentinel's
		// or the lane rule's "needs a human" is answered for it, and the
		// author acts next (hivecommons/hive#15159). A new head re-asks.
		note("@"+requester+" requested changes @"+ShortSHA(e.Head), LaneReasonHumanChangesRequested)
	} else if e.HiveSuperseder {
		if token := strings.TrimSpace(e.HiveSupersederHardStop); token != "" {
			// The one exception to the superseder rule: an emergent
			// problem with the PR itself parks it, and the caption names it.
			reasons := []string{"hive-authored superseding PR parked: " + HiveSupersederHardStopProse(token)}
			if e.Verdict == VerdictRequiresHuman {
				reasons = append(reasons, "the reviewer swarm returned `requires_human` @"+ShortSHA(e.Head))
				if f := strings.TrimSpace(e.DecisionFinding); f != "" {
					reasons = append(reasons, "the review found: "+f)
				}
			}
			return Route{Stage: NeedsDecision, Reasons: reasons, LaneReason: LaneReasonHiveSupersederHardStopPrefix + token, Summary: summary, Head: e.Head, SelfAuthored: e.SelfAuthored, Verdict: e.Verdict, HumanApprover: strings.TrimSpace(e.HumanApprover), Hold: e.Hold}
		}
		if e.Verdict == VerdictRequiresHuman && strings.TrimSpace(e.HumanApprover) == "" && strings.TrimSpace(e.DecisionQuestion) == "" {
			// Owner rule: the reviewer's finding — security-sensitive
			// included — is the fixer's to address, not a person's to rule
			// on. The aggregate routes it as changes_requested; the stage
			// says so rather than "needs your decision". A verdict that
			// still carries its decision question is the one case the
			// aggregate left for a person (a pure approver sign-off with
			// nothing to fix, hivecommons/hive#16607): no fixer is
			// dispatched for it, so captioning it "goes to the fixer"
			// parked it on 070 with nobody on it; it falls through to 085.
			note(HiveSupersederAutoMergeCaption+": the reviewer's finding @"+ShortSHA(e.Head)+" goes to the fixer", LaneReasonHiveSupersederFix)
		}
	}
	if e.Verdict == VerdictChangesRequested {
		note("verdict changes_requested @"+ShortSHA(e.Head), LaneReasonChangesRequested)
	}
	// A red check sends the head back to its author, unless the lane has
	// already merged past it: the merge was refused for a person's step
	// (MergeRefused), and the route must agree with the lane. A head the
	// lane holds for an owner's approval of a workflow change is that
	// owner's to rule on when only checks the base does not require are red
	// (ApprovalOverOptionalRed under the fence an approval releases): the
	// 085 ask below stands, the digest names the red checks for the owner
	// to weigh, and nobody is told the hive is fixing the pull request
	// (hivecommons/hive#29149). A fork guard
	// still gets its own 085 ask below: the maintainer approving the merge
	// is the person who can run it. A held check (HeldChecks) is skipped the
	// same way: it is red for the needs-human label, not for the code.
	approvalOutranksRed := e.ApprovalOverOptionalRed && e.ManualMerge && e.ApprovalReleasesFence
	if e.Checks.Known && len(e.Checks.Red) > 0 && !e.MergeRefused && !approvalOutranksRed {
		var red []string
		for _, name := range e.Checks.Red {
			if !slices.Contains(e.ForkGuard, name) && !slices.Contains(e.HeldChecks, name) {
				red = append(red, name)
			}
		}
		if len(red) > 0 {
			note("red checks: "+strings.Join(red, ", "), laneReasonCheckFailing+red[0])
		}
	}
	if e.DCO == DCONo {
		note("DCO sign-off missing", LaneReasonDCOMissing)
	}
	if e.Conflict {
		note(mergeConflictReason, LaneReasonConflicting)
	}
	if len(fix) > 0 {
		r := Route{Stage: fixing, Reasons: fix, LaneReason: laneReason, Summary: summary}
		if e.Verdict == VerdictChangesRequested {
			r.ReviewAsks = append([]string(nil), e.ReviewAsks...)
		}
		return r
	}
	// A person's own PR with a requires_human verdict and nothing else
	// outstanding is the maintainer's decision (085), the same as anyone
	// else's: whoever pushed the PR, the reviewer deferred to a maintainer,
	// and parking it on the author at 071 left it waiting on someone who
	// cannot settle it (hivecommons/hive#20750). The 085 route below carries
	// the trusted-author lane's note when that lane merges it anyway.
	//
	// A fresh head waits for its verdict, unless the reviewer has already
	// answered for this very head. requires_human owes the person a decision
	// now, not after CI reports (hivecommons/hive#13115). An approve verdict
	// is the reviewer's answer too: the head is reviewed, and the wait below
	// names the checks that have not reported, so it is 060, never 090 (the
	// rule #12531 set for a fresh head). Read as 050 "no reviewer verdict",
	// an approved head whose runs wait for a maintainer's "Approve and run"
	// sat at 050 on every good check read and flipped to 060 whenever the
	// read failed ("checks could not be read"), on the same head.
	//
	// A decision park (DecisionParked) is not waiting on the reviewer: a
	// person was asked, so it stays at 085 below whatever the verdict.
	if !e.DecisionParked && !e.WorkflowRunsHeld && len(e.ForkGuard) == 0 && (e.Verdict == VerdictPending || (e.HeadFresh && e.Verdict != VerdictRequiresHuman && e.Verdict != VerdictApproved && e.Verdict != VerdictAdvisory)) {
		reason := "no reviewer verdict for this head yet"
		if e.ReviewPaused {
			reason = ReviewersPausedReason
		}
		return Route{Stage: ReviewPending, Reasons: []string{reason}, Summary: summary}
	}
	var decide []string
	// decideReason names the fork guard as the 085 reason, unless the
	// reviewer's own question is owed too (that verdict keeps its reason).
	var decideReason string
	if len(e.ForkGuard) > 0 {
		decideReason = LaneReasonForkGuardPrefix + strings.Join(e.ForkGuard, ",")
		subject, verb, it, runs, whose := "check", "refuses", "it", "the check runs", "The check's"
		if len(e.ForkGuard) > 1 {
			subject, verb, it, runs, whose = "checks", "refuse", "them", "the checks run", "Each check's"
		}
		// The run a maintainer dispatches proves one exact head
		// (projectbluefin/utah-packages#862), so the ask names it.
		run, stale := "approve the run", ""
		if h := ShortSHA(e.Head); h != "" {
			run = "run or approve " + it + " for head `" + h + "`"
			// A rebase with a byte-identical patch still sits on a newer
			// base, so the code the check runs differs. Whether an earlier
			// run carries over is the repository's call, and a check still
			// red on this head has said no (projectbluefin/utah-packages#917).
			stale = ". A run that passed on an earlier head does not cover `" + h + "`, even when the change itself is the same: a rebase or a merge of the base changes the code " + runs + ". " + whose + " own failure message on this head says what to run"
		}
		decide = append(decide, subject+" `"+strings.Join(e.ForkGuard, "`, `")+"` "+verb+" pull requests from a fork, so neither the author nor the hive can turn "+it+" green: a maintainer must push this branch to the repository (or "+run+" as the repository requires)"+stale)
	}
	approver := strings.TrimSpace(e.HumanApprover)
	switch e.Verdict {
	case VerdictUnavailable:
		decide = append(decide, "no reviewer agent is configured, so this head will never get a swarm verdict")
	case VerdictRequiresHuman:
		if approver != "" {
			// The person the reviewer deferred to has approved this very
			// head: the decision is made, not owed.
			break
		}
		decide = append(decide, RequiresHumanReasons(e.Head, e.DecisionFinding, e.DecisionQuestion, e.HumanSummaries)...)
		decideReason = ""
	}
	// Sentinel and hold gates ride the progress stage; a hold prevents a
	// fully ready head from reaching 090 below.
	manualMergeApproved := e.Cause == CauseDecision && e.ManualMergeRule && approver != "" && strings.TrimSpace(e.CauseReason) != "" && len(decide) == 0
	// The approval on this head released the workflow-path fence: it is no
	// longer a reason, and no "will not merge unattended" stands in for it.
	fenceReleased := e.CauseAwaitsApproval && !e.ManualMergeRule && approver != ""
	// The trusted-author lane merges an open requires_human head when its
	// review gate does not enforce. With nothing else here that stops it (a
	// dirty or conflicting head does: the lane cannot merge it as it stands),
	// the comment says so whichever lane observed the PR, instead of
	// promising it will not merge (hivecommons/hive#19421).
	trustedMerges := e.TrustedAuthorMerges && e.Verdict == VerdictRequiresHuman && approver == "" && len(e.ForkGuard) == 0 && !e.ManualMerge &&
		!e.HeadDirty && !e.Conflict && strings.TrimSpace(e.CauseReason) == "" && len(GateReasons(e)) == 0
	if e.Cause == CauseDecision && strings.TrimSpace(e.CauseReason) != "" && !manualMergeApproved && !fenceReleased {
		decide = append(decide, e.CauseReason)
	} else if trustedMerges {
		decide = append(decide, trustedAuthorMergesReason)
	} else if e.Cause == CauseDecision && len(e.ForkGuard) == 0 && !manualMergeApproved && !fenceReleased {
		decide = append(decide, decisionConsequenceReason)
	}
	if e.DecisionParked && !slices.Contains(decide, DecisionParkedReason) {
		decide = append([]string{DecisionParkedReason}, decide...)
	}
	if len(decide) > 0 {
		route := Route{Stage: NeedsDecision, Reasons: decide, LaneReason: decideReason, Summary: summary, Head: e.Head, SelfAuthored: e.SelfAuthored, Verdict: e.Verdict,
			Holds: append([]string(nil), e.Holds...), Sentinel: e.Sentinel, ManualMerge: e.ManualMerge, ApprovalReleasesFence: e.ManualMerge && e.ApprovalReleasesFence, ApprovalReleasesPathHold: e.ManualMerge && e.ApprovalReleasesPathHold, HumanApprover: approver, Hold: e.Hold}
		if trustedMerges {
			route.TrustedAuthorMerges, route.TrustedAuthorHoldLabel = true, TrustedAuthorHoldLabelOr(e.TrustedAuthorHoldLabel)
		}
		return route
	}
	if e.HeadDirty {
		// GitHub reports this very head `dirty`: it cannot merge, by the
		// hive or by a person's click, until the conflict is resolved, so
		// it is never 060 or 090. The author resolves it.
		return Route{Stage: fixing, Reasons: []string{mergeConflictReason}, LaneReason: LaneReasonConflicting, Summary: summary}
	}
	var wait []string
	switch {
	case !e.Checks.Known:
		wait = append(wait, "checks could not be read")
	case e.Checks.Pending > 0:
		wait = append(wait, fmt.Sprintf("%d check(s) still running", e.Checks.Pending))
	case e.HeadFresh && (e.Verdict == VerdictApproved || e.Verdict == VerdictAdvisory):
		// An approved head nothing has reported on: without this wait a
		// repository whose required set is unknown would read it as 090.
		wait = append(wait, "no check has reported on this head yet")
	}
	if e.Checks.Known && len(e.Checks.Missing) > 0 {
		wait = append(wait, "required check(s) `"+strings.Join(e.Checks.Missing, "`, `")+"` not reported on this head (a PR opened with GITHUB_TOKEN triggers no workflow): GitHub will not merge it until they run")
	}
	if e.Soak > 0 && e.SoakElapsed < e.Soak {
		// A head the lane has NOT admitted (trust blocks it) is still
		// 060 while its soak runs; 095 pre-merge-soak is the lane's own
		// soak after admission (see PreMergeSoakSummary).
		wait = append(wait, fmt.Sprintf("soak %s remaining", (e.Soak-e.SoakElapsed).Round(time.Minute)))
	}
	if len(wait) > 0 {
		return Route{Stage: Reviewed, Reasons: wait, Summary: summary, HumanApprover: approver}
	}
	for _, hold := range e.Holds {
		if strings.EqualFold(hold, "ready-for-review") {
			continue
		}
		// A real hold must be resolved before the human merge hand-off.
		var reasons []string
		if manualMergeApproved {
			reasons = append(reasons, e.CauseReason)
		}
		return Route{Stage: NeedsDecision, Reasons: reasons, Summary: summary, Head: e.Head, SelfAuthored: e.SelfAuthored, Verdict: e.Verdict,
			Holds: append([]string(nil), e.Holds...), Sentinel: e.Sentinel, HumanApprover: approver, Hold: e.Hold}
	}
	if manualMergeApproved {
		// A manual-merge lane rule the trusted merger has ruled on: the
		// hive still never merges the head itself, so the PR is ready for
		// the person's merge click — a 090 with one named step, not an
		// open-ended 085 (hivecommons/hive#14568, rationguard#401).
		route := Route{Stage: ReadyForHumanMerge, ManualMerge: true, Summary: summary, Head: e.Head, SelfAuthored: e.SelfAuthored, Verdict: e.Verdict, HumanApprover: approver,
			Reasons: []string{e.CauseReason + "; @" + approver + " approved this head, so the only step left is the merge"}}
		if lane := strings.TrimSpace(e.LaneReason); lane != "" {
			route.LaneReason = lane + HumanApprovedReasonSuffix + approver
		}
		return route
	}
	if e.Cause == CauseTrust && e.ManualMergeRule && strings.TrimSpace(e.CauseReason) != "" {
		// A manual-merge rule that owes no decision — the breaking-change
		// title or the needs-owner-merge label (hivecommons/hive#15442):
		// the head is green and reviewed, and the hive still never merges
		// it; the owner's merge click is the one step left.
		route := Route{Stage: ReadyForHumanMerge, ManualMerge: true, Summary: summary, Head: e.Head, SelfAuthored: e.SelfAuthored, Verdict: e.Verdict, HumanApprover: approver,
			Reasons: []string{e.CauseReason}, LaneReason: strings.TrimSpace(e.LaneReason)}
		if approver != "" && route.LaneReason != "" {
			route.LaneReason += HumanApprovedReasonSuffix + approver
		}
		return route
	}
	return Route{Stage: ReadyForHumanMerge, Summary: summary, HumanApprover: approver, BehindBase: strings.TrimSpace(e.BehindBase)}
}

// decisionQuestionPlaceholderMentionRE matches the policy example's
// `@maintainer` / `@maintainers` placeholder copied verbatim into a decision
// question; GitHub notifies no one for it.
var decisionQuestionPlaceholderMentionRE = regexp.MustCompile(`(?i)(^|[^\w/])@maintainers?($|[^\w-])`)

// decisionQuestionPlaceholderMention reports whether a decision question
// addresses the `@maintainer` placeholder instead of a real login, so the
// 085 comment can say that nobody was pinged.
func decisionQuestionPlaceholderMention(q string) bool {
	return decisionQuestionPlaceholderMentionRE.MatchString(q)
}

// DecisionQuestionPlaceholderMention is decisionQuestionPlaceholderMention
// for other packages: the dashboard reads a placeholder-only question as
// naming nobody, by the same rule.
func DecisionQuestionPlaceholderMention(q string) bool {
	return decisionQuestionPlaceholderMention(q)
}

// ShortSHA is the 7-char head rendering used in comments.
func ShortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func summarize(e Evidence) string {
	var parts []string
	asIs := strings.TrimPrefix(strings.TrimSpace(e.ApprovedAsIsBy), "@")
	switch {
	case e.Verdict == VerdictApproved && asIs != "":
		parts = append(parts, "the review asked for changes @"+ShortSHA(e.Head)+"; approved as is by @"+asIs+" after the author's reply")
	case e.Verdict == VerdictApproved:
		parts = append(parts, "verdict approved @"+ShortSHA(e.Head))
	case e.Verdict == VerdictChangesRequested:
		parts = append(parts, "verdict changes_requested @"+ShortSHA(e.Head))
	case e.Verdict == VerdictUnavailable:
		parts = append(parts, "no reviewer configured")
	case e.Verdict == VerdictRequiresHuman:
		parts = append(parts, "verdict requires_human @"+ShortSHA(e.Head))
	case e.Verdict == VerdictAdvisory:
		parts = append(parts, "review advisory @"+ShortSHA(e.Head)+" (read its findings before merging)")
	default:
		parts = append(parts, "verdict pending @"+ShortSHA(e.Head))
	}
	if approver := strings.TrimSpace(e.HumanApprover); approver != "" && !strings.EqualFold(strings.TrimPrefix(approver, "@"), asIs) {
		parts = append(parts, "approved by @"+approver)
	}
	if requester := strings.TrimPrefix(strings.TrimSpace(e.HumanChangeRequester), "@"); requester != "" {
		parts = append(parts, "changes requested by @"+requester)
	}
	switch {
	case !e.Checks.Known:
		parts = append(parts, "checks unknown")
	case len(e.Checks.Red) > 0:
		parts = append(parts, fmt.Sprintf("%d/%d checks green, red: %s", e.Checks.Green, e.Checks.Total, strings.Join(e.Checks.Red, ", ")))
	case e.Checks.Pending > 0:
		parts = append(parts, fmt.Sprintf("%d/%d checks green, %d pending", e.Checks.Green, e.Checks.Total, e.Checks.Pending))
	default:
		parts = append(parts, fmt.Sprintf("%d/%d checks green", e.Checks.Green, e.Checks.Total))
	}
	if e.Checks.Known && len(e.Checks.Missing) > 0 {
		parts = append(parts, "required not reported: "+strings.Join(e.Checks.Missing, ", "))
	}
	switch e.DCO {
	case DCOYes:
		parts = append(parts, "DCO yes")
	case DCONo:
		parts = append(parts, "DCO no")
	}
	if e.Sentinel {
		parts = append(parts, "sentinel alert")
	}
	if e.Conflict {
		parts = append(parts, "merge conflict")
	}
	if base := strings.TrimSpace(e.BehindBase); base != "" {
		parts = append(parts, "behind `"+base+"`")
	}
	if e.Soak > 0 {
		if e.SoakElapsed >= e.Soak {
			parts = append(parts, "soak "+e.Soak.Round(time.Minute).String()+" elapsed")
		} else {
			parts = append(parts, fmt.Sprintf("soak %s of %s", e.SoakElapsed.Round(time.Minute), e.Soak.Round(time.Minute)))
		}
	}
	if len(e.Holds) > 0 {
		parts = append(parts, "labels: "+strings.Join(e.Holds, ", "))
	}
	return strings.Join(parts, ", ")
}

// PreMergeSoakSummary is the one-line 095 explanation — "soaking: admitted,
// 12m of 30m elapsed" — for the stage comment, dashboard and logs. With no
// soak window configured it reads "soaking: admitted, no soak window".
func PreMergeSoakSummary(soak, elapsed time.Duration) string {
	if soak <= 0 {
		return "soaking: admitted, no soak window"
	}
	if elapsed > soak {
		elapsed = soak
	}
	if elapsed < 0 {
		elapsed = 0
	}
	return fmt.Sprintf("soaking: admitted, %s of %s elapsed", elapsed.Round(time.Minute), soak.Round(time.Minute))
}

// Entry-comment markers for the two human stages.
const (
	ReadyCommentMarker    = "<!-- hive:stage-ready-for-human-merge -->"
	DecisionCommentMarker = "<!-- hive:stage-needs-decision -->"
)

// EntryCommentMarker is the marker the entry comment for stage carries, or
// "" for a stage with no entry comment.
func EntryCommentMarker(stage Stage) string {
	switch stage {
	case ReadyForHumanMerge:
		return ReadyCommentMarker
	case NeedsDecision:
		return DecisionCommentMarker
	}
	return ""
}

// EntryCommentUpdated is body — a fresh ReadyComment or DecisionComment —
// as it is written over the PR's existing entry comment: the same text with
// one line saying when it was last rewritten, so a reader who saw the
// earlier wording knows it changed (hivecommons/hive#16433).
func EntryCommentUpdated(body string, at time.Time) string {
	return strings.TrimRight(body, "\n") + "\n\n<sub>Updated " + at.UTC().Format("2006-01-02 15:04 UTC") + ".</sub>"
}

// DecisionSupersededMarker follows DecisionCommentMarker on an 085 entry
// comment rewritten by SupersededDecisionComment.
const DecisionSupersededMarker = "<!-- hive:stage-needs-decision-superseded -->"

// SupersededDecisionComment is what the 085 entry comment is rewritten to
// once the PR has left 085 for next: the question it asked is no longer
// pending, and a reader of the thread must not take it for the PR's state.
// It keeps DecisionCommentMarker, so a return to 085 rewrites this comment
// again instead of posting a second one, and it drops the "Needs a
// decision" text. An edit notifies nobody.
func SupersededDecisionComment(next Stage, at time.Time) string {
	var b strings.Builder
	b.WriteString(DecisionCommentMarker + "\n" + DecisionSupersededMarker + "\n")
	b.WriteString("**Superseded:** this PR has left `" + NeedsDecision.Label() + "`")
	if label := next.Label(); label != "" {
		b.WriteString(" and is now at `" + label + "`")
	}
	b.WriteString(", so the decision this comment asked for is no longer pending. The PR's stage label and the hive status comment show where it stands now.")
	return EntryCommentUpdated(b.String(), at)
}

// ReadyComment renders the 090 entry comment:
//
//	Ready for a human merge: verdict approved @abc1234, 55/55 checks green,
//	DCO yes, soak 2h elapsed. Blocked only by `role/newcomer` (below
//	require_tiers).
//
// blockedBy is the prose for the trust cause ("" when unknown). A head
// behind a base that requires up-to-date branches (r.BehindBase) reads
// "Blocked by …" and names the base merge as well (readyCommentBehindTail).
// A 090 a person merges for another reason (r.HumanMergeWhy: auto-merge
// off, merge method, …) states that reason instead of a trust cause, and a
// repository without Prow (r.NoProw) is asked for a GitHub approve and
// merge rather than `/lgtm` `/approve`.
//
// An approved manual-merge route (r.ManualMerge) names the lane rule and
// the approver instead of a trust cause, and tells the person the one step
// left — the merge click — since no review or reply can make the hive
// merge fenced-file edits itself:
//
//	Ready for a human merge: verdict requires_human @abc1234, approved by
//	@octocat, 55/55 checks green, DCO yes. The PR edits CI workflow / action
//	files, the workflow boundary guard's rule files, or pinned workflow
//	golden files, which the lane never merges unattended; @octocat approved
//	this head, so the only step left is the merge.
func ReadyComment(r Route, blockedBy string) string {
	var b strings.Builder
	b.WriteString(ReadyCommentMarker)
	b.WriteString("\nReady for a human merge: ")
	b.WriteString(r.Summary)
	b.WriteString(".")
	held := func() {
		// A gated head (hivecommons/hive#17327): the stage is its real
		// progress, but the hive never merges it while the gate stands.
		b.WriteString(" Held: ")
		b.WriteString(strings.Join(r.Gates, "; "))
		b.WriteString(". The hive never merges this head while the gate stands.")
	}
	if r.ManualMerge {
		for _, reason := range r.Reasons {
			if reason = strings.TrimSpace(reason); reason != "" && !slices.Contains(r.Gates, reason) {
				b.WriteString(" ")
				b.WriteString(strings.ToUpper(reason[:1]) + reason[1:])
				b.WriteString(".")
			}
		}
		if len(r.Gates) > 0 {
			held()
		}
		merge := "click **Merge**"
		if !r.NoProw {
			merge += " (or `/lgtm` + `/approve` for tide)"
		}
		b.WriteString("\n\n<sub>The hive never merges this lane's changes itself: " + merge + " to land it.</sub>")
		return b.String()
	}
	if len(r.Gates) > 0 {
		held()
		b.WriteString("\n\n<sub>Confirm the intent (resolve the sentinel alert or lift the hold), then " + readyCommentAccept(r) + " if you accept it.</sub>")
		return b.String()
	}
	if why := strings.TrimSpace(r.HumanMergeWhy); why != "" {
		b.WriteString(" ")
		b.WriteString(strings.TrimSuffix(why, "."))
		b.WriteString(".")
	} else if blockedBy = strings.TrimSpace(blockedBy); blockedBy != "" {
		b.WriteString(readyCommentBlockedLead(r))
		b.WriteString(blockedBy)
		b.WriteString(".")
	}
	b.WriteString(readyCommentBehindTail(r))
	return b.String()
}

// readyCommentBlockedLead opens the trust clause of the 090 comment. Trust
// is the only blocker unless the head is behind a base that requires
// up-to-date branches (projectbluefin/common#1619).
func readyCommentBlockedLead(r Route) string {
	if strings.TrimSpace(r.BehindBase) != "" {
		return " Blocked by "
	}
	return " Blocked only by "
}

// readyCommentBehindTail ends the trust-blocked 090 comment. A head behind
// a base that requires up-to-date branches is one GitHub will not merge
// until the base is merged in, so the comment says so and no longer offers
// "(or merge)" (projectbluefin/utah#1072 read "Blocked only by
// `role/untrusted`" while BEHIND).
func readyCommentBehindTail(r Route) string {
	base := strings.TrimSpace(r.BehindBase)
	if base == "" {
		return "\n\n<sub>The hive never approves on your behalf: " + readyCommentAccept(r) + " if you accept it.</sub>"
	}
	approve := "`/lgtm` `/approve`"
	if r.NoProw {
		approve = "approve it on GitHub"
	}
	return " The branch is also behind `" + base + "`, which requires up-to-date branches: GitHub will not merge this head until `" + base + "` is merged into it." +
		"\n\n<sub>The hive never approves on your behalf: " + approve + " if you accept it; the branch still has to be brought up to date before it can merge.</sub>"
}

// readyCommentAccept is the step the 090 comment asks of a person who
// accepts the PR: Prow's `/lgtm` `/approve` (or a merge), or, in a
// repository without Prow, a GitHub approve and merge — `/lgtm` there is a
// comment nothing answers (projectbluefin/actions#757).
func readyCommentAccept(r Route) string {
	if r.NoProw {
		return "approve and merge it on GitHub"
	}
	return "`/lgtm` `/approve` (or merge)"
}

// approvalReleases reports whether a trusted merger's approval of the head
// releases the manual-merge reason: the workflow-path fence
// (ApprovalReleasesFence) or a human-merge path on a repository listed in
// auto_merge.human_merge_owner_approval (ApprovalReleasesPathHold).
func (r Route) approvalReleases() bool {
	return r.ApprovalReleasesFence || r.ApprovalReleasesPathHold
}

// DecisionComment renders the 085 entry comment naming what is owed. A
// route with no reasons names DecisionReasonUnnamed instead of an empty list.
func DecisionComment(r Route) string {
	var b strings.Builder
	b.WriteString(DecisionCommentMarker)
	if r.ManualMerge && !r.approvalReleases() {
		b.WriteString("\nNeeds a manual merge decision")
	} else if r.TrustedAuthorMerges {
		b.WriteString("\nNeeds a decision, but the hive will still merge this PR")
	} else {
		b.WriteString("\nNeeds a decision, not a merge")
	}
	reasons := r.Reasons
	if len(reasons) == 0 {
		reasons = []string{DecisionReasonUnnamed}
	}
	if len(reasons) == 1 {
		b.WriteString(": ")
		b.WriteString(reasons[0])
		b.WriteString(".")
	} else {
		b.WriteString(":\n")
		for _, reason := range reasons {
			b.WriteString("- ")
			b.WriteString(reason)
			b.WriteString("\n")
		}
	}
	if r.Summary != "" {
		b.WriteString("\n\nHead: ")
		b.WriteString(r.Summary)
		b.WriteString(".")
	}
	if actions := DecisionActions(r); actions != "" {
		b.WriteString("\n\n")
		b.WriteString(actions)
	}
	if len(r.Actions) > 0 {
		heading := r.ActionsHeading
		if heading == "" {
			heading = "How to release it:"
		}
		b.WriteString("\n\n**" + heading + "**\n\n")
		for _, action := range r.Actions {
			b.WriteString("- " + action + "\n")
		}
	}
	b.WriteString("\n\n<sub>Clear the cause and the hive re-evaluates on its next pass; the stage moves to `" + ReadyForHumanMerge.Label() + "`, `" + PreMergeSoak.Label() + "` or the merge queue on its own. Approval does not bypass CI, hold labels or other merge gates.</sub>")
	return b.String()
}

// FixerExhaustedRoute is the 085 route for a hive-authored PR whose fix
// dispatcher refused another fix because the re-engagement cap is spent
// (hivecommons/hive#15744). summary is the reviewer's one-line finding the
// fixer never cleared ("" when unknown). The hive re-authors its own PR
// automatically on the first exhaustion (ReauthoringReason), so this
// route is reached only when it cannot (no issue, or the issue was
// already re-authored once: reauthoredFrom names that earlier PR) and
// lists the answers left: give direction, hand it to a person, or close
// it as not planned. Re-authoring is never offered as a human choice. A
// contributor's PR the hive adopted in place takes the same route, never
// re-authored, since the PR is not the hive's.
func FixerExhaustedRoute(head string, attempts int, summary string, reauthoredFrom int) Route {
	reasons := []string{"the hive's fixer gave up after " + strconv.Itoa(attempts) + " attempts on `" + ShortSHA(head) + "`; no fix job is running"}
	if summary = strings.TrimSpace(summary); summary != "" {
		reasons = append(reasons, "last reviewer finding: "+summary)
	}
	if reauthoredFrom > 0 {
		reasons = append(reasons, "this PR is already the hive's re-author of #"+strconv.Itoa(reauthoredFrom)+"; the hive re-authors an issue once and does not try a third time on its own")
	}
	return Route{
		Stage:          NeedsDecision,
		Reasons:        reasons,
		Head:           head,
		SelfAuthored:   true,
		ActionsHeading: "Your options:",
		Actions: []string{
			"**Give direction** — reply `/hive decision <what to change>` (or *Give direction* in the tracker); the hive's fixer gets one more run with your note.",
			fixerExhaustedHandOverAction,
			fixerExhaustedCloseAction,
		},
	}
}

// The fixer-exhausted answers both routes share.
const (
	fixerExhaustedHandOverAction = "**Hand it to a person** — push to the branch yourself or say who takes it; the hive steps back while a human owns it."
	fixerExhaustedCloseAction    = "**Close as not planned** — close the PR (or *Close as not planned* under Decide… in the tracker) when the change is no longer wanted."
)

// FixerExhaustedContributorRoute is FixerExhaustedRoute for a contributor's
// PR the hive adopted in place. It is never re-authored (the PR is not the
// hive's), and no fixer run is promised: at the cap the dispatcher refuses
// every further fix, a person's direction included. The fix cycle cap makes
// the head's verdict requires_human, so approving the head leads: it is
// named whether or not the verdict has flipped when this comment is written,
// since the comment is posted once per head.
func FixerExhaustedContributorRoute(head string, attempts int, summary string) Route {
	r := FixerExhaustedRoute(head, attempts, summary, 0)
	r.SelfAuthored = false
	r.Actions = []string{
		"**Approve to merge as is**: a trusted merger's GitHub **Approve** review of `" + ShortSHA(head) + "`, or a `/hive approve` or `/hive decision approve` reply, releases the review hold (the fix cycle cap made the verdict `requires_human`); the PR then follows the merge path once CI and the other gates pass. Nothing more is fixed.",
		fixerExhaustedHandOverAction,
		fixerExhaustedCloseAction,
	}
	return r
}

// BotAuthorFindingRoute is the 085 route for a PR another bot opened when
// the reviewer asked for changes on head (LaneReasonBotAuthorFinding). bot
// is the PR's author login, base the branch it targets ("" when unknown),
// and summary the reviewer's one-line finding ("" when unknown). The hive
// pushes nothing to the bot's branch and the bot cannot act on a review,
// so the comment hands the finding to a maintainer with the places it can
// land.
func BotAuthorFindingRoute(head, bot, base, summary string) Route {
	bot = strings.TrimSpace(bot)
	reasons := []string{"the reviewer asked for changes @" + ShortSHA(head) + " on a PR that " + bot + " opened and regenerates: the hive does not push to this branch, and a bot cannot act on a review"}
	if summary = strings.TrimSpace(summary); summary != "" {
		reasons = append(reasons, "the review found: "+summary)
	}
	where := "the base branch"
	if base = strings.TrimSpace(base); base != "" {
		where = "`" + base + "`"
	}
	return Route{
		Stage:          NeedsDecision,
		Reasons:        reasons,
		Head:           head,
		ActionsHeading: "Your options:",
		Actions: []string{
			"**Fix it on " + where + "** — when the finding is about code this PR carries over, land the fix there (or open an issue for it); " + bot + "'s next run brings it into this PR, and the new head is reviewed again.",
			"**Merge it as is** — merge this PR yourself when the finding should not hold it back.",
			"**Close it** — close the PR when this run should not land.",
		},
	}
}

// AuthorRepliedReason is the 085 reason for a head the author's reply
// parked (LaneReasonAuthorRepliedAfterNudge), with
// LaneReasonAuthorRepliedPersonChangesSuffix when a person's change request
// stood on the head.
func AuthorRepliedReason(personChanges bool) string {
	if personChanges {
		return LaneReasonAuthorRepliedAfterNudge + LaneReasonAuthorRepliedPersonChangesSuffix
	}
	return LaneReasonAuthorRepliedAfterNudge
}

// ParseAuthorReplied reports whether reason is an AuthorRepliedReason (any
// case), and whether it carries the person's change request.
func ParseAuthorReplied(reason string) (personChanges, ok bool) {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case LaneReasonAuthorRepliedAfterNudge:
		return false, true
	case LaneReasonAuthorRepliedAfterNudge + LaneReasonAuthorRepliedPersonChangesSuffix:
		return true, true
	}
	return false, false
}

// AuthorRepliedRoute is the 085 hand-off for a head the author's reply
// parked: the entry comment says the author answered the review in writing
// instead of pushing, so the hive did not take the PR over, and names the
// answers a maintainer has. changesBy is the person whose change request
// stands on the head ("" when none): merging as is is then not offered.
func AuthorRepliedRoute(head, author, changesBy string) Route {
	who := "The PR's author"
	if author = strings.TrimSpace(author); author != "" {
		who = "The PR's author (`" + author + "`)"
	}
	reasons := []string{who + " replied on the PR after the hive sent it back for the review's requested changes, without pushing a new commit (`" + ShortSHA(head) + "`), so the hive did not take it over; a maintainer decides"}
	merge := "**Merge it as is**: approve this head (Approve on the dashboard, a `/hive decision approve` reply, or a GitHub **Approve** review) when the author's reply settles the review. For this head the approval answers the review's requested changes, and the hive merges it once CI and the other merge gates pass."
	if changesBy = strings.TrimSpace(changesBy); changesBy != "" {
		merge = "**Merge it as is**: not on offer while `" + changesBy + "`'s change request stands on this head; an approval does not clear it. They re-review, or a maintainer dismisses the review first."
	}
	return Route{
		Stage:          NeedsDecision,
		Reasons:        reasons,
		Head:           head,
		ActionsHeading: "Your options:",
		Actions: []string{
			merge,
			"**Give direction**: leave a GitHub **changes requested** review on this head saying what should change. If the author's hive is still offline, the hive takes the PR over on its next pass.",
			"**Adopt now**: let the hive take the PR over now, from the dashboard.",
		},
	}
}

// BotAuthorOptionalRedReason is the 085 reason for a bot's PR whose only
// red checks are not required (LaneReasonBotAuthorOptionalRedPrefix), named
// by the first of them; "" when checks names none.
func BotAuthorOptionalRedReason(checks []string) string {
	for _, c := range checks {
		if c = strings.TrimSpace(c); c != "" {
			return LaneReasonBotAuthorOptionalRedPrefix + c
		}
	}
	return ""
}

// ParseBotAuthorOptionalRed returns the check a
// LaneReasonBotAuthorOptionalRedPrefix reason names, and whether reason is
// one.
func ParseBotAuthorOptionalRed(reason string) (string, bool) {
	check, ok := strings.CutPrefix(strings.TrimSpace(reason), LaneReasonBotAuthorOptionalRedPrefix)
	check = strings.TrimSpace(check)
	return check, ok && check != ""
}

// BotAuthorOptionalRedRoute is the 085 route for a PR another bot opened
// that only a person merges, parked with reason (a
// LaneReasonBotAuthorOptionalRedPrefix reason) because the only red checks
// on head failed and are ones the base branch does not require. bot is the
// PR's author login. The merge-request relay refuses a PR with any failed
// check, the hive does not push to the bot's branch, and nothing the hive
// does to the branch changes what the check reports about the bump, so the
// comment hands the PR to a person with the check named, once per head.
// The route is built from the reason alone, so a pass that keeps the park
// while the checks re-run writes the same comment and never edits it.
func BotAuthorOptionalRedRoute(head, bot, reason string) Route {
	bot = strings.TrimSpace(bot)
	what := "a check the base branch does not require failed"
	if check, ok := ParseBotAuthorOptionalRed(reason); ok {
		what = "the non-required check `" + check + "` failed"
	}
	return Route{
		Stage:          NeedsDecision,
		Reasons:        []string{what + " on head " + ShortSHA(head) + ", and only checks the base branch does not require are red: this PR needs a person to merge it, the merge-request relay refuses a PR with any failed check, and the hive does not push to a branch that " + bot + " opened and regenerates"},
		Head:           head,
		ActionsHeading: "Your options:",
		Actions: []string{
			"**Merge it by hand**: when the failure is acceptable for this update, merge the PR yourself.",
			"**Re-run or fix the check**: re-run it when the failure looks flaky, or fix the cause on the base branch so " + bot + "'s next run brings it in.",
			"**Close or hold it**: close the PR, or put a hold on it, when this update should not land yet.",
		},
	}
}

// FencedFileList mirrors prstage.FencedFileList (stagelabels cannot import
// prstage, which imports this package): the file classes the workflow-path
// fence holds since hivecommons/hive#28724 — CI definitions, the workflow
// boundary guard's rule files, and the pinned workflow golden files. A PR
// held only for a rule file or a golden file must not be told it edits CI
// workflow files. Exported so the consumer-contract test can pin the two
// copies equal (they cannot share one constant).
const FencedFileList = "CI workflow / action files, the workflow boundary guard's rule files, or pinned workflow golden files"

// DecisionActions names what clears an 085 park, per lane
// (hivecommons/hive#13041, hivecommons/hive#13087). Empty when the route
// is not 085 or nothing here applies, so the comment stays as it was.
//
//   - A lane whose rule allows no unattended merge (ManualMerge) is named
//     first and alone: approvals and `/hive approve` do not override it.
//   - A workflow-path fence an approval releases (ApprovalReleasesFence) is
//     not such a rule: a trusted merger's GitHub Approve review on the head
//     releases it and the hive merges once the other gates clear
//     (hivecommons/hive#14664, projectbluefin/testsuite#1037); the sentinel
//     and hold steps below still apply.
//   - `requires_human` on a hive-authored PR: approve the head (GitHub
//     review, or a `/hive approve` reply posted after the verdict) to merge
//     as-is, or request changes (review or `/hive decision`) and the hive
//     pushes the fix.
//   - `requires_human` on any other PR: a trusted merger's approving review
//     on the head, or their `/hive approve` reply posted after the verdict,
//     releases it; the hive does not push to a PR it did not open.
//   - `requires_human` on a PR the trusted-author lane merges anyway
//     (TrustedAuthorMerges): answer the question; the hold label is what
//     stops the merge meanwhile.
//   - A `hold`-class label or sentinel alert names the label a person must
//     clear; `/hive approve` does not remove labels.
func DecisionActions(r Route) string {
	if r.Stage != NeedsDecision {
		return ""
	}
	if r.ManualMerge && !r.approvalReleases() {
		return "**What to do:** a maintainer must review and merge this PR manually; an approving review or `/hive approve` does not override this lane's manual-merge rule."
	}
	var steps []string
	head := "`" + ShortSHA(r.Head) + "`"
	if approver := strings.TrimPrefix(strings.TrimSpace(r.HumanApprover), "@"); approver != "" && (r.ManualMerge || r.Verdict == VerdictRequiresHuman) {
		// The approval this step would ask for is already recorded on the
		// head: it released the fence and answered requires_human, so the
		// park is for another reason (projectbluefin/utah#1078 kept asking
		// "a trusted merger approves this head" next to "approved by
		// @Danathar"). Say it is done; the reasons name what is left.
		steps = append(steps, "nothing more to approve: @"+approver+" approved this head ("+head+"); resolve the other reasons listed above")
	} else if r.ManualMerge && r.ApprovalReleasesPathHold {
		// auto_merge.human_merge_owner_approval: an explicit approval of the
		// head releases the hive's human-merge-path label; `/hive approve`
		// counts here, unlike for the workflow-path fence.
		settles := ""
		if r.Verdict == VerdictRequiresHuman {
			settles = " (a GitHub **Approve** review or `/hive decision approve` also settles the reviewer's `requires_human` verdict)"
		}
		steps = append(steps, "a trusted merger approves this head ("+head+") with a GitHub **Approve** review, a `/hive decision approve` reply (typed here or from the dashboard) or a `/hive approve` reply; that releases the hive's `needs-owner-merge` label for this repository's human-merge paths"+settles+", and the hive merges the PR once the other gates clear. A new push needs a new approval, except the hive's own update from the base branch")
	} else if r.ManualMerge {
		// Only `/hive decision approve` (typed or from the dashboard) and
		// an Approve review release the fence; `/hive approve` never does
		// (hivecommons/hive#14672). The first two also answer a
		// requires_human verdict on the head, so the owner of their own PR,
		// whom GitHub refuses as a reviewer, has one command for both.
		settles := ""
		if r.Verdict == VerdictRequiresHuman {
			settles = " and settles the reviewer's `requires_human` verdict"
		}
		steps = append(steps, "a trusted merger approves this head ("+head+") with a GitHub **Approve** review (or a `/hive decision approve` reply, typed here or from the dashboard), which releases the workflow-path fence (it holds "+FencedFileList+")"+settles+", and the hive merges the PR once the other gates clear; approval on an earlier head carries over only the hive's own merge of the base branch (diff unchanged), and a `/hive approve` reply does not release the fence")
	} else if r.Verdict == VerdictRequiresHuman && r.TrustedAuthorMerges {
		// The trusted-author lane does not hold on the verdict here, so an
		// approval releases nothing: the answer decides the question, and
		// only the hold label stops the merge (hivecommons/hive#19421).
		steps = append(steps, "answer the reviewer's question on this PR (a reply, or a maintainer's decision). The hive does not wait for the answer: to stop the merge until it is answered, add the `"+TrustedAuthorHoldLabelOr(r.TrustedAuthorHoldLabel)+"` label")
	} else if r.Verdict == VerdictRequiresHuman {
		if r.SelfAuthored {
			steps = append(steps, "approve this head ("+head+") to merge as-is — a GitHub **Approve** review, or a `/hive approve` reply posted after the verdict — or leave a *changes requested* review (or reply `/hive decision <what to change>`) and the hive will push the fix")
		} else {
			steps = append(steps, "a trusted merger approves this head ("+head+") — a GitHub **Approve** review, or a `/hive approve` reply posted after the verdict — and the hive re-evaluates on its next pass; the PR author cannot release their own PR, and the hive does not push to a PR it did not open")
		}
	}
	if r.Sentinel {
		steps = append(steps, oneApproveSentinelStep(r))
	}
	for _, h := range r.Holds {
		if (h == "hold" || isHiveGateLabelName(h)) && r.Hold.SelfImposed() {
			step := selfImposedHoldStep(r.Hold)
			if h != "hold" {
				// The hive applies its gate labels, never `hold`
				// (hivecommons/hive#18468): name the label it applied.
				step = strings.ReplaceAll(step, "`hold`", "`"+h+"`")
			}
			steps = append(steps, step)
			continue
		}
		steps = append(steps, "resolve the reason for `"+h+"` and have a maintainer remove that label (`/hive approve` does not remove it)")
	}
	if len(steps) == 0 {
		return ""
	}
	if len(steps) == 1 {
		return "**What to do:** " + steps[0] + "."
	}
	var b strings.Builder
	b.WriteString("**What to do:**\n")
	for _, s := range steps {
		b.WriteString("\n- " + s + ".")
	}
	return b.String()
}

// selfImposedHoldStep is the release step for a `hold` the hive set itself,
// worded for the gate that set it. Only the reporter-trust gate's hold is
// released into an unattended merge; a human-merge-path hold stays a
// person's merge whatever the label says (projectbluefin/utah#1097,
// projectbluefin/finpilot#627 were told the lane would merge them); a hold
// the hive can attribute only to its label event names no gate it cannot see.
// isHiveGateLabelName reports whether label is one of the hive's default gate
// labels (github.DefaultReadyForReviewLabel / DefaultDecisionNeededLabel),
// which replaced the hive's own `hold` (hivecommons/hive#18468).
func isHiveGateLabelName(label string) bool {
	label = strings.TrimSpace(label)
	return strings.EqualFold(label, "ready-for-review") || strings.EqualFold(label, "decision-needed")
}

func selfImposedHoldStep(h *HoldProvenance) string {
	reason := strings.TrimSpace(h.Reason)
	switch {
	case h.ReporterTrust():
		if reason == "" {
			reason = "its own gate"
		}
		return "The hive set `hold` itself for " + reason + ". **Release** it (dashboard row menu → Release hold, or remove the `hold` label) and the lane merges on its next pass once the other gates are clear, or **keep** it until a maintainer has reviewed the issue's reporter; `/hive approve` does not remove it"
	case h.HumanMergePath():
		return "The hive set `hold` because this PR changes " + HumanMergePathReason + ": the hive never merges it, so a maintainer reviews it and merges it by hand; removing `hold` does not hand it back to the lane"
	}
	if reason == "" {
		return "The hive set `hold` itself; its notice on this PR names the gate. Resolve that, then remove the `hold` label; `/hive approve` does not remove it"
	}
	return "The hive set `hold` itself for " + reason + ". Resolve that, then remove the `hold` label; `/hive approve` does not remove it"
}

// HumanAuthorOwesAnswer reports whether a requires_human verdict is on a PR
// a person pushed themselves with nothing else owed: the author is human
// and not this hive, no trusted merger has approved the head, and nothing
// else (a fork guard, a human-only lane rule) asks a maintainer for a
// decision. It used to route that verdict to the author (071); RouteHuman
// no longer consults it, and the verdict is the maintainer's decision (085)
// whoever pushed the PR (hivecommons/hive#20750).
func HumanAuthorOwesAnswer(e Evidence) bool {
	if e.SelfAuthored || e.AuthorKind != authorkind.Human || e.Verdict != VerdictRequiresHuman {
		return false
	}
	if strings.TrimSpace(e.HumanApprover) != "" || len(e.ForkGuard) > 0 {
		return false
	}
	return e.Cause != CauseDecision || strings.TrimSpace(e.CauseReason) == "" || IsDecisionRequestedReason(e.CauseReason)
}

// IsDecisionRequestedReason matches the lane reason the reviewer's
// decision-request verdict is recorded under; it names no lane rule of
// its own, so it never turns a human author's question into a decision.
func IsDecisionRequestedReason(reason string) bool {
	return strings.EqualFold(strings.TrimSpace(reason), "contributor-lane:decision-requested")
}

// AlreadyLandedReason is LaneReasonAlreadyLanded with the PR that landed
// the change (":#N"), or bare when none was named.
func AlreadyLandedReason(landed int) string {
	if landed <= 0 {
		return LaneReasonAlreadyLanded
	}
	return LaneReasonAlreadyLanded + ":#" + strconv.Itoa(landed)
}

// AlreadyLandedCaption is the tracker caption for an AlreadyLandedReason
// ("already landed via #N — closing as superseded"); ok is false for any
// other reason.
func AlreadyLandedCaption(reason string) (caption string, ok bool) {
	r := strings.TrimSpace(reason)
	if r != LaneReasonAlreadyLanded && !strings.HasPrefix(r, LaneReasonAlreadyLanded+":#") {
		return "", false
	}
	if n, err := strconv.Atoi(strings.TrimPrefix(r, LaneReasonAlreadyLanded+":#")); err == nil && n > 0 {
		return "already landed via #" + strconv.Itoa(n) + " — closing as superseded", true
	}
	return "already landed on the base — closing as superseded", true
}

// AlreadyLandedAuthorReason is the log reason for an already-landed close
// of any author's PR (hivecommons/hive#15732): "already-landed:<kind>",
// so a contributor's or trusted author's close reads apart from the
// hive's own (LaneReasonAlreadyLanded). An unknown kind reads "unknown".
func AlreadyLandedAuthorReason(kind authorkind.Kind) string {
	k := strings.TrimSpace(string(kind))
	if k == "" {
		k = "unknown"
	}
	return "already-landed:" + k
}
