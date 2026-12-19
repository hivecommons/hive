package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// reworkPolicyHub seeds the measured failure shape of the operator's rule: a
// contributor's issue claim kept for the holder's open PR (the PR-held claim a
// finished lease leaves behind), with that PR at a stage that hands the work
// back to its author and a reason that is CI failure or reviewer
// changes-requested at its head.
func reworkPolicyHub(t *testing.T, stage stagelabels.Stage, reason string) (*ContributeWSHub, *Server, *claims.Ledger) {
	t.Helper()
	hub, s, l := claimsHub(t)
	store := stagelabels.NewStore("", time.Now)
	hub.stageStore = store
	pr := ghpkg.IssueClaim{
		Repo: "myorg/repo1", Issue: 100, PRNumber: 200, PRRepo: "myorg/repo1",
		PRURL: "https://example.test/myorg/repo1/pull/200", PRAuthor: "worker",
		PRState: ghpkg.PRStateOpen, PRHead: "head-1",
	}
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		if number == 100 {
			return pr, true
		}
		return ghpkg.IssueClaim{}, false
	}
	if stage != stagelabels.None {
		store.ObserveHead(stagelabels.Key("myorg/repo1", 200), "head-1", stage, reason)
	}
	seedPRHeldContributorClaim(t, l, 100, "c-worker#a", "worker", "a", "myorg/repo1", 200)
	return hub, s, l
}

// seedPRHeldContributorClaim records a contributor claim and then converts it to
// the PR-held hold the release machinery leaves once the lease ends: exactly the
// claim that sat for hours in the measured incident.
func seedPRHeldContributorClaim(t *testing.T, l *claims.Ledger, issue int, holderID, holder, session, prRepo string, prNumber int) {
	t.Helper()
	res, err := l.Claim(claims.Request{
		Repo: "myorg/repo1", Issue: issue, Holder: holder, HolderID: holderID,
		Kind: claims.KindContributor, Session: session,
	})
	if err != nil || res.Outcome != claims.OutcomeClaimed {
		t.Fatalf("seed claim: outcome=%v err=%v", res.Outcome, err)
	}
	if _, ok := l.HoldForPR(holderID, claims.Key("myorg/repo1", issue), prRepo, prNumber); !ok {
		t.Fatal("seed PR-held claim: HoldForPR refused")
	}
}

// (i) A claim on a CI-failing head whose holder does not accept inside the
// window is released, and the item is offerable to the pool afterwards.
func TestReworkCall_ExpiryReleasesUnacceptedClaimAndReturnsItemToPool(t *testing.T) {
	hub, _, l := reworkPolicyHub(t, stagelabels.ReturnedToContributor, "check-failing:unit")
	key := claims.Key("myorg/repo1", 100)
	t0 := time.Now()

	if offered, released := hub.sweepReworkOffers(t0); offered != 1 || released != 0 {
		t.Fatalf("first sweep: offered=%d released=%d, want 1/0", offered, released)
	}
	if _, ok := l.Lookup("myorg/repo1", 100); !ok {
		t.Fatal("claim released as soon as the call was made")
	}
	// The offer is inspectable: "rework offered to @worker, 60s left".
	views := hub.reworkOffersForView(t0)
	if len(views) != 1 || views[0].Holder != "worker" || views[0].SecondsLeft != 60 || views[0].PR != stagelabels.Key("myorg/repo1", 200) {
		t.Fatalf("offer view = %+v, want holder=worker seconds_left=60 pr=myorg/repo1#200", views)
	}

	if _, released := hub.sweepReworkOffers(t0.Add(30 * time.Second)); released != 0 {
		t.Fatalf("released=%d inside the window, want 0", released)
	}
	if _, ok := l.Lookup("myorg/repo1", 100); !ok {
		t.Fatal("claim released inside the acceptance window")
	}

	if _, released := hub.sweepReworkOffers(t0.Add(61 * time.Second)); released != 1 {
		t.Fatalf("released=%d after the window, want 1", released)
	}
	if c, ok := l.Lookup("myorg/repo1", 100); ok {
		t.Fatalf("claim %+v survived an unaccepted rework call", c)
	}
	// Back in the ready pool: HeldKeys is what selectTask and the governor's
	// in-flight filter read.
	if l.HeldKeys("")[key] {
		t.Fatal("unclaimed item is still withheld as held")
	}
	if got := hub.reworkUnclaimedCount(); got != 1 {
		t.Fatalf("rework unclaimed counter = %d, want 1", got)
	}
	// Idempotent: a later pass releases nothing and re-offers nothing.
	if offered, released := hub.sweepReworkOffers(t0.Add(2 * time.Minute)); offered != 0 || released != 0 {
		t.Fatalf("pass after release: offered=%d released=%d, want 0/0", offered, released)
	}
}

