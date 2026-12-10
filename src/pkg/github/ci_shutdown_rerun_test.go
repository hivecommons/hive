package github

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/writeback"
)

// The runner-shutdown CI re-run (hivecommons/hive#22622): a head whose red
// runs were all cancelled is re-run through the Actions API - the workflow
// re-run for a cancelled run, failed jobs for a failed one - and never by
// pushing an empty retrigger commit. A carried PR, a mixed failing set, a
// write-back refusal and the per-head budget each stop the re-run.
// ciShutdownRerunAllowingGate is the write-back configuration under which
// the runner-shutdown re-run may act on a contributor's item: per-repo
// full mode, the operator opt-in. The default policy (level + review
// opt-in label for a foreign item) refuses, and the nudge then proceeds
// with the no-retrigger instruction instead.
func ciShutdownRerunAllowingGate() writeback.Config {
	return writeback.Config{PerRepo: map[string]writeback.RepoOverride{
		"org/repo": {Mode: writeback.RepoModeFull},
	}}
}

func TestRerunShutDownCIHead(t *testing.T) {
	resetCIShutdownRerunLedgerForTest()
	cancelledRuns := func() []*sharedCIRerunPR {
		return []*sharedCIRerunPR{{Number: 1, SHA: "aaaaaaaaaa", Runs: []sharedCIRerunRun{
			{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "cancelled"},
			{ID: 22, WorkflowID: 2, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "cancelled"},
		}}}
	}

	t.Run("all-cancelled head is re-run through the workflow re-run, never a push", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, cancelledRuns())
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		got, err := c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if !got.Rerun || got.Skipped != "" {
			t.Fatalf("outcome = %+v, want a re-run", got)
		}
		fake.mu.Lock()
		full := append([]int64(nil), fake.fullReruns...)
		jobs := append([]int64(nil), fake.reruns...)
		posted := len(fake.posted)
		fake.mu.Unlock()
		// A cancelled run has no failed job for rerun-failed-jobs, so the
		// whole workflow is re-run (the shared-CI re-run's distinction).
		if len(full) != 2 || full[0] != 21 || full[1] != 22 {
			t.Fatalf("workflow re-runs = %v, want [21 22]", full)
		}
		if len(jobs) != 0 {
			t.Fatalf("rerun-failed-jobs calls = %v, want none for cancelled runs", jobs)
		}
		if posted != 0 {
			t.Fatal("a runner-shutdown re-run must not comment")
		}
		// Nothing else was written: the fake fails every unmodeled path, so
		// reaching here means no commit, label or comment endpoint was hit.
	})

	t.Run("a real failure among the red runs is the contributor's", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, []*sharedCIRerunPR{{Number: 1, SHA: "aaaaaaaaaa", Runs: []sharedCIRerunRun{
			{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "cancelled"},
			failedRun(22, 2),
		}}})
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		got, err := c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if got.Rerun || got.Skipped != "not-shutdown" {
			t.Fatalf("outcome = %+v, want skipped not-shutdown", got)
		}
		if reruns, _, _ := fake.snap(); len(reruns) != 0 {
			t.Fatalf("reruns = %v, want none", reruns)
		}
	})

	t.Run("never for a carried PR", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, cancelledRuns())
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		c.rememberStackConsolidations("org/repo", map[int]int{1: 9}, map[int]string{1: CarriedViaContainment})
		got, err := c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if got.Rerun || got.Skipped != "carried" {
			t.Fatalf("outcome = %+v, want skipped carried", got)
		}
		if reruns, _, _ := fake.snap(); len(reruns) != 0 {
			t.Fatalf("reruns = %v, want none for a carried PR", reruns)
		}
	})

	t.Run("write-back gate refusal makes no GitHub write", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, cancelledRuns())
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{
			"org/repo": {Mode: writeback.RepoModeOff},
		}}, writeback.Deps{}, ""))
		got, err := c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if got.Rerun || got.Skipped != writeback.ReasonRepoOff {
			t.Fatalf("outcome = %+v, want skipped for %q", got, writeback.ReasonRepoOff)
		}
		if reruns, _, _ := fake.snap(); len(reruns) != 0 {
			t.Fatalf("reruns = %v, want none", reruns)
		}
	})

	t.Run("an in-flight run waits instead of nudging", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, []*sharedCIRerunPR{{Number: 1, SHA: "aaaaaaaaaa", Runs: []sharedCIRerunRun{
			{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: 2, Status: "in_progress", Conclusion: ""},
		}}})
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		got, err := c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if !got.Waiting || got.Rerun {
			t.Fatalf("outcome = %+v, want waiting", got)
		}
		if reruns, _, _ := fake.snap(); len(reruns) != 0 {
			t.Fatalf("reruns = %v, want none", reruns)
		}
	})

	t.Run("a head no Actions run backs falls through to the nudge", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		// External CI or already resolved: no runs at all. Suppressing the
		// nudge here would strand the contributor (and, in the stage
		// engine, skip every later step of the nudge path).
		srv, fake := newSharedCIRerunFake(t, nil, []*sharedCIRerunPR{{Number: 1, SHA: "aaaaaaaaaa"}})
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		got, err := c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if got.Waiting || got.Rerun || got.Skipped != "no-failed-runs" {
			t.Fatalf("outcome = %+v, want skipped no-failed-runs (the nudge proceeds)", got)
		}
		if reruns, _, _ := fake.snap(); len(reruns) != 0 {
			t.Fatalf("reruns = %v, want none", reruns)
		}
	})

	t.Run("a saturated runner queue skips the re-run without spending the budget", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		SetCIPressure(map[string]CIPressureStatus{"repo": {Level: CIPressureLevelSaturated, Queued: 71}})
		t.Cleanup(func() { SetCIPressure(nil) })
		srv, fake := newSharedCIRerunFake(t, nil, cancelledRuns())
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		got, err := c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if got.Rerun || got.Waiting || got.Skipped != "queue-saturated" {
			t.Fatalf("outcome = %+v, want skipped queue-saturated", got)
		}
		fake.mu.Lock()
		full, jobs := len(fake.fullReruns), len(fake.reruns)
		fake.mu.Unlock()
		if full != 0 || jobs != 0 {
			t.Fatalf("workflow re-runs = %d, failed-jobs re-runs = %d, want none on a saturated queue", full, jobs)
		}
		// A busy (not saturated) queue does not stop the re-run, and the
		// saturated pass left the head's budget whole.
		SetCIPressure(map[string]CIPressureStatus{"repo": {Level: CIPressureLevelBusy}})
		for i := 1; i <= ciShutdownRerunMaxPerHead; i++ {
			got, err = c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
			if err != nil {
				t.Fatalf("rerun %d after drain: %v", i, err)
			}
			if !got.Rerun {
				t.Fatalf("rerun %d after drain outcome = %+v, want a re-run", i, got)
			}
		}
	})

	t.Run("the per-head budget is spent after two re-runs", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		prs := cancelledRuns()
		prs = append(prs, &sharedCIRerunPR{Number: 2, SHA: "bbbbbbbbbb", Runs: []sharedCIRerunRun{
			{ID: 31, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "cancelled"},
		}})
		srv, _ := newSharedCIRerunFake(t, nil, prs)
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		for i := 1; i <= ciShutdownRerunMaxPerHead; i++ {
			got, err := c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
			if err != nil {
				t.Fatalf("rerun %d: %v", i, err)
			}
			if !got.Rerun {
				t.Fatalf("rerun %d outcome = %+v, want a re-run while the budget lasts", i, got)
			}
		}
		got, err := c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun over budget: %v", err)
		}
		if got.Rerun || got.Skipped != "already-rerun" {
			t.Fatalf("outcome = %+v, want skipped already-rerun", got)
		}
		// A new head is a new budget: PR 2's head has its own cancelled runs.
		got, err = c.RerunShutDownCIHead(context.Background(), "org/repo", 2, "bbbbbbbbbb", "contributor")
		if err != nil {
			t.Fatalf("rerun new head: %v", err)
		}
		if !got.Rerun {
			t.Fatalf("new head outcome = %+v, want a fresh budget", got)
		}
	})
}
