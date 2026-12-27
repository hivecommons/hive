package stageengine

import (
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Issue derivation (ADR-0025, plan PR-F). deriveIssue is the body that was
// pkg/github.IssueStageFor until the engine took it over: the enumeration
// still resolves the configurable label families (hold, blocked, park,
// umbrella, triage) into IssueFacts, and the stage follows from those
// facts alone. pkg/github's IssueStageFor is a shim over DeriveIssue and
// its golden corpus (issue_stage_goldens) replays through it, so the
// mapping is pinned byte-for-byte on both sides of the move.

const (
	reasonIssueNotIssue = "stage facts: not an issue"
	reasonIssueNoBucket = "stage facts: no enumeration bucket for the issue"
	// reasonIssueStandingMeta prefixes the bucket of a standing meta issue.
	reasonIssueStandingMeta = "standing meta issue, not work: "
	reasonIssueClosed       = "closed"
	reasonIssueLikelyDone   = "merged PR awaiting confirmation"
	reasonIssueActionable   = "actionable"
	reasonIssueOpenPR       = "open PR covers it"
	// reasonIssuePartialCoverPrefix opens every partial-cover reason once
	// the PR number is taken out; ReasonIsPartialCover reads it.
	reasonIssuePartialCoverPrefix = "open PR addresses part of it"
	// reasonIssueOpenPRPartial is 040 under a PR that references the issue
	// without closing it (ClaimFact.Partial); ReasonIsPartialCover reads it.
	reasonIssueOpenPRPartial = "open PR addresses part of it (references it without a closing keyword)"
	// reasonIssueNeverMergePR prefixes the unclaimed reason of an issue
	// whose covering candidate can never merge — a draft PR, or one
	// carrying a never-merge marker (hivecommons/hive#25907). The PR
	// number follows; the reason deliberately does not open with
	// "open PR #" so ReasonCoveringPR does not read it as a cover.
	reasonIssueNeverMergePR = "never-merge PR #"
	// reasonIssueRemainderCovered is 040 for an issue whose workable
	// remainder is empty: every item it tracks is delivered by an open or
	// merged PR, so the issue waits on its items rather than offering work
	// (hivecommons/hive#22571).
	reasonIssueRemainderCovered = "every listed item is covered by an open or merged PR"
	// reasonIssueOwnerDirection is 010 / 015 for an issue a standing owner
	// direction makes work although its tracked items are all covered or a
	// merged pull request claims it (IssueFacts.StandingDirection,
	// hivecommons/hive#25980). ReasonIsOwnerDirection reads it.
	reasonIssueOwnerDirection = "owner direction given: offered with the direction until a pull request opened after it covers the issue"
	// reasonIssueDecidedHumanWork prefixes the reason of an issue whose
	// direction a person already gave and whose remainder is held for a
	// person (hivecommons/hive#16579).
	reasonIssueDecidedHumanWork = "decided; remaining work held for a person: "
	// reasonIssueOpenForDiscussion prefixes the reason of an unclaimed
	// proposal / design issue (018); the triggering label follows
	// (hivecommons/hive#17150).
	reasonIssueOpenForDiscussion = "open for discussion: "
	// reasonIssueOperationalAlert is 010 for an infrastructure alert the
	// operations-family lanes file: operational work, never a 045 park.
	reasonIssueOperationalAlert = "operations alert worked in the operations lane"
)

// ReasonIsPartialCover reports whether a 040 reason describes a PR that
// references the issue without closing it, so presentation layers can say
// "addresses part of" rather than "covers". It reads both spellings: "open PR
// addresses part of it" and, once the PR has a stage, "open PR #N addresses
// part of it" (hivecommons/hive#27225).
func ReasonIsPartialCover(reason string) bool {
	reason = strings.TrimSpace(reason)
	if n := ReasonCoveringPR(reason); n > 0 {
		reason = "open PR" + strings.TrimPrefix(reason, "open PR #"+strconv.Itoa(n))
	}
	return strings.HasPrefix(reason, reasonIssuePartialCoverPrefix)
}

// ReasonIsRemainderCovered reports whether an issue rests at 040 because every
// item it lists was answered by a pull request, open or merged, so presentation
// layers do not say a pull request is open when none is.
func ReasonIsRemainderCovered(reason string) bool {
	return strings.HasPrefix(strings.TrimSpace(reason), reasonIssueRemainderCovered)
}

// ReasonIsOwnerDirection reports whether an unclaimed issue's reason says a
// standing owner direction is what makes it work, so presentation layers can
// say why a tracker or an issue with a merged pull request is being offered.
func ReasonIsOwnerDirection(reason string) bool {
	return strings.HasPrefix(strings.TrimSpace(reason), "owner direction given")
}

// ReasonCoveringPR reads the pull request number the issue's cover reason
// names — "open PR #15090 covers it (PR at 060-reviewed)" or the partial
// spelling "open PR #15090 addresses part of it (…)" — or 0 when the reason
// names no covering PR. A row riding a covering PR uses it to report that PR
// as its blocker instead of a second human gate.
func ReasonCoveringPR(reason string) int {
	rest, ok := strings.CutPrefix(strings.TrimSpace(reason), "open PR #")
	if !ok {
		return 0
	}
	digits, _, ok := strings.Cut(rest, " ")
	if !ok {
		return 0
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// ReasonDiscussionLabel reads the discussion signal an 018
// open-for-discussion reason names ("open for discussion: proposal", or
// "open for discussion: rfc title" for a title-only RFC), or ""
// when the reason is not one, so presentation layers can name the label
// without re-deriving the stage.
func ReasonDiscussionLabel(reason string) string {
	rest, ok := strings.CutPrefix(strings.TrimSpace(reason), reasonIssueOpenForDiscussion)
	if !ok {
		return ""
	}
	label, _, _ := strings.Cut(rest, ";")
	return strings.TrimSpace(label)
}

const reasonOpenChildrenPrefix = "waiting on "

// ReasonOpenChildren reads the "; waiting on N open child issue(s)" suffix
// deriveIssue appends to a decomposed parent's reason and returns N, or 0
// when the reason carries no such suffix. Presentation layers use it to say
// the parent is tracking its children rather than waiting on the scanner.
func ReasonOpenChildren(reason string) int {
	for _, part := range strings.Split(reason, ";") {
		part = strings.TrimSpace(part)
		if !strings.HasPrefix(part, reasonOpenChildrenPrefix) || !strings.HasSuffix(part, " open child issue(s)") {
			continue
		}
		digits := strings.TrimSuffix(strings.TrimPrefix(part, reasonOpenChildrenPrefix), " open child issue(s)")
		n, err := strconv.Atoi(digits)
		if err != nil || n <= 0 {
			return 0
		}
		return n
	}
	return 0
}

// deriveIssue maps issue Facts to a Decision. Pure: same Facts → same
// Decision. An issue never goes past 040-covered-by-pr: 050+ are PR stages
// (stagelabels.Table, PR: true) and mirroring them onto the issue is what
// left hivecommons/hive#12451 wearing stage/050-review-pending next to its
// own stages.
func deriveIssue(f Facts) Decision {
	if f.Ref.Kind != stagelabels.IssueItem {
		return abstain(reasonIssueNotIssue)
	}
	if f.Issue == nil {
		return abstain(reasonIssueNoBucket)
	}
	// A closed issue is out of the pipeline whatever fact arrived: an
	// out-of-cycle release on an issue that closed meanwhile clears its
	// stage rather than re-staging it 010 (the enumeration never sees it).
	if !f.Open {
		return Decision{Stage: stagelabels.None, Terminal: true, Reason: reasonIssueClosed}
	}
	stage, covered, reason := issueStage(f)
	if f.Issue.OpenChildren > 0 && stage != stagelabels.None {
		// A decomposed parent waits on its children (hivecommons/hive#12857).
		reason += "; waiting on " + strconv.Itoa(f.Issue.OpenChildren) + " open child issue(s)"
	}
	return Decision{
		Stage:    stage,
		Reason:   reason,
		Covered:  covered,
		Progress: issueProgress(f, stage),
		Terminal: stage == stagelabels.None && f.Issue.LikelyDone,
		// The dwell verdict is the sweep's: an out-of-cycle fact carries the
		// label as found and the next sweep re-judges it from the restarted
		// clock. An excluded issue never stalls: the stage has no dwell, so
		// a stale stalled fact from before the hold is dropped, not carried.
		Stalled: f.Issue.Stalled && stage != stagelabels.None && stage != stagelabels.Excluded,
		Clear:   append(append(issueTriageClear(f, stage), issueParkClear(f, stage)...), issueOpenPRLabelClear(f, stage)...),
	}
}

// issueParkClear reconciles `needs-human` against `approved-direction` on
// an issue parked at 045 (hivecommons/hive#15099). That happens for a
// structured blocker — no decision grants the App a permission — and for a
// park let through because a newer, different `/hive decision` is pending
// (Park.DecisionSuperseded): either way the ack is the stale one and the
// writer clears it. A plain `needs-human` next to a standing ack derives
// out of the pipeline instead and keeps it (hivecommons/hive#16579), so
// nothing is cleared for it.
func issueParkClear(f Facts, stage stagelabels.Stage) []string {
	is := f.Issue
	label := strings.TrimSpace(is.ApprovedDirectionLabel)
	if !f.Park.NeedsHuman || label == "" || stage != stagelabels.IssueNeedsDecision {
		return nil
	}
	return []string{label}
}

// issueOpenPRLabelClear names `has-open-pr` once the issue sweep found no
// open PR linking the issue (IssueFacts.StaleOpenPRLabel). The open-PR
// guard adds the label when it refuses a dispatch, and its description says
// an open PR links the issue; once that PR merged or closed the claim is
// false, so the writer takes it off in the same write as the stage.
func issueOpenPRLabelClear(f Facts, stage stagelabels.Stage) []string {
	label := strings.TrimSpace(f.Issue.StaleOpenPRLabel)
	if label == "" || stage == stagelabels.None {
		return nil
	}
	return []string{label}
}

// issueTriageClear names the reporter-trust awaiting label the issue still
// wears once its stage has settled triage (020 claimed and later), so the
// writer removes it in the same label write as the stage. 015 is a tracking
// state, not a gate: the scanner claims an untriaged issue exactly as a
// triaged one, which left hive-filed self-reports (fleetreport stamps
// `needs-triage` at filing) claimed, closed and still "needing triage"
// (hivecommons/hive#14586). Nil at 010/015/017/045 and when the label is
// absent, so an issue before the claim keeps the label and nothing else
// churns. Nil too once the hive yielded the label on this issue
// (TriageClearYielded): it came back after the one removal, so another
// writer owns it and clearing it again only restarts a remove / re-add
// loop (hivecommons/hive#18387).
func issueTriageClear(f Facts, stage stagelabels.Stage) []string {
	label := strings.TrimSpace(f.Issue.TriageAwaitingLabel)
	if label == "" || f.Issue.TriageClearYielded || !stage.SettlesTriage() {
		return nil
	}
	return []string{label}
}

// issueStage is the bucket → stage mapping. covered reports whether an open
// PR the lanes have staged at 040 or later covers the issue (health then
// belongs to the PR, whose stage the reason names).
//
// Every OPEN issue lands on an explicit stage: an issue the pipeline holds
// out on purpose (held, blocked, a standing meta/tracker, work decided for a
// person, or sidelined by the issue filter) derives 005-excluded naming why
// in its reason, never a blank stage. Before 005 existed these issues
// carried no stage label at all: they sat in no lane, were invisible to
// every stage-reading surface (the scanner band, the board filters) and
// permanently inflated the "no stage" count. Only the terminal states stay
// stageless: a closed issue, and one whose merged PR is awaiting
// confirmation (likely-done) — both are about to leave the board.
func issueStage(f Facts) (stage stagelabels.Stage, covered bool, reason string) {
	is := f.Issue
	// A standing meta issue is a control panel or a report, never work:
	// projectbluefin/gutenprint-printer-app#45, ps-printer-app#50 and
	// hplip-printer-app#42 (mergeraptor's Dependency Dashboards) wore
	// stage/045 because a triage bot added `needs-human`.
	if is.Bucket == BucketDependencyDashboard || is.Bucket == BucketHiveAdvisory {
		return stagelabels.Excluded, false, reasonIssueStandingMeta + string(is.Bucket)
	}
	// A merged pull request awaiting confirmation takes the issue out of the
	// pipeline, unless the owner gave a direction after that evidence on an
	// issue nobody holds: the direction says there is work, and the
	// unclaimed bucket below stages it.
	if is.LikelyDone && !directionMakesWork(is) {
		return stagelabels.None, false, reasonIssueLikelyDone
	}
	// A held issue is paused, not parked on a person: it shows as
	// "Open · hold" beside its 005-excluded stage, and hold outranks
	// needs-human / needs-decision / needs-spec (hivecommons/hive#13012).
	// PR holds keep 085 (RouteHuman).
	if is.HoldLabel != "" {
		return stagelabels.Excluded, false, "held: " + is.HoldLabel
	}
	// A blocked issue waits on an unmerged PR (or another outside blocker):
	// nothing to decide, nothing to claim, so it is parked out of the
	// pipeline like a hold until the sweep lifts the label
	// (hivecommons/hive#13093).
	if is.BlockedReason != "" {
		return stagelabels.Excluded, false, is.BlockedReason
	}
	// An operations-family infrastructure alert is operational work at 010,
	// never a park: a needs-human / needs-decision label added to it later
	// must not open the decision inbox (see IssueFacts.OperationalAlert).
	if is.OperationalAlert && (is.Bucket == BucketActionable || is.Bucket == BucketReporterTriage) {
		return stagelabels.Actionable, false, reasonIssueOperationalAlert
	}
	if f.Park.NeedsHuman {
		// A structured blocker names what would actually unblock the issue
		// (a permission the App lacks, a CLA): it is parked on a person for
		// that, and `approved-direction` next to it is the contradiction
		// hivecommons/hive#14976 wore — the direction did not take, so the
		// reason says why and the writer clears the ack (#15099).
		if is.Blocker != "" {
			short := strings.TrimSpace(is.BlockerShort)
			if short == "" {
				short = is.Blocker
			}
			return stagelabels.IssueNeedsDecision, false, "blocked: " + short
		}
		// A decision is already recorded (`approved-direction`): a
		// `needs-human` next to it is the agent standing down on work only
		// a person can do (a cluster rollout, a backup, an out-of-repo
		// step) — what the re-park refusal tells agents to do — not a new
		// question. Re-deriving 045 stripped the ack and re-opened the
		// decision inbox on every scanner pass, and the un-park sweep
		// re-applied the same old decision: a bounce loop
		// (hivecommons/hive#16579, seen on hivecommons/dibs#567). The
		// issue is held out of the pipeline like a hold and keeps the ack;
		// a person who wants to decide again removes `approved-direction`
		// — or posts a new `/hive decision`: the label relay lets an
		// agent's park through on that newer, different decision
		// (Park.DecisionSuperseded), the ack is stale again, and the issue
		// re-parks at 045 with it cleared until the un-park sweep answers.
		if strings.TrimSpace(is.ApprovedDirectionLabel) != "" && !f.Park.DecisionSuperseded {
			return stagelabels.Excluded, false, reasonIssueDecidedHumanWork + is.NeedsHumanLabel
		}
		return stagelabels.IssueNeedsDecision, false, "held for a person: " + is.NeedsHumanLabel
	}
	// The prior-art gate's park is its own stage, 017, not 045: nothing is
	// being decided by a maintainer — the author is being asked whether
	// the request already exists (hivecommons/hive#13575).
	if f.Park.PossiblyExists {
		return stagelabels.PossiblyExisting, false, "possibly exists: awaiting the author"
	}
	if f.Park.DecisionLabel != "" {
		return stagelabels.IssueNeedsDecision, false, "parked on a person: " + f.Park.DecisionLabel
	}
	// An umbrella issue (governor.claims.never_claim_labels, default
	// `epic`) is the list of work, not the work: a claim or start mark on
	// it is never staged 020/030 — admission refuses new ones, and one that
	// exists (recorded before the gate, or by a human) leaves the epic at
	// its unclaimed stage, 010 while open (hivecommons/hive#12999).
	if is.UmbrellaLabel != "" && (is.Bucket == BucketClaimed || is.Bucket == BucketInProgress) {
		stage, reason := unclaimedIssueStage(is, "umbrella issue ("+is.UmbrellaLabel+"): claim not staged")
		return stage, false, reason
	}
	// An open PR covering the issue outranks the bucket: whatever list the row
	// arrived on — the actionable set, a live claim, an in-progress start mark
	// — the fact that a pull request already owns the work is what the scanner
	// lane refuses an offer under, so the label must say 040-covered-by-pr and
	// never 010-actionable. The buckets below still own every other case.
	if stage, covered, reason, ok := coveringPRStage(is); ok {
		return stage, covered, reason
	}
	claim := is.Claim
	prStarted := claim != nil && claim.PRStarted
	switch is.Bucket {
	case BucketActionable, BucketReporterTriage:
		// An issue whose workable remainder is empty rests at 040, the
		// same stage an open cover gives it, instead of falling back to
		// 010 between covering PRs (hivecommons/hive#22571): the merged
		// Refs claim of a fully picked-up tracker released the issue to
		// the actionable set, the next open reference covered it again,
		// and the label flapped while nothing was left to claim. 040
		// outranks the 015 the reporter-trust bucket would derive for the
		// same reason a covering PR does: it is a tracking state, not a
		// gate.
		//
		// A standing owner direction outranks the rest
		// (hivecommons/hive#25980): the items were covered before the owner
		// said what to do next, so the issue is work again, at 010 (015
		// while untriaged) with a reason that names the direction, until a
		// pull request opened after the direction covers it. Without a
		// direction a tracker rests exactly as before.
		if directionMakesWork(is) && (is.RemainderCovered || is.LikelyDone) {
			stage, reason := actionableIssueStage(is, reasonIssueOwnerDirection)
			return stage, false, reason
		}
		if is.RemainderCovered {
			return stagelabels.CoveredByPR, false, reasonIssueRemainderCovered
		}
		stage, reason := unclaimedIssueStage(is, reasonIssueActionable)
		return stage, false, reason
	case BucketClaimed:
		if prStarted {
			return stagelabels.PRInProgress, false, "live claim with a PR under way"
		}
		if claim != nil && strings.EqualFold(string(claim.Kind), string(claims.KindAgent)) {
			return stagelabels.Claimed, false, "live agent claim (no PR yet)"
		}
		return stagelabels.Claimed, false, "live issue claim"
	case BucketInProgress:
		if prStarted {
			return stagelabels.PRInProgress, false, "in-progress start mark with a PR under way"
		}
		return stagelabels.Claimed, false, "in-progress start mark (no PR yet)"
	case BucketCoveredByPR:
		// Every case with a named covering PR was answered above; this is the
		// bucket whose row carried no PR number.
		if claim != nil && claim.Partial {
			return stagelabels.CoveredByPR, false, reasonIssueOpenPRPartial
		}
		return stagelabels.CoveredByPR, false, reasonIssueOpenPR
	}
	return stagelabels.Excluded, false, "outside the pipeline: " + string(is.Bucket)
}

// directionMakesWork reports whether a standing owner direction is what
// stages the issue: it carries one (IssueFacts.StandingDirection) and sits
// in an unclaimed bucket. A claimed, in-progress, covered or filtered issue
// keeps its own bucket's rule; the direction rides along as text.
func directionMakesWork(is *IssueFacts) bool {
	return is.StandingDirection && (is.Bucket == BucketActionable || is.Bucket == BucketReporterTriage)
}

// coveringPRStage is the 040 derivation for an issue whose Facts name the pull
// request that covers it. ok is false when no covering PR is named. A MERGED
// claim never reaches here: the caller names a covering PR only for a live
// open claim, and the sweep clears the bucket of a merged one before deriving
// (a merged PR's issue is a verification matter for the merged-PR handling,
// not a cover). covered reports that the covering PR is itself staged at 040
// or later, so the issue's health belongs to the PR and the reason can name
// its stage.
//
// A PR that can never merge — a draft, or one carrying a never-merge marker
// (hivecommons/hive#25907) — is not a cover however strongly it references
// the issue: it can never deliver the work, so parking the issue at 040 under
// it strands the row forever (no scanner is ever offered it). The issue is
// routed back to its unclaimed stage — 010, or 015/018 where those signals
// stand — with the PR named in the reason, and the cover returns the moment
// the PR is marked ready and its never-merge marker comes off.
func coveringPRStage(is *IssueFacts) (stage stagelabels.Stage, covered bool, reason string, ok bool) {
	pr := is.CoveringPR
	if pr == nil || pr.Number <= 0 {
		return stagelabels.None, false, "", false
	}
	if is.CoveringPRNeverMerges {
		// A live claim keeps its own stage (020/030): the never-merge PR
		// settles the cover question, not whether someone holds the issue.
		if is.Bucket == BucketClaimed || is.Bucket == BucketInProgress {
			return stagelabels.None, false, "", false
		}
		stage, reason := unclaimedIssueStage(is, reasonIssueNeverMergePR+strconv.Itoa(pr.Number)+" references it (a draft or a never-merge marker); the issue is still workable")
		return stage, false, reason, true
	}
	partial := is.Claim != nil && is.Claim.Partial
	if s := is.CoveringPRStage; s != stagelabels.None && !s.Before(stagelabels.CoveredByPR) {
		if partial {
			return stagelabels.CoveredByPR, true, "open PR #" + strconv.Itoa(pr.Number) + " addresses part of it (references it without a closing keyword; PR at " + s.String() + ")", true
		}
		return stagelabels.CoveredByPR, true, "open PR #" + strconv.Itoa(pr.Number) + " covers it (PR at " + s.String() + ")", true
	}
	if partial {
		return stagelabels.CoveredByPR, false, reasonIssueOpenPRPartial, true
	}
	return stagelabels.CoveredByPR, false, reasonIssueOpenPR, true
}

// issueProgress reports whether an issue back at an unclaimed stage got
// there by a PR landing: close-on-merge labels the issue partially-addressed
// when the merged PR covered only part of it and leaves the remainder at
// 010 — or at 018 when what remains of a proposal is its discussion
// (hivecommons/hive#17150). Seen from the stage number alone that is
// 040 → 010 / 018, a fall; seen from the label it is work that merged, so
// the Store must not book a regression for it.
func issueProgress(f Facts, stage stagelabels.Stage) bool {
	if stage != stagelabels.Actionable && stage != stagelabels.TriageNeeded && stage != stagelabels.OpenForDiscussion {
		return false
	}
	return HasLabelFold(f.Labels, stagelabels.PartiallyAddressedLabel)
}

// unclaimedIssueStage is the stage of an open issue nobody holds a live
// claim on. A proposal / design issue (IssueFacts.DiscussionLabel) is
// 018-open-for-discussion, naming the label: what is left on it is a
// discussion, not agent work, so it must not read as idle agent work at
// 010 (hivecommons/hive#17150). It is not a gate — admission still lets
// anyone claim it, and that claim stages 020/030 — and it outranks the
// untriaged 015 the same way: a person owns the next move either way.
// Everything else is actionableIssueStage.
func unclaimedIssueStage(is *IssueFacts, reason string) (stagelabels.Stage, string) {
	if label := strings.TrimSpace(is.DiscussionLabel); label != "" {
		return stagelabels.OpenForDiscussion, reasonIssueOpenForDiscussion + label
	}
	return actionableIssueStage(is, reason)
}

// actionableIssueStage is 010-actionable or, for an untriaged issue, 015.
// The deriver reads only the enumeration's IssueFacts.TriageAwaiting, which
// names why the issue awaits a person's first look when it does; issues
// the hive's own accounts file and issues from trusted reporters are 010
// even when a triage bot labelled them (owner decision, hivecommons/hive#13298): pkg/github
// resolves TriageAwaiting with IssueFacts.AuthorTrusted.
func actionableIssueStage(is *IssueFacts, reason string) (stagelabels.Stage, string) {
	if is.TriageAwaiting != "" {
		return stagelabels.TriageNeeded, "triage needed: " + is.TriageAwaiting
	}
	return stagelabels.Actionable, reason
}
