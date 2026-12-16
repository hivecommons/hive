package dashboard

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// hivecommons/hive#24607: a fix dispatched to a contributor relay had no
// bounded lease. A relay that went offline or turned to another hive kept
// the fix booked in flight, and nothing released it until that same relay
// asked for its next task.

type leaseClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *leaseClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *leaseClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

type leaseDispatch struct {
	conn *ContributorConnection
	msg  WSMessage
}

// leasedFix dispatches org/r#7 to a fresh relay of alice's and returns the
// hub, the relay, the scheduler clock and the dispatch capture.
func leasedFix(t *testing.T) (*ContributeWSHub, *ContributorConnection, *leaseClock, *[]leaseDispatch) {
	t.Helper()
	hub, _ := covK2Hub(t)
	clk := &leaseClock{at: time.Now()}
	hub.fixSched = fixqueue.New(fixqueue.Options{Now: clk.now})
	hub.fixPRStateHook = func(context.Context, string, int) (fixPRState, string, error) {
		return fixPRStateOpen, "", nil
	}
	var got []leaseDispatch
	hub.fixDispatched = func(c *ContributorConnection, m WSMessage) { got = append(got, leaseDispatch{c, m}) }
	a := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now().Add(-2*time.Second))
	hub.fixQueue().Enqueue("alice", fixqueue.Item{Repo: "org/r", Number: 7, HeadSHA: "abc123", Title: "red", URL: "https://x/org/r/pull/7"})
	hub.rememberFixOwner("alice", "org/r#7")
	hub.dispatchFixes("alice", []*ContributorConnection{a}, false)
	if len(got) != 1 || got[0].conn != a {
		t.Fatalf("setup dispatches = %+v, want one to relay A", got)
	}
	inflight := hub.fixQueue().InFlight("alice")
	if len(inflight) != 1 || inflight[0].Lease.Relay != fixLeaseRelay(a) {
		t.Fatalf("setup in flight = %+v, want the dispatch leased to relay A (%s)", inflight, fixLeaseRelay(a))
	}
	return hub, a, clk, &got
}

func stalePong(c *ContributorConnection) {
	c.mu.Lock()
	c.lastPong = time.Now().Add(-24 * time.Hour)
	c.mu.Unlock()
}

func TestFixLeaseRenewedWhileHolderLive(t *testing.T) {
	hub, a, clk, got := leasedFix(t)
	for i := 0; i < 3; i++ {
		clk.advance(fixqueue.DefaultDispatchLeaseTTL - time.Second)
		if n := hub.sweepFixLeases(time.Now()); n != 0 {
			t.Fatalf("sweep %d expired %d leases of a live holder", i, n)
		}
	}
	if st := hub.FixQueueStatus("alice"); st.InFlight != 1 {
		t.Fatalf("status = %+v, want the fix still in flight", st)
	}
	a.mu.Lock()
	held := len(a.fixTasks)
	a.mu.Unlock()
	if held != 1 || len(*got) != 1 {
		t.Fatalf("held=%d dispatches=%d, want the live holder to keep its one fix", held, len(*got))
	}
}

func TestFixLeaseExpiryGoesToAnotherLiveRelayOfSameIdentity(t *testing.T) {
	hub, a, clk, got := leasedFix(t)
	first := (*got)[0].msg.TaskID
	stalePong(a)
	b := fixConn(hub, "alice", fixCaps(capFixPRInterrupt), time.Now())
	if fixLeaseRelay(b) == fixLeaseRelay(a) {
		t.Fatal("setup: both relays share one lease identity")
	}

	clk.advance(fixqueue.DefaultDispatchLeaseTTL)
	if n := hub.sweepFixLeases(time.Now()); n != 1 {
		t.Fatalf("expired = %d, want 1", n)
	}
	if len(*got) != 2 || (*got)[1].conn != b || (*got)[1].msg.Number != 7 || (*got)[1].msg.TaskID == first {
		t.Fatalf("dispatches = %+v, want #7 handed to relay B under a new id", *got)
	}
	a.mu.Lock()
	_, stillHeld := a.fixTasks[first]
	a.mu.Unlock()
	if stillHeld {
		t.Fatal("the expired holder still holds the fix")
	}
	if _, released := hub.FixLeaseRelease("org/r", 7); released {
		t.Fatal("released to the hive lane while another relay of the identity was live")
	}
	if inflight := hub.fixQueue().InFlight("alice"); len(inflight) != 1 || inflight[0].Lease.Relay != fixLeaseRelay(b) {
		t.Fatalf("in flight = %+v, want the fix leased to relay B", inflight)
	}
}

func TestFixLeaseExpiryWithNoLiveRelayReleasesToHiveLane(t *testing.T) {
	hub, a, clk, got := leasedFix(t)
	stalePong(a)

	clk.advance(fixqueue.DefaultDispatchLeaseTTL)
	if n := hub.sweepFixLeases(time.Now()); n != 1 {
		t.Fatalf("expired = %d, want 1", n)
	}
	if len(*got) != 1 {
		t.Fatalf("dispatches = %+v, want no new dispatch", *got)
	}
	r, ok := hub.FixLeaseRelease("org/r", 7)
	if !ok || r.Owner != "alice" || r.Relay != fixLeaseRelay(a) || r.By != fixLeaseReleasedBy ||
		!strings.HasPrefix(r.Reason, fixqueue.ReasonLeaseExpired) || !strings.Contains(r.Reason, fixLeaseHolderStale) {
		t.Fatalf("release = %+v ok=%v, want who and why recorded", r, ok)
	}
	if !hub.LeaseReleased(context.Background(), "Alice", "org/r", 7) {
		t.Fatal("the stage engine is not told the lease was released")
	}
	if hub.LeaseReleased(context.Background(), "mallory", "org/r", 7) {
		t.Fatal("a release reads as another author's")
	}
	if st := hub.FixQueueStatus("alice"); st.InFlight != 0 || st.Queued != 0 {
		t.Fatalf("status = %+v, want the fix out of alice's queue", st)
	}
	if fixOwned(hub, "alice", "org/r#7") {
		t.Fatal("a released fix is still recorded as alice's")
	}

	hub.Resolve(context.Background(), "org", "r", 7)
	if _, ok := hub.FixLeaseRelease("org/r", 7); ok {
		t.Fatal("the release outlived the PR leaving the fix stage")
	}
}

func TestFixLeaseHolderBusyElsewhereIsNotRenewed(t *testing.T) {
	hub, a, clk, _ := leasedFix(t)
	a.mu.Lock()
	a.busyElsewhere = true
	a.mu.Unlock()
	clk.advance(fixqueue.DefaultDispatchLeaseTTL)
	if n := hub.sweepFixLeases(time.Now()); n != 1 {
		t.Fatalf("expired = %d, want the busy-elsewhere holder's lease to run out", n)
	}
	r, ok := hub.FixLeaseRelease("org/r", 7)
	if !ok || !strings.Contains(r.Reason, fixLeaseHolderElsewhere) {
		t.Fatalf("release = %+v ok=%v, want reason %s", r, ok, fixLeaseHolderElsewhere)
	}
}
