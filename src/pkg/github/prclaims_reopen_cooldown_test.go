package github

import (
	"context"
	"testing"
	"time"
)

func TestMarkIssueReopenedNotifiesCooldownHook(t *testing.T) {
	var got []IssueClaim
	var gotAt time.Time
	SetIssueReopenCooldownHook(func(c IssueClaim, at time.Time) {
		got = append(got, c)
		gotAt = at
	})
	t.Cleanup(func() { SetIssueReopenCooldownHook(nil) })

	ledger := NewClaimLedger("", testLogger())
	ledger.Reconcile([]IssueClaim{reopenTestClaim()}, true)

	// Reopen before merge does not void the claim and must not fire the hook.
	if ledger.MarkIssueReopened("r", 7, reopenTestMerged.Add(-time.Hour)) || len(got) != 0 {
		t.Fatalf("pre-merge reopen fired cooldown hook: %+v", got)
	}
	if _, ok := ledger.ReopenedAt("r", 7); ok {
		t.Fatal("ReopenedAt must be false before reopen")
	}

	// Post-merge reopen voids the claim and notifies the cooldown hook once.
	if !ledger.MarkIssueReopened("r", 7, reopenTestReopened) {
		t.Fatal("post-merge reopen must void the claim")
	}
	if len(got) != 1 || got[0].Issue != 7 || got[0].PRNumber != 42 || !gotAt.Equal(reopenTestReopened) {
		t.Fatalf("cooldown hook got (%+v, %v), want issue 7 PR 42 at %v", got, gotAt, reopenTestReopened)
	}
	if at, ok := ledger.ReopenedAt("r", 7); !ok || !at.Equal(reopenTestReopened) {
		t.Fatalf("ReopenedAt = (%v, %v), want (%v, true)", at, ok, reopenTestReopened)
	}

	// Duplicate reopen is a no-op and must not re-fire the hook.
	if ledger.MarkIssueReopened("r", 7, reopenTestReopened.Add(time.Hour)) || len(got) != 1 {
		t.Fatalf("duplicate reopen re-fired cooldown hook: %+v", got)
	}

	// Open-PR claim is never voided and must not fire the hook.
	open := NewClaimLedger("", testLogger())
	c := reopenTestClaim()
	c.MergedPR, c.MergedAt = false, time.Time{}
	open.Reconcile([]IssueClaim{c}, true)
	if open.MarkIssueReopened("r", 7, reopenTestReopened) || len(got) != 1 {
		t.Fatalf("open-PR claim fired cooldown hook: %+v", got)
	}
	if _, ok := open.ReopenedAt("r", 7); ok {
		t.Fatal("ReopenedAt must be false for open-PR claim")
	}
}

func TestReconcileReopenedIssuesNotifiesCooldownHook(t *testing.T) {
	var got []IssueClaim
	var gotAt time.Time
	SetIssueReopenCooldownHook(func(c IssueClaim, at time.Time) {
		got = append(got, c)
		gotAt = at
	})
	t.Cleanup(func() { SetIssueReopenCooldownHook(nil) })

	identity := HiveIdentity{AppLogin: "hive[bot]"}
	now := reopenTestReopened.Add(time.Hour)
	f := &reopenPollFixture{timeline: []map[string]any{
		reopenTimelineEvent("closed", reopenTestMerged.Format(time.RFC3339), "hive[bot]", "Bot"),
		reopenTimelineEvent("reopened", reopenTestReopened.Format(time.RFC3339), "octocat", "User"),
	}}
	srv := f.server(t)
	defer srv.Close()
	c := newTestClient(t, srv, "o", []string{"r"})
	ledger := NewClaimLedger("", testLogger())
	ledger.SetClock(func() time.Time { return now })
	ledger.Reconcile([]IssueClaim{reopenTestClaim()}, true)

	if voided := ledger.ReconcileReopenedIssues(context.Background(), c, identity, reopenPollResult(true, now), testLogger()); voided != 1 {
		t.Fatalf("voided = %d, want 1", voided)
	}
	if len(got) != 1 || got[0].Issue != 7 || !gotAt.Equal(reopenTestReopened) {
		t.Fatalf("polling reopen cooldown hook got (%+v, %v), want issue 7 at %v", got, gotAt, reopenTestReopened)
	}
	if at, ok := ledger.ReopenedAt("r", 7); !ok || !at.Equal(reopenTestReopened) {
		t.Fatalf("ReopenedAt = (%v, %v), want (%v, true)", at, ok, reopenTestReopened)
	}
}
