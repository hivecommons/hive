package dashboard

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A pull request nobody can move is offered again, not handed to its owner
// (hivecommons/hive#28269).
//
// The loop guard used to ask the owner as soon as the workers on a head gave
// up, and the board asked as soon as a contributor went offline, although
// somebody else could go on with the work. Now the hive goes on by itself:
//
//   - A branch workers may push to goes back on offer with its turn count at
//     zero, other logins first, each told what the earlier ones reported.
//   - A fork no worker may push to is superseded, by the hive or by another
//     worker (fork_carrier.go).
//
// hub.pr_takeover_limit rounds follow at once. After that each round waits
// longer than the last (prRetryPause), and it never ends in an ask: every turn
// is on the row's history and a pull request that keeps failing is counted in
// the health line (fix_attempts.go). What only a person can do still asks: a
// security flag, a hold, a person's instruction, a report that asks something,
// or work nobody can technically do.

// simpleTakeover is how the hive goes on with a head its workers gave up on.
type simpleTakeover int

const (
	// takeoverNone: no takeover is left or allowed; the owner is asked.
	takeoverNone simpleTakeover = iota
	// takeoverWorkers: the head goes back on offer with its turns at zero.
	takeoverWorkers
	// takeoverFork: the hive opens its own pull request on the fork's commits.
	takeoverFork
	// takeoverReroute: another worker carries the fork on under its own login.
	takeoverReroute
	// takeoverRunning: that was asked for and has not finished.
	takeoverRunning
	// takeoverPaused: the head is offered again when its pause is over.
	takeoverPaused
)

const (
	// simpleHeldTakeover is why the lane does not offer a head in the minutes
	// before the sweep takes it over.
	simpleHeldTakeover = "The hive hands it to another worker, or takes it over itself, on its next sweep"
	// simpleHeldRetry is why it is not offered between two rounds.
	simpleHeldRetry = "Workers could not move this; it is offered to them again after a pause"
	// simpleHeldFreshRun: the author's next push runs CI again.
	simpleHeldFreshRun = "Its author is online: their next push runs CI again"
	// autoActionKindTakeover is the audit kind of a takeover.
	autoActionKindTakeover = "takeover"
)

// prTakeoverLimit resolves hub.pr_takeover_limit; on is false when failing pull
// requests are not offered again.
func (s *Server) prTakeoverLimit() (limit int, on bool) {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return config.DefaultPRTakeoverLimit, true
	}
	return s.deps.Config.HubView().EffectivePRTakeoverLimit()
}

// prRetryPause is the pause before the round-th offer that has one: from
// hub.pr_wait_recheck, doubling up to hub.pr_retry_pause_max.
func (s *Server) prRetryPause(round int) time.Duration {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return config.HubConfig{}.PRRetryPause(round)
	}
	return s.deps.Config.HubView().PRRetryPause(round)
}

// simpleTakeoverWait is how long a step the hive asked its engine for, or could
// not take, may last before the hive goes on without it: hub.pr_wait_recheck.
func (s *Server) simpleTakeoverWait() time.Duration {
	return s.deps.Config.HubView().EffectivePRWaitRecheck()
}

// simpleTakeoverBarred reports a pull request that is a person's to move,
// whoever is gone from it.
func simpleTakeoverBarred(it StageTrackerItem) bool {
	return it.OnHold || it.Hold != nil || stageTrackerOnHold(it) || delegatedecision.AutoActionHeld(it.Labels) ||
		parkedPersonOnly(it) || simpleParkOtherQuestion(it) || simpleReviewAsksPerson(it)
}

// simpleReviewAsksPerson reports that the review of the row's current head
// hands it to a person. Not while it owes changes: those are the hive's to make
// when their author does not (hivecommons/hive#28794).
func simpleReviewAsksPerson(it StageTrackerItem) bool {
	if stageTrackerFixOwed(it) {
		return false
	}
	a := it.ReviewActivity
	return stageTrackerHumanGateOnHead(a, it.Head) && (a.State == reviewStateHumanDecision || slices.ContainsFunc(a.Perspectives, func(p StageTrackerPerspective) bool {
		return p.Verdict == reviewVerdictRequiresHuman
	}))
}

