package main

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/derivedconflict"
	"github.com/hivecommons/hive/pkg/github"
)

// The conflict bucket tries the mechanical derived-file merge before it
// hands a conflict out (hivecommons/hive#28957): a resolved conflict lists
// no fix row (the pushed head is classified fresh next pass), a declined one
// is handed to the fixer exactly as before, and each head is attempted once.

// installDerivedConflictStub swaps the resolver and the ledger for the test
// and restores both.
func installDerivedConflictStub(t *testing.T, stub derivedConflictResolveFunc) *derivedConflictLedger {
	t.Helper()
	ledger := &derivedConflictLedger{entries: map[string]derivedConflictRecord{}}
	prevResolver := derivedConflictResolver
	prevLedger := derivedConflictLedgerFor
	setDerivedConflictResolver(stub)
	derivedConflictLedgerFor = func() *derivedConflictLedger { return ledger }
	t.Cleanup(func() {
		setDerivedConflictResolver(prevResolver)
		derivedConflictLedgerFor = prevLedger
	})
	return ledger
}

func derivedConflictLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// conflictedOwnPR is a same-repo, hive-authored PR in the conflict bucket's
// population (the App's own PR, GitHub reports it dirty). The base ref is
// never empty on a real PR, and the mechanical merge refuses one without it
// (the resolver reads the merge script at the base ref), so a fixture that
// omits it never reaches the resolver at all.
func conflictedOwnPR() github.PullRequest {
	return github.PullRequest{Number: 29001, Repo: "hive", Author: "hivecommons-hive[bot]", AppAuthored: true,
		HeadRef: "feat/x", HeadSHA: "cafe1234", HeadRepo: "hivecommons/hive", BaseRef: "v6",
		Mergeable: github.MergeableNo, MergeableState: "dirty", CIStatus: "pending"}
}

func TestWriteMergeEligible_ResolvedConflictListsNoRow(t *testing.T) {
	var calls struct {
		mu    sync.Mutex
		count int
	}
	installDerivedConflictStub(t, func(_ context.Context, _ *config.Config, _ *slog.Logger, _ github.PullRequest, _ string) (derivedconflict.Outcome, bool) {
		calls.mu.Lock()
		calls.count++
		calls.mu.Unlock()
		return derivedconflict.Outcome{Status: derivedconflict.StatusResolved, NewHead: "beef5678", TreeSHA: "tree", BaseTip: "tip"}, true
	})
	_, failing := runWriteMergeEligible(t, []github.PullRequest{conflictedOwnPR()}, mergeEligibleInputs{org: "hivecommons"})
	if len(failing) != 0 {
		t.Fatalf("ci_failing = %+v, want no row: the mechanical merge resolved the conflict", failing)
	}
	calls.mu.Lock()
	defer calls.mu.Unlock()
	if calls.count != 1 {
		t.Fatalf("resolver called %d times, want once", calls.count)
	}
}

func TestWriteMergeEligible_DeclinedConflictIsHandedOutAsToday(t *testing.T) {
	installDerivedConflictStub(t, func(_ context.Context, _ *config.Config, _ *slog.Logger, _ github.PullRequest, _ string) (derivedconflict.Outcome, bool) {
		return derivedconflict.Outcome{Status: derivedconflict.StatusDeclined, Reason: "src/main.go is not a derived file"}, true
	})
	_, failing := runWriteMergeEligible(t, []github.PullRequest{conflictedOwnPR()}, mergeEligibleInputs{org: "hivecommons"})
	if len(failing) != 1 || !failing[0].Conflict {
		t.Fatalf("ci_failing = %+v, want the conflict row listed as before the decline", failing)
	}
}

// A declined head is not attempted again: the resolver is deterministic, so
// the same inputs cannot answer differently on the next pass.
func TestWriteMergeEligible_DeclinedHeadIsAttemptedOnce(t *testing.T) {
	var calls int
	installDerivedConflictStub(t, func(_ context.Context, _ *config.Config, _ *slog.Logger, _ github.PullRequest, _ string) (derivedconflict.Outcome, bool) {
		calls++
		return derivedconflict.Outcome{Status: derivedconflict.StatusDeclined, Reason: "not derived"}, true
	})
	pr := conflictedOwnPR()
	for i := 0; i < 2; i++ {
		_, failing := runWriteMergeEligible(t, []github.PullRequest{pr}, mergeEligibleInputs{org: "hivecommons"})
		if len(failing) != 1 {
			t.Fatalf("pass %d: ci_failing = %+v, want the conflict row", i+1, failing)
		}
	}
	if calls != 1 {
		t.Fatalf("resolver called %d times for one head, want once", calls)
	}
}

