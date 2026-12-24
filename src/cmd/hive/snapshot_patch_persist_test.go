package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// manualSchedule captures the write a snapshotPatcher schedules so a test
// fires it when it chooses.
type manualSchedule struct {
	delays []time.Duration
	fns    []func()
}

func (m *manualSchedule) schedule(d time.Duration, f func()) {
	m.delays = append(m.delays, d)
	m.fns = append(m.fns, f)
}

// fire runs the oldest scheduled write.
func (m *manualSchedule) fire(t *testing.T) {
	t.Helper()
	if len(m.fns) == 0 {
		t.Fatal("no write scheduled")
	}
	f := m.fns[0]
	m.fns = m.fns[1:]
	f()
}

// restoredActionable reads path the way bootCollectorsWith restores
// last-actionable.json on start.
func restoredActionable(t *testing.T, path string) *github.ActionableResult {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var cached github.ActionableResult
	if err := json.Unmarshal(data, &cached); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	cached.MarkAllStale()
	return &cached
}

func listedPRs(a *github.ActionableResult) map[string]bool {
	out := map[string]bool{}
	for _, pr := range a.PRs.Items {
		out[pr.Repo+"#"+strconv.Itoa(pr.Number)] = true
	}
	return out
}

// The live records of hivecommons/hive#26000: the reconcile pass listed
// these PRs at 05:38:09Z, five of them merged before the 05:53:33Z restart
// and the process dropped each on its webhook re-read. The snapshot a
// restart restores must be the patched one, so none of the five returns as
// an open review-pending row, while the PRs still open stay listed.
func TestSnapshotPatchPersistKeepsMergedPRsOutOfTheRestoredSnapshot(t *testing.T) {
	reconciledAt := time.Date(2026, 12, 22, 5, 38, 9, 0, time.UTC)
	open := []github.PullRequest{
		{Repo: "hivecommons/buzzsaw", Number: 264, HeadSHA: "b264"},
		{Repo: "hivecommons/buzzsaw", Number: 268, HeadSHA: "abf9929"},
		{Repo: "hivecommons/buzzsaw", Number: 269, HeadSHA: "94cf692"},
		{Repo: "hivecommons/crux", Number: 221, HeadSHA: "c221"},
		{Repo: "hivecommons/crux", Number: 223, HeadSHA: "cee79c5"},
		{Repo: "hivecommons/quorum-companion", Number: 310, HeadSHA: "289ad10"},
		{Repo: "hivecommons/quorum-companion", Number: 318, HeadSHA: "8ae64e8"},
		{Repo: "hivecommons/quorum-companion", Number: 320, HeadSHA: "f76876c"},
	}
	merged := []struct {
		repo   string
		number int
		at     time.Time
	}{
		{"hivecommons/buzzsaw", 268, time.Date(2026, 12, 22, 5, 43, 28, 0, time.UTC)},
		{"hivecommons/quorum-companion", 320, time.Date(2026, 12, 22, 5, 45, 12, 0, time.UTC)},
		{"hivecommons/crux", 223, time.Date(2026, 12, 22, 5, 46, 38, 0, time.UTC)},
		{"hivecommons/buzzsaw", 269, time.Date(2026, 12, 22, 5, 47, 21, 0, time.UTC)},
		{"hivecommons/quorum-companion", 310, time.Date(2026, 12, 22, 5, 51, 39, 0, time.UTC)},
	}
	stillOpen := []string{"hivecommons/buzzsaw#264", "hivecommons/crux#221", "hivecommons/quorum-companion#318"}

	path := filepath.Join(t.TempDir(), "last-actionable.json")
	var last atomic.Pointer[github.ActionableResult]
	seed := &github.ActionableResult{
		GeneratedAt: reconciledAt,
		PRs:         github.PRResult{Count: len(open), Items: open},
		TotalByRepo: map[string]github.RepoCounts{
			"hivecommons/buzzsaw": {PRs: 3}, "hivecommons/crux": {PRs: 2}, "hivecommons/quorum-companion": {PRs: 3},
		},
	}
	last.Store(seed)
	// The reconcile pass's own write.
	writeLastActionable(path, seed)

	var sched manualSchedule
	p := &snapshotPatcher{target: &last, schedule: sched.schedule,
		persist: func() { writeStoredActionable(path, &last) }}
	for _, m := range merged {
		snap := github.WebhookItemSnapshot{Repo: m.repo, Number: m.number, IsPR: true, State: "closed", Merged: true, MergedAt: m.at, UpdatedAt: m.at}
		if p.apply([]github.WebhookItemSnapshot{snap}) != 1 {
			t.Fatalf("merge of %s#%d not applied to the snapshot", m.repo, m.number)
		}
	}

	// Until the write-back runs the file is the reconcile pass's: this is
	// the listing a restart restored before the fix.
	before := listedPRs(restoredActionable(t, path))
	for _, m := range merged {
		if !before[m.repo+"#"+strconv.Itoa(m.number)] {
			t.Fatalf("fixture: %s#%d should still be in the unpatched file", m.repo, m.number)
		}
	}

	sched.fire(t)

	restored := restoredActionable(t, path)
	after := listedPRs(restored)
	for _, m := range merged {
		if after[m.repo+"#"+strconv.Itoa(m.number)] {
			t.Errorf("%s#%d merged at %s but the restored snapshot lists it open", m.repo, m.number, m.at.Format(time.RFC3339))
		}
	}
	for _, key := range stillOpen {
		if !after[key] {
			t.Errorf("%s is still open but the restored snapshot dropped it", key)
		}
	}
	if restored.PRs.Count != len(stillOpen) || len(after) != len(stillOpen) {
		t.Fatalf("restored PR count = %d (%v), want %d", restored.PRs.Count, after, len(stillOpen))
	}
	// The write-back does not pass the patched copy off as a new listing:
	// the restored snapshot is still dated by its reconcile pass.
	if !restored.GeneratedAt.Equal(reconciledAt) {
		t.Fatalf("restored generated_at = %s, want the reconcile pass's %s", restored.GeneratedAt, reconciledAt)
	}
}

