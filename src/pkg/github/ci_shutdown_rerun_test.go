package github

import (
	"context"
	"testing"

	gh "github.com/google/go-github/v72/github"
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

	t.Run("failed runs on git transport are re-run", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, []*sharedCIRerunPR{{Number: 1, SHA: "aaaaaaaaaa", Runs: []sharedCIRerunRun{
			failedRun(21, 1),
			failedRun(22, 2),
		}}})
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		c.gitTransportCheck = func(context.Context, string, string, *gh.WorkflowRun) bool { return true }
		got, err := c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if !got.Rerun || got.Skipped != "" {
			t.Fatalf("outcome = %+v, want a re-run", got)
		}
		if reruns, _, _ := fake.snap(); len(reruns) != 2 || reruns[0] != 21 || reruns[1] != 22 {
			t.Fatalf("rerun-failed-jobs calls = %v, want [21 22]", reruns)
		}
	})

	t.Run("failed runs not on git transport are the contributor's", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, []*sharedCIRerunPR{{Number: 1, SHA: "aaaaaaaaaa", Runs: []sharedCIRerunRun{
			failedRun(21, 1),
		}}})
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		c.gitTransportCheck = func(context.Context, string, string, *gh.WorkflowRun) bool { return false }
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

// A head the hive triaged as transient (hivecommons/hive#22886) is re-run
// whatever its red runs concluded - a step timeout concludes `failure` -
// once per head, behind the same write-back gate and queue checks.
func TestRerunTransientCIHead(t *testing.T) {
	failedHead := func() []*sharedCIRerunPR {
		return []*sharedCIRerunPR{{Number: 1, SHA: "aaaaaaaaaa", Runs: []sharedCIRerunRun{failedRun(22, 2)}}}
	}

	t.Run("a failed run is re-run once through failed jobs, then the nudge proceeds", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, failedHead())
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		got, err := c.RerunTransientCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if !got.Rerun || got.Skipped != "" {
			t.Fatalf("outcome = %+v, want a re-run of the failed run", got)
		}
		// The shutdown path would have refused the same head.
		if out, _ := c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor"); out.Skipped != "not-shutdown" {
			t.Fatalf("shutdown outcome = %+v, want not-shutdown", out)
		}
		got, err = c.RerunTransientCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("second rerun: %v", err)
		}
		if got.Rerun || got.Waiting || got.Skipped != "not-shutdown" {
			t.Fatalf("second outcome = %+v, want the nudge to proceed (not-shutdown)", got)
		}
		if reruns, posted, _ := fake.snap(); len(reruns) != 1 || reruns[0] != 22 || len(posted) != 0 {
			t.Fatalf("failed-jobs re-runs = %v posted = %v, want [22] and no comment", reruns, posted)
		}
	})

	t.Run("an all-cancelled head keeps the runner-shutdown second attempt", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, []*sharedCIRerunPR{{Number: 1, SHA: "aaaaaaaaaa", Runs: []sharedCIRerunRun{
			{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "cancelled"},
		}}})
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		for i := 1; i <= ciShutdownRerunMaxPerHead; i++ {
			got, err := c.RerunTransientCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
			if err != nil || !got.Rerun {
				t.Fatalf("rerun %d outcome = %+v err = %v, want a re-run", i, got, err)
			}
		}
		if got, _ := c.RerunTransientCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor"); got.Skipped != "already-rerun" {
			t.Fatalf("over budget outcome = %+v, want already-rerun", got)
		}
		fake.mu.Lock()
		full := len(fake.fullReruns)
		fake.mu.Unlock()
		if full != ciShutdownRerunMaxPerHead {
			t.Fatalf("workflow re-runs = %d, want %d", full, ciShutdownRerunMaxPerHead)
		}
	})

	t.Run("write-back gate refusal makes no GitHub write", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, failedHead())
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{
			"org/repo": {Mode: writeback.RepoModeOff},
		}}, writeback.Deps{}, ""))
		got, err := c.RerunTransientCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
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

	t.Run("a saturated runner queue holds without spending the budget", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		SetCIPressure(map[string]CIPressureStatus{"repo": {Level: CIPressureLevelSaturated}})
		t.Cleanup(func() { SetCIPressure(nil) })
		srv, fake := newSharedCIRerunFake(t, nil, failedHead())
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		got, err := c.RerunTransientCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if got.Rerun || got.Skipped != CIShutdownRerunSkippedQueueSaturated {
			t.Fatalf("outcome = %+v, want skipped queue-saturated", got)
		}
		SetCIPressure(nil)
		if got, err = c.RerunTransientCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor"); err != nil || !got.Rerun {
			t.Fatalf("after drain outcome = %+v err = %v, want the re-run the saturated pass deferred", got, err)
		}
		if reruns, _, _ := fake.snap(); len(reruns) != 1 {
			t.Fatalf("reruns = %v, want one after the queue drained", reruns)
		}
	})
}

