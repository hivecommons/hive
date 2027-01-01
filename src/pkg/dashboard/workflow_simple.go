package dashboard

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/stallfallback"
	"github.com/hivecommons/hive/pkg/worksource"
)

// The simple workflow (hub.workflow_mode: simple, src/docs/simple-workflow.md).
//
// One rule decides what is on offer: an item that needs a first pull request,
// a fix or a rebase is offered to every worker unless a worker holds a live
// claim on it. The central functions that withhold work ask simpleWorkflow and
// return early; everything the mode needs that they do not already have is in
// this file. In detailed mode nothing here runs.

// The words of a simple-mode row that is not on offer. Each names the stage or
// the holder that has the item.
const (
	simpleHeldHold   = "On hold: a person put a hold on it, and it moves when the hold comes off"
	simpleHeldReview = "In Review: CI on this head has finished green, or its new head is waiting for the review"
	simpleHeldFork   = "The branch is an outside contributor's fork, or a fork nobody here may push to: the hive's adoption carries it, not a worker's push"

	simpleHeldSignOff = "A forward-merge whose sign-off is red on a commit it carries: no push turns it green, so a maintainer merges it"

	simpleHeldReviewRunning = "In Review: a reviewer asked for changes and others are still reading this head. It is offered when they have answered, or 10 minutes after the last answer"

	// simpleUnmovedReason is the reason the loop guard sends an item to Needs
	// decision with.
	simpleUnmovedReason = "workers could not move this"
)

// simpleReviewSettleWait is how long a head whose reviewers have not all
// answered waits after the newest answer. A reviewer that never answers delays
// the fix by this much and no more.
const simpleReviewSettleWait = 10 * time.Minute

// simpleReworkStages are the stages the simple workflow reads as "PR in
// progress": the pull request waits for somebody's push.
var simpleReworkStages = []int{
	stagelabels.Fixing.Number(),
	stagelabels.NeedsAuthor.Number(),
	stagelabels.ReturnedToContributor.Number(),
	stagelabels.AdoptedByHive.Number(),
}

// simpleWorkflow reports whether this hive follows the simple workflow.
func (s *Server) simpleWorkflow() bool {
	return s != nil && s.deps != nil && s.deps.Config != nil && s.deps.Config.HubView().SimpleWorkflow()
}

func (h *ContributeWSHub) simpleWorkflow() bool {
	return h != nil && h.server.simpleWorkflow()
}