// (ii) A holder that accepts inside the window keeps the claim, and the call is
// not repeated for the same failing head.
func TestReworkCall_AcceptanceInsideWindowKeepsClaim(t *testing.T) {
	hub, _, l := reworkPolicyHub(t, stagelabels.ReturnedToContributor, "contributor-lane:changes-requested")
	t0 := time.Now()

	if offered, _ := hub.sweepReworkOffers(t0); offered != 1 {
		t.Fatalf("offered=%d, want 1", offered)
	}
	// Acceptance is the existing claim renew: the same claim path a relay or a
	// person uses, whose OnClaimed hook the rework call listens to.
	res, err := l.Claim(claims.Request{
		Repo: "myorg/repo1", Issue: 100, Holder: "worker", HolderID: "c-worker#a",
		Kind: claims.KindContributor, Session: "a",
	})
	if err != nil || res.Outcome != claims.OutcomeRenewed {
		t.Fatalf("renew: outcome=%v err=%v", res.Outcome, err)
	}
	if _, released := hub.sweepReworkOffers(t0.Add(61 * time.Second)); released != 0 {
		t.Fatalf("released=%d after an acceptance, want 0", released)
	}
	if _, ok := l.Lookup("myorg/repo1", 100); !ok {
		t.Fatal("an accepted rework call released the claim")
	}
	views := hub.reworkOffersForView(t0.Add(61 * time.Second))
	if len(views) != 1 || !views[0].Accepted {
		t.Fatalf("accepted offer view = %+v, want accepted=true", views)
	}
	// Same head, same reason: the call is answered, not re-made, however long
	// the PR stays red.
	if offered, released := hub.sweepReworkOffers(t0.Add(10 * time.Minute)); offered != 0 || released != 0 {
		t.Fatalf("later pass re-made or released an accepted call: offered=%d released=%d", offered, released)
	}
	if _, ok := l.Lookup("myorg/repo1", 100); !ok {
		t.Fatal("accepted claim did not survive later passes")
	}
}

// (iii) A claim on a healthy head, a conflicting head, or any non-rework state
// is never offered and never released by this path, even at expiry, whatever
// the holder's connection state.
func TestReworkCall_NeverTouchesAClaimThatIsNotReworkBlocked(t *testing.T) {
	cases := []struct {
		name   string
		stage  stagelabels.Stage
		reason string
	}{
		{"healthy head waiting for review", stagelabels.ReviewPending, ""},
		{"conflicting head is not CI or review", stagelabels.ReturnedToContributor, "conflicting"},
		{"base branch red", stagelabels.ReturnedToContributor, "base-branch-red:main"},
		{"pending check", stagelabels.ReturnedToContributor, "check-pending"},
		{"hive fixing its own PR", stagelabels.Fixing, "check-failing:unit"},
		{"no stage record", stagelabels.None, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub, _, l := reworkPolicyHub(t, tc.stage, tc.reason)
			t0 := time.Now()
			for _, at := range []time.Time{t0, t0.Add(61 * time.Second), t0.Add(10 * time.Minute)} {
				if offered, released := hub.sweepReworkOffers(at); offered != 0 || released != 0 {
					t.Fatalf("%s: offered=%d released=%d, want 0/0", tc.name, offered, released)
				}
			}
			if _, ok := l.Lookup("myorg/repo1", 100); !ok {
				t.Fatal("a claim that is not rework-blocked was released")
			}
		})
	}
}

