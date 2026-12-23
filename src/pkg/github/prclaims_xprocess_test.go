package github

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Two pods hold their own ledger over one /data/pr-claims.json during a
// hosted-spoke rolling update (hivecommons/hive#26414). Whichever saves last
// must not drop the claim the other recorded.
func TestClaimLedgerTwoPodsKeepBothClaims(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-claims.json")
	now := time.Now()
	podA := NewClaimLedger(path, testLogger())
	podB := NewClaimLedger(path, testLogger())

	if err := podA.Record(IssueClaim{Repo: "o/r", Issue: 1, PRNumber: 10, PRRepo: "o/r", ObservedAt: now}); err != nil {
		t.Fatalf("pod A Record: %v", err)
	}
	if err := podB.Record(IssueClaim{Repo: "o/r", Issue: 2, PRNumber: 20, PRRepo: "o/r", ObservedAt: now}); err != nil {
		t.Fatalf("pod B Record: %v", err)
	}
	// Pod A saves its older snapshot last.
	if err := podA.Save(); err != nil {
		t.Fatalf("pod A Save: %v", err)
	}

	reloaded, err := LoadClaimLedger(path, testLogger())
	if err != nil {
		t.Fatalf("LoadClaimLedger: %v", err)
	}
	for _, issue := range []int{1, 2} {
		if _, ok := reloaded.LookupAny("o/r", issue); !ok {
			t.Errorf("issue %d claim lost across the two-pod overlap; file has %+v", issue, reloaded.Claims())
		}
	}
	// The merge also reaches memory: pod B's next save adopts pod A's claim.
	if err := podB.Save(); err != nil {
		t.Fatalf("pod B Save: %v", err)
	}
	if _, ok := podB.LookupAny("o/r", 1); !ok {
		t.Errorf("pod B did not adopt pod A's claim on save")
	}
}

// A claim this pod deliberately dropped must not come back from the copy of
// it that was already on disk when this pod last read the file.
func TestClaimLedgerMergeDoesNotResurrectDroppedClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-claims.json")
	now := time.Now()
	podA := NewClaimLedger(path, testLogger())
	if err := podA.Record(IssueClaim{Repo: "o/r", Issue: 1, PRNumber: 10, PRRepo: "o/r", ObservedAt: now}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	podB, err := LoadClaimLedger(path, testLogger())
	if err != nil {
		t.Fatalf("LoadClaimLedger: %v", err)
	}
	// Pod A rewrites the file without changing the claim.
	if err := podA.Save(); err != nil {
		t.Fatalf("pod A Save: %v", err)
	}
	// Pod B's scan finds the PR gone.
	podB.Reconcile(nil, true)
	if err := podB.Save(); err != nil {
		t.Fatalf("pod B Save: %v", err)
	}
	if _, ok := podB.LookupAny("o/r", 1); ok {
		t.Fatalf("dropped claim resurrected into memory by the merge")
	}
	reloaded, err := LoadClaimLedger(path, testLogger())
	if err != nil {
		t.Fatalf("LoadClaimLedger: %v", err)
	}
	if _, ok := reloaded.LookupAny("o/r", 1); ok {
		t.Fatalf("dropped claim resurrected on disk by the merge")
	}
}

// One pod's reopen void on a merged claim must survive the other pod's
// fresher re-observation of the same PR's claim.
func TestClaimLedgerMergeKeepsReopenVoidAcrossPods(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-claims.json")
	merged := time.Now().Add(-2 * time.Hour)
	claim := IssueClaim{Repo: "o/r", Issue: 7, PRNumber: 70, PRRepo: "o/r",
		MergedPR: true, MergedAt: merged, PRState: PRStateMerged, ObservedAt: merged}
	podA := NewClaimLedger(path, testLogger())
	podA.Reconcile([]IssueClaim{claim}, true)
	if err := podA.Save(); err != nil {
		t.Fatalf("pod A Save: %v", err)
	}
	podB, err := LoadClaimLedger(path, testLogger())
	if err != nil {
		t.Fatalf("LoadClaimLedger: %v", err)
	}

	reopened := merged.Add(time.Hour)
	if !podA.MarkIssueReopened("o/r", 7, reopened) {
		t.Fatalf("MarkIssueReopened did not change the ledger")
	}
	if err := podA.Save(); err != nil {
		t.Fatalf("pod A Save after reopen: %v", err)
	}
	fresher := claim
	fresher.ObservedAt = reopened.Add(time.Minute)
	podB.Reconcile([]IssueClaim{fresher}, false)
	if err := podB.Save(); err != nil {
		t.Fatalf("pod B Save: %v", err)
	}

	reloaded, err := LoadClaimLedger(path, testLogger())
	if err != nil {
		t.Fatalf("LoadClaimLedger: %v", err)
	}
	got, ok := reloaded.LookupAny("o/r", 7)
	if !ok {
		t.Fatalf("merged claim lost")
	}
	if !got.ReopenedAt.Equal(reopened) {
		t.Errorf("ReopenedAt = %v, want %v: pod B's save dropped pod A's reopen void", got.ReopenedAt, reopened)
	}
	if got.ObservedAt.Before(fresher.ObservedAt) {
		t.Errorf("ObservedAt = %v, want at least pod B's newer %v", got.ObservedAt, fresher.ObservedAt)
	}
}

