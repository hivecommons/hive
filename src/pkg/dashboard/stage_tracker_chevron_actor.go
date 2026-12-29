package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/claims"
)

// The face on the lit chevron (hivecommons/hive#27918).
//
// Every stage that knows who is on the row, or who it waits for, shows that
// account's face with one badge. The server picks both here, once per row, so
// the stages cannot drift apart; the page only draws them.

// What a holder is (StageTrackerWork.Via, StageTrackerChevronActor.Kind). A
// login alone does not say it: one account can run a worker loop, a relay and a
// session of its owner's at the same time.
const (
	// actorViaAgent is one of the hive's own agents, in its pod.
	actorViaAgent = "agent"
	// actorViaWorker is a ClankeR worker loop: it sends the hive heartbeats
	// under the name it claims work with.
	actorViaWorker = "worker"
	// actorViaRelay is a contributor's relay, handed work over its connection.
	actorViaRelay = "relay"
	// actorViaSession is a lane claim under a login that no worker loop
	// answers for. The hive cannot tell the person from a session they run, so
	// the badge is a person's.
	actorViaSession = "session"
	actorViaPerson  = "person"
	// actorYou is whoever reads the page: the row asks them. It has no login
	// here; the page puts the reader's own face on it.
	actorYou = "you"
	// actorTheHive is the hive itself, with no agent named.
	actorTheHive = "the hive"
)

// StageTrackerChevronActor is whose face the lit chevron shows.
type StageTrackerChevronActor struct {
	Login string `json:"login,omitempty"`
	// Kind is you, agent, worker, relay, session or person, or "clanker" for a
	// worker the hive has no record of how it is connected.
	Kind string `json:"kind"`
	// Waiting is true when the row waits for them; else they are on it.
	Waiting bool `json:"waiting,omitempty"`
}

// stageTrackerLiveHolderVia is what kind of worker a live holder is.
func (s *Server) stageTrackerLiveHolderVia(h *StageTrackerLiveHolder) string {
	switch h.Source {
	case stageTrackerLiveHolderPresenceSource:
		return actorViaWorker
	case stageTrackerLiveHolderRosterSource:
		return actorViaRelay
	}
	return s.stageTrackerLaneHolderVia(h.Login, h.Instance)
}

// stageTrackerLaneHolderVia tells a worker loop's lane claim from any other
// made under the same login: the loop's heartbeat names the instance it claims
// as. A worker that does not send that name is known by its own, which ends it.
func (s *Server) stageTrackerLaneHolderVia(login, instance string) string {
	instance = strings.TrimSpace(instance)
	store := s.workerPresence()
	if store == nil || instance == "" {
		return actorViaSession
	}
	for _, rec := range store.List(store.now()) {
		own := strings.TrimSpace(rec.Instance)
		if strings.EqualFold(rec.Login, login) && (instance == rec.ClaimInstance || own != "" && (instance == own || strings.HasSuffix(instance, "-"+own))) {
			return actorViaWorker
		}
	}
	return actorViaSession
}

// stageTrackerClaimVia is what kind of holder a ledger claim names.
func stageTrackerClaimVia(kind claims.Kind) string {
	switch kind {
	case claims.KindAgent:
		return actorViaAgent
	case claims.KindContributor:
		return actorViaRelay
	case claims.KindHuman:
		return actorViaPerson
	}
	return ""
}

// stageTrackerSetChevronActors runs last, over the settled rows.
func stageTrackerSetChevronActors(items []StageTrackerItem) {
	stageTrackerEachSubject(items, func(row *StageTrackerSimple, subject StageTrackerItem) {
		row.Actor = stageTrackerChevronActorOf(subject, *row)
	})
}

