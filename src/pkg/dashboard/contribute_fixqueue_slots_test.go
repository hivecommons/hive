package dashboard

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#25905: fix-queue slots are counted per relay connection.
// One contributor runs many relays against the global queue; a fix held by one
// relay must not refuse every other relay with fix_pr_in_flight.

func enqueueFixSlotTestItem(hub *ContributeWSHub, n int) {
	now := time.Now()
	hub.fixQueue().Enqueue("", fixqueue.Item{
		Repo: "org/r", Number: n, HeadSHA: fmt.Sprintf("head-%d", n),
		Title: "fix", URL: fmt.Sprintf("https://x/org/r/%d", n),
		OpenedAt: now.Add(-time.Duration(n) * time.Minute),
		Cause:    fixqueue.Cause{Check: "build", Signature: fmt.Sprintf("unit-%d", n)},
		Author:   "alice",
	})
}

func TestFixQueueTwoRelaysHoldTwoFixesConcurrently(t *testing.T) {
	hub, _ := covK2Hub(t)
	captureFixDispatch(hub)
	now := time.Now()
	// Same contributor, two relay connections, each able to run one fix.
	a := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now)
	b := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now.Add(time.Second))
	for n := 1; n <= 3; n++ {
		enqueueFixSlotTestItem(hub, n)
	}

	first := hub.dispatchFixes([]*ContributorConnection{a}, false)
	second := hub.dispatchFixes([]*ContributorConnection{b}, false)
	if first == nil || second == nil {
		t.Fatalf("both relays should be offered a fix: first=%v second=%v", first, second)
	}
	if first.Number == second.Number {
		t.Fatalf("relays got the same PR #%d", first.Number)
	}
	if got := len(hub.fixQueue().InFlight("")); got != 2 {
		t.Fatalf("in-flight dispatches = %d, want 2", got)
	}

	// Both are at their own limit now: a queued fix still refuses new work
	// on each connection that holds one.
	for name, c := range map[string]*ContributorConnection{"a": a, "b": b} {
		msg := hub.selectFixTask(c)
		if msg == nil || msg.Type != "task_unavailable" || msg.Reason != taskUnavailableFixInFlight {
			t.Fatalf("relay %s at its own limit: got %+v, want task_unavailable/%s", name, msg, taskUnavailableFixInFlight)
		}
	}
}

func TestFixQueueOneHeldFixDoesNotStarveOtherRelays(t *testing.T) {
	hub, _ := covK2Hub(t)
	captureFixDispatch(hub)
	now := time.Now()
	const relays = 4
	conns := make([]*ContributorConnection, 0, relays)
	for i := 0; i < relays; i++ {
		conns = append(conns, fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now.Add(time.Duration(i)*time.Second)))
	}
	for n := 1; n <= relays; n++ {
		enqueueFixSlotTestItem(hub, n)
	}

	holder := conns[0]
	held := hub.dispatchFixes([]*ContributorConnection{holder}, false)
	if held == nil {
		t.Fatal("the first relay should take a fix")
	}
	taken := map[int]bool{held.Number: true}
	for i, c := range conns[1:] {
		msg := hub.selectFixTask(c)
		if msg == nil {
			t.Fatalf("relay %d starved while another relay held one fix", i+1)
		}
		if msg.Type == "task_unavailable" || msg.Kind != taskKindFixPR {
			t.Fatalf("relay %d refused: %+v", i+1, msg)
		}
		if taken[msg.Number] {
			t.Fatalf("relay %d got PR #%d already taken", i+1, msg.Number)
		}
		taken[msg.Number] = true
	}
	if len(taken) != relays {
		t.Fatalf("distinct fixes handed out = %d, want %d", len(taken), relays)
	}
}

// The held count a dispatch pass books against is derived from the
// connection's fixTasks, which the send records only at the end of the pass.
// Concurrent dispatch passes aimed at one relay must serialize on
// fixDispatchMu, or several of them can each read an empty slot set and book
// several fix tasks for one capacity-1 relay (hivecommons/hive#25905).
func TestFixQueueConcurrentDispatchesRespectOneSlot(t *testing.T) {
	hub, _ := covK2Hub(t)
	now := time.Now()
	c := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), now)
	const racers = 8
	for n := 1; n <= racers; n++ {
		enqueueFixSlotTestItem(hub, n)
	}
	var wg sync.WaitGroup
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hub.dispatchFixes([]*ContributorConnection{c}, false)
		}()
	}
	wg.Wait()
	c.mu.Lock()
	held := len(c.fixTasks)
	c.mu.Unlock()
	if held != 1 {
		t.Fatalf("concurrent dispatches booked %d fix tasks on one capacity-1 relay, want exactly 1", held)
	}
	if got := hub.fixQueue().HeldBy("alice"); got != 1 {
		t.Fatalf("contributor in-flight = %d, want exactly 1", got)
	}
}