// simpleReworkLaneVerdict is the shared lane's admission decision for one pull
// request in simple mode, used by the listing, the claim-time re-check and the
// board's caption alike. A pull request that needs a push is offered whoever
// opened it. What is not offered is waiting on a person (Needs decision, On
// hold), is in CI or Review, or has a live holder. One that waits on a decision
// may still be offered for its conflict or its red checks alone
// (workflow_simple_rebase.go).
func (s *Server) simpleReworkLaneVerdict(it StageTrackerItem, claims *clankerLaneClaimStore) authorOwnedLaneVerdict {
	skip := authorOwnedLaneVerdict{skip: true}
	if stageTrackerSentinelHeld(it) || slices.Contains(it.Modifiers, modUnauthorized) {
		return skip
	}
	// A draft is its author's work in progress and is offered to nobody,
	// except the hive's own once nothing has moved it for its idle limit
	// (workflow_simple_own_draft.go, hivecommons/hive#27329).
	finishDraft := false
	if slices.Contains(it.Modifiers, modDraft) {
		at, own := s.simpleOwnDraftOfferAt(it)
		if !own || simpleLaneNow(claims).Before(at) {
			return skip
		}
		finishDraft = true
	}
	if s.rerunRefusedOnHead(it) {
		_, on := s.prTakeoverLimit()
		switch {
		case !on:
			// No turn of a worker's makes this head green: only a re-run does.
			return authorOwnedLaneVerdict{withheldReason: withheldReasonRerunRefused, detail: rerunRefusedStep}
		case it.FromFork && stageTrackerAuthorOnline(it):
			return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: simpleHeldFreshRun}
		case it.FromFork:
			if how, at := s.simpleTakeoverComing(it, claims); how != takeoverNone {
				return authorOwnedLaneVerdict{withheldReason: completionVerdictNeedsDecision, detail: rerunRefusedStep, takeover: how, retryAt: at}
			}
			return authorOwnedLaneVerdict{withheldReason: withheldReasonRerunRefused, detail: rerunRefusedStep}
		}
		// A branch of the repository: a worker's new commit runs CI again, and
		// its title says that is all there is to do (takeoverTitle).
	}
	parkedFix := s.simpleParkedFix(it)
	if simpleParked(it) && parkedFix == "" {
		return skip
	}
	needsFix, inRework := parkedFix != "" || simpleNeedsFix(it), slices.Contains(simpleReworkStages, it.Stage)
	if !needsFix && !inRework && !finishDraft {
		return skip
	}
	if (it.OnHold || slices.Contains(it.Modifiers, modHold)) && (it.Hold != nil || !stageTrackerLevelGateOnly(it.Labels, it.hiveID)) {
		// ready-for-review alone stops the merge, not the work a review asks for.
		return authorOwnedLaneVerdict{withheldReason: contributorAdmissionReasonHeld, detail: simpleHeldHold}
	}
	// A live holder is on the same job the row would be offered for.
	held := func(detail string) authorOwnedLaneVerdict {
		return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: detail, parkedFix: parkedFix}
	}
	if it.FromFork && (!it.MaintainerCanModify || !s.authorOwnedReworkItem(it) && !s.hiveAuthoredReworkItem(it)) {
		// The push credential's limit, unchanged: no worker pushes a fork it
		// has no right to, and no credentialed session is handed a stranger's
		// branch. A same-repository branch was pushed by somebody who already
		// has write access.
		// Deliberately not held(): nobody is coming for this branch, so the
		// verdict carries no parkedFix and the row keeps asking its question.
		return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: simpleHeldFork}
	}
	if simpleForwardMergeSignOffRed(it) {
		// A forward-merge carries other people's commits, which no fix lane may
		// rewrite (stage_tracker_merge_kinds.go), and its branch is rebuilt on
		// every push to its source, so a worker's answer never outlives a head
		// (hivecommons/hive#27899). Another red check does not change that
		// (hivecommons/hive#27958). No parkedFix: the row keeps asking its
		// question.
		return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: simpleHeldSignOff}
	}
	// Live holders. A lane or relay claim is marked on the row by the listing
	// and refused by the claim itself.
	if it.Rework != nil && it.Rework.State == reworkStateInProgress {
		return held(stageTrackerReworkHoldDetail(it, stageTrackerAdoptHeldLane))
	}
	if it.Rebase != nil && it.Rebase.Delivered {
		return held(hiveReworkHeldRebaseLoop)
	}
	if it.RebaseMerge != nil {
		return held(hiveReworkHeldRebaseMerge)
	}
	if agent, working := hiveAuthoredReworkResidentWorking(it); working && !(it.Remediation.Source == "fix-dispatch" && s.residentFixTurnEnded(it.Repo, it.Number, it.Remediation.Since)) {
		return held(strings.TrimSpace(hiveReworkHeldResidentFixer + " " + agent))
	}
	if claims != nil && !simpleRedOnHead(it) && claims.settledAtHeadAnyRole(it.Repo, it.Number, it.Head) {
		// A worker just pushed this head and nothing on it asks for another
		// push yet: it is in CI.
		return authorOwnedLaneVerdict{withheldReason: withheldReasonSettledAfterPush, detail: stageTrackerAdoptHeldCI}
	}
	if !needsFix {
		switch {
		case stageTrackerAuthorOwnedCIUnsettled(it):
			return held(stageTrackerAdoptHeldCI)
		case finishDraft:
			// A green draft is not in review: nobody reviews a draft.
		case stageTrackerPushPending(it), simpleCIGreen(it):
			return held(simpleHeldReview)
		}
	}
	if parkedFix == "" && simpleReviewStillRunning(it, simpleLaneNow(claims)) {
		return held(simpleHeldReviewRunning)
	}
	// Red only because its base is: no worker can fix it, and nobody is asked
	// (workflow_simple_base_red.go).
	if wait := s.simpleBaseRedWaitFor(it, claims, time.Now()); wait != "" {
		return authorOwnedLaneVerdict{withheldReason: fixingWithheldBaseRed, detail: wait}
	}
	if !finishDraft && s.simpleNothingLeftToFix(it, claims) {
		return held(simpleHeldReview)
	}
	if finding := s.simplePRFinding(it, claims); finding != "" {
		if offer, open := s.baseMergeOffered(claims, it.Repo, it.Number, it.Head); open {
			return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: offer.detail(), baseMerge: offer.detail()}
		}
		how, at := s.simpleTakeoverComing(it, claims)
		if rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number)); how == takeoverNone && rec.CopyOutcomeOf(it.Head).Refused != "" {
			finding += " The hive opens no copy of it: " + rec.CopyOutcomeOf(it.Head).Refused + "."
		}
		return authorOwnedLaneVerdict{withheldReason: completionVerdictNeedsDecision, detail: finding, parkedFix: parkedFix, takeover: how, retryAt: at}
	}
	if !finishDraft {
		// On offer for hub.pr_stuck_after and nobody who can push it came: the
		// hive takes the next step (simple_takeover.go).
		if how, _ := s.simpleTakeoverComing(it, claims); how.elsewhere(it) && how != takeoverAuthorFirst {
			return authorOwnedLaneVerdict{withheldReason: completionVerdictNeedsDecision, detail: simpleHeldTakeover, takeover: how}
		}
	}
	if at := s.redPushRetryAt(it); !finishDraft && simpleLaneNow(claims).Before(at) {
		return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: simpleHeldRetry, takeover: takeoverPaused, retryAt: at}
	}
	if finishDraft && s.simpleOwnDraftSpent(it) {
		v := authorOwnedLaneVerdict{withheldReason: completionVerdictNeedsDecision, detail: simpleUnmovedFinding("push or a close")}
		if _, on := s.prTakeoverLimit(); on {
			v.takeover, v.retryAt = takeoverPaused, s.simpleOwnDraftRetryAt(it) // simpleOwnDraftSpent ends with the pause
		}
		return v
	}
	return authorOwnedLaneVerdict{admitted: true, parkedFix: parkedFix, finishDraft: finishDraft}
}

