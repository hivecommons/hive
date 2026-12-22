package dashboard

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// hivecommons/hive#25986: pluk PR 642 was authored by one login and
// remediated by a scanner working under another, and its Remediating chevron
// still wore the author's avatar. The chevron draws its face from
// stage_actor and its holder name from claimant, and the live-holder pass
// left both describing the author. These tests pin the rule: while a live
// holder works a 070/072 row, both fields name the holder; the row's author
// is untouched; and with no holder the earlier derivation stands.

const (
	liveHolderOtherAuthor = "hanthor"
	liveHolderWorkerLogin = "clubanderson"
)

// assertHolderIdentity fails unless the row's chevron identity is the
// holder's and nothing in it names the author.
func assertHolderIdentity(t *testing.T, it StageTrackerItem, wantSource string) {
	t.Helper()
	if it.Author != liveHolderOtherAuthor {
		t.Fatalf("#%d: author = %q, want it left as %q (the face beside the PR number)", it.Number, it.Author, liveHolderOtherAuthor)
	}
	sa := it.StageActor
	if sa == nil {
		t.Fatalf("#%d: no stage_actor on a held row", it.Number)
	}
	if sa.Kind != StageActorClanker || sa.Login != liveHolderWorkerLogin {
		t.Fatalf("#%d: stage_actor = %+v, want clanker @%s (the holder)", it.Number, sa, liveHolderWorkerLogin)
	}
	if want := it.LiveHolder.Name() + stageTrackerLiveHolderWhySuffix; sa.Why != want {
		t.Fatalf("#%d: stage_actor.why = %q, want %q", it.Number, sa.Why, want)
	}
	if sa.HumanReason != "" {
		t.Fatalf("#%d: stage_actor still carries a person's reason %q", it.Number, sa.HumanReason)
	}
	c := it.Claimant
	if c == nil {
		t.Fatalf("#%d: no claimant on a held row", it.Number)
	}
	if c.Kind != claimantKindClanker || c.Login != liveHolderWorkerLogin || c.Source != wantSource {
		t.Fatalf("#%d: claimant = %+v, want clanker @%s from %s", it.Number, c, liveHolderWorkerLogin, wantSource)
	}
	for _, text := range []string{sa.Why, sa.Login, c.Login} {
		if strings.Contains(text, liveHolderOtherAuthor) {
			t.Fatalf("#%d: held row's chevron identity still names the author: %q", it.Number, text)
		}
	}
}

// The measured shape and its 070 sibling: a PR authored by one login, held
// by a scanner under another, through a role-work claim or a presence
// heartbeat.
func TestStageTrackerLiveHolderIsTheChevronIdentityNotTheAuthor(t *testing.T) {
	now := time.Date(2026, 12, 22, 5, 40, 0, 0, time.UTC)
	cases := []struct {
		name       string
		number     int
		stage      int
		holder     func(*Server)
		wantSource string
	}{
		{"072 role-work scanner claim", 642, trackerNumberReturned, claimScannerHolder("hivecommons/hive", 642), stageTrackerLiveHolderClaimSource},
		{"070 worker-presence scanner", 221, trackerNumberFixing, announceScannerHolder("hivecommons/hive", 221, time.Hour), stageTrackerLiveHolderPresenceSource},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, store, status := liveHolderFixtureBy(t, now, liveHolderOtherAuthor, tc.number, tc.stage, tc.stage == trackerNumberReturned, tc.holder)
			it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", tc.number)
			assertRemediatingRow(t, it)
			assertHolderIdentity(t, it, tc.wantSource)
		})
	}
}

// Negative: nobody holds the row, so the chevron identity is still the
// author's, exactly as the earlier passes derived it.
func TestStageTrackerNoLiveHolderKeepsAuthorAsChevronIdentity(t *testing.T) {
	now := time.Date(2026, 12, 22, 5, 40, 0, 0, time.UTC)
	s, store, status := liveHolderFixtureBy(t, now, liveHolderOtherAuthor, 642, trackerNumberReturned, true, nil)
	it := trackerItem(t, s.buildStageTracker(status, store, now), "pr", 642)
	if it.LiveHolder != nil {
		t.Fatalf("live_holder on a row nobody holds: %+v", it.LiveHolder)
	}
	if it.StageActor == nil || it.StageActor.Login != liveHolderOtherAuthor {
		t.Fatalf("unheld row's stage_actor = %+v, want the author @%s", it.StageActor, liveHolderOtherAuthor)
	}
	if it.Claimant == nil || it.Claimant.Login != liveHolderOtherAuthor || it.Claimant.Source != claimantSourceAuthor {
		t.Fatalf("unheld row's claimant = %+v, want the author fallback @%s", it.Claimant, liveHolderOtherAuthor)
	}
}

