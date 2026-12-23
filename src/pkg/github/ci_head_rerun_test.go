package github

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

func boundedRerunFixture(t *testing.T, runs ...sharedCIRerunRun) (*Client, *sharedCIRerunFake) {
	t.Helper()
	resetCIShutdownRerunLedgerForTest()
	resetCIHeadRerunMemosForTest()
	srv, fake := newSharedCIRerunFake(t, nil, []*sharedCIRerunPR{{Number: 1, SHA: "aaaaaaaaaa", Runs: runs}})
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	c.SetWritebackGate(writeback.New(ciShutdownRerunAllowingGate(), writeback.Deps{}, ""))
	return c, fake
}

// A head a worker found nothing to change on has its failed run re-run, and
// the head waits while the listing still shows the finished attempt.
func TestRerunNoChangeHeadRerunsAFailedRunOnce(t *testing.T) {
	c, fake := boundedRerunFixture(t, failedRun(21, 1))
	got, err := c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
	if err != nil || !got.Rerun {
		t.Fatalf("outcome = %+v, %v, want a re-run", got, err)
	}
	got, err = c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
	if err != nil || !got.Waiting {
		t.Fatalf("second pass = %+v, %v, want waiting", got, err)
	}
	if reruns, _, _ := fake.snap(); len(reruns) != 1 {
		t.Fatalf("re-run calls = %v, want one", reruns)
	}
}

// The budget is GitHub's run attempt, so it survives a hive restart.
func TestRerunHeadBoundedByRunAttempt(t *testing.T) {
	const maxPerHead = 2
	for _, tc := range []struct {
		attempt int
		rerun   bool
	}{{1, true}, {2, true}, {3, false}} {
		run := failedRun(21, 1)
		run.Attempt = tc.attempt
		c, fake := boundedRerunFixture(t, run)
		got, err := c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", maxPerHead)
		if err != nil || got.Rerun != tc.rerun {
			t.Fatalf("attempt %d: outcome = %+v, %v, want rerun=%v", tc.attempt, got, err, tc.rerun)
		}
		reruns, _, _ := fake.snap()
		if !tc.rerun && (got.Skipped != CIRerunSkippedExhausted || len(reruns) != 0 || got.Detail == nil || got.Detail.RunID != 21) {
			t.Fatalf("attempt %d: outcome = %+v, calls %v, want exhausted naming run 21", tc.attempt, got, reruns)
		}
	}
}

// An unfinished optional run is re-run; a head with a real failure is not.
func TestRerunUnfinishedOptionalHead(t *testing.T) {
	for conclusion, want := range map[string]bool{"cancelled": true, "timed_out": true, "failure": false} {
		c, _ := boundedRerunFixture(t, sharedCIRerunRun{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: conclusion})
		got, err := c.RerunUnfinishedOptionalHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
		if err != nil || got.Rerun != want {
			t.Fatalf("%s: outcome = %+v, %v, want rerun=%v", conclusion, got, err, want)
		}
	}
}

// Off, and a skip remembered: neither lists runs again.
func TestRerunHeadBoundedOffAndRemembered(t *testing.T) {
	c, fake := boundedRerunFixture(t, failedRun(21, 1))
	if got, _ := c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 0); got.Rerun || got.Skipped == "" {
		t.Fatalf("max 0 = %+v, want skipped", got)
	}
	c.markSharedCIRerunForbidden("org/repo")
	got, err := c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
	if err != nil || got.Skipped != CIRerunSkippedForbidden {
		t.Fatalf("refused repo = %+v, %v, want %s", got, err, CIRerunSkippedForbidden)
	}
	c.sharedCIRerunMu.Lock()
	c.sharedCIRerunForbidden["org/repo"] = time.Now().Add(-2 * sharedCIRerunForbiddenTTL)
	c.sharedCIRerunMu.Unlock()
	if got, _ = c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2); got.Skipped != CIRerunSkippedForbidden {
		t.Fatalf("within the recheck interval = %+v, want the remembered refusal", got)
	}
	if reruns, _, _ := fake.snap(); len(reruns) != 0 {
		t.Fatalf("re-run calls = %v, want none", reruns)
	}
}

func TestNoChangeReportedAt(t *testing.T) {
	t.Cleanup(func() { PublishNoChangeHeads(nil) })
	PublishNoChangeHeads(map[string]string{"Org/Repo#7": "abc"})
	if !NoChangeReportedAt("org/repo", 7, "ABC") {
		t.Fatal("the reported head is not found")
	}
	if NoChangeReportedAt("org/repo", 7, "def") || NoChangeReportedAt("org/repo", 8, "abc") || NoChangeReportedAt("org/repo", 8, "") {
		t.Fatal("another head or pull request reads as reported")
	}
}
