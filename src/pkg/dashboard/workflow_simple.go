package dashboard

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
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
	simpleHeldHold     = "On hold: a person put a hold on it, and it moves when the hold comes off"
	simpleHeldReview   = "In Review: CI on this head has finished green, or its new head is waiting for the review"
	simpleHeldFork     = "The branch is an outside contributor's fork, or a fork nobody here may push to: the hive's adoption carries it, not a worker's push"
	simpleHeldNotMoved = simpleUnmovedReason + ": it goes to Needs decision"

	// simpleUnmovedReason is the reason the loop guard sends an item to Needs
	// decision with.
	simpleUnmovedReason = "workers could not move this"
)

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
	return s != nil && s.deps != nil && s.deps.Config != nil && s.deps.Config.Hub.SimpleWorkflow()
}

func (h *ContributeWSHub) simpleWorkflow() bool {
	return h != nil && h.server.simpleWorkflow()
}

// simpleReworkLaneVerdict is the shared lane's admission decision for one pull
// request in simple mode, used by the listing, the claim-time re-check and the
// board's caption alike. A pull request that needs a push is offered whoever
// opened it. What is not offered is waiting on a person (Needs decision, On
// hold), is in CI or Review, or has a live holder.
func (s *Server) simpleReworkLaneVerdict(it StageTrackerItem, claims *clankerLaneClaimStore) authorOwnedLaneVerdict {
	skip := authorOwnedLaneVerdict{skip: true}
	held := func(detail string) authorOwnedLaneVerdict {
		return authorOwnedLaneVerdict{withheldReason: withheldReasonInFlight, detail: detail}
	}
	if it.Stage == stagelabels.NeedsDecision.Number() || stageTrackerSentinelHeld(it) || slices.Contains(it.Modifiers, modDraft) {
		return skip
	}
	for _, m := range []string{modNeedsHuman, modNeedsDecision, modUnauthorized} {
		if slices.Contains(it.Modifiers, m) {
			return skip
		}
	}
	needsFix, inRework := simpleNeedsFix(it), slices.Contains(simpleReworkStages, it.Stage)
	if !needsFix && !inRework {
		return skip
	}
	if it.OnHold || slices.Contains(it.Modifiers, modHold) {
		return authorOwnedLaneVerdict{withheldReason: contributorAdmissionReasonHeld, detail: simpleHeldHold}
	}
	if it.FromFork && (!it.MaintainerCanModify || !s.authorOwnedReworkItem(it) && !s.hiveAuthoredReworkItem(it)) {
		// The push credential's limit, unchanged: no worker pushes a fork it
		// has no right to, and no credentialed session is handed a stranger's
		// branch. A same-repository branch was pushed by somebody who already
		// has write access.
		return held(simpleHeldFork)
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
		case stageTrackerPushPending(it), simpleCIGreen(it):
			return held(simpleHeldReview)
		}
	}
	rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number))
	if simpleTurnsSpent(rec, it.Head) {
		return authorOwnedLaneVerdict{withheldReason: completionVerdictNeedsDecision, detail: simpleHeldNotMoved}
	}
	return authorOwnedLaneVerdict{admitted: true}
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
	s.contributeHub.takeLaneReworkHandout(stagelabels.Key(repo, number), head, now)
}

// simpleBookIssueTurn books a relay's turn on an issue that ended without a
// pull request. A pull request's turns are booked when it is handed out.
func (h *ContributeWSHub) simpleBookIssueTurn(itemKey string, now time.Time) {
	ref, ok := worksource.ParseKey(itemKey)
	if !ok || !ref.IsGitHubIssue() || !h.server.laneItemIsActionableIssue(ref.Repo, ref.Number) {
		return
	}
	h.takeLaneReworkHandout(stagelabels.Key(ref.Repo, ref.Number), "", now)
}

// simpleIssueSpent reports an issue whose worker turns are spent, or whose last
// worker said a person has to act on it.
func (h *ContributeWSHub) simpleIssueSpent(itemKey string, now time.Time) bool {
	ref, ok := worksource.ParseKey(itemKey)
	if !ok || !ref.IsGitHubIssue() {
		return false
	}
	h.completedMu.Lock()
	streak := h.noPRStreaks[itemKey]
	verdict, asked := h.noWorkVerdicts[itemKey]
	h.completedMu.Unlock()
	if asked && (verdict.Blocked || verdict.NeedsDecision) && now.Sub(verdict.RecordedAt) < quarantineCooldownHours*time.Hour {
		return true
	}
	if streak.Count >= config.SimpleWorkflowMaxUnmovedTurns && now.Sub(streak.LastAt) < noPRStreakResetAfter {
		return true
	}
	rec, _ := h.stageStoreOrShared().Get(stagelabels.Key(ref.Repo, ref.Number))
	return simpleTurnsSpent(rec, "") && now.Sub(rec.ReworkRequeue.At) < noPRStreakResetAfter
}

