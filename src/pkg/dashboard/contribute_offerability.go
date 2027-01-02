package dashboard

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/worksource"
)

// The ONE admission ladder (the role-work offerable-depth defect, measured
// live on a hosted hive 2026-12-20).
//
// Three surfaces answer "is this item offerable to a contributor right now?":
// the websocket dispatcher (selectTask), the Operations ready-work queue
// (admissionQueueSnapshot) and the Clanker role-work lanes
// (api_clanker_role_work.go). Before this file the ladder lived inline in the
// queue sweep and the role-work lane read the raw ActionableIssues set with
// only the lane matcher — so the lane advertised items the dispatcher refused
// (a claimed issue, an issue covered by an open PR, a tracker), the cluster
// autoscaler kept scanner replicas up for work nobody would ever be handed,
// and the operator read a non-empty lane beside idle scanners.
//
// This file is the ladder extracted once. admissionQueueSnapshot and the
// role-work lane both call classifyIssue; selectTask keeps its own richer
// per-connection pass (capabilities, repo scope, quotas) but shares the gate
// ORDER and the reason vocabulary, and its repo-level refusals are counted in
// the same `filtered` map keys withheldFilteredKey maps onto.

// admissionLadder is the per-sweep observation state the ladder reads: the
// live issue holds, the operator's parked keys, the disabled repositories and
// one bead-ledger sweep. It is built once per pass (never cached) so every
// classification in one pass observes the same state, and discarded when the
// pass ends — the same lifetime contract contributorAdmissionSweep has.
type admissionLadder struct {
	hub          *ContributeWSHub
	active       map[string]string
	held         map[string]struct{}
	holdReasons  map[string]string
	disabledRepo []string
	cfg          *config.Config
	sweep        *contributorAdmissionSweep
	now          time.Time
	// verdict is the one verdict's offers for this pass, while
	// decisions.worker_verdict reads it (worker_verdict.go, #28659).
	verdict workerVerdictLadder
}

// newAdmissionLadder snapshots the observation state for one pass. repos is
// the status payload's repository set (the same slice every surface reads),
// used for the live issue-hold scan.
func (h *ContributeWSHub) newAdmissionLadder(now time.Time, repos []FrontendRepo) *admissionLadder {
	lc := &admissionLadder{hub: h, now: now, active: h.issueHolds(repos, now)}
	if h != nil && h.server != nil && h.server.deps != nil {
		lc.cfg = h.server.deps.Config
		if lc.cfg != nil {
			lc.disabledRepo = lc.cfg.HubView().DisabledRepos
			lc.held = queueHoldSet(lc.cfg.HubView().ContributeQueueHold)
			lc.holdReasons = lc.cfg.HubView().ContributeQueueHoldReasons
		}
		lc.sweep = h.newAdmissionSweep()
		lc.verdict = newWorkerVerdictLadder(h.server, now)
	}
	return lc
}

// repoOfferRefusal is a repository-level refusal: every issue in the
// repository is withheld for this reason, connection-independent. Until is
// when the refusal lapses (the repo-unmintable cooldown); zero otherwise.
type repoOfferRefusal struct {
	Reason string
	Until  time.Time
}

// repoSwitchedOff reports whether a repository is offered to no relay: it is
// in hub.disabled_repos, or the operator paused it. The pause is asked here
// too because the status payload can still list a paused repository's issues.
func repoSwitchedOff(cfg *config.Config, full, name string, disabled []string) bool {
	return config.RepoMatchesAny(full, name, disabled) || cfg.IsRepoPaused(full)
}

