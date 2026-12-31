package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// An author-owned rework item belongs to the owner's own clanker while that
// clanker is live, and must reach the shared clanker lane when it is not
// (hivecommons/hive#25724): the board showed a dozen returned PRs captioned
// "waiting on a human" that no lane counted, so the scanner pool starved.
func TestAuthorOwnedReworkLaneOffer(t *testing.T) {
	onlinePresence := func(string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{Registered: true, Online: true}, true
	}
	offlinePresence := func(string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{Registered: true, Online: false}, true
	}
	noPresence := func(string) (automerge.ContributorPresence, bool) {
		return automerge.ContributorPresence{}, false
	}
	item := func(author, kind string) StageTrackerItem {
		return StageTrackerItem{Kind: "pr", Repo: "hivecommons/hive", Number: 25724, Author: author, AuthorKind: kind}
	}
	check := func(item StageTrackerItem, presence func(string) (automerge.ContributorPresence, bool), wantOffer, wantWorking bool) {
		t.Helper()
		offer := stageTrackerAuthorOwnedLaneOfferable(item, presence)
		working := stageTrackerAuthorOwnedOwnerWorking(item, presence)
		if offer != wantOffer || working != wantWorking {
			t.Fatalf("author=%q kind=%q: offerable=%v ownerWorking=%v, want %v/%v", item.Author, item.AuthorKind, offer, working, wantOffer, wantWorking)
		}
	}

	t.Run("author-owned and no presence is offerable", func(t *testing.T) {
		check(item("clubanderson", authorKindClanker), noPresence, true, false)
		check(item("castrojo", ""), noPresence, true, false)
	})
	t.Run("a missing presence source is not a known absence", func(t *testing.T) {
		// The claim path can run on a hub-less server; nothing is offered on
		// a guess (stageTrackerAdoptLane's known result).
		check(item("castrojo", ""), nil, false, false)
		check(item("clubanderson", authorKindClanker), nil, false, false)
	})
	t.Run("author-owned with a live non-clanker owner is withheld as owner_working", func(t *testing.T) {
		check(item("castrojo", authorKindHuman), onlinePresence, false, true)
	})
	t.Run("author-owned clanker identity is offerable even while its relay is live", func(t *testing.T) {
		check(item("clubanderson", authorKindClanker), onlinePresence, true, false)
		check(item("kellyaa", authorKindClanker), noPresence, true, false)
	})
	t.Run("regression: a human-owned item with live presence is never offered to the pool", func(t *testing.T) {
		check(item("zoe", authorKindHuman), onlinePresence, false, true)
		check(item("zoe", authorKindHuman), offlinePresence, true, false)
	})
}

