package dashboard

import (
	"strings"
	"time"
)

// Actor labelling for activity items (the Hive activity monitor's rows).
//
// One contributor registration (one ContributorID, one GitHub login) is used
// by BOTH the person clicking in the dashboard and the relay sessions their
// clanker runs. The author of a GitHub item therefore cannot say which of the
// two produced it: a login that has a contributor profile is labelled
// "clanker" by stageTrackerRegistryAuthorKind whatever produced the item, and
// a person's dashboard action under the same login reads identically. The
// actor label below is recorded from evidence instead of guessed from the
// login:
//
//   - a contributor claim in the worker ledger carries the relay session that
//     took the work (claims.Claim.Kind + claims.Claim.Session), so an item a
//     relay session holds is actorKindClanker with that session id;
//   - an operator-action record is written only by the dashboard wrapper
//     (recordOperatorAction) around an authenticated person's request, so it
//     is actorKindHuman;
//   - anything else is actorKindUnknown. Absent means unknown: an old relay
//     that declares no session kind, and an item with no recorded claim or
//     action, must never render as a confident human or clanker.
//
// This is display metadata only. It changes nothing about claims, attribution
// credit, assignment or merge admission.
const (
	// actorKindUnknown is the empty string: the producer was never recorded.
	// It rides every wire field as an omitted key (omitempty).
	actorKindUnknown = ""
	// actorKindHuman is a person acting from the dashboard.
	actorKindHuman = authorKindHuman
	// actorKindClanker is a relay session (the clanker) acting under the
	// contributor's registration.
	actorKindClanker = authorKindClanker
)

// sessionKindRelay is the wire value a relay session declares for its kind
// (WSMessage.SessionKind). "clanker" is accepted as the same declaration so a
// relay can say either word; both normalize to actorKindClanker.
const (
	sessionKindRelay   = "relay"
	sessionKindClanker = "clanker"
)

// normalizeSessionKind maps a client-declared session kind onto the actor
// label a relay session gets, or actorKindUnknown for anything unrecognized
// (including a legacy relay that declares nothing at all). An unknown value is
// never echoed: it degrades to unknown, not to a wrong indicator.
func normalizeSessionKind(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case sessionKindRelay, sessionKindClanker:
		return actorKindClanker
	}
	return actorKindUnknown
}

// stageTrackerItemActor labels the producer of the item's most recent recorded
// activity. A dashboard action and a relay session can both touch one item, so
// the newest of the two wins; with neither recorded it is unknown.
//
// Only the human/clanker split is resolved here. A hive agent's claim is
// deliberately left unknown: this label exists to separate the two actors that
// share one contributor id, and hive work has its own indicators.
func stageTrackerItemActor(claimant *StageTrackerClaimant, action *StageTrackerOperatorAction) (kind, session string) {
	claimKind, claimSession := actorKindUnknown, ""
	var claimAt time.Time
	if claimant != nil && claimant.Source == claimantSourceClaimLedger {
		// Only the hub's own claim ledger records who took the work. A kind
		// read off the author, an assignee or a GitHub-side marker is the very
		// guess this label replaces, so it stays unknown.
		switch claimant.Kind {
		case claimantKindClanker:
			claimKind, claimSession = actorKindClanker, claimant.Session
		case claimantKindPerson:
			claimKind = actorKindHuman
		}
		if claimant.Since != nil {
			claimAt = *claimant.Since
		}
	}
	actionKind := actorKindUnknown
	var actionAt time.Time
	if action != nil {
		// Only a record that says it was a person is a person. A legacy record
		// written before actor_kind existed says nothing and stays unknown.
		actionKind = action.ActorKind
		actionAt = action.At
	}
	if actionKind != actorKindUnknown && !actionAt.Before(claimAt) {
		return actionKind, ""
	}
	return claimKind, claimSession
}

// stageTrackerResolveActivityActors stamps actor_kind / actor_session onto
// every item and its nested linked PRs from the evidence the tracker already
// carries. It runs after the claimants and operator actions are stamped and
// before the payload is served.
func stageTrackerResolveActivityActors(items []StageTrackerItem) {
	for i := range items {
		it := &items[i]
		it.ActorKind, it.ActorSession = stageTrackerItemActor(it.Claimant, it.LastOperatorAction)
		for j := range it.LinkedPRs {
			lp := &it.LinkedPRs[j]
			lp.ActorKind, lp.ActorSession = stageTrackerItemActor(lp.Claimant, lp.LastOperatorAction)
		}
	}
}