// A burst of deliveries costs one write: a patch landing while a write is
// pending schedules nothing, and the next patch after the write schedules
// the next one.
func TestSnapshotPatchPersistCoalescesABurstIntoOneWrite(t *testing.T) {
	var last atomic.Pointer[github.ActionableResult]
	last.Store(&github.ActionableResult{
		GeneratedAt: time.Now().Add(-time.Minute),
		Issues: github.IssueResultFromItems([]github.Issue{
			{Repo: "org/repo", Number: 1}, {Repo: "org/repo", Number: 2}, {Repo: "org/repo", Number: 3}, {Repo: "org/repo", Number: 4},
		}),
	})
	var sched manualSchedule
	writes := 0
	p := &snapshotPatcher{target: &last, schedule: sched.schedule, persist: func() { writes++ }}

	for n := 1; n <= 3; n++ {
		if p.apply([]github.WebhookItemSnapshot{{Repo: "org/repo", Number: n, State: "closed"}}) != 1 {
			t.Fatalf("close of #%d not applied", n)
		}
	}
	if len(sched.fns) != 1 {
		t.Fatalf("3 patches scheduled %d writes, want 1", len(sched.fns))
	}
	if sched.delays[0] != snapshotPatchPersistDelay {
		t.Fatalf("write scheduled after %s, want the default %s", sched.delays[0], snapshotPatchPersistDelay)
	}
	if writes != 0 {
		t.Fatalf("%d writes on the patch path, want none before the delay", writes)
	}
	sched.fire(t)
	if writes != 1 {
		t.Fatalf("writes after the delay = %d, want 1", writes)
	}

	// The pending mark was cleared: the next patch schedules its own write,
	// at the configured delay.
	p.persistDelay = time.Second
	if p.apply([]github.WebhookItemSnapshot{{Repo: "org/repo", Number: 4, State: "closed"}}) != 1 {
		t.Fatal("close of #4 not applied")
	}
	if len(sched.fns) != 1 || sched.delays[1] != time.Second {
		t.Fatalf("patch after a write: %d scheduled, delays %v; want one at 1s", len(sched.fns), sched.delays)
	}
	sched.fire(t)
	if writes != 2 {
		t.Fatalf("writes = %d, want 2", writes)
	}
}

// Nothing changed, nothing written: a delivery that does not move the
// snapshot schedules no write, and a patcher with no persist never
// schedules one.
func TestSnapshotPatchPersistSkipsWhenNothingChangedOrNoWriter(t *testing.T) {
	var last atomic.Pointer[github.ActionableResult]
	last.Store(&github.ActionableResult{
		GeneratedAt: time.Now().Add(-time.Minute),
		Issues:      github.IssueResultFromItems([]github.Issue{{Repo: "org/repo", Number: 1}}),
	})
	var sched manualSchedule
	writes := 0
	p := &snapshotPatcher{target: &last, schedule: sched.schedule, persist: func() { writes++ }}
	// #9 is not listed: closing it changes nothing.
	if n := p.apply([]github.WebhookItemSnapshot{{Repo: "org/repo", Number: 9, State: "closed"}}); n != 0 {
		t.Fatalf("no-op patch applied %d", n)
	}
	if len(sched.fns) != 0 {
		t.Fatal("a patch that changed nothing scheduled a write")
	}

	memoryOnly := &snapshotPatcher{target: &last, schedule: sched.schedule}
	if memoryOnly.apply([]github.WebhookItemSnapshot{{Repo: "org/repo", Number: 1, State: "closed"}}) != 1 {
		t.Fatal("close of #1 not applied")
	}
	if len(sched.fns) != 0 || writes != 0 {
		t.Fatalf("patcher without persist scheduled %d writes (%d ran)", len(sched.fns), writes)
	}
	// A write left pending when persist is taken away is a no-op.
	memoryOnly.flushPersist()
}