// authorOwnedLaneTestServer builds the live shape: two owner-authored 072 PRs
// with no relay here (offerable), one human owner's 072 PR whose relay is
// online (owner_working), one owner PR whose head was just pushed (in flight),
// and one external contributor's 072 PR that the lane must never carry.
func authorOwnedLaneTestServer(t *testing.T) *Server {
	t.Helper()
	s := localClankerTestServer(t)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	store := stagelabels.NewStore("", func() time.Time { return now })
	s.stageStore = store
	s.deps.OwnerLogin = func(login string) bool {
		return login == "clubanderson" || login == "kellyaa" || login == "castrojo"
	}
	s.presenceLookup = func(login string) (automerge.ContributorPresence, bool) {
		if login == "castrojo" {
			return automerge.ContributorPresence{Registered: true, Online: true}, true
		}
		return automerge.ContributorPresence{}, false
	}
	s.contributeHub = &ContributeWSHub{server: s, logger: s.logger}
	status := minimalPayload()
	status.HiveID = "hive"
	status.Repos = []FrontendRepo{{
		Name: "hive", Full: "hivecommons/hive",
		OpenPrs: []any{
			FrontendPR{PullRequest: ghpkg.PullRequest{Number: 25724, Title: "CI failed", Author: "clubanderson", HeadSHA: "aaa", Labels: []string{"stage/072-returned-to-contributor", "author/clanker"}}},
			FrontendPR{PullRequest: ghpkg.PullRequest{Number: 25813, Title: "conflicting", Author: "kellyaa", HeadSHA: "bbb", Labels: []string{"stage/072-returned-to-contributor", "author/clanker"}}},
			FrontendPR{PullRequest: ghpkg.PullRequest{Number: 25460, Title: "changes requested", Author: "castrojo", HeadSHA: "ccc", Labels: []string{"stage/072-returned-to-contributor", "author/human"}}},
			FrontendPR{PullRequest: ghpkg.PullRequest{Number: 25600, Title: "just pushed", Author: "clubanderson", HeadSHA: "ddd", Labels: []string{"stage/072-returned-to-contributor", "author/clanker"}}},
			FrontendPR{PullRequest: ghpkg.PullRequest{Number: 25500, Title: "external contributor", Author: "stranger", HeadSHA: "eee", Labels: []string{"stage/072-returned-to-contributor", "author/human"}}},
		},
	}}
	for _, n := range []int{25724, 25813, 25460, 25600, 25500} {
		store.Observe(stagelabels.Key("hivecommons/hive", n), stagelabels.ReturnedToContributor, "check-failing:x")
	}
	// #25600's owner already pushed a new head: its own CI/re-review is in
	// flight, so the shared lane must not hand it out.
	key25600 := stagelabels.Key("hivecommons/hive", 25600)
	store.NoteActivity(key25600, stagelabels.Activity{Head: "ccc", At: now.Add(-time.Hour)})
	store.NotePush(key25600, "ddd", now)
	s.UpdateStatus(status)
	return s
}

// TestRoleWorkCountsAuthorOwnedRework pins the fix: the returned PRs are in
// the lane's total, the two with no live lane are offerable, and the one a
// live human owner holds is withheld with its own reason instead of vanishing.
func TestRoleWorkCountsAuthorOwnedRework(t *testing.T) {
	s := authorOwnedLaneTestServer(t)
	items, withheld, offerable, withheldTotal, _ := s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	offered := map[int]clankerRoleWorkItem{}
	for _, it := range items {
		offered[it.Number] = it
	}
	for _, n := range []int{25724, 25813} {
		it, ok := offered[n]
		if !ok {
			t.Fatalf("#%d not offered; items=%+v", n, items)
		}
		if it.Source != clankerLaneSourceRework {
			t.Fatalf("#%d source = %q, want %q", n, it.Source, clankerLaneSourceRework)
		}
	}
	blocked := map[int]clankerRoleWorkWithheld{}
	for _, w := range withheld {
		blocked[w.Number] = w
	}
	w, ok := blocked[25460]
	if !ok {
		t.Fatalf("#25460 not withheld; withheld=%+v", withheld)
	}
	if w.Reason != withheldReasonOwnerWorking || w.Filtered != filterInFlight {
		t.Fatalf("#25460 withheld = %+v, want reason %q / filtered %q", w, withheldReasonOwnerWorking, filterInFlight)
	}
	held, ok := blocked[25600]
	if !ok {
		t.Fatalf("#25600 not withheld; withheld=%+v", withheld)
	}
	if held.Reason != withheldReasonInFlight {
		t.Fatalf("#25600 withheld = %+v, want reason %q", held, withheldReasonInFlight)
	}
	if _, ok := offered[25600]; ok {
		t.Fatalf("#25600 was offered while a pushed head's CI/re-review is in flight")
	}
	// An external contributor's PR is not author-owned: the lane must never
	// carry it (Nudge's comment-only path, #15202's explicit Adopt).
	if _, ok := offered[25500]; ok {
		t.Fatalf("#25500 (external contributor) was offered to the shared lane")
	}
	if _, ok := blocked[25500]; ok {
		t.Fatalf("#25500 (external contributor) was withheld as lane work")
	}
	if offerable != 2 || withheldTotal != 2 || offerable+withheldTotal != 4 {
		t.Fatalf("offerable=%d withheld=%d, want 2/2 (lane total 4)", offerable, withheldTotal)
	}
	if _, ok := offered[25460]; ok {
		t.Fatalf("#25460 was offered to the pool while its owner's lane is live")
	}
}

