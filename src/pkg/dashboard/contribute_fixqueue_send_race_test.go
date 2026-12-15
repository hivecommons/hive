package dashboard

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#24085: dispatchFixesHeld books a fix-pr dispatch in the
// scheduler before sendFixTask records it on the connection, and the GitHub
// read in between (fixPRMeta, for a requeued item with no title, URL or
// head) took about a second. A `ready` on another lane of the same
// contributor in that gap released the dispatch as orphaned and handed the
// PR out again, while the first send still went out: one PR ran on several
// relay lanes at once. A dispatch still being sent is not orphaned; once it
// is sent, a dropped connection still releases it.
func TestFixDispatchBeingSentIsNotReleasedAsOrphaned(t *testing.T) {
	hub, srv, _ := reworkHub(t)
	srv.deps.Config.Contribute.MaxParallelFixes = 4
	fixPRStates(hub, nil)
	sched := hub.fixQueue()

	var mu sync.Mutex
	var released []string
	var assigned []WSMessage
	sched.SetLogger(func(event, _ string, d fixqueue.Dispatch, _ int) {
		if event == "release" {
			mu.Lock()
			released = append(released, d.ID)
			mu.Unlock()
		}
	})
	hub.fixDispatched = func(_ *ContributorConnection, m WSMessage) {
		mu.Lock()
		assigned = append(assigned, m)
		mu.Unlock()
	}

	// The first PR read (lane A's fixPRMeta) blocks until the test lets it
	// go; every later read answers at once.
	entered, unblock := make(chan struct{}), make(chan struct{})
	var unblockOnce sync.Once
	letGo := func() { unblockOnce.Do(func() { close(unblock) }) }
	t.Cleanup(letGo)
	var reads atomic.Int32
	hub.fixPRReadHook = func(context.Context, string, int) (*gh.PullRequest, error) {
		if reads.Add(1) == 1 {
			close(entered)
			<-unblock
		}
		return &gh.PullRequest{
			Title: gh.Ptr("fix: thing"), HTMLURL: gh.Ptr("https://github.com/org/r/pull/1903"),
			Head: &gh.PullRequestBranch{SHA: gh.Ptr("abc123")},
		}, nil
	}

	lane := func(pong time.Time) *ContributorConnection {
		caps := &ContributorCapabilities{RelayCapabilities: []string{capFixPRInterrupt, capParallelSessions}, MaxParallelFixes: 4}
		return fixConn(hub, "alice", caps, pong)
	}
	now := time.Now()
	laneA, laneB := lane(now), lane(now.Add(-time.Second))
	// Requeued rework carries no title, URL or head, so sendFixTask reads them.
	sched.Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 1903, Cause: fixqueue.Cause{Signature: "fork-workflow-update"}})

	gotA := make(chan *WSMessage, 1)
	go func() { gotA <- hub.selectFixTask(laneA) }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("lane A never read the PR for its fix-pr task")
	}
	inFlight := sched.InFlight("alice")
	if len(inFlight) != 1 {
		t.Fatalf("in flight while lane A sends = %+v, want lane A's dispatch", inFlight)
	}
	id := inFlight[0].ID

	// Lane B asks for work while lane A's dispatch is still being sent.
	if msg := hub.selectFixTask(laneB); msg != nil && msg.Kind == taskKindFixPR {
		t.Fatalf("lane B was handed %s (%+v) while lane A's dispatch %s was still being sent", msg.TaskID, msg.FixPRs, id)
	}
	if got := sched.InFlight("alice"); len(got) != 1 || got[0].ID != id {
		t.Fatalf("in flight after lane B's ready = %+v, want only %s", got, id)
	}
	mu.Lock()
	gotReleased := append([]string(nil), released...)
	mu.Unlock()
	if len(gotReleased) != 0 {
		t.Fatalf("released %v while lane A was still sending %s", gotReleased, id)
	}

	letGo()
	var msgA *WSMessage
	select {
	case msgA = <-gotA:
	case <-time.After(10 * time.Second):
		t.Fatal("lane A's ready never returned")
	}
	if msgA == nil || msgA.TaskID != id || msgA.Kind != taskKindFixPR || len(msgA.FixPRs) != 1 || msgA.FixPRs[0].Number != 1903 {
		t.Fatalf("lane A got %+v, want fix-pr %s for org/r#1903", msgA, id)
	}
	mu.Lock()
	n := len(assigned)
	mu.Unlock()
	if n != 1 {
		t.Fatalf("fix-pr assignments for org/r#1903 = %d, want exactly one", n)
	}

	// Sent, the dispatch is lane A's own: when lane A's socket drops, lane
	// B's next `ready` releases it and takes the PR over.
	hub.mu.Lock()
	delete(hub.connections, laneA.connID)
	hub.mu.Unlock()
	msgB := hub.selectFixTask(laneB)
	if msgB == nil || msgB.Kind != taskKindFixPR || msgB.TaskID == id || len(msgB.FixPRs) != 1 || msgB.FixPRs[0].Number != 1903 {
		t.Fatalf("lane B after lane A dropped got %+v, want a new fix-pr dispatch for org/r#1903", msgB)
	}
	mu.Lock()
	gotReleased = append([]string(nil), released...)
	mu.Unlock()
	if len(gotReleased) != 1 || gotReleased[0] != id {
		t.Fatalf("released = %v, want lane A's orphaned dispatch %s once", gotReleased, id)
	}
}