// An errored attempt is retried once the retry window has passed, so a
// transient fetch failure does not settle the head.
func TestDerivedConflictLedger_RetriesErrorsAfterWindow(t *testing.T) {
	ledger := &derivedConflictLedger{entries: map[string]derivedConflictRecord{}}
	now := time.Now()
	ledger.record("hivecommons/hive#29001@cafe1234", derivedconflict.StatusError, "fetch failed", now)
	if !ledger.known("hivecommons/hive#29001@cafe1234", now.Add(derivedConflictRetryAfter-time.Minute)) {
		t.Fatalf("an error younger than the window is settled")
	}
	if ledger.known("hivecommons/hive#29001@cafe1234", now.Add(derivedConflictRetryAfter)) {
		t.Fatalf("an error past the window is still settled")
	}
	ledger.record("hivecommons/hive#29001@cafe1234", derivedconflict.StatusDeclined, "not derived", now)
	if !ledger.known("hivecommons/hive#29001@cafe1234", now.Add(100*derivedConflictRetryAfter)) {
		t.Fatalf("a decline must stay settled for its head")
	}
}

// A transient pre-check failure — a failed script existence read or a failed
// credential lookup — must not consume the pass's one mechanical-merge
// budget: the next conflicted PR in the same pass still gets its attempt.
func TestWriteMergeEligible_PreCheckFailureKeepsTheBudget(t *testing.T) {
	var calls int
	installDerivedConflictStub(t, func(_ context.Context, _ *config.Config, _ *slog.Logger, pr github.PullRequest, _ string) (derivedconflict.Outcome, bool) {
		calls++
		if pr.Number == 29001 {
			// The script existence read failed: not attempted, retried on
			// the next pass.
			return derivedconflict.Outcome{}, false
		}
		return derivedconflict.Outcome{Status: derivedconflict.StatusResolved, NewHead: "beef5678", TreeSHA: "tree", BaseTip: "tip"}, true
	})
	transient := conflictedOwnPR()
	resolvable := conflictedOwnPR()
	resolvable.Number = 29002
	resolvable.HeadSHA = "beef1234"
	_, failing := runWriteMergeEligible(t, []github.PullRequest{transient, resolvable}, mergeEligibleInputs{org: "hivecommons"})
	if calls != 2 {
		t.Fatalf("resolver called %d times, want the second PR attempted after the first PR's transient pre-check failure", calls)
	}
	if len(failing) != 1 || failing[0].Number != 29001 {
		t.Fatalf("ci_failing = %+v, want only the transient PR's conflict row", failing)
	}
}

// A fork's head branch is not reachable through the base repository's
// remote, so the mechanical merge is never attempted for it.
func TestWriteMergeEligible_ForkConflictSkipsMechanicalMerge(t *testing.T) {
	var calls int
	installDerivedConflictStub(t, func(_ context.Context, _ *config.Config, _ *slog.Logger, _ github.PullRequest, _ string) (derivedconflict.Outcome, bool) {
		calls++
		return derivedconflict.Outcome{Status: derivedconflict.StatusResolved}, true
	})
	pr := conflictedOwnPR()
	pr.FromFork = true
	pr.HeadRepo = "someone/hive"
	pr.MaintainerCanModify = true
	_, failing := runWriteMergeEligible(t, []github.PullRequest{pr}, mergeEligibleInputs{org: "hivecommons"})
	if calls != 0 {
		t.Fatalf("resolver called %d times for a fork head, want never", calls)
	}
	if len(failing) != 1 || !failing[0].Conflict {
		t.Fatalf("ci_failing = %+v, want the conflict row dispatched as today", failing)
	}
}

// The ledger persists its entries, so a restart does not re-attempt a head.
func TestDerivedConflictLedger_Persists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "derived-conflict-merges.json")
	first := &derivedConflictLedger{path: path, entries: map[string]derivedConflictRecord{}}
	now := time.Now()
	first.record("acme/widget#7@head", derivedconflict.StatusDeclined, "not derived", now)
	second := &derivedConflictLedger{path: path, entries: map[string]derivedConflictRecord{}}
	if !second.known("acme/widget#7@head", now.Add(time.Minute)) {
		t.Fatalf("a reloaded ledger lost the recorded head")
	}
}