// (iv) The release ends at the ledger's revision guard: a renewal that lands
// after the revision was observed (here through ExtendHeld, which fires no
// OnClaimed and so is not an acceptance) is not clobbered.
func TestReworkCall_ReleaseHonoursTheRevisionGuard(t *testing.T) {
	hub, _, l := reworkPolicyHub(t, stagelabels.ReturnedToContributor, "check-failing:unit")
	t0 := time.Now()
	if offered, _ := hub.sweepReworkOffers(t0); offered != 1 {
		t.Fatalf("offered=%d, want 1", offered)
	}
	observed, ok := l.Lookup("myorg/repo1", 100)
	if !ok {
		t.Fatal("claim missing before the guard test")
	}
	offer := reworkOfferState{
		Holder: "worker", HolderID: "c-worker#a", Kind: claims.KindContributor,
		PRKey: stagelabels.Key("myorg/repo1", 200), Head: "head-1", Reason: stagelabels.NudgeReasonCIFailure,
		OfferedAt: t0, ExpiresAt: t0.Add(60 * time.Second),
	}
	// A renewal lands between the observation and the release.
	renewed, ok := l.ExtendHeld(observed.Key(), "c-worker#a")
	if !ok {
		t.Fatal("ExtendHeld refused the renewal")
	}
	if renewed == observed {
		t.Fatal("renewal left the claim identical to the observed revision; the guard has nothing to detect")
	}
	if hub.expireReworkOffer(observed, offer) {
		t.Fatal("expiry released a claim whose revision moved after it was observed")
	}
	got, ok := l.Lookup("myorg/repo1", 100)
	if !ok {
		t.Fatal("renewed claim was clobbered by the rework release")
	}
	// The renewal resets the expiry to the lease TTL, which can be shorter than
	// the observed claim's; assert it kept the renewed revision, not a later time.
	if got != renewed {
		t.Fatalf("claim = %+v, want the renewed revision %+v", got, renewed)
	}
}

// A human's claim follows the same rule (stated policy): a person's PR handed
// back for CI or changes-requested gets the same window, and a renewed claim
// keeps it. The release path for a human has no HolderID, so it must still land
// on the ledger primitive rather than being silently skipped.
func TestReworkCall_HumanClaimFollowsTheSameRule(t *testing.T) {
	hub, s, l := claimsHub(t)
	store := stagelabels.NewStore("", time.Now)
	hub.stageStore = store
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		if number == 300 {
			return ghpkg.IssueClaim{Repo: "myorg/repo1", Issue: 300, PRNumber: 400, PRRepo: "myorg/repo1",
				PRAuthor: "alice", PRState: ghpkg.PRStateOpen}, true
		}
		return ghpkg.IssueClaim{}, false
	}
	store.ObserveHead(stagelabels.Key("myorg/repo1", 400), "h", stagelabels.NeedsAuthor, "reviewer-verdict:changes_requested")
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 300, Holder: "alice", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	if offered, released := hub.sweepReworkOffers(t0); offered != 1 || released != 0 {
		t.Fatalf("human offer: offered=%d released=%d, want 1/0", offered, released)
	}
	if _, released := hub.sweepReworkOffers(t0.Add(61 * time.Second)); released != 1 {
		t.Fatalf("human release: released=%d, want 1", released)
	}
	if _, ok := l.Lookup("myorg/repo1", 300); ok {
		t.Fatal("a human's unaccepted rework claim survived the window")
	}

	// A human who renews inside the window keeps the claim.
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 300, Holder: "alice", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	if offered, _ := hub.sweepReworkOffers(t0.Add(2 * time.Minute)); offered != 1 {
		t.Fatalf("re-offer for a new claim: offered=%d, want 1", offered)
	}
	if _, err := l.Claim(claims.Request{Repo: "myorg/repo1", Issue: 300, Holder: "alice", Kind: claims.KindHuman}); err != nil {
		t.Fatal(err)
	}
	if _, released := hub.sweepReworkOffers(t0.Add(3 * time.Minute)); released != 0 {
		t.Fatalf("released=%d after the human renewed, want 0", released)
	}
	if _, ok := l.Lookup("myorg/repo1", 300); !ok {
		t.Fatal("a human's renewed claim was released")
	}
}

// The rule is off with hub.rework_accept_window_s: 0, and never releases.
func TestReworkCall_DisabledByConfig(t *testing.T) {
	hub, s, l := reworkPolicyHub(t, stagelabels.ReturnedToContributor, "check-failing:unit")
	zero := 0
	if s.deps.Config == nil {
		t.Fatalf("test deps carry no config")
	}
	s.deps.Config.Hub.ReworkAcceptWindowS = &zero
	t0 := time.Now()
	if offered, released := hub.sweepReworkOffers(t0); offered != 0 || released != 0 {
		t.Fatalf("disabled: offered=%d released=%d, want 0/0", offered, released)
	}
	if _, released := hub.sweepReworkOffers(t0.Add(10 * time.Minute)); released != 0 {
		t.Fatalf("disabled: released=%d, want 0", released)
	}
	if _, ok := l.Lookup("myorg/repo1", 100); !ok {
		t.Fatal("disabled rule released a claim")
	}
}