// repoRefusal names why the whole repository's issues are withheld from
// offer, or nil when they may be offered. It is the connection-independent
// subset of selectTask's repository gates: a disabled repository, a
// repository the contributor identity rules refuse (unsupported forge, a
// Forgejo repository without a scoped credential), a repository inside its
// post-mint-failure cooldown, an archived repository, or one paused by CI
// pressure. Per-connection gates (the relay's repo scope, its declared
// capabilities, its own push holds) are the dispatcher's business and are
// answered there, counted under the same keys.
func (lc *admissionLadder) repoRefusal(repo FrontendRepo) *repoOfferRefusal {
	h := lc.hub
	if h == nil {
		return nil
	}
	if repoSwitchedOff(lc.cfg, repo.Full, repo.Name, lc.disabledRepo) {
		return &repoOfferRefusal{Reason: withheldReasonDisabledRepo}
	}
	if _, _, _, eligible := contributorRepoIdentity(lc.cfg, repo.Full); !eligible {
		return &repoOfferRefusal{Reason: contributorRepoRefusal(lc.cfg, repo.Full)}
	}
	// The remaining three gates run in selectTaskPass's order (CI pressure,
	// archived, mint cooldown) so a repository refused by more than one of
	// them reports the same reason code here and in the relay's filtered
	// counts. The gate set is unchanged; only the tie-break order is.
	if h.ciPressureRelayPaused(repo.Full) {
		return &repoOfferRefusal{Reason: filterCIPressure}
	}
	if h.repoArchived(repo.Full) {
		return &repoOfferRefusal{Reason: filterArchivedRepo}
	}
	if until := h.repoUnmintableUntil(repo.Full, lc.now); !until.IsZero() {
		return &repoOfferRefusal{Reason: withheldReasonRepoUnmintable, Until: until}
	}
	return nil
}

// admissionOutcome is exactly one of: an offered ready-work item, an
// operator-parked item (surfaced, never offered, never a withheld row), or a
// refused item with the reason the ladder recorded. A nil on every field
// means the candidate could not be decoded — the same silence the ladder
// itself has always had for an undecodable entry.
type admissionOutcome struct {
	offered  *ReadyQueueItem
	heldItem *ReadyQueueItem
	withheld *AdmissionWithheldItem
}

// classifyCandidate is the ONE entry point every offerability surface calls:
// the repository-level refusal first (every issue in a refused repository is
// withheld for the same connection-independent reason), then the per-issue
// ladder. Folding the repo gate into the same call means a future caller of
// the ladder cannot apply classifyIssue alone and quietly re-introduce the
// defect this file exists to fix (an item advertised by a surface that the
// dispatcher refuses). refusal is the pass's repoRefusal(repo) result, read
// once per repository; passing nil is re-checked rather than trusted, so a
// caller that forgets the per-repository read still gets the repo gate (at
// the cost of one repo-level read per item).
func (lc *admissionLadder) classifyCandidate(repo FrontendRepo, issue map[string]any, ref worksource.Ref, refusal *repoOfferRefusal) admissionOutcome {
	if refusal == nil {
		refusal = lc.repoRefusal(repo)
	}
	if refusal != nil {
		w := lc.withholdRefusal(repo, issue, ref, refusal)
		return admissionOutcome{withheld: &w}
	}
	return lc.workerVerdictGate(repo, issue, ref, lc.classifyIssue(repo, issue, ref))
}

// issueOffer is the one answer to "is this issue on offer to a worker?" for the
// issue lane, its claim and the board's row, so a row never reads Actionable
// while the lane withholds it for a reason the row does not know. The standing
// labels run before the ladder: the lane names them by the label a person sees.
func (lc *admissionLadder) issueOffer(repo FrontendRepo, issue map[string]any, ref worksource.Ref, refusal *repoOfferRefusal) admissionOutcome {
	if refusal == nil {
		refusal = lc.repoRefusal(repo)
	}
	if refusal == nil {
		if reason, ok := standingLabelReason(issue, lc.hub.standingDirectionAt(repo.Full, ref.Number)); ok {
			w := newWithheldItem(withheldCandidateFrom(repo.Full, ref, issue), reason)
			return admissionOutcome{withheld: &w}
		}
	}
	return lc.classifyCandidate(repo, issue, ref, refusal)
}

// withholdRefusal projects one repository-level refusal onto a candidate row.
// It is the single definition of that projection, so the three surfaces (and
// any future one) cannot disagree about how a refused repository is worded.
func (lc *admissionLadder) withholdRefusal(repo FrontendRepo, issue map[string]any, ref worksource.Ref, refusal *repoOfferRefusal) AdmissionWithheldItem {
	return withheldCooldownItem(withheldCandidateFrom(repo.Full, ref, issue), refusal.Reason, refusal.Until)
}

