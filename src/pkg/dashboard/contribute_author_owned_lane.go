package dashboard

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github/automerge"
)

// Author-owned rework in the shared clanker lane.
//
// The stage-ladder RFC (hivecommons/hive#25724) is the design context this rule
// follows, not the request that produced it: the request is the measured
// scanner starvation below.
//
// Measured live (2026-12-20): the board showed a dozen pull requests parked at
// stage/072-returned-to-contributor with captions like "author-owned —
// @clubanderson remains the owner; human availability is unknown", and none of
// them was counted in GET /api/contribute/role-work?role=scanner — not even in
// lane_total. They sat outside every role lane: the issue lane lists issues,
// and the fix lane lists only what the fix queue carries, which for an author
// with no contributor profile here means nothing at all (Nudge: "External
// contributor: GitHub comment only").
//
// The ownership rule was doing the starving. An item returned to a contributor
// belongs to that contributor's own clanker while it is live, but an owner
// identity that posts from another machine (or from none) has no live relay
// here, and the rework then had no lane to reach. This file is the lane's half
// of the rule: an author-owned rework row is counted in lane_total and offered
// to the shared clanker lane when the owner has no live presence here or the
// owner is a clanker identity, and it is withheld with the distinct reason
// owner_working (never silently dropped) when the owner's own live clanker is
// on it. The caption reads the same two helpers
// (stageTrackerAuthorOwnedLaneOfferable, stageTrackerAuthorOwnedOwnerWorking),
// so the board and the lane cannot disagree.

// authorOwnedLaneItemKey is the dedupe key between the fix queue and the
// author-owned rework list: the canonical repository spelling plus the number.
func authorOwnedLaneItemKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", normalizeClankerLaneRepo(repo), number)
}

// authorOwnedReworkItem reports whether a tracker row is an author-owned PR:
// its author is one of this hive's owners, the same check the delegated
// decision uses. The recorded author-is-person adoption refusal is NOT part of
// this test: the engine classifies every human author that way, external
// contributors included, and those PRs must stay on the comment-only path
// (`Nudge`: "External contributor: GitHub comment only") and behind #15202's
// explicit operator Adopt. Widening the lane to them would hand a credentialed
// clanker session an untrusted contributor's branch (hivecommons/hive#25844
// review).
func (s *Server) authorOwnedReworkItem(it StageTrackerItem) bool {
	return s.delegatedOwnerLogin(it.Author)
}

