package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/github"
)

// TestIssueClaimCommit_TwoReplicaRaceExactlyOneWins drives the hub wiring of
// the atomic gate from hivecommons/hive#21860: two autoscaled replicas of one
// lane claim the same issue at the same moment, neither kick listing recorded
// yet (the kick is delivered before onDelivered runs). MarkListed is
// serialised, so exactly one replica wins and the other learns the winner and
// backs off.
func TestIssueClaimCommit_TwoReplicaRaceExactlyOneWins(t *testing.T) {
	l := testClaimsLedger(t)
	commit := issueClaimCommit(func() *claims.Ledger { return l }, "acme")

	var wg sync.WaitGroup
	type outcome struct {
		won    bool
		holder string
		err    error
	}
	got := make([]outcome, 2)
	for i, agent := range []string{"scanner-2", "scanner-4"} {
		wg.Add(1)
		go func(i int, agent string) {
			defer wg.Done()
			won, holder, err := commit(context.Background(), "widgets", 21860, agent)
			got[i] = outcome{won: won, holder: holder, err: err}
		}(i, agent)
	}
	wg.Wait()

	winners := 0
	for i, o := range got {
		if o.err != nil {
			t.Fatalf("replica %d: %v", i, o.err)
		}
		if o.won {
			winners++
			continue
		}
		if got[0].won == got[1].won {
			t.Fatalf("both replicas refused: %+v", got)
		}
		if o.holder == "" {
			t.Fatalf("loser was told no holder: %+v", got)
		}
	}
	if winners != 1 {
		t.Fatalf("%d replicas won, want exactly 1: %+v", winners, got)
	}
	c, ok := l.Lookup("acme/widgets", 21860)
	if !ok {
		t.Fatal("no ledger claim after the race")
	}
	if !got[0].won && c.Holder != got[0].holder {
		t.Fatalf("loser reported %q, ledger holds %q", got[0].holder, c.Holder)
	}
	if !got[1].won && c.Holder != got[1].holder {
		t.Fatalf("loser reported %q, ledger holds %q", got[1].holder, c.Holder)
	}
}

// TestIssueClaimCommit_RenewalAndStaleReclaim covers the two lifecycle ends:
// the same replica renewing its claim is still a win (the request retry path),
// and after the claim TTL lapses another replica can list and take the issue.
func TestIssueClaimCommit_RenewalAndStaleReclaim(t *testing.T) {
	l := testClaimsLedger(t)
	now := time.Date(2026, 12, 6, 17, 15, 0, 0, time.UTC)
	l.SetNow(func() time.Time { return now })
	commit := issueClaimCommit(func() *claims.Ledger { return l }, "")

	if won, _, err := commit(context.Background(), "o/r", 7, "scanner-2"); err != nil || !won {
		t.Fatalf("first claim: won=%v err=%v", won, err)
	}
	if won, _, err := commit(context.Background(), "o/r", 7, "scanner-2"); err != nil || !won {
		t.Fatalf("same-replica renewal: won=%v err=%v", won, err)
	}
	if won, holder, err := commit(context.Background(), "o/r", 7, "scanner-4"); err != nil || won || holder != "scanner-2" {
		t.Fatalf("sibling claim while live: won=%v holder=%q err=%v", won, holder, err)
	}

	now = now.Add(claims.DefaultAgentTTL + time.Minute)
	if won, _, err := commit(context.Background(), "o/r", 7, "scanner-4"); err != nil || !won {
		t.Fatalf("stale-claim reclaim: won=%v err=%v", won, err)
	}
	if c, ok := l.Lookup("o/r", 7); !ok || c.Holder != "scanner-4" {
		t.Fatalf("holder after reclaim = %+v, %v; want scanner-4", c, ok)
	}
}

// With the claims ledger disabled the commit admits and reports the claim as
// unrecorded, so the relay releases the filed-for-help marker itself
// (hivecommons/hive#23286).
func TestIssueClaimCommit_NoLedgerReportsUnrecorded(t *testing.T) {
	commit := issueClaimCommit(func() *claims.Ledger { return nil }, "acme")
	won, holder, err := commit(context.Background(), "repo", 1, "scanner")
	if err != nil || !won || holder != github.IssueClaimUnrecorded {
		t.Fatalf("commit = (%v, %q, %v), want (true, IssueClaimUnrecorded, nil)", won, holder, err)
	}
}

// Admission can refuse a claim without any live owner. The adapter must
// preserve that reason so the decomposition guard can distinguish it from
// a claim attempt that could not identify a holder.
func TestIssueClaimCommit_AdmissionRefusalPreservesReason(t *testing.T) {
	l := testClaimsLedger(t)
	l.SetAdmissionCheck(func(claims.Request) (string, error) { return "hold", nil })
	commit := issueClaimCommit(func() *claims.Ledger { return l }, "o")
	won, holder, err := commit(context.Background(), "r", 1, "scanner")
	var refused *github.IssueClaimRefusalError
	if won || holder != "" || !errors.As(err, &refused) || refused.Reason != "hold" {
		t.Fatalf("commit = (%v, %q, %v), want an admission refusal with no holder", won, holder, err)
	}
	if _, ok := l.Lookup("o/r", 1); ok {
		t.Fatal("admission refusal must not record a claim")
	}
}

// hivecommons/hive#25645: `/unclaim` from an agent releases that agent's
// own claim and nobody else's.
func TestIssueClaimRelease_OnlyTheAgentsOwnClaim(t *testing.T) {
	l := testClaimsLedger(t)
	commit := issueClaimCommit(func() *claims.Ledger { return l }, "acme")
	release := issueClaimRelease(func() *claims.Ledger { return l }, "acme")

	if won, _, err := commit(context.Background(), "widgets", 25097, "scanner-3"); err != nil || !won {
		t.Fatalf("setup claim: won=%v err=%v", won, err)
	}
	if release("widgets", 25097, "scanner-2") {
		t.Fatal("scanner-2 released scanner-3's claim")
	}
	if c, ok := l.Lookup("acme/widgets", 25097); !ok || c.Holder != "scanner-3" {
		t.Fatalf("claim after a sibling's /unclaim = %+v, %v; want scanner-3 still holding", c, ok)
	}
	if !release("widgets", 25097, "scanner-3") {
		t.Fatal("scanner-3 could not release its own claim")
	}
	if c, ok := l.Lookup("acme/widgets", 25097); ok {
		t.Fatalf("claim still live after its holder released it: %+v", c)
	}

	for i, kind := range []claims.Kind{claims.KindHuman, claims.KindContributor} {
		issue := i + 1
		if _, err := l.Claim(claims.Request{Repo: "acme/widgets", Issue: issue, Holder: "scanner-3", Kind: kind}); err != nil {
			t.Fatal(err)
		}
		if release("widgets", issue, "scanner-3") {
			t.Fatalf("an agent released a %s claim with the same name", kind)
		}
		if _, ok := l.Lookup("acme/widgets", issue); !ok {
			t.Fatalf("the %s claim is gone", kind)
		}
	}

	none := issueClaimRelease(func() *claims.Ledger { return nil }, "acme")
	if none("widgets", 25097, "scanner-3") {
		t.Fatal("release reported success with claims disabled")
	}
}