// classifyIssue runs the per-issue admission ladder ONCE for one candidate:
// the same gates, in the same order, with the same reason codes, that
// admissionQueueSnapshot applied inline and selectTask enforces on the
// assignment path. It is a pure classification over the snapshot state —
// nothing is leased, claimed, minted or written.
//
// staleClaimAdmission (stalled_claim_lane.go) re-runs this ladder's
// per-issue gates for a board row that no longer sits in the actionable
// band, so it has no enumeration envelope to run the whole ladder on: a
// per-issue gate added here must be mirrored there by hand, or the
// scanner's stale-claim takeover will offer a row the ladder refuses.
//
// Gate order (deliberately unchanged from the queue sweep):
//
// A standing owner direction on the issue (standingDirectionAt, #25980)
// sets aside the flagged-tracker hold of step 1, a no_work_needed verdict of
// step 3 recorded before it, and in step 5 a merged claim older than it and
// the churn hold; see contribute_owner_direction.go.
//
//  0. operator hold (#queue-hold) — parked, surfaced, never offered;
//  1. umbrella / owner-only exclusion (#19078), then the tracker hold, then
//     the rest of a partly done issue (partialRemainderHold);
//  2. remembered live-gate refusal (#23488);
//  3. completion cooldown, live no_work_needed verdict, failure cooldown;
//  4. live issue hold (#23609) — a contributor is on it right now;
//  5. the contributor-neutral admission decision (#8380 claims, #3768
//     open-PR claims, churn, workflow labels, dependencies, owner grace);
//  6. the hub's title/author/label contribute filters, then skip-assigned.
func (lc *admissionLadder) classifyIssue(repo FrontendRepo, issue map[string]any, ref worksource.Ref) admissionOutcome {
	h := lc.hub
	if h == nil {
		return admissionOutcome{}
	}
	itemKey := ref.Key()
	// Operator HOLD (#queue-hold): a parked issue is never offered. It is
	// still surfaced (tagged Held) so the operator can see and Resume it, so
	// it is not a withheld row either.
	if _, isHeld := lc.held[itemKey]; isHeld {
		title, _ := issue["title"].(string)
		url, _ := issue["url"].(string)
		held := ReadyQueueItem{
			Repo:       repo.Full,
			Number:     ref.Number,
			Key:        itemKey,
			SourceType: ref.SourceType,
			ExternalID: ref.ExternalID,
			Title:      title,
			URL:        url,
			Labels:     stringSliceFromAny(issue["labels"]),
			Held:       true,
			HeldReason: lc.holdReasons[itemKey],
		}
		return admissionOutcome{heldItem: &held}
	}
	cand := withheldCandidateFrom(repo.Full, ref, issue)
	// #19078: umbrella and owner-only issues are refused; a tracker goes
	// through the tracker rule, which also holds a parent with open
	// sub-issues.
	if reason, _ := h.contributorExclusion(repo.Full, issue); reason != "" && reason != withheldReasonTracker {
		w := newWithheldItem(cand, reason)
		return admissionOutcome{withheld: &w}
	}
	// A standing owner direction makes a flagged tracker work and sets
	// aside the verdicts and claims older than it (#25980); the stage
	// record the board derived from is the one source for it.
	directionAt := h.standingDirectionAt(repo.Full, ref.Number)
	if hold := h.trackerHoldFor(repo.Full, ref.Number, issue); hold.held {
		w := withheldTrackerItem(cand, hold)
		return admissionOutcome{withheld: &w}
	}
	labels := stringSliceFromAny(issue["labels"])
	if reason, detail, held := h.partialRemainderHold(repo.Full, ref.Number, issue); held {
		w := newWithheldItem(cand, reason)
		if detail != "" {
			w.Detail = detail
		}
		return admissionOutcome{withheld: &w}
	}
	// The live assign gate refused this item on a recent read and the
	// remembered refusal is still in force: selection skips it without
	// another forge read (#23488).
	if gateReason, until, gateBlocked := h.assignBlockedRefusal(itemKey, lc.now); gateBlocked {
		w := withheldCooldownItem(cand, withheldReasonLiveGate, until)
		if gateReason != "" && !until.IsZero() {
			w.Detail = fmt.Sprintf("%s until %s — %s", withheldReasonLabel(withheldReasonLiveGate), until.UTC().Format("15:04 MST"), gateReason)
		}
		return admissionOutcome{withheld: &w}
	}
	if h.isTaskInCooldownKey(itemKey) {
		idle, hasIdle := h.idleCompletionKey(itemKey)
		w := withheldCooldownIdleItem(withheldCooldownItem(cand, withheldReasonCooldown, h.cooldownExpiryKey(itemKey)), idle, hasIdle)
		return admissionOutcome{withheld: &w}
	}
	// #3987: a live no_work_needed verdict withholds the issue until it
	// changes again.
	if h.isSuppressedByNoWorkVerdictKey(itemKey, issueUpdatedAtFromMap(issue)) && !h.noWorkVerdictPredatesDirection(itemKey, directionAt) {
		if rec, ok := h.noWorkVerdictRecordKey(itemKey); ok {
			w := withheldNoWorkVerdictItem(cand, rec)
			return admissionOutcome{withheld: &w}
		}
		w := newWithheldItem(cand, withheldReasonNoWorkNeeded)
		return admissionOutcome{withheld: &w}
	}
	if h.isTaskInFailureCooldownKey(itemKey) {
		w := withheldCooldownItem(cand, withheldReasonFailureCooldown, h.failureCooldownExpiryKey(itemKey))
		if h.simpleWorkflow() {
			w = newWithheldItem(cand, withheldReasonFailureCooldown)
			w.Detail = simpleTurnsSpentDetail
		}
		return admissionOutcome{withheld: &w}
	}
	if hold, isActive := lc.active[itemKey]; isActive {
		w := withheldHoldItem(cand, hold)
		return admissionOutcome{withheld: &w}
	}
	issueClaim, claimed := h.claimFromIssueMap(issue, lc.now)
	reporter, reporterHuman, reporterAssociation := reporterFieldsFromIssueMap(issue)
	closesOnNextRun, authorCommentedAt, waitForRunDecidedAt := closesOnNextRunFromIssueMap(issue)
	decision := h.evaluateContributorNeutralAdmission(lc.sweep, contributorAdmissionCandidate{
		repoFull:   repo.Full,
		repoName:   repo.Name,
		number:     ref.Number,
		ref:        ref,
		labels:     labels,
		dependsOn:  dependenciesFromIssueMap(issue),
		issueClaim: issueClaim,
		claimed:    claimed,
		createdAt:  issueCreatedAtFromMap(issue),
		// author_trusted rides on the enumerated envelope
		// (github.Issue.AuthorTrusted); absent reads as untrusted.
		authorTrusted: issueAuthorTrustedFromMap(issue),

		author:              reporter,
		authorIsHuman:       reporterHuman,
		authorAssociation:   reporterAssociation,
		closesOnNextRun:     closesOnNextRun,
		authorCommentedAt:   authorCommentedAt,
		waitForRunDecidedAt: waitForRunDecidedAt,
		directionAt:         directionAt,
	})
	if !decision.admitted {
		w := withheldFromAdmissionDecision(cand, decision)
		return admissionOutcome{withheld: &w}
	}
	title, _ := issue["title"].(string)
	url, _ := issue["url"].(string)
	author, _ := issue["author"].(string)
	lane, _ := issue["lane"].(string)
	assignees := stringSliceFromAny(issue["assignees"])
	if lc.cfg != nil {
		hub := lc.cfg.HubView()
		if decision := rejectingContributorFilter(hub, repo.Full, title, author, labels, issueAuthorTrustedFromMap(issue)); !decision.Admitted() {
			w := withheldFilterItem(cand, decision)
			return admissionOutcome{withheld: &w}
		}
		// Own-work is per-contributor and this ladder is anonymous by
		// construction: an issue assigned solely to OTHERS is skipped when
		// the toggle is on, exactly as the shared queue projection does.
		if hub.ContributeSkipAssignedToOthers && assignedToOthers(assignees, "") {
			w := withheldAssignedItem(cand, assignees)
			return admissionOutcome{withheld: &w}
		}
	}
	offered := ReadyQueueItem{
		Repo:           repo.Full,
		Number:         ref.Number,
		Key:            itemKey,
		SourceType:     ref.SourceType,
		ExternalID:     ref.ExternalID,
		Title:          title,
		URL:            url,
		Labels:         labels,
		Lane:           lane,
		UnparkDecision: stringFromAny(issue["unpark_decision"]),
		requiresClose: h.closeCapabilityRequired(labels,
			stringFromAny(issue["unpark_decision"]), directionAt),
		RemainderAsk: h.partialRemainderAsk(repo.Full, ref.Number, labels),
	}
	return admissionOutcome{offered: &offered}
}