// authorOwnedReworkLaneItems lists the author-owned rework rows the shared
// lane offers, and withholds the ones a live, non-clanker owner is working.
// queued holds the fix queue's keys for this response, so an item is never
// listed twice. Rows the tracker cannot describe yet are simply absent: an
// unavailable tracker offers nothing rather than guessing.
//
// trackerItems and ok are the caller's one read of the tracker
// (contributeTrackerItems), which the fix lane also takes its PR labels from.
func (s *Server) authorOwnedReworkLaneItems(trackerItems []StageTrackerItem, ok bool, role string, queued map[string]bool, now time.Time) (items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld) {
	if !ok {
		return nil, nil
	}
	presence := s.stageTrackerPresence()
	claims := s.clankerLaneClaims()
	baseOnlyLast := s.reworkBaseOnlyLastEnabled()
	items = []clankerRoleWorkItem{}
	withheld = []clankerRoleWorkWithheld{}
	for _, it := range trackerItems {
		if it.Kind != "pr" {
			continue
		}
		key := authorOwnedLaneItemKey(s.canonicalLaneRepo(it.Repo), it.Number)
		if queued[key] {
			continue
		}
		verdict := s.authorOwnedReworkLaneVerdict(it, role, presence, claims)
		if verdict.skip {
			continue
		}
		queued[key] = true
		if verdict.withheldReason != "" {
			row := AdmissionWithheldItem{
				Repo: it.Repo, Number: it.Number, Title: it.Title, URL: it.URL,
				Reason: verdict.withheldReason, Detail: verdict.detail,
			}
			// An in-flight rework names its holder structurally too, not only
			// in the detail sentence.
			if it.Rework != nil && it.Rework.State == reworkStateInProgress {
				row.ClaimedBy = it.Rework.Actor
			}
			withheld = append(withheld, clankerWithheldRow(row))
			continue
		}
		if !verdict.admitted {
			continue
		}
		item := clankerRoleWorkItem{
			Source:       clankerLaneSourceRework,
			Role:         role,
			Repo:         it.Repo,
			Number:       it.Number,
			HeadSHA:      it.Head,
			Title:        it.Title,
			URL:          it.URL,
			Author:       it.Author,
			Stage:        it.StageLabel,
			AgeMinutes:   authorOwnedLaneAgeMinutes(it, now),
			PriorityTier: prPriorityTier,
			ClaimKey:     clankerLaneClaimKey(role, it.Repo, it.Number),

			priorityLabels: it.Labels,
		}
		// The hive's own PR, offered to any worker that can push it
		// (hivecommons/hive#26253): the row says so, and rework whose only
		// problem is its base is marked so the shared order puts it after
		// rework with a defect of its own.
		item.HiveAuthored = s.hiveAuthoredLaneRow(it)
		if verdict.parkedFix != "" {
			item.RebaseOnly, item.CIOnly = verdict.parkedFix == parkedFixRebase, verdict.parkedFix == parkedFixCI
			item.Title = parkedFixTitle(verdict.parkedFix, it.Title)
			item.HiveAuthored = s.hiveAuthoredReworkEnabled() && s.hiveAuthoredReworkItem(it)
		}
		item.reworkAsk = laneReworkAsk(it)
		item.Title = s.takeoverTitle(it, item.Title)
		if verdict.finishDraft {
			item.FinishDraft, item.Title, item.reworkAsk = true, finishDraftTitle(it.Title), finishDraftAsk
			item.HiveAuthored = s.hiveAuthoredReworkEnabled() && s.hiveAuthoredReworkItem(it)
		}
		// Overdue is never a resting state (hivecommons/hive#27710): a row on
		// offer past its limit is handed out first, so the next worker that
		// frees up takes it instead of the offer resting behind newer work.
		item.offerOverdue = s.stageTrackerOfferPastLimit(it, now)
		item.BaseOnly = baseOnlyLast && stageTrackerReworkDefects(it).baseOnly()
		if claims != nil {
			if claim, ok := claims.claimRecord(role, it.Repo, it.Number); ok {
				item.ClaimedBy = claim.Holder
				item.ClaimedSince = laneClaimWireTime(claim.ClaimedAt)
				item.ClaimExpiresAt = laneClaimWireTime(claim.ExpiresAt)
			}
		}
		items = append(items, item)
	}
	return items, withheld
}

// authorOwnedLaneAgeMinutes is the item's creation age for the shared offer
// order; 0 when the tracker does not know it.
func authorOwnedLaneAgeMinutes(it StageTrackerItem, now time.Time) int {
	if it.CreatedAt == nil || it.CreatedAt.IsZero() {
		return 0
	}
	if age := int(now.Sub(*it.CreatedAt).Minutes()); age > 0 {
		return age
	}
	return 0
}

// stageTrackerOfferPastLimit reports a row the lane offers whose offer limit
// (hub.pr_wait_offer_limit, the same deadline `pr_wait` names, computed by
// prWaitOfferDueAt) has passed. A row a lane worker already holds is marked
// too: it is listed first, but the claim gates still refuse a second worker,
// so nothing is handed out twice. The take is due, so the lane hands the row out first
// (arrangeLanePriority) and the row says the step that runs instead of resting
// as a bare offer (hivecommons/hive#27710).
func (s *Server) stageTrackerOfferPastLimit(it StageTrackerItem, now time.Time) bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return false
	}
	quiet := stageTrackerQuietSince(it)
	if quiet.IsZero() {
		// A row that does not say when it last moved gets no deadline from
		// pr_wait either; it is counted there, and offered in the ordinary
		// order here.
		return false
	}
	limit := s.deps.Config.HubView().EffectivePRWaitOfferLimit()
	if limit <= 0 {
		return false
	}
	ownDraftAt, own := s.simpleOwnDraftOfferAt(it)
	return now.After(prWaitOfferDueAt(laterOf(quiet, s.retryOfferedAt(it)), limit, ownDraftAt, own))
}

