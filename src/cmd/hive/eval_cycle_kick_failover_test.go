package main

import (
	"testing"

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

// TestOfferKickFailoverWorkNilServer: an embedded hive with no dashboard is
// not a crash — the work simply has nowhere to be offered.
func TestOfferKickFailoverWorkNilServer(t *testing.T) {
	// vacuous: panic contract — the offer returns nothing and writes no
	// state a caller can see, so the crash itself is the only failure
	// mode this test can catch (#28798).
	offerKickFailoverWork(nil, []scheduler.KickMessage{{Agent: "scanner", IssueRefs: []string{"alice/repo#1"}}}, "provider quota exhausted")
	offerKickFailoverWork(nil, nil, "")
}