// filteredMapKeys are the task_unavailable.filtered keys (#19052): the wire
// vocabulary a relay already renders ("3 claimed by an open PR or another
// holder", "1 trackers or owner-only issues", "1 claimed by another
// worker"). withheldFilteredKey maps a ladder reason onto it so the role-work
// withheld list speaks the relay's own strings rather than a second
// vocabulary.
var filteredMapKeys = map[string]bool{
	filterDisabledRepo: true, filterUnsupportedForge: true,
	filterMissingForgejoCredential: true, filterForgejoCapabilityRequired: true,
	filterForgejoTierIneligible: true, filterForgejoExternalUnsupported: true,
	filterOperatorHold: true, filterCooldown: true, filterNoWorkVerdict: true,
	filterFailureCooldown: true, filterReclaimCooldown: true, filterInFlight: true,
	filterAdmission: true, filterExcluded: true, filterRoleMismatch: true,
	filterConfigFilter: true, filterAssignedToOthers: true, filterLiveGate: true,
	filterClosePermission: true,
	filterArchivedRepo:    true, filterCIPressure: true, filterRepoOutOfScope: true,
	filterRepoPushHold: true, taskUnavailableRepoUnmintable: true,
	filterForkArchived: true,
}

// withheldFilteredKey maps one ladder refusal code onto the
// task_unavailable.filtered key selectTask counts the same refusal under —
// the string the relay already prints. Ladder codes that ARE filtered keys
// (the repository gates, the live gate) pass through unchanged.
func withheldFilteredKey(reason string) string {
	if spec, ok := laneWithheldReasons[reason]; ok {
		return spec.filtered
	}
	switch reason {
	case withheldReasonTracker, withheldReasonUmbrella, withheldReasonHumanOnly:
		return filterExcluded
	case withheldReasonInFlight, withheldReasonOwnerWorking, withheldReasonHumanClaim, withheldReasonInPodAdjudicator:
		return filterInFlight
	case withheldReasonAuthorDirection:
		// The row waits for one named contributor's own machinery, the
		// same class of hold an owner_working row is.
		return filterInFlight
	case withheldReasonCooldown:
		return filterCooldown
	case withheldReasonNoWorkNeeded, withheldReasonPRSuperseded, withheldReasonPRNoWorkNeeded:
		// The fix lanes' nothing-to-push withholds are the same class as an
		// issue's standing verdict: a worker already said there is no work.
		return filterNoWorkVerdict
	case withheldReasonFailureCooldown:
		return filterFailureCooldown
	case withheldReasonContributorFilter:
		return filterConfigFilter
	case withheldReasonAssignedToOther:
		return filterAssignedToOthers
	case withheldReasonReviewSettled, withheldReasonAdjudicated:
		// Not offered at all: the aggregate verdict already answered this
		// head. "excluded" is the relay's existing key for that class.
		return filterExcluded
	case withheldReasonNoProgress:
		// Not offered at all on this head: the lane's turns on it are spent.
		return filterExcluded
	case withheldReasonReviewStage, withheldReasonReviewRedCI, withheldReasonReviewChecksRunning, withheldReasonReviewHeadMoved, withheldReasonReviewOwnPR, withheldReasonReviewNotGranted:
		// Not offered to this reviewer at all: the head is out of the review
		// lane, or a verdict on it would be refused. Same class as above.
		return filterExcluded
	case withheldReasonRecommended, withheldReasonChecksRunning, withheldReasonReviewRunning, withheldReasonNoAnswer:
		// The your-turn lane's withholds: the adjudicator already answered
		// this revision, CI or review still own it, or its turns are spent.
		// Not offered at this head — the same class as the review lane's own
		// busy rows above, never a claim by another holder.
		return filterExcluded
	case fixingWithheldTaken:
		// A stage-070 pull request somebody is fixing right now.
		return filterInFlight
	case fixingWithheldSharedCI, fixingWithheldBaseRed, fixingWithheldInfraGate, fixingWithheldCINotReady,
		fixingWithheldForkUnpushable, fixingWithheldAuthorEngaged, fixingWithheldHumanAuthor, fixingWithheldBotAuthor,
		fixingWithheldHeld, fixingWithheldNoFixableSignal:
		// A stage-070 pull request no fixer may take: not the hive's to
		// repair, or nothing on it to repair yet.
		return filterExcluded
	case withheldReasonMergeTrainWaits:
		// A train member waiting for its front is not offered to any worker
		// until its turn: the same class as the other exclusions.
		return filterExcluded
	}
	if filteredMapKeys[reason] {
		return reason
	}
	// Every admission-decision reason — open-PR and issue claims, merged
	// claims, churn, workflow labels, owner grace, dependencies — counts
	// under claimed_by_pr, exactly as selectTask counts
	// evaluateContributorNeutralAdmission refusals.
	return filterAdmission
}

