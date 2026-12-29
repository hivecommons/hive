package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// Every stage that knows who is on the row, or whom it waits for, names them for
// the chevron's face; a row that names nobody has none.
func TestTheChevronNamesWhoeverTheRowIsWith(t *testing.T) {
	held := func(active bool, via string) *StageTrackerWork {
		return &StageTrackerWork{Active: active, Kind: workKindClanker, Login: "sam", Via: via}
	}
	row := func(kind, stage string, edit func(*StageTrackerItem)) StageTrackerItem {
		it := StageTrackerItem{Repo: "acme/api", Number: 1, Kind: kind, Simple: &StageTrackerSimple{Stage: stage}}
		edit(&it)
		return it
	}
	for name, tc := range map[string]struct {
		it   StageTrackerItem
		want *StageTrackerChevronActor
	}{
		"claimed, nobody has started": {row("issue", simpleStageClaimed, func(it *StageTrackerItem) {
			it.Simple.Claim, it.Work = simpleClaimWaiting, held(true, actorViaRelay)
		}), &StageTrackerChevronActor{Login: "sam", Kind: actorViaRelay, Waiting: true}},
		"claimed, known from its claim alone": {row("issue", simpleStageClaimed, func(it *StageTrackerItem) {
			it.Claimant = &StageTrackerClaimant{Kind: claimantKindClanker, Login: "@sam", Source: claimantSourceClaimLedger}
		}), &StageTrackerChevronActor{Login: "sam", Kind: actorViaRelay}},
		"a pull request at work": {row("pr", simpleStagePR, func(it *StageTrackerItem) { it.Work = held(true, actorViaWorker) }),
			&StageTrackerChevronActor{Login: "sam", Kind: actorViaWorker}},
		"held without a push": {row("pr", simpleStagePR, func(it *StageTrackerItem) { it.Work = held(false, actorViaSession) }),
			&StageTrackerChevronActor{Login: "sam", Kind: actorViaSession, Waiting: true}},
		"a draft that waits for its author": {row("pr", simpleStagePR, func(it *StageTrackerItem) {
			it.Author, it.Work = "ann", &StageTrackerWork{Idle: workIdleNobody, WaitingFor: "the author (ann) to mark this draft ready for review"}
		}), &StageTrackerChevronActor{Login: "ann", Kind: actorViaPerson, Waiting: true}},
		"a pull request that waits for its relay": {row("pr", simpleStagePR, func(it *StageTrackerItem) {
			it.Presence = &StageTrackerPresence{Kind: presenceKindClanker, Login: "ann"}
			it.Work = &StageTrackerWork{Idle: workIdleNobody, WaitingFor: "ann's relay (offline)"}
		}), &StageTrackerChevronActor{Login: "ann", Kind: actorViaRelay, Waiting: true}},
		"CI, a worker holds it": {row("pr", simpleStageCI, func(it *StageTrackerItem) { it.Work = held(true, actorViaAgent) }),
			&StageTrackerChevronActor{Login: "sam", Kind: actorViaAgent}},
		"CI, held and quiet": {row("pr", simpleStageCI, func(it *StageTrackerItem) { it.Work = held(false, actorViaWorker) }), nil},
		"a reviewer who was asked": {row("pr", simpleStageReview, func(it *StageTrackerItem) {
			it.Work = &StageTrackerWork{Review: &StageTrackerWork{Idle: workIdleNoReviewer, Login: "sam"}}
		}), &StageTrackerChevronActor{Login: "sam", Kind: workKindClanker, Waiting: true}},
		"the review's question names a person": {row("pr", simpleStageReview, func(it *StageTrackerItem) {
			it.Simple.NeedsDecision, it.Simple.WaitsFor = true, "ann"
		}), &StageTrackerChevronActor{Login: "ann", Kind: actorViaPerson, Waiting: true}},
		"the merge waits for a person": {row("pr", simpleStageMerge, func(it *StageTrackerItem) {
			it.StageActor = &StageTrackerActor{Kind: StageActorHuman, Login: "ann"}
		}), &StageTrackerChevronActor{Login: "ann", Kind: actorViaPerson, Waiting: true}},
		"the merge waits for the hive": {row("pr", simpleStageMerge, func(it *StageTrackerItem) {
			it.StageActor = &StageTrackerActor{Kind: StageActorHive, Login: "merger"}
		}), nil},
		"you decide": {row("pr", simpleStageReview, func(it *StageTrackerItem) {
			it.Simple.NeedsDecision, it.Work = true, &StageTrackerWork{Review: held(true, actorViaWorker)}
		}), &StageTrackerChevronActor{Kind: actorYou, Waiting: true}},
		"an issue asks you": {row("issue", simpleStageActionable, func(it *StageTrackerItem) { it.Simple.NeedsDecision = true }),
			&StageTrackerChevronActor{Kind: actorYou, Waiting: true}},
		"a finished review waits for the hive": {row("pr", simpleStageReview, func(it *StageTrackerItem) {
			it.Simple.Outcome = &StageTrackerOutcome{State: string(askpolicy.StateMoving), Step: string(askpolicy.StepMerge)}
		}), &StageTrackerChevronActor{Login: actorTheHive, Kind: actorViaAgent, Waiting: true}},
		"a review asked its author for changes": {row("pr", simpleStageReview, func(it *StageTrackerItem) {
			it.Author, it.AuthorKind = "ann", authorKindHuman
			it.Simple.Outcome = &StageTrackerOutcome{State: string(askpolicy.StateMoving), Step: string(askpolicy.StepAskAuthor)}
		}), &StageTrackerChevronActor{Login: "ann", Kind: actorViaPerson, Waiting: true}},
		"on hold": {row("pr", simpleStagePR, func(it *StageTrackerItem) {
			it.Simple.Marker, it.Work = simpleMarkerHold, held(true, actorViaWorker)
		}), nil},
		"nobody": {row("pr", simpleStagePR, func(it *StageTrackerItem) { it.Work = &StageTrackerWork{Idle: workIdleNobody} }), nil},
	} {
		items := []StageTrackerItem{tc.it}
		stageTrackerSetChevronActors(items)
		got := items[0].Simple.Actor
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s: actor = %+v, want %+v", name, got, tc.want)
		}
	}
}