// simpleTakeoverComing is how the hive goes on with the row's current head,
// which a worker's report or its spent turns keep off the lanes, and when, where
// it waits first.
func (s *Server) simpleTakeoverComing(it StageTrackerItem, claims *clankerLaneClaimStore) (simpleTakeover, time.Time) {
	limit, on := s.prTakeoverLimit()
	if !on || it.Kind != "pr" || it.Head == "" || simpleTakeoverBarred(it) || s.simpleWorkflowsFinding(it) != "" {
		return takeoverNone, time.Time{} // the last: no worker can push that change
	}
	repo := s.canonicalLaneRepo(it.Repo)
	rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(repo, it.Number))
	if !ok {
		return takeoverNone, time.Time{} // nothing to count it on
	}
	used := rec.WorkerTakeovers(it.Head, s.personDecidedAt(repo, it.Number))
	if used > 0 {
		by, _ := rec.AdoptionForced()
		adopted := rec.AdoptionLive(it.Head)
		if adopted && rec.AdoptedBy > 0 ||
			(adopted || by == stagelabels.AdoptForcedByAbandoned || by == stagelabels.AdoptForcedByGraceElapsed) && simpleLaneNow(claims).Before(rec.WorkerTakeover.At.Add(s.simpleTakeoverWait())) {
			return takeoverRunning, time.Time{}
		}
		if rec.Rerouted(it.Head) != "" && (simpleLaneNow(claims).Before(rec.WorkerTakeover.At.Add(s.reroutePickupTimeout())) || !s.simpleReworkUnheld(it, simpleLaneNow(claims))) {
			return takeoverRunning, time.Time{}
		}
	}
	report, standing := s.standingNoWork(claims, repo, it.Number, it.Head)
	how := s.simpleTakeoverFor(it, report, standing)
	if how == takeoverNone || used < limit {
		return how, time.Time{}
	}
	// The pause counts from when the last round failed.
	failed := rec.ReworkRequeue.At
	if standing {
		failed = report.At
	}
	if rec.WorkerTakeover.At.After(failed) {
		failed = rec.WorkerTakeover.At
	}
	if at := failed.Add(s.prRetryPause(used - limit + 1)); simpleLaneNow(claims).Before(at) {
		return takeoverPaused, at
	}
	return how, time.Time{}
}

// simpleTakeoverFor is who can go on with a head under report, or under spent
// turns when no report stands.
func (s *Server) simpleTakeoverFor(it StageTrackerItem, report clankerLaneNoWork, standing bool) simpleTakeover {
	switch {
	case it.FromFork && s.rerunRefusedOnHead(it):
		// Superseding it is the fresh run it needs.
		how, _ := s.forkStepFor(it, time.Now())
		return how
	case !standing:
		if s.simpleHeadTurnsSpent(it) {
			return takeoverWorkers
		}
	case report.Outcome == clankerLaneOutcomeUnmoved:
		return takeoverWorkers
	case report.Outcome == clankerLaneOutcomeNoWorkNeeded:
		// "Nothing I can change" answers a person's instruction, and a note
		// that asks something is a question.
		if req, stands := s.standingDirection(it); stands && !req.Delegated || workerNoteAsks(report.Reason) {
			return takeoverNone
		}
		return takeoverWorkers
	case report.Outcome == clankerLaneOutcomeNotWritable:
		if !it.FromFork {
			return takeoverWorkers // another login may push to this branch
		}
		how, _ := s.forkStepFor(it, time.Now())
		return how
	}
	// "Already done elsewhere" asks whether to close it, and "blocked" waits
	// for something another worker cannot bring about either.
	return takeoverNone
}