// stageTrackerChevronActorOf is who is on the row at its stage, or whom it
// waits for; nil when nobody is named. it is the item the row speaks for.
func stageTrackerChevronActorOf(it StageTrackerItem, row StageTrackerSimple) *StageTrackerChevronActor {
	if row.parked() || row.Checking {
		return nil // nobody is meant to be on it, or it is being read again
	}
	person := func(login string) *StageTrackerChevronActor {
		return stageTrackerActorNamed(login, actorViaPerson, true)
	}
	if row.NeedsDecision {
		if named := person(row.WaitsFor); named != nil {
			return named
		}
		return &StageTrackerChevronActor{Kind: actorYou, Waiting: true}
	}
	switch row.Stage {
	case simpleStageClaimed:
		holder := stageTrackerWorkActor(it.Work)
		if holder == nil {
			holder = stageTrackerClaimantActor(it.Claimant)
		}
		if holder != nil {
			holder.Waiting = row.Claim == simpleClaimWaiting
		}
		return holder
	case simpleStagePR:
		if holder := stageTrackerWorkActor(it.Work); holder != nil {
			return holder
		}
		return stageTrackerAwaitedActor(it)
	case simpleStageCI:
		if it.Work != nil && it.Work.Active {
			return stageTrackerWorkActor(it.Work)
		}
	case simpleStageReview:
		if it.Work != nil {
			if reviewer := stageTrackerWorkActor(it.Work.Review); reviewer != nil {
				return reviewer
			}
		}
		return stageTrackerReviewAwaits(it, row.Outcome)
	case simpleStageMerge:
		if a := it.StageActor; a != nil && a.Kind == StageActorHuman {
			return person(a.Login)
		}
	}
	return nil
}

// stageTrackerReviewAwaits is whom a row at Review waits for when no reviewer is
// named: its author for the changes a review asked for, else the hive, whose
// step comes next.
func stageTrackerReviewAwaits(it StageTrackerItem, o *StageTrackerOutcome) *StageTrackerChevronActor {
	if o == nil || o.State != string(askpolicy.StateMoving) {
		return nil
	}
	if o.Step == string(askpolicy.StepAskAuthor) && it.AuthorKind != authorKindHive {
		kind := actorViaPerson
		if it.AuthorKind == authorKindClanker {
			kind = workKindClanker
		}
		return stageTrackerActorNamed(it.Author, kind, true)
	}
	return stageTrackerActorNamed(actorTheHive, actorViaAgent, true)
}

// stageTrackerWorkActor is the holder `work` names, at work or not.
func stageTrackerWorkActor(w *StageTrackerWork) *StageTrackerChevronActor {
	if w == nil {
		return nil
	}
	kind := w.Via
	if kind == "" {
		kind = map[string]string{workKindHive: actorViaAgent, workKindPerson: actorViaPerson}[w.Kind]
	}
	return stageTrackerActorNamed(w.Login, kind, !w.Active)
}

// stageTrackerClaimantActor is a claimed issue's holder where `work` has none.
func stageTrackerClaimantActor(c *StageTrackerClaimant) *StageTrackerChevronActor {
	if c == nil {
		return nil
	}
	return stageTrackerActorNamed(nonEmpty(c.Login, c.Agent), stageTrackerClaimantActorKind(c), false)
}

// stageTrackerClaimantActorKind is what kind of holder a claimant is, "" for a
// contributor known only from GitHub.
func stageTrackerClaimantActorKind(c *StageTrackerClaimant) string {
	switch {
	case c.Kind == claimantKindHiveAgent:
		return actorViaAgent
	case c.Kind == claimantKindPerson:
		return actorViaPerson
	case c.Kind == claimantKindClanker && c.Source == claimantSourceClaimLedger:
		return actorViaRelay
	}
	return ""
}

// stageTrackerAwaitedActor is the one account the hover's "Waiting for" names
// on a pull request nobody is on: its contributor's relay, or its author.
func stageTrackerAwaitedActor(it StageTrackerItem) *StageTrackerChevronActor {
	if it.Work == nil || it.Work.WaitingFor == "" {
		return nil
	}
	if p := it.Presence; p != nil && p.Kind == presenceKindClanker && strings.HasPrefix(it.Work.WaitingFor, stageTrackerPlainLogin(p.Login)+"'s relay") {
		return stageTrackerActorNamed(p.Login, actorViaRelay, true)
	}
	if author := stageTrackerPlainLogin(it.Author); author != "" && strings.HasPrefix(it.Work.WaitingFor, "the author ("+author+")") {
		return stageTrackerActorNamed(author, actorViaPerson, true)
	}
	return nil
}

// stageTrackerActorNamed is nil without a login: no face for nobody.
func stageTrackerActorNamed(login, kind string, waiting bool) *StageTrackerChevronActor {
	login = stageTrackerPlainLogin(login)
	if login == "" {
		return nil
	}
	return &StageTrackerChevronActor{Login: login, Kind: nonEmpty(kind, workKindClanker), Waiting: waiting}
}

func stageTrackerPlainLogin(login string) string {
	return strings.TrimPrefix(strings.TrimSpace(login), "@")
}