// simpleParkUnmoved sends one item whose worker turns are spent to Needs
// decision: the needs-human label, which carries the owner's decision control,
// and one comment with the reason. The count then starts over, so an item the
// owner sends back is on offer again. It reports whether it wrote.
func (s *Server) simpleParkUnmoved(ctx context.Context, it StageTrackerItem, store *stagelabels.Store, now time.Time) bool {
	if it.Number <= 0 || it.OnHold {
		return false
	}
	itemKey := worksource.Ref{Repo: it.Repo, Number: it.Number}.Key()
	switch it.Kind {
	case "pr":
		// The verdict the lane reads: the head still needs a push, nobody holds
		// it, and its turns are spent. A row that already asks a person is no
		// lane work, so only its count is left to clear.
		if escalation.HasNeedsHumanLabel(it.Labels) {
			store.SetReworkRequeue(stagelabels.Key(it.Repo, it.Number), stagelabels.ReworkRequeue{})
			return false
		}
		if s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()).withheldReason != completionVerdictNeedsDecision || !s.simpleReworkUnheld(it) {
			return false
		}
	case "issue":
		if s.contributeHub == nil || !s.contributeHub.simpleIssueSpent(itemKey, now) {
			return false
		}
		if escalation.HasNeedsHumanLabel(it.Labels) {
			s.contributeHub.simpleForgetIssueTurns(itemKey)
			return false
		}
		if it.Stage != stagelabels.Actionable.Number() || !s.simpleReworkUnheld(it) {
			return false
		}
	default:
		return false
	}
	if detail, paused := s.repoWritesPaused(it.Repo); paused {
		s.logger.Info("simple workflow: unmoved item not parked: repository writes paused", "repo", it.Repo, "number", it.Number, "reason", detail)
		return false
	}
	// The stall fallback's own needs-human write, with this guard's reason.
	stall := stallfallback.Stall{
		Class: simpleUnmovedReason, Head: it.Head, Actor: stallfallback.ActorOperator, Outcome: "the owner decides what happens next",
		Cycles: config.SimpleWorkflowMaxUnmovedTurns, Budget: config.SimpleWorkflowMaxUnmovedTurns,
	}
	if err := s.applyStallFallback(ctx, it, stallfallback.NeedsHuman, stall); err != nil {
		s.logger.Warn("simple workflow: sending an unmoved item to Needs decision failed; the next sweep tries again", "repo", it.Repo, "number", it.Number, "error", err)
		return false
	}
	store.SetReworkRequeue(stagelabels.Key(it.Repo, it.Number), stagelabels.ReworkRequeue{})
	if it.Kind == "issue" {
		s.contributeHub.simpleForgetIssueTurns(itemKey)
	}
	return true
}

// simpleReworkUnheld reports that no live lane claim holds the item: a
// worker on its last allowed turn finishes it first.
func (s *Server) simpleReworkUnheld(it StageTrackerItem) bool {
	repo := normalizeClankerLaneRepo(s.canonicalLaneRepo(it.Repo))
	for _, c := range s.clankerLaneClaims().heldClaims() {
		if c.Number == it.Number && laneRepoMatches(c.Repo, repo) {
			return false
		}
	}
	return true
}

func simpleUnmovedComment() string {
	return fmt.Sprintf("Needs decision: %s. %d worker turns in a row ended without a new commit, or the last worker said a person has to act. Approve it, send it back with a direction, or take it over; sending it back puts it on offer again.",
		simpleUnmovedReason, config.SimpleWorkflowMaxUnmovedTurns)
}

// simpleForgetIssueTurns starts an issue's count over.
func (h *ContributeWSHub) simpleForgetIssueTurns(itemKey string) {
	h.completedMu.Lock()
	delete(h.noPRStreaks, itemKey)
	delete(h.noWorkVerdicts, itemKey)
	delete(h.failedTasks, itemKey)
	delete(h.consecutiveFailures, itemKey)
	h.completedMu.Unlock()
	if ref, ok := worksource.ParseKey(itemKey); ok {
		h.stageStoreOrShared().SetReworkRequeue(stagelabels.Key(ref.Repo, ref.Number), stagelabels.ReworkRequeue{})
	}
	h.saveNoPRStreaks()
	h.saveNoWorkVerdicts()
	h.saveFailedTasks()
}