// simpleForwardMergeSignOffRed reports a forward-merge with a red sign-off on a
// commit it carries, no conflict and no changes requested. No worker's push can
// make it mergeable, whatever else is red: the sign-off needs a person, and the
// branch is rebuilt from its base on every push to its source.
func simpleForwardMergeSignOffRed(it StageTrackerItem) bool {
	if !it.forwardMerge || !it.signOffRed {
		return false
	}
	d := stageTrackerReworkDefects(it)
	return !d.Conflicting && !d.ChangesRequested
}

// simpleLaneNow is the lane's clock: the claim store's, so a test that moves
// the store's clock moves every deadline read with it.
func simpleLaneNow(claims *clankerLaneClaimStore) time.Time {
	if claims != nil {
		return claims.now()
	}
	return time.Now()
}

// simpleNeedsFix reports a pull request whose current head needs a push: it
// conflicts with its base, a check on it is red, or changes were asked for. A
// recorded stage reason older than the last push speaks for the head before
// it, except a conflict, which no CI run ends.
func simpleNeedsFix(it StageTrackerItem) bool {
	d := stageTrackerReworkDefects(it)
	if d.Conflicting {
		return true
	}
	returnedAfterPush := it.StageSince != nil && it.Push != nil && it.Push.Since != nil && it.StageSince.After(*it.Push.Since)
	if (stageTrackerPushPending(it) && !returnedAfterPush) || stageTrackerAuthorOwnedCIUnsettled(it) {
		it.Reason = "" // it is a copy
		d = stageTrackerReworkDefects(it)
	}
	return d.any()
}

// simpleReviewStillRunning reports a pull request in review whose only defect is
// a change request, while other reviewers have not answered on the same head. A
// fix now would miss their findings, and its push would start the review again.
// A conflict or a red check does not wait for the review.
func simpleReviewStillRunning(it StageTrackerItem, now time.Time) bool {
	a := it.ReviewActivity
	if it.Stage != trackerNumberReviewPending || a == nil || !strings.EqualFold(a.State, "changes_requested") ||
		it.Head == "" || !strings.EqualFold(a.Head, it.Head) || a.PerspectivesDone >= a.PerspectivesTotal ||
		a.Since == nil || now.Sub(*a.Since) >= simpleReviewSettleWait {
		return false
	}
	it.ReviewActivity = nil // it is a copy
	return !simpleNeedsFix(it)
}

// simpleRedOnHead reports a defect observed on the row's current head itself: a
// red check, a change request, or needs-rebase. The recorded stage reason is
// left out, since it can predate the head.
func simpleRedOnHead(it StageTrackerItem) bool {
	it.Reason = "" // it is a copy
	return stageTrackerReworkDefects(it).any()
}