// The identity step on its own: which claimant it may replace, where the
// actor's since comes from, and the holders it must not speak for.
func TestStageTrackerApplyLiveHolderIdentity(t *testing.T) {
	stageSince := time.Date(2026, 12, 21, 22, 53, 4, 0, time.UTC)
	heldSince := time.Date(2026, 12, 22, 5, 32, 49, 0, time.UTC)
	authorRow := func() StageTrackerItem {
		return StageTrackerItem{
			Kind: "pr", Repo: "hivecommons/pluk", Number: 642, Stage: trackerNumberReturned,
			Author: liveHolderOtherAuthor, StageSince: &stageSince,
			StageActor: &StageTrackerActor{Kind: StageActorHuman, Login: liveHolderOtherAuthor, Since: &stageSince, Why: "@hanthor must act", HumanReason: "@hanthor must act"},
			Claimant:   &StageTrackerClaimant{Kind: claimantKindClanker, Login: liveHolderOtherAuthor, Since: &stageSince, Source: claimantSourceAuthor},
		}
	}
	holder := func() *StageTrackerLiveHolder {
		return &StageTrackerLiveHolder{Login: liveHolderWorkerLogin, Role: "scanner", Source: stageTrackerLiveHolderClaimSource, Since: &heldSince}
	}

	t.Run("author fallback is replaced and dated from the hold", func(t *testing.T) {
		it := authorRow()
		it.LiveHolder = holder()
		stageTrackerApplyLiveHolderIdentity(&it, it.LiveHolder)
		assertHolderIdentity(t, it, stageTrackerLiveHolderClaimSource)
		if it.StageActor.Since == nil || !it.StageActor.Since.Equal(heldSince) || it.Claimant.Since == nil || !it.Claimant.Since.Equal(heldSince) {
			t.Fatalf("since = actor %v claimant %v, want the hold's %v", it.StageActor.Since, it.Claimant.Since, heldSince)
		}
		if want := "@clubanderson's scanner clanker is remediating it"; it.StageActor.Why != want {
			t.Fatalf("why = %q, want %q", it.StageActor.Why, want)
		}
	})

	t.Run("a missing claimant is filled", func(t *testing.T) {
		it := authorRow()
		it.Claimant = nil
		it.LiveHolder = holder()
		stageTrackerApplyLiveHolderIdentity(&it, it.LiveHolder)
		assertHolderIdentity(t, it, stageTrackerLiveHolderClaimSource)
	})

	t.Run("a hold with no start time is dated from the stage", func(t *testing.T) {
		it := authorRow()
		h := holder()
		h.Since = nil
		stageTrackerApplyLiveHolderIdentity(&it, h)
		if it.StageActor.Since == nil || !it.StageActor.Since.Equal(stageSince) || it.Claimant.Since == nil || !it.Claimant.Since.Equal(stageSince) {
			t.Fatalf("since = actor %v claimant %v, want the stage's %v", it.StageActor.Since, it.Claimant.Since, stageSince)
		}
		zero := time.Time{}
		it = authorRow()
		h.Since = &zero
		stageTrackerApplyLiveHolderIdentity(&it, h)
		if it.StageActor.Since == nil || !it.StageActor.Since.Equal(stageSince) {
			t.Fatalf("zero hold time dated the actor %v, want the stage's %v", it.StageActor.Since, stageSince)
		}
	})

	t.Run("a recorded claim is never overwritten", func(t *testing.T) {
		for _, source := range []string{claimantSourceClaimLedger, claimantSourceClaimComment, claimantSourceAssignee, claimantSourceKickHistory} {
			it := authorRow()
			it.Claimant = &StageTrackerClaimant{Kind: claimantKindPerson, Login: "alice", Source: source}
			stageTrackerApplyLiveHolderIdentity(&it, holder())
			if it.Claimant.Login != "alice" || it.Claimant.Source != source || it.Claimant.Kind != claimantKindPerson {
				t.Fatalf("%s claim was overwritten: %+v", source, it.Claimant)
			}
			if it.StageActor.Login != liveHolderWorkerLogin {
				t.Fatalf("%s claim: stage_actor = %+v, want the holder", source, it.StageActor)
			}
		}
	})

	t.Run("a holder with no login names nobody", func(t *testing.T) {
		for _, h := range []*StageTrackerLiveHolder{nil, {Login: "  ", Role: "scanner", Source: stageTrackerLiveHolderRosterSource}} {
			it := authorRow()
			stageTrackerApplyLiveHolderIdentity(&it, h)
			if it.StageActor.Login != liveHolderOtherAuthor || it.StageActor.Kind != StageActorHuman || it.Claimant.Login != liveHolderOtherAuthor || it.Claimant.Source != claimantSourceAuthor {
				t.Fatalf("holder %+v rewrote the row: actor=%+v claimant=%+v", h, it.StageActor, it.Claimant)
			}
		}
		stageTrackerApplyLiveHolderIdentity(nil, holder())
	})
}