// With no schedule injected the write runs on a timer after persistDelay.
func TestSnapshotPatchPersistRunsOnATimerByDefault(t *testing.T) {
	var last atomic.Pointer[github.ActionableResult]
	last.Store(&github.ActionableResult{
		GeneratedAt: time.Now().Add(-time.Minute),
		Issues:      github.IssueResultFromItems([]github.Issue{{Repo: "org/repo", Number: 1}}),
	})
	wrote := make(chan struct{}, 1)
	p := &snapshotPatcher{target: &last, persistDelay: time.Millisecond, persist: func() { wrote <- struct{}{} }}
	if p.apply([]github.WebhookItemSnapshot{{Repo: "org/repo", Number: 1, State: "closed"}}) != 1 {
		t.Fatal("close of #1 not applied")
	}
	select {
	case <-wrote:
	case <-time.After(10 * time.Second):
		t.Fatal("the patched snapshot was never written")
	}
}

// The write-back writes whatever snapshot is stored when it runs, so a
// reconcile pass that published after the patch is not rolled back on disk
// to the snapshot the patch was applied to.
func TestWriteStoredActionableWritesTheNewestPublishedSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "last-actionable.json")
	var last atomic.Pointer[github.ActionableResult]
	older := time.Date(2026, 12, 22, 5, 38, 9, 0, time.UTC)
	last.Store(&github.ActionableResult{GeneratedAt: older,
		Issues: github.IssueResultFromItems([]github.Issue{{Repo: "org/repo", Number: 1}, {Repo: "org/repo", Number: 2}})})
	var sched manualSchedule
	p := &snapshotPatcher{target: &last, schedule: sched.schedule, persist: func() { writeStoredActionable(path, &last) }}
	if p.apply([]github.WebhookItemSnapshot{{Repo: "org/repo", Number: 1, State: "closed"}}) != 1 {
		t.Fatal("close of #1 not applied")
	}
	// A reconcile pass publishes and writes before the pending write runs.
	newer := older.Add(15 * time.Minute)
	reconciled := &github.ActionableResult{GeneratedAt: newer,
		Issues: github.IssueResultFromItems([]github.Issue{{Repo: "org/repo", Number: 2}, {Repo: "org/repo", Number: 7}})}
	publishEnumeratedSnapshot(&last, reconciled, nil)
	writeLastActionable(path, reconciled)

	sched.fire(t)

	got := restoredActionable(t, path)
	if !got.GeneratedAt.Equal(newer) {
		t.Fatalf("file generated_at = %s, want the reconcile pass's %s (the write-back rolled it back)", got.GeneratedAt, newer)
	}
	if got.Issues.Count != 2 {
		t.Fatalf("file lists %d issues, want the reconcile pass's 2", got.Issues.Count)
	}
}

// No snapshot, no file: neither writer creates last-actionable.json from
// nothing, so a restart never restores an empty listing as last-good.
func TestLastActionableWritersWriteNothingWithoutASnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "last-actionable.json")
	var empty atomic.Pointer[github.ActionableResult]
	writeStoredActionable(path, &empty)
	writeStoredActionable(path, nil)
	writeLastActionable(path, nil)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a writer created %s with no snapshot to write (stat err = %v)", path, err)
	}
}

// A webhook PR claim that drops a covered issue from the snapshot is a
// patch like any other: it is written back, so the restart does not offer
// the claimed issue again.
func TestSnapshotPatchPersistFollowsAClaimSuppression(t *testing.T) {
	now := time.Now()
	ledger := github.NewClaimLedger(filepath.Join(t.TempDir(), "claims.json"), nil)
	ledger.Record(github.IssueClaim{Repo: "repo", Issue: 14765, PRNumber: 14772, PRRepo: "repo", PRAuthor: "owner", ExternalAuthor: true, ObservedAt: now})
	var last atomic.Pointer[github.ActionableResult]
	last.Store(&github.ActionableResult{GeneratedAt: now, Issues: github.IssueResult{
		Count: 2, Items: []github.Issue{{Repo: "repo", Number: 14765}, {Repo: "repo", Number: 14766}},
	}})
	var sched manualSchedule
	writes := 0
	p := &snapshotPatcher{target: &last, schedule: sched.schedule, persist: func() { writes++ }}
	if n := p.suppressClaimed(ledger, nil); n != 1 {
		t.Fatalf("suppressed %d, want 1", n)
	}
	if len(sched.fns) != 1 {
		t.Fatalf("claim suppression scheduled %d writes, want 1", len(sched.fns))
	}
	// Nothing left to suppress: no second write.
	sched.fire(t)
	if n := p.suppressClaimed(ledger, nil); n != 0 {
		t.Fatalf("second pass suppressed %d, want 0", n)
	}
	if len(sched.fns) != 0 || writes != 1 {
		t.Fatalf("no-op suppression scheduled %d writes (%d ran, want 1)", len(sched.fns), writes)
	}
}