// simpleCIGreen reports that every check on the row's current head passed.
func simpleCIGreen(it StageTrackerItem) bool {
	a := it.CIActivity
	return a != nil && a.State == "passing" && it.Head != "" && strings.EqualFold(a.Head, it.Head)
}

// ── The loop guard ──────────────────────────────────────────────────────────
//
// The hand-out count the stage record already keeps (stagelabels.ReworkRequeue)
// is the counter. A pull request is counted per head, so a new commit starts it
// over. An issue has no head: its count is the turns that ended without a pull
// request, and it lapses with the no-PR streak.

// simpleTurnsSpent reports a pull request head that had its full number of
// worker turns and did not move.
func simpleTurnsSpent(rec stagelabels.Record, head string) bool {
	rq := rec.ReworkRequeue
	return rq.PushChecked && rq.Count >= config.SimpleWorkflowMaxUnmovedTurns && (head == "" || strings.EqualFold(rq.Head, head))
}

// laneClaimBooksSimpleTurn reports whether a granted REST lane hand-out books
// the simple-lane turn (and its fix attempt) for repo#number. The simple
// workflow always books. Detailed mode books only a rework hand-out of a pull
// request without a stage record - the hive's own stale draft on the rework
// lane - so a REST claim restarts its idle clock and counts toward the round
// cap, exactly like the relay hand-out does (hivecommons/hive#29304).
func (s *Server) laneClaimBooksSimpleTurn(repo string, number int, reworkRotated bool) bool {
	if s.simpleWorkflow() {
		return true
	}
	if !reworkRotated || s.laneItemIsActionableIssue(repo, number) {
		return false
	}
	// A draft has no stage record to count its turns on.
	_, hasRec := s.stageStoreOrShared().Get(stagelabels.Key(repo, number))
	return !hasRec
}

// simpleLaneClaimed books the turn a REST lane claim starts.
func (s *Server) simpleLaneClaimed(ctx context.Context, repo string, number int, now time.Time) {
	if s.contributeHub == nil {
		return
	}
	head := ""
	if !s.laneItemIsActionableIssue(repo, number) {
		if head = s.lanePRHead(ctx, repo, number); head == "" {
			return
		}
	}
	if s.contributeHub.takeLaneReworkHandout(stagelabels.Key(repo, number), head, now) == filterReworkNoRecord {
		// A draft has no stage record to count its turns on.
		s.simpleBookOwnDraftTurn(repo, number, head, now)
	}
}

// simpleBookIssueTurn books a relay's turn on an issue that ended without a
// pull request, returning when the turn was booked (zero when nothing was
// counted). A pull request's turns are booked when it is handed out.
func (h *ContributeWSHub) simpleBookIssueTurn(itemKey string, now time.Time) time.Time {
	ref, ok := worksource.ParseKey(itemKey)
	if !ok || !ref.IsGitHubIssue() || !h.server.simpleTurnIsOnAnIssue(ref.Repo, ref.Number) {
		return time.Time{}
	}
	h.simpleDropDecidedTurns(itemKey)
	if h.takeLaneReworkHandout(stagelabels.Key(ref.Repo, ref.Number), "", now) != "" {
		return time.Time{}
	}
	return now
}

// simpleDecidedAtKey is when the state workers report on last changed, for a
// stage-record or work-item key: a person's decision, the merge of a pull
// request that did part of the issue, or an agent's finished change whose pull
// request has to wait for an open one (hivecommons/forager#441). What workers
// reported before it no longer counts, so each partial merge puts the rest on
// offer once.
func (h *ContributeWSHub) simpleDecidedAtKey(key string) time.Time {
	ref, ok := worksource.ParseKey(key)
	if !ok || !ref.IsGitHubIssue() {
		return time.Time{}
	}
	at := h.server.itemDecidedAt(ref.Repo, ref.Number)
	if merged := h.partialMergedAt(ref); merged.After(at) {
		at = merged
	}
	if finished := h.claimsLedger().LastPRBlocked(ref.Repo, ref.Number); finished.After(at) {
		at = finished
	}
	return at
}

// simpleCountSinceDecision is rq without the turns a person's decision ended.
func (h *ContributeWSHub) simpleCountSinceDecision(key string, rq stagelabels.ReworkRequeue) stagelabels.ReworkRequeue {
	if rq.Count > 0 && rq.At.Before(h.simpleDecidedAtKey(key)) {
		return stagelabels.ReworkRequeue{}
	}
	return rq
}

