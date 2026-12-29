package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#27912: the stage record can still hold an older head than
// the one a worker reported blocked. The lost-delivery requeue asks about that
// older head, and the report on the live head must survive the question.
func TestStaleHeadRequeueKeepsTheBlockedReport(t *testing.T) {
	hub, srv, store := reworkHub(t)
	hub.prOpenFn = func(string, int) (bool, bool) { return true, true }
	fixPRStates(hub, nil)
	got := captureFixDispatch(hub)
	srv.deps.Scheduler = metricsSchedulerStub{actionable: &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{
		{Repo: "org/r", Number: 1, Author: "alice", HeadSHA: "abc123", CIStatus: "failure"},
	}}}}
	key := stagelabels.Key("org/r", 1)
	store.Observe(key, stagelabels.ReturnedToContributor, "check-failing:coverage")
	store.NoteAuthor(key, "alice")
	store.MarkNudged(key, "old000", 1, true, time.Now().Add(-time.Hour))
	blocked := clankerLaneNoWork{HeadSHA: "abc123", Outcome: clankerLaneOutcomeBlocked, Reason: "the base branch fails the same test", Holder: "alice"}
	if !srv.clankerLaneClaims().recordNoWork("org/r", 1, blocked) {
		t.Fatal("setup: record refused")
	}

	if n := hub.requeueLostRework("", hub.fixQueue()); n != 1 {
		t.Fatalf("setup: requeued = %d, want the older head requeued", n)
	}
	fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	hub.Nudge(context.Background(), fixNudge("r", 1, "coverage"))
	if len(*got) != 0 {
		t.Fatalf("dispatches = %d, want none on a head a worker reported blocked", len(*got))
	}
}