// A required check GitHub concluded `cancelled` or `stale` on an approved,
// otherwise-ready PR is re-run once per head; a failed run never is
// (hivecommons/forager#145 sat hours on a cancelled Accessibility gate).
func TestRerunCancelledCheckHead(t *testing.T) {
	head := func(runs ...sharedCIRerunRun) []*sharedCIRerunPR {
		return []*sharedCIRerunPR{{Number: 1, SHA: "aaaaaaaaaa", Runs: runs}}
	}
	cancelledRun := sharedCIRerunRun{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "cancelled"}

	t.Run("a cancelled required check is re-run once per head", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, head(cancelledRun))
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		got, err := c.RerunCancelledCheckHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if !got.Rerun || got.Skipped != "" {
			t.Fatalf("outcome = %+v, want a re-run", got)
		}
		fake.mu.Lock()
		full := append([]int64(nil), fake.fullReruns...)
		fake.mu.Unlock()
		if len(full) != 1 || full[0] != 21 {
			t.Fatalf("workflow re-runs = %v, want exactly [21]", full)
		}
		// A second pass on the same head spends no second API call.
		got, err = c.RerunCancelledCheckHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("second rerun: %v", err)
		}
		if got.Rerun || got.Skipped != "already-rerun" {
			t.Fatalf("second outcome = %+v, want skipped already-rerun", got)
		}
		fake.mu.Lock()
		after := len(fake.fullReruns)
		fake.mu.Unlock()
		if after != 1 {
			t.Fatalf("workflow re-runs = %d, want the head bounded to one", after)
		}
	})

	t.Run("a stale required check is re-run too", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, head(sharedCIRerunRun{ID: 22, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "stale"}))
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		got, err := c.RerunCancelledCheckHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if !got.Rerun {
			t.Fatalf("outcome = %+v, want the stale run re-run", got)
		}
		// A stale run has no failed job to re-run: the whole workflow is
		// re-run, like a cancelled one.
		if reruns, _, _ := fake.snap(); len(reruns) != 0 {
			t.Fatalf("rerun-failed-jobs calls = %v, want none for a stale run", reruns)
		}
		fake.mu.Lock()
		full := append([]int64(nil), fake.fullReruns...)
		fake.mu.Unlock()
		if len(full) != 1 || full[0] != 22 {
			t.Fatalf("workflow re-runs = %v, want exactly [22]", full)
		}
	})

	t.Run("a failed required check is never re-run", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		srv, fake := newSharedCIRerunFake(t, nil, head(cancelledRun, failedRun(23, 2)))
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		c.gitTransportCheck = func(context.Context, string, string, *gh.WorkflowRun) bool { return false }
		got, err := c.RerunCancelledCheckHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if got.Rerun || got.Skipped != "not-shutdown" {
			t.Fatalf("outcome = %+v, want skipped not-shutdown (a failure needs a fixer)", got)
		}
		fake.mu.Lock()
		full, jobs := len(fake.fullReruns), len(fake.reruns)
		fake.mu.Unlock()
		if full != 0 || jobs != 0 {
			t.Fatalf("workflow re-runs = %d, failed-jobs re-runs = %d, want none", full, jobs)
		}
	})

	// A genuine failure is not masked by a sibling run still settling: the
	// eligibility check runs before the in-flight wait, so the head answers
	// not-shutdown (the author's to fix) instead of Waiting, which the stage
	// engine would record as a re-run it never took (#25815's second review).
	t.Run("a genuine failure with a sibling run in flight is not waiting", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		inFlight := sharedCIRerunRun{ID: 24, WorkflowID: 2, RunNumber: 1, Attempt: 1, Status: "in_progress", Conclusion: ""}
		srv, fake := newSharedCIRerunFake(t, nil, head(failedRun(23, 1), inFlight))
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		c.gitTransportCheck = func(context.Context, string, string, *gh.WorkflowRun) bool { return false }
		got, err := c.RerunCancelledCheckHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if got.Rerun || got.Waiting || got.Skipped != "not-shutdown" {
			t.Fatalf("outcome = %+v, want skipped not-shutdown, never waiting over a real failure", got)
		}
		fake.mu.Lock()
		full, jobs := len(fake.fullReruns), len(fake.reruns)
		fake.mu.Unlock()
		if full != 0 || jobs != 0 {
			t.Fatalf("workflow re-runs = %d, failed-jobs re-runs = %d, want none", full, jobs)
		}
	})

	// `stale` belongs to the cancelled-required-check cause alone: the
	// runner-shutdown path keeps its pre-existing cancelled-only reading, so
	// a stale-only head there is backed by no re-runnable run and the nudge
	// proceeds as it always did (#25815's second review, the scope finding).
	t.Run("a stale-only head is not red for the runner-shutdown cause", func(t *testing.T) {
		resetCIShutdownRerunLedgerForTest()
		staleOnly := head(sharedCIRerunRun{ID: 22, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "stale"})
		srv, fake := newSharedCIRerunFake(t, nil, staleOnly)
		c := newTestClient(t, srv, "org", []string{"org/repo"})
		c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
		got, err := c.RerunShutDownCIHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("rerun: %v", err)
		}
		if got.Rerun || got.Waiting || got.Skipped != "no-failed-runs" {
			t.Fatalf("outcome = %+v, want skipped no-failed-runs (the shutdown path never counted stale)", got)
		}
		fake.mu.Lock()
		full, jobs := len(fake.fullReruns), len(fake.reruns)
		fake.mu.Unlock()
		if full != 0 || jobs != 0 {
			t.Fatalf("workflow re-runs = %d, failed-jobs re-runs = %d, want none", full, jobs)
		}
		// The cancelled-check cause still counts the same run: a fresh
		// ledger (the shutdown pass spent nothing) re-runs it once.
		resetCIShutdownRerunLedgerForTest()
		got, err = c.RerunCancelledCheckHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor")
		if err != nil {
			t.Fatalf("cancelled-check rerun: %v", err)
		}
		if !got.Rerun {
			t.Fatalf("outcome = %+v, want the stale run re-run for the cancelled-check cause", got)
		}
	})
}