// simpleDropDecidedTurns forgets an issue's streak and verdict when a person
// decided after them, so only later turns count (hivecommons/quorum#205 was
// sent back and parked again on a verdict the owner had just answered).
func (h *ContributeWSHub) simpleDropDecidedTurns(itemKey string) {
	if !h.simpleWorkflow() {
		return
	}
	decided := h.simpleDecidedAtKey(itemKey)
	if decided.IsZero() {
		return
	}
	h.completedMu.Lock()
	streak, hasStreak := h.noPRStreaks[itemKey]
	if hasStreak = hasStreak && streak.LastAt.Before(decided); hasStreak {
		delete(h.noPRStreaks, itemKey)
	}
	verdict, hasVerdict := h.noWorkVerdicts[itemKey]
	if hasVerdict = hasVerdict && verdict.RecordedAt.Before(decided); hasVerdict {
		delete(h.noWorkVerdicts, itemKey)
	}
	h.completedMu.Unlock()
	if hasStreak {
		h.saveNoPRStreaks()
	}
	if hasVerdict {
		h.saveNoWorkVerdicts()
	}
}

// simpleBookVanishedTurn counts a turn whose worker went away with the claim
// and left nothing. Only the turn that still held the claim counts, so one
// vanished worker is one turn. Without it hivecommons/forager#335 was taken
// and dropped for hours and nothing said so. A disconnect or lease-expiry
// release no longer reaches here (hivecommons/hive#28632): a worker that went
// away never reported it could not finish, so its claim release puts the
// issue back on offer without spending a turn, and only this path — an agent
// that held its claim past the no-evidence window with no sign of work —
// still books one.
func (h *ContributeWSHub) simpleBookVanishedTurn(itemKey string, now time.Time) time.Time {
	if h.simpleWorkflow() {
		return h.simpleBookIssueTurn(itemKey, now)
	}
	return time.Time{}
}

// simpleTurnLedger remembers who had the last turns on an issue and why the last
// one failed (hivecommons/hive#29157). It decides no count and starts no wait:
// the turns are counted by the stage record, and a worker is passed over only
// while another one is free (simplePassedOver). In memory only; after a restart
// the owner's question does not claim how many workers there were.
type simpleTurnLedger struct {
	mu    sync.Mutex
	turns map[string][]simpleTurn
	// unserved is when each worker last asked for work and got none.
	unserved map[string]time.Time
}

type simpleTurn struct {
	worker, why string
	at          time.Time
}

// note records a turn worker ended on itemKey without a pull request.
func (l *simpleTurnLedger) note(itemKey, worker string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.turns == nil {
		l.turns = map[string][]simpleTurn{}
	}
	for key, turns := range l.turns {
		if at.Sub(turns[len(turns)-1].at) >= noPRStreakResetAfter {
			delete(l.turns, key)
		}
	}
	turns := append(l.turns[itemKey], simpleTurn{worker: worker, at: at})
	l.turns[itemKey] = turns[max(0, len(turns)-config.SimpleWorkflowMaxIssueTurns):]
}

// sayWhy keeps the reason of the turn just noted.
func (l *simpleTurnLedger) sayWhy(itemKey, why string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if turns := l.turns[itemKey]; len(turns) > 0 {
		turns[len(turns)-1].why = why
	}
}

// since is the turns on itemKey that ended after the owner's last decision.
func (l *simpleTurnLedger) since(itemKey string, decided time.Time) []simpleTurn {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(l.turns[itemKey]), func(t simpleTurn) bool { return t.at.Before(decided) })
}

// failureText is a failed run's reason, safe to show: tokens removed, bounded,
// one line, no mention.
func failureText(reason string) string { return workerFindingText(redactTokens(reason)) }

// bookFailedTurn is bookReclaimCooldown for a run that failed: in the simple
// workflow the owner's question, and the comment that asks it, carry its reason.
func (h *ContributeWSHub) bookFailedTurn(identity, itemKey, reason string) {
	h.bookReclaimCooldown(identity, itemKey)
	if h.simpleWorkflow() {
		h.simpleTurns.sayWhy(itemKey, failureText(reason))
	}
}

