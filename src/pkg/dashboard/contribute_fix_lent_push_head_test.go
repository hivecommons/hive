package dashboard

import (
	"context"
	"errors"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The PR was queued at head "abc" and moved to "def" before it was handed
// out. Observed 2026-12-28 on hivecommons/hive#27778 (hive v6): the relay was
// told the old head, so its push command counted v6's own workflow changes as
// the worker's and refused the push. The hive saved the refusal for the old
// head and lent the same PR again one second later.
func TestFixLentPushUsesTheHeadAtHandOut(t *testing.T) {
	// The cached PR facts can know the new head, or still hold the old one.
	for _, cached := range []string{"def", "abc"} {
		lp := newLentPushHub(t, config.FixLentPushAlways)
		lp.seedFacts(fixPushFactsEntry{author: "alice", headRepo: "org/r", headRef: "feat", headSHA: cached})
		lp.enqueue()
		lp.hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) {
			return &gh.PullRequest{Head: &gh.PullRequestBranch{SHA: gh.Ptr("def")}}, nil
		}
		msg := lp.hub.selectFixTask(lp.reader)
		if msg == nil || len(msg.FixPRs) != 1 || !msg.FixPRs[0].LentPush {
			t.Fatalf("setup: ready = %+v, want the lent fix", msg)
		}
		if got := msg.FixPRs[0].HeadSHA; got != "def" {
			t.Errorf("facts at %s: lent head = %q, want the PR's head at hand-out, def", cached, got)
		}
		resumed := WSFixPR{Repo: "org/r", Number: 7, HeadSHA: "abc"}
		lp.hub.fillLentFixPR(msg.TaskID, &resumed)
		if resumed.HeadSHA != "def" {
			t.Errorf("facts at %s: head after a reconnect = %q, want def", cached, resumed.HeadSHA)
		}

		lp.hub.deliverFixPushKey(lp.reader, msg.TaskID)
		lp.hub.failFixTask(lp.reader, WSMessage{Type: "task_failed", TaskID: msg.TaskID, Reason: fixPushRefusal,
			LentPushResult: fixLentPushRefused, LentPushDetail: "workflow-files"})
		if rec, _ := lp.store.Get(stagelabels.Key("org/r", 7)); rec.LentPushRefusedHead != "def" {
			t.Errorf("facts at %s: refused head = %q, want def", cached, rec.LentPushRefusedHead)
		}
		if got := lp.hub.fixLentPushRefusal(lp.reader, "org/r", 7, time.Now()); got != "refused-at-head" {
			t.Errorf("facts at %s: refusal after a refused push = %q, want refused-at-head", cached, got)
		}
	}
}

// When GitHub cannot be read the task still goes out, with the queued head.
func TestFixLentPushKeepsTheQueuedHeadWhenTheReadFails(t *testing.T) {
	lp := newLentPushHub(t, config.FixLentPushAlways)
	// A title and a URL, so that only the lent hand-out reads the PR.
	lp.hub.fixQueue().Enqueue("", fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc", Title: "fix: thing",
		URL: "https://github.com/org/r/pull/7", OpenedAt: time.Now().Add(-time.Hour)})
	lp.hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) {
		return nil, errors.New("502 Bad Gateway")
	}
	msg := lp.hub.selectFixTask(lp.reader)
	if msg == nil || len(msg.FixPRs) != 1 || !msg.FixPRs[0].LentPush || msg.FixPRs[0].HeadSHA != "abc" {
		t.Fatalf("ready = %+v, want the lent fix at the queued head abc", msg)
	}
}
