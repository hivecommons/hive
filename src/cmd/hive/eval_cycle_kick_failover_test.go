package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// Kick failover selection tests (hivecommons/hive#29406). The selection is
// the parity guarantee: only messages the quota hold actually dropped become
// offers, so a kick that reached its native agent — kept, or released as a
// probe — routes nothing to clankers. Parity, not preference, is decided
// here before the dashboard's own per-lane switch is ever consulted.

func TestKickFailoverQuotaOffersSelectsOnlyWithheld(t *testing.T) {
	msgs := []scheduler.KickMessage{
		{Agent: "scanner", IssueRefs: []string{"alice/repo#2"}},
		{Agent: "scanner", IssueRefs: []string{"alice/repo#3"}},
		{Agent: "quality", IssueRefs: []string{"alice/repo#4"}},
		{Agent: "reviewer", IssueRefs: []string{"alice/repo#5"}},
	}
	// scanner's two messages were withheld; quality's was kept; reviewer's
	// was released as the hold's probe (kept, never offered).
	withheld := []string{"scanner", "scanner"}

	got := kickFailoverQuotaOffers(msgs, msgs[2:], withheld)
	if len(got) != 2 {
		t.Fatalf("offers = %d, want the 2 withheld scanner messages", len(got))
	}
	for i, want := range []string{"alice/repo#2", "alice/repo#3"} {
		if got[i].Agent != "scanner" || len(got[i].IssueRefs) != 1 || got[i].IssueRefs[0] != want {
			t.Fatalf("offer %d = %+v, want scanner %s", i, got[i], want)
		}
	}
}

func TestKickFailoverQuotaOffersExcludesHeldAgentProbe(t *testing.T) {
	msgs := []scheduler.KickMessage{
		{Agent: "scanner", IssueRefs: []string{"alice/repo#2"}},
		{Agent: "quality", IssueRefs: []string{"alice/repo#4"}},
		{Agent: "scanner", IssueRefs: []string{"alice/repo#3"}},
	}
	kept := []scheduler.KickMessage{msgs[0], msgs[1]}

	got := kickFailoverQuotaOffers(msgs, kept, []string{"scanner"})
	if len(got) != 1 {
		t.Fatalf("offers = %d, want only scanner's withheld tail", len(got))
	}
	if got[0].IssueRefs[0] != "alice/repo#3" {
		t.Fatalf("offered refs = %v, want withheld alice/repo#3, not the delivered probe", got[0].IssueRefs)
	}
}

func TestKickFailoverQuotaOffersNoneWhenNothingWithheld(t *testing.T) {
	msgs := []scheduler.KickMessage{
		{Agent: "scanner", IssueRefs: []string{"alice/repo#2"}},
		{Agent: "quality", IssueRefs: []string{"alice/repo#4"}},
	}
	if got := kickFailoverQuotaOffers(msgs, msgs, nil); got != nil {
		t.Fatalf("offers with no withhold = %d, want none (a healthy lane routes nothing)", len(got))
	}
	if got := kickFailoverQuotaOffers(msgs, msgs, []string{"ci-maintainer"}); got != nil {
		t.Fatalf("offers for an agent with no message = %d, want none", len(got))
	}
	if got := kickFailoverQuotaOffers(nil, nil, []string{"scanner"}); got != nil {
		t.Fatalf("offers with no messages = %d, want none", len(got))
	}
}