// bookRefusedHandout keeps identity off an item the hive refused to give it (a
// person holds it, or its draft is on a branch this relay cannot push to). No
// worker had it, so in the simple workflow it is no turn (hivecommons/hive#29157):
// the refusal is read again on the next hand-out.
func (h *ContributeWSHub) bookRefusedHandout(identity, itemKey string) {
	if !h.simpleWorkflow() {
		h.bookReclaimCooldown(identity, itemKey)
	}
}

// simpleAnswered records, for simplePassedOver, that c asked for work and was
// given none.
func (h *ContributeWSHub) simpleAnswered(c *ContributorConnection, answer *WSMessage) *WSMessage {
	if c == nil || !h.simpleWorkflow() || answer == nil || answer.Type != "task_unavailable" {
		return answer
	}
	h.simpleTurns.mu.Lock()
	defer h.simpleTurns.mu.Unlock()
	if h.simpleTurns.unserved == nil {
		h.simpleTurns.unserved = map[string]time.Time{}
	}
	h.simpleTurns.unserved[identityOf(c)] = time.Now()
	return answer
}

// simplePassedOver reports that c had a turn on the issue and did not finish it
// while another worker is free to take it. Free is: connected, idle, asking for
// work, no turn on this issue, and not asked since the turn ended. The next
// time that worker asks it is given the issue, or it cannot take it and is no
// longer in the way. With nobody free, c gets the issue at once.
func (h *ContributeWSHub) simplePassedOver(c *ContributorConnection, itemKey string, now time.Time) bool {
	if c == nil || !h.simpleWorkflow() {
		return false
	}
	had := map[string]time.Time{}
	var last time.Time
	for _, t := range h.simpleTurns.since(itemKey, time.Time{}) {
		had[t.worker], last = t.at, t.at
	}
	if _, mine := had[identityOf(c)]; !mine {
		return false
	}
	h.simpleTurns.mu.Lock()
	asked := maps.Clone(h.simpleTurns.unserved)
	h.simpleTurns.mu.Unlock()
	h.mu.RLock()
	defer h.mu.RUnlock()
	window := h.presenceWindow()
	for _, other := range h.connections {
		if other == c {
			continue
		}
		who := identityOf(other)
		at, asks := asked[who]
		if _, tried := had[who]; tried || !asks || !at.Before(last) || now.Sub(at) > window {
			continue
		}
		other.mu.Lock()
		free := other.currentTask == nil && len(other.fixTasks) == 0 && !other.quotaHeld && !other.loginHeld && !other.busyElsewhere &&
			!other.lastPong.IsZero() && now.Sub(other.lastPong) <= window
		other.mu.Unlock()
		if free {
			return true
		}
	}
	return false
}

// simpleTurnIsOnAnIssue reports whether repo#number is an issue workers take:
// on offer, or off the actionable list only because a worker has it. A turn
// ends while the last status still shows its claim (hivecommons/hive#26985).
func (s *Server) simpleTurnIsOnAnIssue(repo string, number int) bool {
	if s == nil {
		return false
	}
	if s.laneItemIsActionableIssue(repo, number) {
		return true
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return false
	}
	for _, r := range status.Repos {
		if !sameLaneRepo(r.Full, repo) && !sameLaneRepo(r.Name, repo) {
			continue
		}
		for _, raw := range r.NonActionableIssues {
			w, ok := repoWorkIssue(raw)
			if ok && w.Number == number && (w.Bucket == repoWorkBucketClaimed || w.Bucket == repoWorkBucketInProgress) {
				return true
			}
		}
	}
	return false
}

// simpleIssueSpent reports an issue whose worker turns are spent, or whose last
// worker said there is nothing left to do or a person has to act. Only turns
// after the last decision a person recorded count.
func (h *ContributeWSHub) simpleIssueSpent(itemKey string, now time.Time) bool {
	ref, ok := worksource.ParseKey(itemKey)
	if !ok || !ref.IsGitHubIssue() {
		return false
	}
	if _, found := h.simpleIssueFinding(itemKey, now); found {
		return true
	}
	decided := h.simpleDecidedAtKey(itemKey)
	h.completedMu.Lock()
	streak := h.noPRStreaks[itemKey]
	h.completedMu.Unlock()
	if !streak.LastAt.Before(decided) && streak.Count >= config.SimpleWorkflowMaxIssueTurns && now.Sub(streak.LastAt) < noPRStreakResetAfter {
		return true
	}
	rec, _ := h.stageStoreOrShared().Get(stagelabels.Key(ref.Repo, ref.Number))
	return !rec.ReworkRequeue.At.Before(decided) && rec.ReworkRequeue.PushChecked && rec.ReworkRequeue.Count >= config.SimpleWorkflowMaxIssueTurns && now.Sub(rec.ReworkRequeue.At) < noPRStreakResetAfter
}

