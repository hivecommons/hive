package dashboard

import (
	"testing"
	"time"
)

// TestStageTrackerItemActor is the owner's rule: one contributor id is used by
// both the person and their clanker's relay sessions, so the producer label is
// read from recorded evidence (a relay claim's session, a dashboard action),
// never from the shared login. Absent evidence is unknown.
func TestStageTrackerItemActor(t *testing.T) {
	t1 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	clankerClaim := &StageTrackerClaimant{Kind: claimantKindClanker, Login: "clubanderson", Session: "claude", Source: claimantSourceClaimLedger, Since: &t1}
	personClaim := &StageTrackerClaimant{Kind: claimantKindPerson, Login: "clubanderson", Source: claimantSourceClaimLedger, Since: &t1}
	authorGuess := &StageTrackerClaimant{Kind: claimantKindClanker, Login: "clubanderson", Source: claimantSourceAuthor, Since: &t1}
	humanAction := func(at time.Time) *StageTrackerOperatorAction {
		return &StageTrackerOperatorAction{Action: operatorActionApprove, Actor: "clubanderson", ActorKind: actorKindHuman, At: at}
	}
	legacyAction := func(at time.Time) *StageTrackerOperatorAction {
		return &StageTrackerOperatorAction{Action: operatorActionApprove, Actor: "clubanderson", At: at}
	}
	for _, tc := range []struct {
		name    string
		claim   *StageTrackerClaimant
		action  *StageTrackerOperatorAction
		want    string
		session string
	}{
		{"relay session claim under the human's own id is clanker", clankerClaim, nil, actorKindClanker, "claude"},
		{"dashboard action by the same id is human", nil, humanAction(t1), actorKindHuman, ""},
		{"the newer dashboard action wins over an earlier relay claim", clankerClaim, humanAction(t2), actorKindHuman, ""},
		{"a relay claim taken after the action wins again", clankerClaim, humanAction(t1.Add(-time.Minute)), actorKindClanker, "claude"},
		{"a person's own ledger claim is human", personClaim, nil, actorKindHuman, ""},
		{"an author-kind guess is not evidence", authorGuess, nil, actorKindUnknown, ""},
		{"a legacy action record says nothing, so it is unknown", nil, legacyAction(t1), actorKindUnknown, ""},
		{"no evidence at all is unknown", nil, nil, actorKindUnknown, ""},
	} {
		kind, session := stageTrackerItemActor(tc.claim, tc.action)
		if kind != tc.want || session != tc.session {
			t.Errorf("%s: got kind=%q session=%q, want kind=%q session=%q", tc.name, kind, session, tc.want, tc.session)
		}
	}
}

// TestStageTrackerResolveActivityActorsStampsLinkedPRs keeps a nested PR's
// sub-row on the same label as its own row.
func TestStageTrackerResolveActivityActorsStampsLinkedPRs(t *testing.T) {
	since := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	items := []StageTrackerItem{
		{Kind: "issue", Number: 7, Claimant: &StageTrackerClaimant{Kind: claimantKindClanker, Session: "claude", Source: claimantSourceClaimLedger, Since: &since}},
		{Kind: "pr", Number: 8, LinkedPRs: []StageTrackerLinkedPR{{Number: 9, Claimant: &StageTrackerClaimant{Kind: claimantKindClanker, Session: "codex", Source: claimantSourceClaimLedger, Since: &since}}}},
		{Kind: "pr", Number: 10},
	}
	stageTrackerResolveActivityActors(items)
	if items[0].ActorKind != actorKindClanker || items[0].ActorSession != "claude" {
		t.Fatalf("issue 7 actor = %q/%q, want clanker/claude", items[0].ActorKind, items[0].ActorSession)
	}
	if got := items[1].LinkedPRs[0]; got.ActorKind != actorKindClanker || got.ActorSession != "codex" {
		t.Fatalf("linked PR 9 actor = %q/%q, want clanker/codex", got.ActorKind, got.ActorSession)
	}
	if items[2].ActorKind != actorKindUnknown || items[2].ActorSession != "" {
		t.Fatalf("PR 10 with no evidence actor = %q/%q, want unknown", items[2].ActorKind, items[2].ActorSession)
	}
}
