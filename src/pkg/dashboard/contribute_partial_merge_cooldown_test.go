package dashboard

import (
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Regression for hivecommons/hive#24716: a with-PR completion booked against a
// `Refs #N` PR must stop withholding the issue once that PR merges and leaves
// the issue open (hive/partially-addressed). A completion recorded after the
// merge keeps its cooldown, and a merged CLOSING PR does not clear it.
func TestIsTaskInCooldownKey_MergedPartialPRClearsCompletionCooldown(t *testing.T) {
	hub, s := covK2Hub(t)

	const repo = "myorg/repo1"
	const issue = 24613
	const key = "myorg/repo1#24613"
	mergedAt := time.Now().Add(-1 * time.Hour)

	ledger := ghpkg.NewClaimLedger("", hub.logger)
	ledger.Reconcile([]ghpkg.IssueClaim{{
		Repo: "repo1", Issue: issue, PRNumber: 24622, PRRepo: "repo1",
		Reference: true, MergedPR: true, MergedAt: mergedAt,
		ObservedAt: mergedAt, FirstObservedAt: mergedAt,
	}}, true)
	s.deps.IssueClaimed = ledger.Lookup

	// Completion booked when the partial PR was reported, before it merged.
	hub.markTaskCompleted(repo, issue, "https://github.com/myorg/repo1/pull/24622")
	hub.completedMu.Lock()
	hub.completedTasks[key] = mergedAt.Add(-2 * time.Hour)
	hub.completedMu.Unlock()

	if hub.isTaskInCooldown(repo, issue) {
		t.Fatal("completion cooldown must end once its partial Refs PR merged with the issue still open")
	}
	if exp := hub.cooldownExpiryKey(key); !exp.IsZero() {
		t.Fatalf("cooldownExpiryKey = %v, want zero after the merged partial PR cleared it", exp)
	}

	// A new completion for the remainder, recorded after the merge, keeps its cooldown.
	hub.markTaskCompleted(repo, issue, "https://github.com/myorg/repo1/pull/24700")
	if !hub.isTaskInCooldown(repo, issue) {
		t.Fatal("a completion recorded after the partial merge must keep its cooldown")
	}
}

func TestIsTaskInCooldownKey_MergedClosingPRKeepsCompletionCooldown(t *testing.T) {
	hub, s := covK2Hub(t)

	const repo = "myorg/repo1"
	const issue = 24615
	const key = "myorg/repo1#24615"
	mergedAt := time.Now().Add(-1 * time.Hour)

	ledger := ghpkg.NewClaimLedger("", hub.logger)
	ledger.Reconcile([]ghpkg.IssueClaim{{
		Repo: "repo1", Issue: issue, PRNumber: 24624, PRRepo: "repo1",
		Closing: true, MergedPR: true, MergedAt: mergedAt,
		ObservedAt: mergedAt, FirstObservedAt: mergedAt,
	}}, true)
	s.deps.IssueClaimed = ledger.Lookup

	hub.markTaskCompleted(repo, issue, "https://github.com/myorg/repo1/pull/24624")
	hub.completedMu.Lock()
	hub.completedTasks[key] = mergedAt.Add(-2 * time.Hour)
	hub.completedMu.Unlock()

	if !hub.isTaskInCooldown(repo, issue) {
		t.Fatal("a merged closing PR is not a partial merge; the completion cooldown must stay")
	}
}

func TestPartialMergeEndsCompletion(t *testing.T) {
	merged := time.Date(2026, 12, 17, 2, 10, 0, 0, time.UTC)
	before := merged.Add(-time.Hour)
	after := merged.Add(time.Hour)
	cases := []struct {
		name string
		c    ghpkg.IssueClaim
		at   time.Time
		want bool
	}{
		{"merged reference before", ghpkg.IssueClaim{Reference: true, MergedPR: true, MergedAt: merged}, before, true},
		{"merged reference same instant", ghpkg.IssueClaim{Reference: true, MergedPR: true, MergedAt: merged}, merged, true},
		{"completion after merge", ghpkg.IssueClaim{Reference: true, MergedPR: true, MergedAt: merged}, after, false},
		{"open reference PR", ghpkg.IssueClaim{Reference: true, ObservedAt: merged}, before, false},
		{"merged closing PR", ghpkg.IssueClaim{Closing: true, MergedPR: true, MergedAt: merged}, before, false},
		{"no merge instant falls back to first observed", ghpkg.IssueClaim{Reference: true, MergedPR: true, FirstObservedAt: merged}, before, true},
		{"no instants at all", ghpkg.IssueClaim{Reference: true, MergedPR: true}, before, false},
	}
	for _, tc := range cases {
		if got := partialMergeEndsCompletion(tc.c, tc.at); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
