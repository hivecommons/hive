package dashboard

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// An abandoned pull request is taken over, not handed to its owner
// (hivecommons/hive#28269).
//
// The loop guard used to ask the owner as soon as the workers on a head gave
// up, and the board asked as soon as a contributor went offline, although
// somebody else could go on with the work. Now the hive first takes the pull
// request over, up to hub.pr_takeover_limit times per head:
//
//   - A branch workers may push to goes back on offer with its turn count at
//     zero, to any eligible worker.
//   - A fork no worker may push to goes to the adoption engine, which opens the
//     hive's own pull request on the author's commits and marks this one
//     superseded, under its own guards.
//
// Only a head whose takeover failed as well asks, with the finding. A security
// flag, a hold, a person's question or instruction, and a finding that says a
// person has to act are never taken over.

// simpleTakeover is how the hive goes on with a head its workers gave up on.
type simpleTakeover int

const (
	// takeoverNone: no takeover is left or allowed; the owner is asked.
	takeoverNone simpleTakeover = iota
	// takeoverWorkers: the head goes back on offer with its turns at zero.
	takeoverWorkers
	// takeoverFork: the hive opens its own pull request on the fork's commits.
	takeoverFork
	// takeoverRunning: that was asked for and the engine has not finished.
	takeoverRunning
)

const (
	// simpleHeldTakeover is why the lane does not offer a head in the minutes
	// before the sweep takes it over.
	simpleHeldTakeover = "The hive hands it to another worker, or takes it over itself, on its next sweep"
	// autoActionKindTakeover is the audit kind of a takeover.
	autoActionKindTakeover = "takeover"
)

// prTakeoverLimit resolves hub.pr_takeover_limit.
func (s *Server) prTakeoverLimit() int {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return config.DefaultPRTakeoverLimit
	}
	return s.deps.Config.HubView().EffectivePRTakeoverLimit()
}

// simpleTakeoverWait is how long a takeover the engine was asked for, or is due
// to make, may take before the owner is asked after all: hub.pr_wait_recheck.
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
// hands it to a person.
func simpleReviewAsksPerson(it StageTrackerItem) bool {
	a := it.ReviewActivity
	return stageTrackerHumanGateOnHead(a, it.Head) && (a.State == reviewStateHumanDecision || slices.ContainsFunc(a.Perspectives, func(p StageTrackerPerspective) bool {
		return p.Verdict == reviewVerdictRequiresHuman
	}))
}

// simpleTakeoverComing is how the hive goes on with the row's current head,
// which a worker's report or its spent turns keep off the lanes.
func (s *Server) simpleTakeoverComing(it StageTrackerItem, claims *clankerLaneClaimStore) simpleTakeover {
	limit := s.prTakeoverLimit()
	if limit == 0 || it.Kind != "pr" || it.Head == "" || simpleTakeoverBarred(it) || s.simpleWorkflowsFinding(it) != "" {
		return takeoverNone // the last: no worker can push that change
	}
	repo := s.canonicalLaneRepo(it.Repo)
	rec, ok := s.stageStoreOrShared().Get(stagelabels.Key(repo, it.Number))
	if !ok {
		return takeoverNone // nothing to count it on
	}
	if used := rec.WorkerTakeovers(it.Head, s.itemDecidedAt(repo, it.Number)); used > 0 {
		by, _ := rec.AdoptionForced()
		adopted := rec.AdoptionLive(it.Head)
		if adopted && rec.AdoptedBy > 0 ||
			(adopted || by == stagelabels.AdoptForcedByAbandoned) && simpleLaneNow(claims).Before(rec.WorkerTakeover.At.Add(s.simpleTakeoverWait())) {
			return takeoverRunning
		}
		if used >= limit {
			return takeoverNone
		}
	}
	report, standing := s.standingNoWork(claims, repo, it.Number, it.Head)
	switch {
	case !standing:
		if s.simpleHeadTurnsSpent(it) {
			return takeoverWorkers
		}
	case report.Outcome == clankerLaneOutcomeUnmoved:
		return takeoverWorkers
	case report.Outcome == clankerLaneOutcomeNoWorkNeeded:
		// "Nothing I can change" answers a person's instruction, and a re-run
		// GitHub refuses the hive is that person's to start.
		if req, stands := s.standingDirection(it); stands && !req.Delegated || s.ciRerunRefused(it, repo) {
			return takeoverNone
		}
		return takeoverWorkers
	case report.Outcome == clankerLaneOutcomeNotWritable:
		if !it.FromFork {
			return takeoverWorkers // another login may push to this branch
		}
		if s.stageAdoptionEnabled() && s.stageTrackerMaintainerPolicy() == config.AdoptionMaintainerPolicyAdopt && forkRehomeSupersedeInReach(it, false) {
			return takeoverFork
		}
	}
	// "Already done elsewhere" asks whether to close it, and "blocked" waits
	// for something another worker cannot bring about either.
	return takeoverNone
}