// simpleParkUnmoved sends one item no worker can move to Needs decision: the
// needs-human label, which carries the owner's decision control, and one
// comment with the finding. A pull request's finding then stays on its head, so
// it is not offered again while the label is on; an item the owner sends back
// starts over. It reports whether it wrote.
func (s *Server) simpleParkUnmoved(ctx context.Context, it StageTrackerItem, store *stagelabels.Store, now time.Time) bool {
	if it.Number <= 0 || it.OnHold {
		return false
	}
	labelled := escalation.HasNeedsHumanLabel(it.Labels)
	key := stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number)
	switch it.Kind {
	case "pr":
		claims, repo := s.clankerLaneClaims(), s.canonicalLaneRepo(it.Repo)
		rec, standing := s.simpleSettlePRFinding(it, labelled, now)
		s.simpleSettleNothingLeft(it, claims, store, now)
		v := s.simpleReworkLaneVerdict(it, claims)
		if v.parkedFix != "" {
			// The row asks its own question already: its turns still count, and
			// once they are spent the head is pinned without a second question.
			labelled = true
			if v.admitted {
				s.logParkedFix(it, v.parkedFix)
			}
			if v.withheldReason != completionVerdictNeedsDecision {
				// On offer, or a worker has it: the count runs on.
				return false
			}
		}
		if v.withheldReason != completionVerdictNeedsDecision {
			if labelled && !simpleConflictsNow(it) {
				// The row asks a person already: only its count is left. A
				// conflict is still offered under the label, so its turns
				// count on.
				store.SetReworkRequeue(key, stagelabels.ReworkRequeue{})
			}
			return false
		}
		if !s.simpleReworkUnheld(it, now) || s.simpleAwaitsCIRerun(it, now) {
			return false
		}
		switch {
		case !standing:
			// The turns are spent. Pin that to the head before the count starts
			// over: needs-human alone does not keep a pull request that needs a
			// push off the lanes (hivecommons/crux#222).
			claims.recordNoWork(repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeUnmoved, Asked: labelled,
				Seen: &clankerLaneHeadSignals{Conflict: simpleConflictsNow(it)}})
			rec, standing = claims.noWorkAtHead(repo, it.Number, it.Head)
		case rec.Outcome == clankerLaneOutcomeNotWritable && !rec.TurnsSpent:
			// A "may not push" report binds its reporters alone, so spent turns
			// are pinned on it: the count starts over below
			// (hivecommons/hive#28233).
			if srec, _ := store.Get(key); simpleTurnsSpent(srec, it.Head) {
				claims.changeNoWork(repo, it.Number, rec, func(k string, cur clankerLaneNoWork) {
					cur.TurnsSpent = true
					claims.noWork[k] = cur
				})
				rec.TurnsSpent = true
			}
		}
		if labelled || !rec.ParkedAt.IsZero() {
			store.SetReworkRequeue(key, stagelabels.ReworkRequeue{})
			return false
		}
		// The hive does not ask for a step it may take itself: where "Let
		// hive decide" would only send the pull request back to be rebased
		// or to get CI green, it does that now (simple_auto_action.go).
		// Neither step delivers a workflow change no worker can push
		// (hivecommons/hive#28151).
		// Nor does either make a push no worker may make (simple_takeover.go).
		if !v.takeover.elsewhere(it) && s.simpleWorkflowsFinding(it) == "" && s.simpleActBeforeAsking(ctx, it, rec, standing, store, now) {
			return true
		}
		// Nor does it ask while another worker, or the hive itself, may still
		// take the pull request over (simple_takeover.go).
		if v.takeover != takeoverNone {
			return s.simpleTakeOver(ctx, it, rec, v.takeover, store, now)
		}
		if !s.parkUnmoved(ctx, it, v.detail) {
			return false
		}
		// The ledger says this needs-human is the hive's own, so the
		// adjudicator's clearance can lift it (liftStallFallbackNeedsHuman).
		// The outcome rides along, so the settled lift can tell a finding a
		// new green head answers from one only a person can.
		store.NoteStallFallback(key, simpleUnmovedReason, it.Head, string(simpleUnmovedAction), simpleParkOutcome(rec), config.SimpleWorkflowMaxUnmovedTurns, now)
		store.SetReworkRequeue(key, stagelabels.ReworkRequeue{})
		if standing {
			claims.changeNoWork(repo, it.Number, rec, func(k string, cur clankerLaneNoWork) {
				cur.ParkedAt = now
				claims.noWork[k] = cur
			})
		}
		return true
	case "issue":
		itemKey := worksource.Ref{Repo: s.canonicalLaneRepo(it.Repo), Number: it.Number}.Key()
		finding, park := s.simpleParkIssue(it, itemKey, labelled, now)
		if !park || !s.parkUnmoved(ctx, it, finding) {
			return false
		}
		if _, found := s.contributeHub.simpleIssueFinding(itemKey, now); found {
			s.contributeHub.editNoWorkVerdict(itemKey, func(r *noWorkVerdictRecord) { r.ParkedAt = now })
			s.contributeHub.simpleForgetCounts(itemKey)
		} else {
			s.contributeHub.simpleKeepUnmoved(itemKey, finding, now)
		}
		return true
	}
	return false
}