func TestGateProviderBudgetKickFailoverIncludesSuppressionAndExcludesProbe(t *testing.T) {
	msgs := []scheduler.KickMessage{
		{Agent: "reviewer", IssueRefs: []string{"alice/repo#1"}},
		{Agent: "ci-maintainer", IssueRefs: []string{"alice/repo#2"}},
	}
	gate, offers := gateProviderBudgetKickFailover(msgs, true, true)
	if len(gate.Kept) != 0 || len(offers) != 2 {
		t.Fatalf("full suppression: kept=%d offers=%d, want 0 and 2", len(gate.Kept), len(offers))
	}
	gate, offers = gateProviderBudgetKickFailover(msgs, false, true)
	if !gate.ReleaseProbe || len(gate.Kept) != 1 || gate.Kept[0].Agent != "reviewer" {
		t.Fatalf("probe gate = %+v, want only the native reviewer probe", gate)
	}
	if len(offers) != 1 || offers[0].Agent != "ci-maintainer" {
		t.Fatalf("probe offers = %+v, want only the withheld CI work", offers)
	}
	gate, offers = gateProviderBudgetKickFailover(msgs, false, false)
	if len(gate.Kept) != 2 || len(offers) != 0 {
		t.Fatalf("healthy gate: kept=%d offers=%d, want 2 and 0", len(gate.Kept), len(offers))
	}
}

// TestOfferKickFailoverWorkNilServer: an embedded hive with no dashboard is
// not a crash — the work simply has nowhere to be offered.
func TestOfferKickFailoverWorkNilServer(t *testing.T) {
	// vacuous: panic contract — the offer returns nothing and writes no
	// state a caller can see, so the crash itself is the only failure
	// mode this test can catch (#28798).
	offerKickFailoverWork(nil, []scheduler.KickMessage{{Agent: "scanner", IssueRefs: []string{"alice/repo#1"}}}, "provider quota exhausted")
	offerKickFailoverWork(nil, nil, "")
}

func TestReleaseWithheldNativeWorkPersistsOnlyTheProviderRelease(t *testing.T) {
	redirectReviewPaths(t)
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	kick := review.DispatchKick{Kind: "review", Agent: "reviewer", Repo: "alice/repo", Number: 7, HeadSHA: "withheld", Perspective: review.PerspectiveCorrectness, Message: "review withheld"}
	kept := review.DispatchKick{Kind: "review", Agent: "reviewer-2", Repo: "alice/repo", Number: 8, HeadSHA: "native", Perspective: review.PerspectiveCorrectness, Message: "review native"}
	plan := review.DispatchPlan{
		ReviewKicks: []review.DispatchKick{kick, kept},
		State: review.DispatchState{GeneratedAt: now, Pending: []review.PendingReview{
			{Agent: kick.Agent, Repo: kick.Repo, Number: kick.Number, HeadSHA: kick.HeadSHA, Perspective: kick.Perspective, Dispatched: now},
			{Agent: kept.Agent, Repo: kept.Repo, Number: kept.Number, HeadSHA: kept.HeadSHA, Perspective: kept.Perspective, Dispatched: now},
		}},
	}
	msg := scheduler.KickMessage{Agent: kick.Agent, Message: kick.Message, IssueRefs: []string{kick.PRRef}}
	plan = releaseWithheldNativeWork(&config.Config{}, plan, []scheduler.KickMessage{msg}, map[string]review.DispatchKick{reviewKickKey(msg): kick}, restoreTestLogger())

	state, err := review.LoadDispatchState("")
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Pending) != 1 || state.Pending[0].Number != kept.Number {
		t.Fatalf("pending = %+v, want only the native review left for delivery", state.Pending)
	}
	if len(state.Recent) != 0 || !state.Pending[0].Delivered.IsZero() {
		t.Fatalf("native review was confirmed before delivery: %+v", state)
	}

	// A later native delivery failure must build on the already released state,
	// not reintroduce the provider-withheld row from the original plan.
	keptMsg := scheduler.KickMessage{Agent: kept.Agent, Message: kept.Message, IssueRefs: []string{kept.PRRef}}
	plan = releaseWithheldNativeWork(&config.Config{}, plan, []scheduler.KickMessage{keptMsg}, map[string]review.DispatchKick{reviewKickKey(keptMsg): kept}, restoreTestLogger())
	state, err = review.LoadDispatchState("")
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Pending) != 0 {
		t.Fatalf("second release reintroduced withheld work: %+v", state.Pending)
	}
}