// simpleTakeoversTried closes the question about a head that was taken over
// before: how often that was tried. "" when it never was.
func (s *Server) simpleTakeoversTried(it StageTrackerItem) string {
	repo := s.canonicalLaneRepo(it.Repo)
	rec, _ := s.stageStoreOrShared().Get(stagelabels.Key(repo, it.Number))
	switch n := rec.WorkerTakeovers(it.Head, s.itemDecidedAt(repo, it.Number)); n {
	case 0:
		return ""
	case 1:
		return " The hive had it taken over once already, and that did not move it."
	default:
		return " The hive had it taken over " + strconv.Itoa(n) + " times already, and that did not move it."
	}
}

// simpleTakeOver carries out how on a head nobody holds and counts it. rec is
// the report that kept the head off the lanes. It reports whether it wrote.
func (s *Server) simpleTakeOver(ctx context.Context, it StageTrackerItem, rec clankerLaneNoWork, how simpleTakeover, store *stagelabels.Store, now time.Time) bool {
	repo := s.canonicalLaneRepo(it.Repo)
	key := stagelabels.Key(repo, it.Number)
	switch how {
	case takeoverWorkers:
	case takeoverFork:
		if _, paused := s.repoWritesPaused(repo); paused || s.deps.GHClient == nil {
			return false
		}
		if err := s.requestForkTakeover(ctx, repo, it.Number); err != nil {
			s.logger.Warn("simple workflow: takeover of a fork no worker may push to not requested; the next sweep tries again", "repo", repo, "number", it.Number, "error", err)
			return false
		}
	default:
		return false
	}
	count, ok := store.NoteWorkerTakeover(key, it.Head, s.itemDecidedAt(repo, it.Number), now)
	if !ok {
		return false
	}
	store.SetReworkRequeue(key, stagelabels.ReworkRequeue{})
	what := "offered to workers again, turns at zero"
	if how == takeoverFork {
		what = "the hive opens its own pull request on the author's commits"
		// The report stays: it is the question if the takeover opens nothing.
		store.NoteAdoptionForced(key, stagelabels.AdoptForcedByAbandoned, now)
		if s.deps.SweepNudge != nil {
			s.deps.SweepNudge(repo, it.Number)
		}
	} else {
		s.clankerLaneClaims().takeOverNoWork(repo, it.Number, rec)
	}
	if s.audit != nil {
		s.audit.LogRecord(s.delegateHiveID(), auditAutoAction, auditDetail("repo", repo, "number", strconv.Itoa(it.Number), "head", it.Head,
			"kind", autoActionKindTakeover, "what", what, "after", rec.Outcome, "count", strconv.Itoa(count)+"/"+strconv.Itoa(s.prTakeoverLimit())), "", repo, it.Number)
	}
	s.invalidateStageTrackerCache()
	s.logger.Info("simple workflow: abandoned pull request taken over", "repo", repo, "number", it.Number, "head", it.Head, "what", what, "after", rec.Outcome, "count", count, "max", s.prTakeoverLimit())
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

// requestForkTakeover puts the adoption request on repo#number that Adopt now
// puts on, so the stage pass takes the head up whatever stage it is at.
func (s *Server) requestForkTakeover(ctx context.Context, repo string, number int) error {
	gh := s.deps.GHClient
	if err := gh.EnsureIssueLabel(ctx, repo, delegatedecision.LabelAdoptSupersede, adoptRequestLabelColor, adoptRequestLabelDesc); err != nil {
		return err
	}
	return gh.AddLabels(ctx, repo, number, []string{delegatedecision.LabelAdoptSupersede})
}

// simpleParkTakeover is how the hive goes on with a pull request it parked on
// this very head before anybody took it over: a park from before this rule, or
// one whose limit was raised since. Everything but the hive's own needs-human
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
	return s.simpleTakeoverComing(it, s.clankerLaneClaims())
}

// stageTrackerCoverAbandoned keeps a row from asking because its contributor is
// offline, or because the hive's own fixer stalled, while somebody else moves
// it: a lane offers it or has it, or the engine's own takeover is due. A
// takeover that is overdue by hub.pr_wait_recheck asks as before.
func (s *Server) stageTrackerCoverAbandoned(items []StageTrackerItem, store *stagelabels.Store, now time.Time) {
	if store == nil || !s.simpleWorkflow() || s.prTakeoverLimit() == 0 {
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
	v := stageTrackerAutoAdoption(it, rec, true, s.stageTrackerPresence(), clock, now)
	return v.Running && now.Before(v.At.Add(s.simpleTakeoverWait()))
}
