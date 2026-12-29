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

// A timed-out or stale optional run is re-run; a head with a real failure is
// not.
func TestRerunUnfinishedOptionalHead(t *testing.T) {
	for conclusion, want := range map[string]bool{"timed_out": true, "stale": true, "cancelled": false, "failure": false} {
		c, _ := boundedRerunFixture(t, sharedCIRerunRun{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: conclusion})
		got, err := c.RerunUnfinishedOptionalHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
		if err != nil || got.Rerun != want {
			t.Fatalf("%s: outcome = %+v, %v, want rerun=%v", conclusion, got, err, want)
		}
	}
}

// A cancelled run whose jobs do not show that it was cut off is touched by no
// bounded re-run, whichever way it was asked for (ci_cut_off_cancel_test.go
// has the run that was cut off). A failed run beside it is still re-run, on
// its own.
func TestBoundedRerunNeverTouchesACancelledRun(t *testing.T) {
	cancelled := sharedCIRerunRun{ID: 21, WorkflowID: 1, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "cancelled"}
	for name, rerun := range map[string]func(*Client) (CIShutdownRerunOutcome, error){
		"no change": func(c *Client) (CIShutdownRerunOutcome, error) {
			return c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
		},
		"unfinished optional": func(c *Client) (CIShutdownRerunOutcome, error) {
			return c.RerunUnfinishedOptionalHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
		},
	} {
		c, fake := boundedRerunFixture(t, cancelled)
		got, err := rerun(c)
		if err != nil || got.Rerun || got.Skipped != CIRerunSkippedCancelled || got.Detail == nil || got.Detail.RunID != 21 {
			t.Fatalf("%s: outcome = %+v, %v, want %s naming run 21", name, got, err, CIRerunSkippedCancelled)
		}
		if reruns, _, _ := fake.snap(); len(reruns) != 0 {
			t.Fatalf("%s: re-run calls = %v, want none", name, reruns)
		}
	}
	c, fake := boundedRerunFixture(t, cancelled, failedRun(22, 2))
	if got, err := c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2); err != nil || !got.Rerun {
		t.Fatalf("failed run beside a cancelled one: %+v, %v, want a re-run", got, err)
	}
	if reruns, _, _ := fake.snap(); len(reruns) != 1 || reruns[0] != 22 {
		t.Fatalf("re-run calls = %v, want the failed run 22 alone", reruns)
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

// ciRerunLevelSixGate is the default write-back policy on a repository at the
// level a CI re-run needs, with no opt-in label anywhere.
func ciRerunLevelSixGate() *writeback.Gate {
	const level = 6
	return writeback.New(writeback.Config{}, writeback.Deps{LevelFor: func(string) int { return level }}, "")
}

// hivecommons/hive#27632: the pull request is a contributor's and nobody put a
// review opt-in label on it. A worker asked for the re-run, so the hive
// re-runs the failed job. A re-run nobody asked for on the same pull request
// is still refused for want of the label.
func TestRerunNoChangeHeadNeedsNoOptInLabel(t *testing.T) {
	c, fake := boundedRerunFixture(t, failedRun(21, 1))
	c.SetWritebackGate(ciRerunLevelSixGate())
	got, err := c.RerunBotPRHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
	if err != nil || got.Rerun || got.Skipped != writeback.ReasonNeedsLabel {
		t.Fatalf("unasked re-run = %+v, %v, want refused as %s", got, err, writeback.ReasonNeedsLabel)
	}
	got, err = c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
	if err != nil || !got.Rerun {
		t.Fatalf("worker-requested re-run = %+v, %v, want a re-run", got, err)
	}
	if reruns, _, _ := fake.snap(); len(reruns) != 1 {
		t.Fatalf("re-run calls = %v, want one", reruns)
	}
}

// A fork's run that waits for a maintainer's approval is not a red run: the
// worker-requested re-run neither restarts nor approves it, alone or beside a
// failed run.
func TestRerunNoChangeHeadNeverStartsARunAwaitingApproval(t *testing.T) {
	awaiting := sharedCIRerunRun{ID: 22, WorkflowID: 2, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "action_required"}
	c, fake := boundedRerunFixture(t, awaiting)
	c.SetWritebackGate(ciRerunLevelSixGate())
	got, err := c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
	if err != nil || got.Rerun || got.Waiting {
		t.Fatalf("only a run awaiting approval: outcome = %+v, %v, want nothing re-run", got, err)
	}
	if reruns, _, _ := fake.snap(); len(reruns) != 0 {
		t.Fatalf("re-run calls = %v, want none", reruns)
	}

	c, fake = boundedRerunFixture(t, failedRun(21, 1), awaiting)
	c.SetWritebackGate(ciRerunLevelSixGate())
	got, err = c.RerunNoChangeHead(context.Background(), "org/repo", 1, "aaaaaaaaaa", "contributor", 2)
	if err != nil || !got.Rerun {
		t.Fatalf("beside a failed run: outcome = %+v, %v, want the failed run re-run", got, err)
	}
	reruns, _, _ := fake.snap()
	if len(reruns) != 1 || reruns[0] != 21 {
		t.Fatalf("re-run calls = %v, want run 21 alone", reruns)
	}
}