// Churn history recorded by either pod survives the other's save.
func TestClaimLedgerMergeKeepsBothPodsHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-claims.json")
	now := time.Now()
	podA := NewClaimLedger(path, testLogger())
	podB := NewClaimLedger(path, testLogger())
	podA.RecordPRHistory([]IssuePRRecord{{Repo: "o/r", Issue: 3, PRNumber: 30, State: PRStateClosed, ObservedAt: now}})
	podB.RecordPRHistory([]IssuePRRecord{{Repo: "o/r", Issue: 3, PRNumber: 31, State: PRStateMerged, ObservedAt: now}})
	if err := podB.Save(); err != nil {
		t.Fatalf("pod B Save: %v", err)
	}
	if err := podA.Save(); err != nil {
		t.Fatalf("pod A Save: %v", err)
	}
	reloaded, err := LoadClaimLedger(path, testLogger())
	if err != nil {
		t.Fatalf("LoadClaimLedger: %v", err)
	}
	if got := len(reloaded.PRHistory()); got != 2 {
		t.Fatalf("history records = %d, want 2 (both pods'): %+v", got, reloaded.PRHistory())
	}
}

// Concurrent saves from two ledgers over one file never lose either side's
// claims and never leave a temp file behind.
func TestClaimLedgerConcurrentTwoPodSaves(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pr-claims.json")
	now := time.Now()
	pods := []*ClaimLedger{NewClaimLedger(path, testLogger()), NewClaimLedger(path, testLogger())}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for p, pod := range pods {
		wg.Add(1)
		go func(p int, pod *ClaimLedger) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				if err := pod.Record(IssueClaim{Repo: "o/r", Issue: 100*(p+1) + i, PRNumber: 1000*(p+1) + i, PRRepo: "o/r", ObservedAt: now}); err != nil {
					errs <- err
					return
				}
			}
		}(p, pod)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("Record: %v", err)
	}
	// Each pod saves once more so the last writer has seen the other's work.
	for _, pod := range pods {
		if err := pod.Save(); err != nil {
			t.Fatalf("Save: %v", err)
		}
	}
	reloaded, err := LoadClaimLedger(path, testLogger())
	if err != nil {
		t.Fatalf("LoadClaimLedger: %v", err)
	}
	if got := reloaded.Len(); got != 20 {
		t.Fatalf("claims on disk = %d, want 20", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "pr-claims.json" && e.Name() != "pr-claims.json.lock" {
			t.Errorf("unexpected leftover %q", e.Name())
		}
	}
}

// A torn or unparseable file does not block the save; the save replaces it.
func TestClaimLedgerSaveHealsUnparseableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pr-claims.json")
	if err := os.WriteFile(path, []byte(`{"claims": [`), 0o644); err != nil {
		t.Fatal(err)
	}
	l := NewClaimLedger(path, testLogger())
	if err := l.Record(IssueClaim{Repo: "o/r", Issue: 5, PRNumber: 50, PRRepo: "o/r", ObservedAt: time.Now()}); err != nil {
		t.Fatalf("Record over a torn file: %v", err)
	}
	reloaded, err := LoadClaimLedger(path, testLogger())
	if err != nil {
		t.Fatalf("LoadClaimLedger after heal: %v", err)
	}
	if _, ok := reloaded.LookupAny("o/r", 5); !ok {
		t.Fatalf("claim missing after the save healed the file")
	}
}

// A peer's churn record that does not name an issue, a repository, a pull
// request and a state is ignored by the merge, at the boundary as well as
// below it: issue 0 and PR 0 are not records, while issue 1 and PR 1 are.
func TestClaimLedgerMergePeerHistoryRejectsIncompleteRecords(t *testing.T) {
	now := time.Now()
	valid := IssuePRRecord{Repo: "o/r", Issue: 1, PRNumber: 1, State: PRStateMerged, ObservedAt: now}
	for name, r := range map[string]IssuePRRecord{
		"issue zero":     {Repo: "o/r", Issue: 0, PRNumber: 1, State: PRStateMerged, ObservedAt: now},
		"issue negative": {Repo: "o/r", Issue: -1, PRNumber: 1, State: PRStateMerged, ObservedAt: now},
		"pr zero":        {Repo: "o/r", Issue: 1, PRNumber: 0, State: PRStateMerged, ObservedAt: now},
		"pr negative":    {Repo: "o/r", Issue: 1, PRNumber: -1, State: PRStateMerged, ObservedAt: now},
		"no repo":        {Repo: "", Issue: 1, PRNumber: 1, State: PRStateMerged, ObservedAt: now},
		"no state":       {Repo: "o/r", Issue: 1, PRNumber: 1, State: "", ObservedAt: now},
	} {
		l := NewClaimLedger(filepath.Join(t.TempDir(), "pr-claims.json"), testLogger())
		l.mu.Lock()
		l.mergePeerHistoryLocked(r)
		l.mu.Unlock()
		if got := len(l.PRHistory()); got != 0 {
			t.Fatalf("%s: history records = %d, want 0: %+v", name, got, l.PRHistory())
		}
	}
	l := NewClaimLedger(filepath.Join(t.TempDir(), "pr-claims.json"), testLogger())
	l.mu.Lock()
	l.mergePeerHistoryLocked(valid)
	l.mu.Unlock()
	if got := len(l.PRHistory()); got != 1 {
		t.Fatalf("valid record at the boundary: history records = %d, want 1", got)
	}
}