// simpleTakeOver carries out how on a head nobody holds and counts it. rec is
// the report that kept the head off the lanes. It reports whether it wrote.
func (s *Server) simpleTakeOver(ctx context.Context, it StageTrackerItem, rec clankerLaneNoWork, how simpleTakeover, store *stagelabels.Store, now time.Time) bool {
	repo := s.canonicalLaneRepo(it.Repo)
	key := stagelabels.Key(repo, it.Number)
	what := "offer it to another worker"
	if how == takeoverFork || how == takeoverReroute {
		if _, paused := s.repoWritesPaused(repo); paused || s.deps.GHClient == nil {
			return false
		}
		if how == takeoverFork {
			workflow, err := s.pullChangesWorkflows(ctx, repo, it.Number)
			if err != nil {
				s.logger.Warn("simple workflow: the files of a fork were not read; the next sweep tries again", "repo", repo, "number", it.Number, "error", err)
				return false
			}
			if workflow {
				// The engine refuses to supersede this diff: GitHub refuses
				// the hive the workflow-file push, and the fence refuses to
				// publish the other fenced files. Kept on the record, so the
				// row knows it too.
				store.NoteAdoptDiffFence(key, prstage.ContributorLaneReasonWorkflowPath)
			}
		}
		step, to := s.forkStepFor(it, now)
		if step == takeoverNone {
			return false
		}
		var err error
		if step == takeoverFork {
			what = "open its own pull request on the author's commits"
			err = s.requestForkTakeover(ctx, repo, it, store, now)
		} else {
			what = "hand it to " + to + ", who pushes the fix or opens a pull request that supersedes this one"
			err = s.handForkOn(ctx, repo, it, to, now)
		}
		if err != nil {
			s.logger.Warn("simple workflow: a fork no worker may push to was not carried on; the next sweep tries again", "repo", repo, "number", it.Number, "what", what, "error", err)
			return false
		}
	} else if how != takeoverWorkers {
		return false
	}
	count, ok := store.NoteWorkerTakeover(key, it.Head, s.personDecidedAt(repo, it.Number), now)
	if !ok {
		return false
	}
	store.SetReworkRequeue(key, stagelabels.ReworkRequeue{})
	if how == takeoverWorkers {
		s.clankerLaneClaims().takeOverNoWork(repo, it.Number, rec)
	}
	if err := s.operatorActions().Record(repo, it.Number, OperatorAction{
		Action: operatorActionLetHiveDecide, Actor: s.delegateHiveID(), At: now, HeadSHA: it.Head, Stage: it.Stage,
		Note: autoActionNotePrefix + autoActionKindTakeover + ": " + what, Outcome: operatorActionOutcomeApplied, Detail: what,
	}); err != nil {
		s.logger.Warn("operator action ledger write failed", "path", operatorActionsPath, "error", err)
	}
	if s.audit != nil {
		s.audit.LogRecord(s.delegateHiveID(), auditAutoAction, auditDetail("repo", repo, "number", strconv.Itoa(it.Number), "head", it.Head,
			"kind", autoActionKindTakeover, "what", what, "after", rec.Outcome, "count", strconv.Itoa(count)), "", repo, it.Number)
	}
	s.invalidateStageTrackerCache()
	s.logger.Info("simple workflow: abandoned pull request taken over", "repo", repo, "number", it.Number, "head", it.Head, "what", what, "after", rec.Outcome, "count", count)
	return true
}

// takeOverNoWork answers rec with a takeover by other workers. The logins that
// reported they cannot push the head are kept, so it goes to another one
// (hivecommons/hive#28233); without any the report is simply gone.
func (st *clankerLaneClaimStore) takeOverNoWork(repo string, number int, rec clankerLaneNoWork) {
	st.changeNoWork(repo, number, rec, func(key string, cur clankerLaneNoWork) {
		logins := cur.cannotPushLogins()
		if len(logins) == 0 {
			delete(st.noWork, key)
			return
		}
		st.noWork[key] = clankerLaneNoWork{HeadSHA: cur.HeadSHA, At: cur.At, Outcome: clankerLaneOutcomeNotWritable,
			Holder: logins[len(logins)-1], EarlierCannotPush: logins[:len(logins)-1], TakenOver: true}
	})
}

