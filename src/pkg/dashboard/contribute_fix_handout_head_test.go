package dashboard

import (
	"context"
	"errors"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// The PR was queued at head "abc123". Observed 2026-12-29 on
// hivecommons/hive#27877 (hive v6): a fix task went back to the queue after
// 35 minutes and was handed out at its old head, 59 seconds after the PR had
// moved. The relay counted the move as its own push, and the worker's
// "blocked" report did not hold the head.
func readyForQueuedFix(t *testing.T, read func() (*gh.PullRequest, error)) *WSMessage {
	t.Helper()
	hub, _, _ := reworkHub(t)
	fixPRStates(hub, nil)
	hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) { return read() }
	// A title and a URL, so that nothing else has a reason to read the PR.
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 1903, HeadSHA: "abc123", Title: "fix: thing",
		URL: "https://github.com/org/r/pull/1903", Cause: fixqueue.Cause{Signature: "fork-workflow-update"}})
	return hub.selectFixTask(fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now()))
}

func TestFixUsesTheHeadAtHandOut(t *testing.T) {
	msg := readyForQueuedFix(t, func() (*gh.PullRequest, error) {
		return &gh.PullRequest{Head: &gh.PullRequestBranch{SHA: gh.Ptr("def456")}}, nil
	})
	if msg == nil || len(msg.FixPRs) != 1 {
		t.Fatalf("setup: ready = %+v, want the queued fix", msg)
	}
	if got := msg.FixPRs[0].HeadSHA; got != "def456" {
		t.Errorf("handed-out head = %q, want the PR's head at hand-out, def456", got)
	}
}

// When GitHub cannot be read the task still goes out, with the queued head.
func TestFixKeepsTheQueuedHeadWhenTheReadFails(t *testing.T) {
	msg := readyForQueuedFix(t, func() (*gh.PullRequest, error) { return nil, errors.New("502 Bad Gateway") })
	if msg == nil || len(msg.FixPRs) != 1 || msg.FixPRs[0].HeadSHA != "abc123" {
		t.Fatalf("ready = %+v, want the fix at the queued head abc123", msg)
	}
}