// claimInAuthorOwnedReworkLane re-reads the tracker at CLAIM time: the item
// must still be an author-owned rework row the shared lane offers, at the same
// stage set the listing read, and not one a live owner is working. known is
// false when the tracker itself could not be read (a build failure, or a
// caller whose context ended while the build was in flight): the lane then
// carries no answer either way.
func (s *Server) claimInAuthorOwnedReworkLane(ctx context.Context, role, repo string, number int) (string, bool, bool) {
	trackerItems, ok := s.contributeTrackerItems(ctx)
	if !ok {
		return "", false, false
	}
	want := normalizeClankerLaneRepo(repo)
	presence := s.stageTrackerPresence()
	claims := s.clankerLaneClaims()
	for _, it := range trackerItems {
		if it.Number != number || it.Kind != "pr" || !laneRepoMatches(it.Repo, want) {
			continue
		}
		if s.authorOwnedReworkLaneVerdict(it, role, presence, claims).admitted {
			return it.Repo, true, true
		}
	}
	return "", false, true
}

// authorOwnedReworkWithheldReason is the claim answer's withheld_reason for an
// author-owned rework row the lane lists as withheld (owner_working, in_flight,
// no_progress): the same verdict, so the refusal names the code the listing's
// withheld row carries. Empty when the item is not such a row — and empty for a
// hive-authored row on purpose: the claim handler's own refusal for those names
// who holds the head (the resident fixer with its agent, the rebase loop),
// words a bare withheld code would drop (hivecommons/hive#26253).
func (s *Server) authorOwnedReworkWithheldReason(ctx context.Context, role, repo string, number int) string {
	trackerItems, ok := s.contributeTrackerItems(ctx)
	if !ok {
		return ""
	}
	want := normalizeClankerLaneRepo(repo)
	presence := s.stageTrackerPresence()
	claims := s.clankerLaneClaims()
	for _, it := range trackerItems {
		if it.Number != number || it.Kind != "pr" || !laneRepoMatches(it.Repo, want) {
			continue
		}
		if s.hiveAuthoredLaneRow(it) {
			continue
		}
		if reason := s.authorOwnedReworkLaneVerdict(it, role, presence, claims).withheldReason; reason != "" {
			return reason
		}
	}
	return ""
}

// authorOwnedLaneVerdict is the ONE admission decision the listing and the
// claim-time re-check share, so the two cannot drift: stage 072 only, this
// hive's owners only, a pushable head, outside the settlement window, not held
// (pushed head still settling, rework its lane holds, operator hold), and
// offerable to the pool. skip means the row is not lane work at all; a
// withheldReason means it IS lane work the lane reports as withheld;
// admitted means the lane offers it.
type authorOwnedLaneVerdict struct {
	admitted       bool
	withheldReason string
	detail         string
	skip           bool
	// parkedFix: a parked row, offered for this one mechanical job alone
	// (parkedFixRebase or parkedFixCI). A live holder's verdict carries it too.
	parkedFix string
	// finishDraft: the hive's own stale draft, offered to be finished or
	// closed (workflow_simple_own_draft.go).
	finishDraft bool
	// draftOfferAt is set when the draft is still inside its idle window.
	draftOfferAt time.Time
	// baseMerge: withheld from this worker because the head is on offer to its
	// author's own relay for a base merge (clanker_lane_base_moved.go).
	baseMerge string
	// takeover: withheld for a decision, but the hive takes the head over
	// first and asks nobody meanwhile (simple_takeover.go).
	// retryAt is when, on takeoverPaused.
	takeover simpleTakeover
	retryAt  time.Time
}

func (s *Server) authorOwnedReworkLaneVerdict(it StageTrackerItem, role string, presence func(string) (automerge.ContributorPresence, bool), claims *clankerLaneClaimStore) authorOwnedLaneVerdict {
	v := s.reworkLaneVerdictOf(it, role, presence, claims)
	if v.admitted {
		if train, held := s.openTrainHold(it.Repo, it.Number); held {
			return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: openTrainHoldDetail(train)}
		}
	}
	return v
}