// The issue riding a held PR and its nested PR sub-row take the holder's
// identity too: the pass runs before the actors are resolved onto them. Both
// issue shapes are covered: 030 PR in progress, and 040 covered-by-PR whose
// own actor is "its PR" (the row that showed no face while its PR was being
// remediated).
func TestStageTrackerLiveHolderIdentityReachesTheCoveringIssue(t *testing.T) {
	now := time.Date(2026, 12, 22, 5, 40, 0, 0, time.UTC)
	authorActor := func() *StageTrackerActor {
		return &StageTrackerActor{Kind: StageActorHuman, Login: liveHolderOtherAuthor, Why: "@hanthor must act", HumanReason: "@hanthor must act"}
	}
	cases := []struct {
		name  string
		stage int
		actor string
	}{
		{"030 PR in progress", trackerNumberPRInProgress, ""},
		{"040 covered by PR", trackerNumberCoveredByPR, "its PR"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer()
			s.workerPresence().Announce(liveHolderWorkerLogin, "scanner", "t7vmj",
				[]externalWorkerPresenceItem{{Repo: "hivecommons/pluk", Number: 642, Kind: "fix-pr", State: "working"}}, true, time.Hour)
			items := []StageTrackerItem{
				{Kind: "issue", Repo: "hivecommons/pluk", Number: 640, Stage: tc.stage, Actor: tc.actor, LinkedPR: 642, StageActor: authorActor(),
					LinkedPRs: []StageTrackerLinkedPR{{Number: 642, StageActor: authorActor()}}},
				{Kind: "pr", Repo: "hivecommons/pluk", Number: 642, Stage: trackerNumberReturned, Author: liveHolderOtherAuthor, StageActor: authorActor()},
			}
			s.stageTrackerApplyLiveHolderPresentation(items, nil, now)
			stageTrackerResolveActors(items)
			got := items[0].StageActor
			if got == nil || got.Login != liveHolderWorkerLogin || got.Kind != StageActorClanker {
				t.Fatalf("covering issue's stage_actor = %+v, want the holder @%s", got, liveHolderWorkerLogin)
			}
			if got.HumanReason != "" || strings.Contains(got.Why, liveHolderOtherAuthor) {
				t.Fatalf("covering issue still asks for the author: %+v", got)
			}
			if lp := items[0].LinkedPRs[0].StageActor; lp == nil || lp.Login != liveHolderWorkerLogin {
				t.Fatalf("nested PR's stage_actor = %+v, want the holder @%s", lp, liveHolderWorkerLogin)
			}
		})
	}
}

// TestStageTrackerLiveHolderFaceJS runs the render proof under node: the
// real chevron renderer draws the holder's face, hover name and holder name
// on a held row, the PR number keeps the author's face, and a row nobody
// holds is unchanged.
func TestStageTrackerLiveHolderFaceJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	if out, err := exec.Command(node, "--test", "stage_tracker_live_holder_face.test.js").CombinedOutput(); err != nil {
		t.Fatalf("live-holder face JavaScript: %v\n%s", err, out)
	}
}