// withheldShortPhrase is the scannable clause a row-level badge or a lane
// answer carries for one withheld item: "covered by #152", "tracker",
// "claimed by @Karibhou". It names the evidence, not just the code, so an
// operator can act without opening the Withheld panel.
func withheldShortPhrase(w AdmissionWithheldItem) string {
	if spec, ok := laneWithheldReasons[w.Reason]; ok {
		return spec.short
	}
	switch w.Reason {
	case contributorAdmissionReasonOpenPRClaim, contributorAdmissionReasonOpenPRLinked:
		if n := withheldClaimPRNumber(w.ClaimURL); n > 0 {
			return fmt.Sprintf("covered by #%d", n)
		}
		return "covered by an open pull request"
	case contributorAdmissionReasonMergedPRClaim, contributorAdmissionReasonMergedClaimStale:
		if n := withheldClaimPRNumber(w.ClaimURL); n > 0 {
			return fmt.Sprintf("fixed by merged PR #%d", n)
		}
		return "fixed by a merged pull request"
	case contributorAdmissionReasonIssueClaim:
		if w.ClaimedBy != "" {
			return "claimed by @" + strings.TrimPrefix(w.ClaimedBy, "@")
		}
		return "claimed by someone"
	case withheldReasonTracker:
		return "tracker"
	case withheldReasonUmbrella:
		return "umbrella"
	case withheldReasonHumanOnly:
		return "owner-only"
	case withheldReasonInFlight:
		if w.ClaimedBy != "" {
			return "claimed by @" + strings.TrimPrefix(w.ClaimedBy, "@")
		}
		return "already in flight"
	case withheldReasonHumanClaim:
		if w.ClaimedBy != "" {
			return "claimed by @" + strings.TrimPrefix(w.ClaimedBy, "@") + " (a person)"
		}
		return "claimed by a person"
	case withheldReasonOwnerWorking:
		return "owner is working it"
	case withheldReasonNoProgress:
		return "no progress on this head"
	case filterOperatorHold:
		return "operator hold"
	case withheldReasonCooldown:
		return "cooldown"
	case withheldReasonFailureCooldown:
		if w.Detail == simpleTurnsSpentDetail {
			return "worker turns spent"
		}
		return "failure cooldown"
	case withheldReasonRepoUnmintable:
		return "repo token mint failed"
	case filterArchivedRepo:
		return "repository archived"
	case filterCIPressure:
		return "CI pressure"
	case withheldReasonDisabledRepo:
		return "repository disabled"
	case withheldReasonAssignedToOther, filterAssignedToOthers:
		if len(w.Assignees) > 0 {
			return "assigned to @" + strings.TrimPrefix(w.Assignees[0], "@")
		}
		return "assigned to someone else"
	case withheldReasonClosePermission:
		return "awaiting a close-capable worker"
	case withheldReasonReviewSettled:
		return "already reviewed"
	case withheldReasonReviewStage:
		return "not in a review stage"
	case withheldReasonReviewRedCI:
		return "checks failing"
	case withheldReasonReviewChecksRunning:
		return "checks still running"
	case withheldReasonReviewHeadMoved:
		return "a new commit replaced this head"
	case withheldReasonReviewOwnPR:
		return "the reviewer's own pull request"
	case withheldReasonReviewNotGranted:
		return "repository not in the review grant"
	case withheldReasonPRSuperseded:
		return "reported superseded"
	case withheldReasonPRNoWorkNeeded:
		return "nothing to push at this head"
	case withheldReasonAuthorDirection:
		if w.ClaimedBy != "" {
			return "direction for @" + strings.TrimPrefix(w.ClaimedBy, "@")
		}
		return "author's recorded direction"
	case withheldReasonMergeTrainWaits:
		return "waiting member of a merge train"
	case withheldReasonAdjudicated:
		return "already adjudicated"
	case withheldReasonInPodAdjudicator:
		return "in-pod adjudicator"
	case withheldReasonRecommended:
		return "already recommended"
	case withheldReasonChecksRunning:
		return "checks still running"
	case withheldReasonReviewRunning:
		return "review still running"
	case withheldReasonNoAnswer:
		return "turns spent without an answer"
	case withheldReasonContributorFilter, filterConfigFilter:
		return "filtered out"
	case withheldReasonNoWorkNeeded, filterNoWorkVerdict:
		return "nothing to do"
	// The repository-level refusal codes repoRefusal and selectTask count
	// under the same keys (the filteredMap vocabulary): a wire key that
	// reaches a lane or board row must render words in the same register as
	// the codes above, never its raw snake_case (the register mismatch this
	// ladder exists to remove). missing_forgejo_credential is the one
	// repoRefusal emits that no other vocabulary carries.
	case filterMissingForgejoCredential:
		return "no forgejo credential"
	case filterForgejoCapabilityRequired:
		return "forgejo capability required"
	case filterForgejoTierIneligible:
		return "forgejo tier ineligible"
	case filterForgejoExternalUnsupported:
		return "forgejo execution unsupported"
	case filterReclaimCooldown:
		return "reclaim cooldown"
	case filterAdmission:
		return "claimed by another holder"
	case filterExcluded:
		return "excluded"
	case filterRoleMismatch:
		return "role mismatch"
	case filterRepoOutOfScope:
		return "outside the connection's repo scope"
	case filterRepoPushHold:
		return "repository push hold"
	case filterForkArchived:
		return "your fork is archived"
	}
	if tag, ok := withheldReasonTags[w.Reason]; ok {
		return strings.ToLower(tag)
	}
	return w.Reason
}

// withheldClaimPRNumber extracts the pull request number from a claim's PR
// URL ("https://forge/owner/repo/pull/152"), or 0 when the URL carries none.
// The number is what a row-level phrase names — "covered by #152" — because
// the operator reads numbers, not URLs.
func withheldClaimPRNumber(prURL string) int {
	u := strings.TrimSuffix(strings.TrimSpace(prURL), "/")
	if u == "" {
		return 0
	}
	if i := strings.LastIndex(u, "/"); i >= 0 {
		if n, err := strconv.Atoi(u[i+1:]); err == nil && n > 0 {
			return n
		}
	}
	return 0
}