// openTrainHold reports the open train pull request repo#number is, or is a
// member of. A worker's push would void it, so neither is offered as rework
// (hivecommons/hive#26761).
func (s *Server) openTrainHold(repo string, number int) (int, bool) {
	if s == nil || s.deps == nil || s.deps.GHClient == nil {
		return 0, false
	}
	return s.deps.GHClient.TrainHold(s.canonicalLaneRepo(repo), number)
}

func openTrainHoldDetail(train int) string {
	return "it lands through the open train pull request #" + strconv.Itoa(train) + ": a push now would throw that train's checks away"
}

// reworkLaneVerdictOf is authorOwnedReworkLaneVerdict before the open train
// pull request's hold.
func (s *Server) reworkLaneVerdictOf(it StageTrackerItem, role string, presence func(string) (automerge.ContributorPresence, bool), claims *clankerLaneClaimStore) authorOwnedLaneVerdict {
	if it.heldDuplicateOf() > 0 {
		// Not rework: no push lifts the hold (hivecommons/hive#29023). The
		// check reads the merge gate, which survives the tracker payload's
		// JSON round-trip the claim-time re-check decodes; the unexported
		// duplicateHeldBy does not.
		return authorOwnedLaneVerdict{skip: true}
	}
	if s.simpleWorkflow() {
		return s.simpleReworkLaneVerdict(it, claims)
	}
	if s.hiveAuthoredLaneRow(it) {
		// The hive's own PR in rework (070 or 072) has its own admission
		// rule: no owner presence to wait for, and the resident fixer to
		// keep apart from (hivecommons/hive#26253). With
		// contribute.hive_authored_rework off this branch is never taken and
		// the lane is exactly what it was.
		return s.hiveAuthoredReworkLaneVerdict(it, role, claims)
	}
	if !stageTrackerAuthorOwnedLaneStage(it.Stage) || !s.authorOwnedReworkItem(it) {
		return authorOwnedLaneVerdict{skip: true}
	}
	if it.FromFork && !it.MaintainerCanModify {
		// The hive cannot push to this fork's branch, so no clanker can fix
		// this head in place; the stage engine's fork-rehome path owns it
		// (stageTrackerAdoptable refuses the same heads). Offering it would
		// only hand a worker a task it must refuse.
		return authorOwnedLaneVerdict{skip: true}
	}
	if claims != nil && claims.settledFor(role, it.Repo, it.Number, it.Head) {
		// Released after a push and no new head since: CI/review own it,
		// exactly as the fix lane reads the same window.
		return authorOwnedLaneVerdict{skip: true}
	}
	if row, held := s.laneNoWorkWithheld(claims, it.Repo, it.Number, it.Head, it.Title, it.URL); held {
		// A fixer already found nothing to push on this head
		// (hivecommons/hive#25979): withheld by name until the head moves,
		// and refused at claim time by the same verdict.
		return authorOwnedLaneVerdict{withheldReason: row.Reason, detail: row.Detail}
	}
	if hold := stageTrackerAuthorOwnedLaneHold(it); hold != "" {
		// The head's own work is in flight (a pushed head or a head whose
		// checks still run, a rework its lane already holds, or an operator's
		// hold). Every other takeover surface refuses these heads
		// (stageTrackerAdoptOfferHeld); the lane must too, or a second clanker
		// is handed a mid-work head and pushes onto it
		// (#24915/#24917/#24922).
		return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: stageTrackerReworkHoldDetail(it, hold)}
	}
	if stageTrackerAuthorOwnedOwnerWorking(it, presence) {
		return authorOwnedLaneVerdict{withheldReason: withheldReasonOwnerWorking, detail: withheldReasonLabel(withheldReasonOwnerWorking)}
	}
	if !stageTrackerAuthorOwnedLaneOfferable(it, presence) {
		return authorOwnedLaneVerdict{skip: true}
	}
	if rec, exhausted, _ := claims.noProgressAt(role, it.Repo, it.Number, it.Head); exhausted {
		// The lane already spent its turns on this head and none of them
		// pushed (or a worker said it cannot push here at all). Offering it
		// again only buys the same turn, and the same comment on the pull
		// request, once more (hivecommons/hive#25999): it stays lane work,
		// withheld under its own reason until the head moves.
		return authorOwnedLaneVerdict{withheldReason: withheldReasonNoProgress, detail: clankerLaneNoProgressDetail(rec)}
	}
	return authorOwnedLaneVerdict{admitted: true}
}