// One login can run a worker loop and a session of its own. Only a claim made
// under the name a live worker loop reports is a worker's.
func TestASessionUnderALoginIsNotAWorker(t *testing.T) {
	now := time.Now()
	s := &Server{}
	store := s.workerPresence()
	for _, rec := range []externalWorkerPresence{
		{Login: "ann", Role: "scanner", Instance: "worker-3", ClaimInstance: "host-worker-3"},
		{Login: "ann", Role: "scanner", Instance: "worker-7"},
	} {
		rec.Since, rec.LastSeen, rec.ExpiresAt = now, now, now.Add(time.Hour)
		store.records[externalWorkerPresenceKey(rec.Login, rec.Role, rec.Instance)] = rec
	}
	for instance, want := range map[string]string{
		"host-worker-3": actorViaWorker, "host-worker-7": actorViaWorker, "host-worker-17": actorViaSession,
		"laptop": actorViaSession, "": actorViaSession,
	} {
		if got := s.stageTrackerLaneHolderVia("Ann", instance); got != want {
			t.Errorf("claim instance %q: %q, want %q", instance, got, want)
		}
	}
	if got := s.stageTrackerLaneHolderVia("sam", "host-worker-3"); got != actorViaSession {
		t.Errorf("another login's claim = %q, want %q", got, actorViaSession)
	}
	for source, want := range map[string]string{stageTrackerLiveHolderPresenceSource: actorViaWorker, stageTrackerLiveHolderRosterSource: actorViaRelay, stageTrackerLiveHolderClaimSource: actorViaSession} {
		if got := s.stageTrackerLiveHolderVia(&StageTrackerLiveHolder{Login: "ann", Instance: "laptop", Source: source}); got != want {
			t.Errorf("%s: %q, want %q", source, got, want)
		}
	}
}