// TestAuthorOwnedReworkClaimPath covers the claim-time re-check the listing
// shares predicates with: an offerable owner row is accepted, a live owner's
// row, a pushed head and an external contributor's PR are refused.
func TestAuthorOwnedReworkClaimPath(t *testing.T) {
	s := authorOwnedLaneTestServer(t)
	cases := []struct {
		name   string
		number int
		want   bool
		why    string
	}{
		{"offerable owner row", 25724, true, "an owner with no live lane is the lane's work"},
		{"live owner is working it", 25460, false, "owner_working rows are never claimable"},
		{"pushed head still in CI", 25600, false, "a mid-check head is not take-over-able"},
		{"external contributor", 25500, false, "not author-owned"},
		{"unknown item", 99999, false, "not in the lane"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, ok, known := s.claimInAuthorOwnedReworkLane(context.Background(), "scanner", "hivecommons/hive", tc.number)
			if !known {
				t.Fatalf("claim(%d): the lane could not be read", tc.number)
			}
			if ok != tc.want {
				t.Fatalf("claim(%d) = %q,%v, want %v (%s)", tc.number, repo, ok, tc.want, tc.why)
			}
		})
	}
}

// TestAuthorOwnedReworkClaimRefusesSettledItem pins the claim path to the
// listing's settlement window: a claim released after a push on the same head
// hides the item from the lane, so the claim must refuse it too; a new head
// clears the settlement and makes it claimable again.
func TestAuthorOwnedReworkClaimRefusesSettledItem(t *testing.T) {
	cases := []struct {
		name        string
		releasedSHA string
		want        bool
	}{
		{"same head is settled", "aaa", false},
		{"a new head clears the settlement", "zzz", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := authorOwnedLaneTestServer(t)
			claims := s.clankerLaneClaims()
			if claims == nil {
				t.Fatal("no claim store")
			}
			if _, status, _ := claims.Claim("scanner", "hivecommons/hive", 25724, clankerLaneSourceRework, "alice"); status == "" {
				t.Fatal("claim refused")
			}
			claims.ReleaseWithOutcome("scanner", "hivecommons/hive", 25724, "alice", clankerLaneReleaseHeadPushed, "", tc.releasedSHA)
			_, ok, known := s.claimInAuthorOwnedReworkLane(context.Background(), "scanner", "hivecommons/hive", 25724)
			if !known {
				t.Fatal("the lane could not be read")
			}
			if ok != tc.want {
				t.Fatalf("claim accepted = %v, want %v (released at head %q)", ok, tc.want, tc.releasedSHA)
			}
		})
	}
}

// TestAuthorOwnedReworkNotListedTwice pins the fix-queue dedupe: an item already
// queued as fix_ci is not also listed as rework_author_owned.
func TestAuthorOwnedReworkNotListedTwice(t *testing.T) {
	s := authorOwnedLaneTestServer(t)
	s.contributeHub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "hivecommons/hive", Number: 25813, HeadSHA: "bbb",
		Cause: fixqueue.Cause{Signature: "check-failing:b"},
	})
	items, _, _, _, _ := s.clankerUnclaimedItems(context.Background(), "scanner", 0)
	seen := map[int]int{}
	sources := map[int]string{}
	for _, it := range items {
		seen[it.Number]++
		sources[it.Number] = it.Source
	}
	if seen[25813] != 1 {
		t.Fatalf("#25813 listed %d times, want once: %+v", seen[25813], items)
	}
	if sources[25813] != clankerLaneSourceFixCI {
		t.Fatalf("#25813 source = %q, want the fix queue's %q", sources[25813], clankerLaneSourceFixCI)
	}
}