// stageTrackerReworkHoldDetail names the holder behind an in-flight rework
// hold, and since when, so a withheld row says WHO is working the head
// instead of only that somebody is. The holder is the dispatch holder the
// tracker recorded (a live one: FixWorkFor no longer reports a dispatch whose
// holder's presence lapsed); a pushed head or an unsettled CI run has no
// holder and keeps the plain hold sentence.
func stageTrackerReworkHoldDetail(it StageTrackerItem, hold string) string {
	if it.Rework == nil || it.Rework.State != reworkStateInProgress || strings.TrimSpace(it.Rework.Actor) == "" {
		return hold
	}
	detail := hold + " · held by @" + it.Rework.Actor
	if it.Rework.Since != nil && !it.Rework.Since.IsZero() {
		detail += " since " + it.Rework.Since.UTC().Format(time.RFC3339)
	}
	return detail
}

// stageTrackerPoolOffered is the board's answer to "does the shared lane offer
// this row?". It asks the same verdict the lane does (for a representative
// role, with the role-agnostic settlement test) so the caption cannot promise
// a pickup a claim would refuse (hivecommons/hive#25844 review).
func (s *Server) stageTrackerPoolOffered(it StageTrackerItem) bool {
	if it.heldDuplicateOf() > 0 {
		// No claim grants a pickup: the row waits for its winner
		// (hivecommons/hive#29023).
		return false
	}
	if _, carried := s.stackCarriedHold(it.Repo, it.Number, it.Head); carried {
		return false
	}
	if s.simpleWorkflow() {
		return s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()).admitted
	}
	if s.hiveAuthoredLaneRow(it) && s.simpleOwnDraft(it) {
		return s.authorOwnedReworkLaneVerdict(it, "", nil, s.clankerLaneClaims()).admitted
	}
	if !stageTrackerAuthorOwnedLaneStage(it.Stage) || !s.authorOwnedReworkItem(it) {
		return false
	}
	if it.FromFork && !it.MaintainerCanModify || stageTrackerAuthorOwnedLaneHold(it) != "" {
		return false
	}
	claims := s.clankerLaneClaims()
	if claims != nil && claims.settledAtHeadAnyRole(it.Repo, it.Number, it.Head) {
		return false
	}
	if _, exhausted := claims.noProgressExhaustedAnyRole(it.Repo, it.Number, it.Head); exhausted {
		// The lane gave up on this head: the caption must not promise a
		// pickup that no claim would be granted (hivecommons/hive#25999).
		return false
	}
	if _, held := s.laneNoWorkWithheld(s.clankerLaneClaims(), it.Repo, it.Number, it.Head, "", ""); held {
		return false
	}
	return stageTrackerAuthorOwnedLaneOfferable(it, s.stageTrackerPresence())
}

// stageTrackerAuthorOwnedLaneHold is the lane's own offering gate for a rework
// row read from the memoised /api/stage-tracker payload.
// stageTrackerAdoptOfferHeld is the canonical gate, but it reads unexported
// fields (ciChecking, ciUnsettled, hiveAuthored, linkedIssueNotPlanned) that do
// not survive the payload's JSON round-trip, so this carries the same legs that
// do: a pushed head the hive has not answered yet, a head whose checks still
// run, a rework its lane already holds, and an operator's hold. Empty means the
// row may be offered.
func stageTrackerAuthorOwnedLaneHold(it StageTrackerItem) string {
	if hold := stageTrackerLanePushHold(it); hold != "" {
		return hold
	}
	if stageTrackerAuthorOwnedCIUnsettled(it) {
		return stageTrackerAdoptHeldCI
	}
	if stageTrackerReworkHeld(it) {
		return stageTrackerAdoptHeldLane
	}
	if slices.Contains(it.Modifiers, modHold) {
		return "a maintainer put a hold on this row; it moves when the hold is released"
	}
	return ""
}