// simpleParkTakeover is how the hive goes on with a pull request it parked on
// this very head: a park from before this rule. Everything but the hive's own needs-human
// is read as it stands.
func (s *Server) simpleParkTakeover(it StageTrackerItem, rec stagelabels.Record, now time.Time) simpleTakeover {
	if it.Kind != "pr" || it.Head == "" || rec.StallAt.IsZero() || !strings.EqualFold(rec.StallHead, it.Head) ||
		rec.StallAction != stagelabels.StallActionNeedsHuman || rec.StallReason != simpleUnmovedReason ||
		!hasLabelFold(it.Labels, config.DefaultNeedsHumanLabel) {
		return takeoverNone
	}
	if reason := strings.TrimSpace(it.Reason); reason != "label:"+config.DefaultNeedsHumanLabel &&
		!stageTrackerReworkDefects(StageTrackerItem{Head: it.Head, Reason: reason, ReasonHead: it.ReasonHead}).any() {
		return takeoverNone // another question parked it too
	}
	// it is a copy: only the hive's own label is looked past.
	it.Labels = slices.DeleteFunc(slices.Clone(it.Labels), func(l string) bool {
		return strings.EqualFold(l, config.DefaultNeedsHumanLabel) || strings.EqualFold(l, stagelabels.NeedsDecision.Label())
	})
	if !s.simpleReworkUnheld(it, now) {
		return takeoverNone
	}
	how, _ := s.simpleTakeoverComing(it, s.clankerLaneClaims())
	return how
}

// stageTrackerCoverAbandoned keeps a row from asking because its contributor is
// offline, or because the hive's own fixer stalled, while somebody else moves
// it: a lane offers it or has it, or the engine's own takeover is due.
func (s *Server) stageTrackerCoverAbandoned(items []StageTrackerItem, store *stagelabels.Store, now time.Time) {
	if _, on := s.prTakeoverLimit(); store == nil || !on || !s.simpleWorkflow() {
		return
	}
	claims := s.clankerLaneClaims()
	for i := range items {
		it := &items[i]
		if it.Kind != "pr" || it.LiveHolder != nil || it.Mirrored || it.workerFinding != "" || simpleTakeoverBarred(*it) ||
			slices.Contains(it.Modifiers, modUnauthorized) {
			continue
		}
		if why := it.NeedsHumanWhy; why != nil && why.Source != needsHumanSourceAuthor && why.Source != needsHumanSourceHiveFixStalled {
			continue // a person is needed for something else too
		}
		kind, _ := stageTrackerWaitKind(*it)
		offline := kind == waitKindReturnedOffline
		if !offline && stageTrackerHiveFixStalledReason(*it) == "" {
			continue
		}
		v := s.simpleReworkLaneVerdict(*it, claims)
		moves := v.admitted || v.takeover != takeoverNone ||
			(v.withheldReason == withheldReasonInFlight || v.withheldReason == withheldReasonSettledAfterPush) && v.detail != simpleHeldFork && v.detail != simpleHeldSignOff
		if !moves && !(offline && s.engineTakesOver(*it, store, now)) {
			continue
		}
		it.takeoverDue, it.DecisionNeeded, it.hiveFixStalled = true, nil, ""
		if it.NeedsHumanWhy != nil && it.NeedsHumanWhy.Source == needsHumanSourceHiveFixStalled {
			it.NeedsHuman, it.NeedsHumanWhy = false, nil
		}
	}
}

// engineTakesOver reports that the adoption engine takes the row over by itself
// at its clock (automerge.AutoAdoption), as far as the row shows its guards.
func (s *Server) engineTakesOver(it StageTrackerItem, store *stagelabels.Store, now time.Time) bool {
	clock := s.stageTrackerAdoptionClock()
	rec, ok := store.Get(stagelabels.Key(it.Repo, it.Number))
	if !ok || !clock.Enabled || it.Adoption == nil || stageTrackerWorkflowPathHeld(it.Reason, rec, true) {
		return false
	}
	if stageTrackerForkRehomeRefused(it, rec) {
		if !forkRehomeSupersedeInReach(it, false) {
			return false
		}
	} else if it.Adoption.BlockedBy != "" {
		return false // a policy, a person's claim or an earlier failure holds it
	}
	return stageTrackerAutoAdoption(it, rec, true, s.stageTrackerPresence(), clock, now).Running
}
