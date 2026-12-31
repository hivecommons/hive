package dashboard

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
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
//   - A branch of the repository no worker may push the fix to is superseded by
//     the hive once its author had hub.pr_copy_after to act (below).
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
	// takeoverAuthorFirst: no worker may push the fix. Its author has a little
	// time, then the hive opens its own pull request on the same commits.
	takeoverAuthorFirst
	// takeoverCopy: that time is over.
	takeoverCopy
	// takeoverCovered: another open pull request already carries the change.
	takeoverCovered
)

// elsewhere reports a step that leaves the row's branch alone: the work goes on
// in another pull request, so the branch is offered to nobody and not sent back.
func (how simpleTakeover) elsewhere(it StageTrackerItem) bool {
	switch how {
	case takeoverAuthorFirst, takeoverCopy, takeoverCovered:
		return true
	case takeoverReroute:
		return !it.FromFork
	}
	return false
}

// takeable reports a step that is the hive's to take now or after a pause.
func (how simpleTakeover) takeable() bool {
	return how != takeoverNone && how != takeoverRunning && how != takeoverCovered
}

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
// hands it to a person. Not while it owes changes or its CI is red: those are
// the hive's to clear when their author does not, and the question is asked
// about the head that comes of it (hivecommons/hive#28794,
// hivecommons/hive#29211).
func simpleReviewAsksPerson(it StageTrackerItem) bool {
	if ci := it.CIActivity; stageTrackerFixOwed(it) || stageTrackerHumanGateOnHead(ci, it.Head) && stageTrackerActivityRed(*ci) {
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
	if copyCoveredBy(s, it, rec) > 0 {
		return takeoverCovered, time.Time{}
	}
	used := rec.WorkerTakeovers(it.Head, s.personDecidedAt(repo, it.Number))
	if used > 0 {
		by, _ := rec.AdoptionForced()
		adopted := rec.AdoptionLive(it.Head)
		if adopted && rec.AdoptedBy > 0 ||
			(adopted || stagelabels.AdoptForcedByTakeover(by)) && simpleLaneNow(claims).Before(rec.WorkerTakeover.At.Add(s.simpleTakeoverWait())) {
			return takeoverRunning, time.Time{}
		}
		if rec.Rerouted(it.Head) != "" && (simpleLaneNow(claims).Before(rec.WorkerTakeover.At.Add(s.reroutePickupTimeout())) || !s.simpleReworkUnheld(it, simpleLaneNow(claims))) {
			return takeoverRunning, time.Time{}
		}
	}
	report, standing := s.standingNoWork(claims, repo, it.Number, it.Head)
	how := s.simpleTakeoverFor(it, report, standing)
	stuck := unwritableStuck(s, it, rec, report, standing, simpleLaneNow(claims))
	conflict := !unpushableConflictSince(s, it, rec).IsZero()
	if how == takeoverWorkers || stuck || conflict {
		if at, copies := unwritableCopyAt(s, it, rec, report, standing, stuck || used >= limit && !report.TakenOver); copies && simpleLaneNow(claims).Before(at) {
			return takeoverAuthorFirst, at
		} else if copies && conflict && stageTrackerAuthorOnline(it) {
			// Its author is at the branch now: the hive waits for them, and
			// looks again after hub.pr_wait_recheck.
			return takeoverAuthorFirst, simpleLaneNow(claims).Add(s.simpleTakeoverWait())
		} else if copies {
			step, _ := unwritableStepFor(s, it, simpleLaneNow(claims))
			switch {
			case step != takeoverNone:
				how = step
			case needsMessageRewrite(it) || rec.CopyOutcomeOf(it.Head).Refused != "":
				// No worker's push can help and there will be no copy: the
				// owner is asked.
				return takeoverNone, time.Time{}
			}
			// Otherwise a login that may push can still come: the head is
			// offered as before.
		}
	}
	if how == takeoverNone || used < limit || how == takeoverCopy && !rec.Adopted(it.Head) {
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
	if how == takeoverFork || how == takeoverReroute || how == takeoverCopy {
		if _, paused := s.repoWritesPaused(repo); paused || s.deps.GHClient == nil {
			return false
		}
		if how == takeoverFork || how == takeoverCopy {
			workflow, err := s.pullChangesWorkflows(ctx, repo, it.Number)
			if err != nil {
				s.logger.Warn("simple workflow: the files of a pull request were not read; the next sweep tries again", "repo", repo, "number", it.Number, "error", err)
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
		var to string
		var step simpleTakeover
		if it.FromFork {
			step, to = s.forkStepFor(it, now)
		} else {
			step, to = unwritableStepFor(s, it, now)
		}
		if step == takeoverNone {
			return false
		}
		var err error
		switch step {
		case takeoverCopy:
			what = "open its own pull request on the author's commits, because no worker may push the fix to this branch"
			err = s.requestForkTakeover(ctx, repo, it, stagelabels.AdoptForcedByUnwritable, store, now)
		case takeoverFork:
			what = "open its own pull request on the author's commits"
			err = s.requestForkTakeover(ctx, repo, it, stagelabels.AdoptForcedByAbandoned, store, now)
		default:
			what = "hand it to " + to + ", who pushes the fix or opens a pull request that supersedes this one"
			err = s.handForkOn(ctx, repo, it, to, now)
		}
		if err != nil {
			s.logger.Warn("simple workflow: a branch no worker may push to was not carried on; the next sweep tries again", "repo", repo, "number", it.Number, "what", what, "error", err)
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
	switch {
	case how == takeoverWorkers:
		s.clankerLaneClaims().takeOverNoWork(repo, it.Number, rec)
	case !it.FromFork:
		s.clankerLaneClaims().keepOffLanes(repo, it.Number, it.Head, rec, now)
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
		if !forkTakeoverOpen(it, false) {
			return false
		}
	} else if it.Adoption.BlockedBy != "" {
		return false // a policy, a person's claim or an earlier failure holds it
	}
	return stageTrackerAutoAdoption(it, rec, true, s.stageTrackerPresence(), clock, now).Running
}

// A pull request whose fix no worker may push is copied, not offered for ever
// (hivecommons/hive#28951).
//
// The fix can be one no worker is allowed to make: a check that reads the commit
// messages goes green only when they are rewritten, and only the owner of a
// branch may do that. Or every login that tried may not push to the branch.
// Offering such a head to the next worker cannot help. hivecommons/hive#28620
// had four workers in thirteen hours, and each left the same report.
//
// So the author gets hub.pr_copy_after from the worker's report; their own relay
// may push the fix meanwhile. After that the work goes to whoever can push it,
// and nobody rewrites the author's branch:
//
//   - The hive opens its own pull request on the same commits, with their
//     authors and sign-offs, and leaves the original open until that merges. The
//     copy is the hive's own pull request, so what it still needs is offered like
//     any other rework: to the hive's own agents, and to a worker that can push
//     there with its own login or a lent key.
//   - Where the hive may not push the copy (it changes a workflow file, or the
//     engine tried and failed), a connected worker that can carries the change on
//     under its own login: the same hand-out as for a fork (fork_carrier.go).
//
// A conflict with the base on a branch the hive did not write is the same case
// without a report (hivecommons/hive#29180): no worker may push the merge, and a
// worker that looks only leaves a note. Its clock counts from when the pull
// request began to conflict, not from its head: a push that leaves the conflict,
// or a conflict back within a day of its end, goes on from that time
// (stagelabels.ConflictClock). While its author is online the hive waits.
//
// A branch another login may still push to is offered to the others first. When
// nobody took it for hub.pr_stuck_after, or a head that needs its messages
// rewritten sat that long without a report, the same step follows.
//
// simpleTakeoverComing decides it, as it does every takeover.

// needsMessageRewrite reports a head with a red check that no added commit can
// clear.
func needsMessageRewrite(it StageTrackerItem) bool {
	ci := it.CIActivity
	if ci == nil || it.Head == "" || ci.Head != "" && !strings.EqualFold(ci.Head, it.Head) {
		return false
	}
	return slices.ContainsFunc(ci.ChecksFailing, ghpkg.IsMessageRewriteCheck) || ghpkg.IsMessageRewriteCheck(ci.Blocker)
}

// unwritableCopyAt is when the row's head may be carried on without its author,
// and whether it is such a head at all. othersTried: other logins had their round
// on it.
//
// Not carried on: a fork (fork_carrier.go has its own guards), an author the
// lanes do not trust, a pull request a person wrote by hand
// (hivecommons/hive#15202), and any pull request where adoption is off or the
// write-back gate refuses it.
func unwritableCopyAt(s *Server, it StageTrackerItem, rec stagelabels.Record, report clankerLaneNoWork, standing, othersTried bool) (time.Time, bool) {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return time.Time{}, false
	}
	wait, on := s.deps.Config.HubView().PRCopyAfterWait()
	if !on || it.FromFork || it.AuthorKind == authorKindHuman || stageTrackerSentinelHeld(it) || slices.Contains(it.Modifiers, modUnauthorized) ||
		!s.stageAdoptionEnabled() || s.stageTrackerMaintainerPolicy() != config.AdoptionMaintainerPolicyAdopt {
		return time.Time{}, false
	}
	notWritable := standing && report.Outcome == clankerLaneOutcomeNotWritable
	conflictSince := unpushableConflictSince(s, it, rec)
	if !needsMessageRewrite(it) && !(notWritable && othersTried) && conflictSince.IsZero() {
		return time.Time{}, false
	}
	if !it.authorTrusted && !it.laneTakesAuthor && !s.authorOwnedReworkItem(it) && !s.hiveAuthoredReworkItem(it) {
		return time.Time{}, false
	}
	if !s.adoptWriteAllowed(s.canonicalLaneRepo(it.Repo), it) {
		return time.Time{}, false
	}
	since := rec.ReworkRequeue.At
	if standing {
		since = report.At
	}
	if !conflictSince.IsZero() && (since.IsZero() || conflictSince.Before(since)) {
		since = conflictSince
	}
	return since.Add(wait), true
}

// unpushableConflictSince is when the row's present conflict with its base
// began, on a branch of the repository the hive did not write and so may not
// push the merge to (policies/scanner.md: never push content to pull requests
// this hive did not author). Zero for any other row, and for an owner's branch,
// which the shared lane's workers do push to (authorOwnedReworkItem).
func unpushableConflictSince(s *Server, it StageTrackerItem, rec stagelabels.Record) time.Time {
	if it.Kind != "pr" || it.FromFork || it.Adopted || it.AuthorKind == authorKindHive || !stageTrackerBaseConflict(it) ||
		s.authorOwnedReworkItem(it) {
		return time.Time{}
	}
	return rec.ConflictingSince()
}

// noteConflicts keeps every pull request's conflict clock: when it began to
// conflict with its base, whatever pushes came since (hivecommons/hive#29180).
func noteConflicts(s *Server, items []StageTrackerItem, store *stagelabels.Store, now time.Time) {
	if store == nil {
		return
	}
	for _, it := range items {
		if it.Kind == "pr" && it.Number > 0 {
			store.NoteConflict(stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number), stageTrackerBaseConflict(it), now)
		}
	}
}

// unwritableStuck reports a head that stayed on offer for hub.pr_stuck_after while
// nobody who can push it took it.
func unwritableStuck(s *Server, it StageTrackerItem, rec stagelabels.Record, report clankerLaneNoWork, standing bool, now time.Time) bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return false
	}
	wait, on := s.deps.Config.HubView().PRStuckAfterWait()
	if !on || it.FromFork || it.LiveHolder != nil {
		return false
	}
	var since time.Time
	switch {
	case standing && report.TakenOver && report.Outcome == clankerLaneOutcomeNotWritable:
		since = rec.TakeoverOf(it.Head, s.personDecidedAt(s.canonicalLaneRepo(it.Repo), it.Number)).At
	case !standing && needsMessageRewrite(it):
		since = laterOf(stageTrackerQuietSince(it), s.retryOfferedAt(it))
	}
	return !since.IsZero() && !now.Before(since.Add(wait))
}

// keepOffLanes keeps a head the hive carries on elsewhere off the lanes until it
// moves: the report that led to it stands again, or a new one is written.
func (st *clankerLaneClaimStore) keepOffLanes(repo string, number int, head string, rec clankerLaneNoWork, now time.Time) {
	if rec.Outcome == "" {
		st.recordNoWork(repo, number, clankerLaneNoWork{HeadSHA: head, At: now, Outcome: clankerLaneOutcomeUnmoved})
		return
	}
	if rec.TakenOver {
		st.changeNoWork(repo, number, rec, func(key string, cur clankerLaneNoWork) {
			cur.TakenOver = false
			st.noWork[key] = cur
		})
	}
}

// copyCoveredBy is the open pull request that already carries the row's change
// on, 0 when none does. A listing that has the row but no longer that pull request
// ends it: the engine then reads whether it was merged.
func copyCoveredBy(s *Server, it StageTrackerItem, rec stagelabels.Record) int {
	o := rec.CopyOutcomeOf(it.Head)
	if o.CoveredBy <= 0 || o.Refused != "" || it.FromFork || s.deps == nil || s.deps.Config == nil {
		return 0
	}
	if _, on := s.deps.Config.HubView().PRCopyAfterWait(); !on {
		return 0
	}
	repo := s.canonicalLaneRepo(it.Repo)
	if _, listed := s.listedPR(repo, it.Number); listed {
		if _, open := s.listedPR(repo, o.CoveredBy); !open {
			return 0
		}
	}
	return o.CoveredBy
}

// unwritableStepFor is who carries such a head on now: the hive with its own copy,
// or the worker to hand it to. takeoverNone when nobody can push it.
func unwritableStepFor(s *Server, it StageTrackerItem, now time.Time) (how simpleTakeover, to string) {
	rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number))
	workflow := it.WorkflowPath || stageTrackerWorkflowPathHeld(it.Reason, rec, ok)
	copied := rec.CopyOutcomeOf(it.Head)
	if copied.Refused != "" && copied.CoveredBy > 0 {
		return takeoverNone, "" // the change is on the base already
	}
	if !workflow && copied.Refused == "" && (!rec.Adopted(it.Head) || copied.CoveredBy > 0) {
		return takeoverCopy, ""
	}
	if to = s.forkCarrier(it, workflow, now); to != "" {
		return takeoverReroute, to
	}
	if !workflow && copied.Refused == "" {
		return takeoverCopy, "" // failed once; its cause may be gone
	}
	return takeoverNone, ""
}

// unwritableFor is what a row waits for while its author has the time.
func unwritableFor(it StageTrackerItem) string {
	if needsMessageRewrite(it) {
		return nonEmpty(strings.TrimPrefix(strings.TrimSpace(it.Author), "@"), "its author") + " to rewrite the commit messages, which only the owner of a branch may do"
	}
	if stageTrackerBaseConflict(it) {
		return nonEmpty(strings.TrimPrefix(strings.TrimSpace(it.Author), "@"), "its author") + " to merge its base in or rebase it: no worker may push to this branch"
	}
	return nonEmpty(strings.TrimPrefix(strings.TrimSpace(it.Author), "@"), "its author") + " to push: no worker may push to this branch"
}

// unwritableThen is what the hive does after that.
const unwritableThen = "the hive, or a worker that can push it, carries the same commits on in a pull request of its own; nothing is pushed to this branch, and it stays open until that merges"