// stageTrackerLaneHeldPushReview is the hold of a pushed head whose checks have
// all finished with none red: the next move on it is the hive's review.
const stageTrackerLaneHeldPushReview = "CI has finished on the pushed head: it waits for the hive to review that head"

// stageTrackerLanePushHold is the push leg of the lane's gate. The row's push
// says only that the current head arrived after the last wait began, and at 070
// it says so until the head changes (stageTrackerPushSettling), so a push alone
// is no evidence that CI runs: read as if it were, it kept red and re-reviewed
// heads from every worker for hours (hivecommons/hive#26558). The CI reading of
// the pushed head decides. With none for this head, or with checks still
// running on it, the push holds as in CI. Once they have finished, a head that
// is already owed another push is offered, and one that is not waits for its
// review and says so.
func stageTrackerLanePushHold(it StageTrackerItem) string {
	if !stageTrackerPushPending(it) {
		return ""
	}
	ci := it.CIActivity
	if it.Push.State != pushStatePushed || !stageTrackerReadOnHead(ci, it.Head) || stageTrackerActivityInMotion(ci) {
		return stageTrackerAdoptHeldCI
	}
	if stageTrackerPushAnswered(it) {
		return ""
	}
	if ci.ChecksTotal == 0 {
		// Nothing has reported yet: the run is still to come.
		return stageTrackerAdoptHeldCI
	}
	return stageTrackerLaneHeldPushReview
}

// stageTrackerReadOnHead reports activity read on exactly this head. A
// missing head on either side is no evidence about the pushed one.
func stageTrackerReadOnHead(a *StageTrackerActivity, head string) bool {
	return a != nil && head != "" && strings.EqualFold(a.Head, head)
}

// stageTrackerActivityInMotion reports a CI reading with checks still to
// finish, red neighbours or not. Merge-gate contexts such as Prow's tide never
// reach the reading (stageTrackerCITestActivity).
func stageTrackerActivityInMotion(a *StageTrackerActivity) bool {
	return a.Active || a.State == "running" || a.State == "queued" || len(a.ChecksPending) > 0
}

// stageTrackerPushAnswered reports that the pushed head is itself owed another
// push: a check on it is red, a reviewer asked for changes on it, or the stage
// engine returned the row to rework after the push landed with a defect a push
// repairs.
func stageTrackerPushAnswered(it StageTrackerItem) bool {
	if ci := it.CIActivity; ci.State == "failing" || ci.ChecksFailed > 0 || len(ci.ChecksFailing) > 0 {
		return true
	}
	if stageTrackerReadOnHead(it.ReviewActivity, it.Head) && it.ReviewActivity.State == "changes_requested" {
		return true
	}
	returned := it.StageSince != nil && it.Push.Since != nil && it.StageSince.After(*it.Push.Since)
	return returned && stageTrackerReworkDefects(it).any()
}

// stageTrackerAuthorOwnedCIUnsettled reports that checks are still running on
// the row's current head. stageTrackerAdoptOfferHeld reads the unexported
// ciChecking/ciUnsettled flags, which are always false after the tracker
// payload's JSON round-trip; the payload's ci_activity is the same reading in
// its exported form (the build maps pr.CIActivity onto it): a running state or
// pending checks with nothing failed yet. A settled red is not unsettled - it
// is the work the lane exists to pick up (hivecommons/hive#25844 review).
func stageTrackerAuthorOwnedCIUnsettled(it StageTrackerItem) bool {
	a := it.CIActivity
	if a == nil || (it.Head != "" && a.Head != "" && !strings.EqualFold(a.Head, it.Head)) {
		return false
	}
	if a.ChecksFailed > 0 || len(a.ChecksFailing) > 0 {
		return false
	}
	return a.State == "running" || a.Active || len(a.ChecksPending) > 0
}
