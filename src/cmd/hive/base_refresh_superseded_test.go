package main

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// supersededBaseRefreshStore injects a stage store in which acme/widgets
// #number was adopted by supersession into copy (0 leaves it unadopted).
func supersededBaseRefreshStore(t *testing.T, number, copyPR int) {
	t.Helper()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	store := stagelabels.NewStore("", func() time.Time { return now })
	if copyPR > 0 {
		key := stagelabels.Key("acme/widgets", number)
		store.Observe(key, stagelabels.AdoptedByHive, "")
		store.MarkAdopted(key, "head1", copyPR, now)
	}
	prev := baseRefreshStageStore
	baseRefreshStageStore = func() *stagelabels.Store { return store }
	t.Cleanup(func() { baseRefreshStageStore = prev })
}

// hivecommons/hive#23328 (exult#573/#577): the original sits at 072 with a
// red head the base has since fixed, which the stale-red refresh treats as
// a candidate. Once the hive opened an adoption copy for it, the hive must
// not merge the base into the original's branch: the copy carries the work.
func TestRefreshStaleRedBehindPRs_SupersededOriginalLeftAlone(t *testing.T) {
	cfg := escalationTestConfig()
	now := time.Date(2026, 11, 10, 5, 5, 0, 0, time.UTC)
	original := staleRedPR(573, "head1")
	original.Labels = append(original.Labels, stagelabels.ReturnedToContributor.Label())

	resetStaleRedRefresh(t)
	supersededBaseRefreshStore(t, 573, 0)
	f := &fakeStaleRedRefresher{bases: greenPytestBase("base1"), out: github.StaleRedRefreshOutcome{Updated: true, Settled: true, BehindBy: 3}}
	refreshStaleRedBehindPRs(context.Background(), cfg, f, actionableWith(original), nil, discardLogger(), now)
	if len(f.calls) != 1 {
		t.Fatalf("refresh calls = %d without an adoption copy, want 1 (the 072 PR is a candidate)", len(f.calls))
	}

	resetStaleRedRefresh(t)
	supersededBaseRefreshStore(t, 573, 577)
	f = &fakeStaleRedRefresher{bases: greenPytestBase("base1"), out: github.StaleRedRefreshOutcome{Updated: true, Settled: true, BehindBy: 3}}
	got := refreshStaleRedBehindPRs(context.Background(), cfg, f, actionableWith(original), nil, discardLogger(), now)
	if len(f.calls) != 0 || got["acme/widgets#573"] {
		t.Fatalf("refresh calls = %+v (keys %v) for an original superseded by #577, want none", f.calls, got)
	}
}

// The missing-check refresh shares the guard.
func TestRefreshMissingCheckBehindPRs_SupersededOriginalLeftAlone(t *testing.T) {
	resetMissingCheckRefresh(t)
	supersededBaseRefreshStore(t, 573, 577)
	cfg := escalationTestConfig()
	f := &fakeMissingCheckRefresher{bases: baseRunning("base1", "dashboard-build"), out: github.StaleRedRefreshOutcome{Updated: true, Settled: true, BehindBy: 5}}
	now := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	refreshMissingCheckBehindPRs(context.Background(), cfg, f, actionableWith(missingCheckPR(573, "head1")), nil, discardLogger(), now)
	if len(f.calls) != 0 {
		t.Fatalf("refresh calls = %+v for an original superseded by #577, want none", f.calls)
	}
}