// simpleReworkUnheld reports that nobody works on the item now, neither a lane
// worker nor a relay from the fix queue, and that no relay is being handed it: a
// worker on its last allowed turn finishes it first.
func (s *Server) simpleReworkUnheld(it StageTrackerItem, now time.Time) bool {
	repo := s.canonicalLaneRepo(it.Repo)
	if s.contributeHub.fixHandoutOpen(repo, it.Number, now) {
		return false
	}
	_, fixing := s.contributeHub.liveFixDispatchFor(repo, it.Number, now)
	want := normalizeClankerLaneRepo(repo)
	for _, c := range s.clankerLaneClaims().heldClaims() {
		if c.Number == it.Number && laneRepoMatches(c.Repo, want) {
			if !clankerLaneClaimIsFix(c) {
				// A review, not a fix, and still a worker on the item.
				return false
			}
			fixing = true
		}
	}
	e := s.fixerStores(repo, it.Number, fixerAsker{display: true}, now)
	e.readLive()
	hold, held := e.whoIsFixing(repo, it.Number, it.Head)
	if s.takesFixerHold(fixerCallerSimple, repo, it.Number, fixing, hold, held) {
		return !held
	}
	return !fixing
}

// simpleUnmovedAction is the stall fallback's own needs-human write.
const simpleUnmovedAction = stallfallback.NeedsHuman

// simpleUnmovedStall carries this guard's reason, and the finding, to it.
func simpleUnmovedStall(it StageTrackerItem, finding string) stallfallback.Stall {
	return stallfallback.Stall{
		Class: simpleUnmovedReason, Head: it.Head, Actor: stallfallback.ActorOperator, Outcome: finding,
		Cycles: config.SimpleWorkflowMaxUnmovedTurns, Budget: config.SimpleWorkflowMaxUnmovedTurns,
	}
}

// simpleUnmovedFinding names what the spent turns did not produce.
func simpleUnmovedFinding(missing string) string {
	return fmt.Sprintf("%d worker turns ended here without a %s. Send it back with a direction, take it over, or close it?", config.SimpleWorkflowMaxUnmovedTurns, missing)
}

func simpleUnmovedComment(finding string) string {
	return ghpkg.SimpleParkQuestionPrefix + " " + finding + "\n\nNo worker is offered this until you decide. Sending it back puts it on offer again."
}

// simpleForgetIssueTurns starts an issue's count over.
func (h *ContributeWSHub) simpleForgetIssueTurns(itemKey string) {
	h.completedMu.Lock()
	delete(h.noWorkVerdicts, itemKey)
	h.completedMu.Unlock()
	h.saveNoWorkVerdicts()
	h.simpleForgetCounts(itemKey)
}

// simpleForgetCounts starts the counts over and keeps the worker's finding.
func (h *ContributeWSHub) simpleForgetCounts(itemKey string) {
	h.completedMu.Lock()
	delete(h.noPRStreaks, itemKey)
	delete(h.failedTasks, itemKey)
	delete(h.consecutiveFailures, itemKey)
	h.completedMu.Unlock()
	if ref, ok := worksource.ParseKey(itemKey); ok {
		h.stageStoreOrShared().SetReworkRequeue(stagelabels.Key(ref.Repo, ref.Number), stagelabels.ReworkRequeue{})
	}
	h.saveNoPRStreaks()
	h.saveFailedTasks()
}