// Automatic upkeep is not acceptance: the lease renewal riding every progress
// message and the PR-held re-hold both fire OnClaimed as a renewal, and an
// online holder must not accept a rework call just by staying connected.
func TestReworkCall_AutomaticUpkeepIsNotAcceptance(t *testing.T) {
	hub, _, l := reworkPolicyHub(t, stagelabels.ReturnedToContributor, "check-failing:unit")
	t0 := time.Now()

	if offered, _ := hub.sweepReworkOffers(t0); offered != 1 {
		t.Fatalf("offered=%d, want 1", offered)
	}
	hub.renewClaimForLease("c-worker#a", "myorg/repo1", 100)
	hub.withoutReworkAcceptance(claims.Key("myorg/repo1", 100), func() {
		l.HoldForPR("c-worker#a", claims.Key("myorg/repo1", 100), "myorg/repo1", 201)
	})
	if views := hub.reworkOffersForView(t0); len(views) != 1 || views[0].Accepted {
		t.Fatalf("upkeep accepted the call: %+v", views)
	}
	if _, released := hub.sweepReworkOffers(t0.Add(61 * time.Second)); released != 1 {
		t.Fatalf("released=%d, want 1: a renewal by upkeep must not save the claim", released)
	}
}

// A connected contributor's only claim writes are hub upkeep, so it accepts a
// call with the relay frame; the frame counts only for the claim's holder.
func TestReworkCall_RelayFrameAcceptsForTheHolderOnly(t *testing.T) {
	hub, _, l := reworkPolicyHub(t, stagelabels.ReturnedToContributor, "contributor-lane:changes-requested")
	t0 := time.Now()
	if offered, _ := hub.sweepReworkOffers(t0); offered != 1 {
		t.Fatalf("offered=%d, want 1", offered)
	}
	if hub.acceptReworkForHolder("c-other#z", "myorg/repo1", 100) {
		t.Fatal("a non-holder accepted the call")
	}
	// Upkeep alone is not an acceptance.
	hub.renewClaimForLease("c-worker#a", "myorg/repo1", 100)
	if v := hub.reworkOffersForView(t0); len(v) != 1 || v[0].Accepted {
		t.Fatalf("upkeep accepted the call: %+v", v)
	}
	if !hub.acceptReworkForHolder("c-worker#a", "myorg/repo1", 100) {
		t.Fatal("the holder's rework_accept was not accepted")
	}
	if _, released := hub.sweepReworkOffers(t0.Add(61 * time.Second)); released != 0 {
		t.Fatalf("released=%d after relay acceptance, want 0", released)
	}
	if _, ok := l.Lookup("myorg/repo1", 100); !ok {
		t.Fatal("accepted claim was released")
	}
}

// A previous holder's acceptance must not exempt a new holder: the changed-hands
// check runs before the Accepted check.
func TestReworkCall_AcceptedOfferDoesNotExemptNewHolder(t *testing.T) {
	hub, _, l := reworkPolicyHub(t, stagelabels.ReturnedToContributor, "contributor-lane:changes-requested")
	t0 := time.Now()
	hub.sweepReworkOffers(t0)
	if !hub.acceptReworkForHolder("c-worker#a", "myorg/repo1", 100) {
		t.Fatal("accept failed")
	}
	l.ReleaseByHolderID("c-worker#a", claims.ReasonCoveringPRDone, claims.Key("myorg/repo1", 100))
	seedPRHeldContributorClaim(t, l, 100, "c-worker#b", "worker", "b", "myorg/repo1", 200)
	if offered, _ := hub.sweepReworkOffers(t0.Add(time.Second)); offered != 0 {
		t.Fatalf("stale offer pass offered=%d, want 0 (offer dropped)", offered)
	}
	if offered, _ := hub.sweepReworkOffers(t0.Add(2 * time.Second)); offered != 1 {
		t.Fatalf("new holder offered=%d, want a fresh call", offered)
	}
	if v := hub.reworkOffersForView(t0.Add(2 * time.Second)); len(v) != 1 || v[0].Accepted || v[0].HolderID != "c-worker#b" {
		t.Fatalf("view=%+v, want a fresh unaccepted call for the new holder", v)
	}
}