// TestAuthorOwnedLaneHold covers the JSON-visible half of the offering gate the
// canonical stageTrackerAdoptOfferHeld applies (whose unexported flags do not
// survive the tracker payload).
func TestAuthorOwnedLaneHold(t *testing.T) {
	sent := &StageTrackerPush{State: pushStatePushed}
	checking := &StageTrackerPush{State: pushStateChecking}
	cases := []struct {
		name string
		item StageTrackerItem
		want bool
	}{
		{"pushed head", StageTrackerItem{Kind: "pr", Push: sent}, true},
		{"checking head", StageTrackerItem{Kind: "pr", Push: checking}, true},
		{"checks running on the head", StageTrackerItem{Kind: "pr", Head: "aaa", CIActivity: &StageTrackerActivity{State: "running", Head: "aaa"}}, true},
		{"checks pending on the head", StageTrackerItem{Kind: "pr", Head: "aaa", CIActivity: &StageTrackerActivity{ChecksPending: []string{"build"}, Head: "aaa"}}, true},
		{"activity from an older head", StageTrackerItem{Kind: "pr", Head: "aaa", CIActivity: &StageTrackerActivity{State: "running", Head: "old"}}, false},
		{"a settled red is the work", StageTrackerItem{Kind: "pr", Head: "aaa", CIActivity: &StageTrackerActivity{State: "failing", ChecksFailed: 2, Head: "aaa"}}, false},
		{"rework in progress", StageTrackerItem{Kind: "pr", Rework: &StageTrackerRework{State: reworkStateInProgress}}, true},
		{"operator hold", StageTrackerItem{Kind: "pr", Modifiers: []string{modHold}}, true},
		{"idle item", StageTrackerItem{Kind: "pr"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stageTrackerAuthorOwnedLaneHold(tc.item) != ""; got != tc.want {
				t.Fatalf("held = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestAuthorOwnedReworkCaptionDoesNotSayHuman pins the caption to the lane:
// an offered item never reads as waiting on a human, and the withheld one
// says its owner is live instead of "human availability is unknown".
func TestAuthorOwnedReworkCaptionDoesNotSayHuman(t *testing.T) {
	cases := []struct {
		name    string
		adopt   StageTrackerAdoption
		want    string
		notWant string
	}{
		{
			name:    "offerable without a live lane",
			adopt:   StageTrackerAdoption{BlockedBy: stagelabels.AdoptBlockedAuthorPerson, PoolOffered: true},
			want:    "released — any worker may take it, @clubanderson's own included",
			notWant: "human availability is unknown",
		},
		{
			name:    "offerable live clanker",
			adopt:   StageTrackerAdoption{BlockedBy: stagelabels.AdoptBlockedAuthorPerson, PoolOffered: true, AuthorClanker: true, AuthorOnline: true},
			want:    "released — any worker may take it",
			notWant: "human availability is unknown",
		},
		{
			name:    "a person who is online",
			adopt:   StageTrackerAdoption{BlockedBy: stagelabels.AdoptBlockedAuthorPerson, AuthorOnline: true},
			want:    "waiting on @clubanderson to push",
			notWant: "is live on its lane",
		},
		{
			name:    "adoption queued for an item the lane carries",
			adopt:   StageTrackerAdoption{QueuedBy: "andan02", PoolOffered: true},
			want:    "the shared clanker lane will take the rework",
			notWant: "waiting for the hive to pick it up",
		},
		{
			name:    "adopt-now the hive took itself once the grace elapsed",
			adopt:   StageTrackerAdoption{QueuedBy: stagelabels.AdoptForcedByGraceElapsed},
			want:    "adoption grace elapsed",
			notWant: "fork",
		},
		{
			name:    "nudge-clock row the lane offers",
			adopt:   StageTrackerAdoption{PoolOffered: true, Nudges: 2},
			want:    "any worker may take it, @clubanderson's own included (2 nudges)",
			notWant: "waiting on",
		},
		{
			name:    "nudge-clock row with a live clanker owner",
			adopt:   StageTrackerAdoption{PoolOffered: true, AuthorClanker: true, AuthorOnline: true, Nudges: 1},
			want:    "any worker may take it, @clubanderson's own included (1 nudge)",
			notWant: "waiting on",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := stageTrackerAdoptionText("clubanderson", tc.adopt, time.Now())
			if !strings.Contains(got, tc.want) || strings.Contains(got, tc.notWant) {
				t.Fatalf("text = %q, want %q and not %q", got, tc.want, tc.notWant)
			}
		})
	}
}
