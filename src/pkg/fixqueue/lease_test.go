package fixqueue

import (
	"strings"
	"testing"
	"time"
)

// hivecommons/hive#24607: a dispatched fix had no bounded lease, so a relay
// that went away kept the slot and the PR for as long as the scheduler lived.

func TestClampDispatchLeaseTTL(t *testing.T) {
	for _, tc := range []struct{ in, want time.Duration }{
		{0, DefaultDispatchLeaseTTL},
		{-time.Minute, DefaultDispatchLeaseTTL},
		{time.Second, MinDispatchLeaseTTL},
		{30 * time.Minute, 30 * time.Minute},
		{48 * time.Hour, MaxDispatchLeaseTTL},
	} {
		if got := ClampDispatchLeaseTTL(tc.in); got != tc.want {
			t.Errorf("ClampDispatchLeaseTTL(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
	if MinDispatchLeaseTTL > DefaultDispatchLeaseTTL || DefaultDispatchLeaseTTL > MaxDispatchLeaseTTL {
		t.Fatal("default lease TTL outside its own clamp")
	}
}

func TestDispatchCarriesLeaseAndExpiresBackToQueueHead(t *testing.T) {
	c := newClock()
	s := newSched(c)
	cap := Capacity{Max: 1}
	s.Enqueue("Alice", red(1, 3*time.Hour, c))
	s.Enqueue("Alice", red(2, time.Hour, c))
	d := s.DispatchAtBoundary("alice", cap)
	if d == nil || d.Items[0].Number != 1 {
		t.Fatalf("dispatch = %+v", d)
	}
	if d.Lease.Owner != "alice" || !d.Lease.Expires.Equal(c.at.Add(DefaultDispatchLeaseTTL)) {
		t.Fatalf("lease = %+v, want owner alice expiring after the default TTL", d.Lease)
	}
	if !s.BindLease("alice", d.ID, "alice@conn-1") {
		t.Fatal("bind failed for an in-flight dispatch")
	}

	c.advance(DefaultDispatchLeaseTTL - time.Second)
	if got := s.ExpireLeases(); len(got) != 0 {
		t.Fatalf("lease expired early: %+v", got)
	}
	c.advance(time.Second)
	got := s.ExpireLeases()["alice"]
	if len(got) != 1 || got[0].ID != d.ID || got[0].Lease.Relay != "alice@conn-1" || got[0].Reason != ReasonLeaseExpired {
		t.Fatalf("expired = %+v, want the bound dispatch", got)
	}
	if st := s.Status("alice", cap); st.InFlight != 0 || st.Queued != 2 {
		t.Fatalf("status after expiry = %+v, want the slot freed and both PRs queued", st)
	}
	q := s.Queued("alice")
	if q[0].Number != 1 || q[0].Attempts != 0 || !q[0].NotBefore.IsZero() {
		t.Fatalf("expired item = %+v, want it back at the head with no attempt or backoff", q[0])
	}
}

func TestRenewLeaseOnlyByHolder(t *testing.T) {
	c := newClock()
	s := New(Options{Now: c.now, LeaseTTL: 10 * time.Minute})
	s.Enqueue("alice", red(1, time.Hour, c))
	d := s.DispatchAtBoundary("alice", Capacity{Max: 1})
	s.BindLease("alice", d.ID, "relay-a")

	c.advance(9 * time.Minute)
	if s.RenewLease("alice", d.ID, "relay-b") {
		t.Fatal("a relay that does not hold the lease renewed it")
	}
	if !s.RenewLease("alice", d.ID, "relay-a") {
		t.Fatal("the holder could not renew its lease")
	}
	c.advance(9 * time.Minute)
	if got := s.ExpireLeases(); len(got) != 0 {
		t.Fatalf("a renewed lease expired: %+v", got)
	}
	c.advance(2 * time.Minute)
	if got := s.ExpireLeases(); len(got["alice"]) != 1 {
		t.Fatalf("an unrenewed lease did not expire: %+v", got)
	}
}

func TestSettledDispatchLeavesNoLease(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("alice", red(1, time.Hour, c))
	d := s.DispatchAtBoundary("alice", Capacity{Max: 1})
	if !s.CompleteDispatch("alice", d.ID) {
		t.Fatal("complete failed")
	}
	c.advance(MaxDispatchLeaseTTL)
	if got := s.ExpireLeases(); len(got) != 0 {
		t.Fatalf("a completed dispatch expired later: %+v", got)
	}
	if s.RenewLease("alice", d.ID, "relay-a") {
		t.Fatal("a completed dispatch was renewed")
	}
}

func TestReleaseToHiveRecordsWhoAndWhy(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("alice", red(1, time.Hour, c))
	d := s.DispatchAtBoundary("alice", Capacity{Max: 1})
	s.BindLease("alice", d.ID, "relay-a")
	c.advance(DefaultDispatchLeaseTTL)
	exp := s.ExpireLeases()["alice"][0]

	rels := s.ReleaseToHive("alice", exp, "hive:test", ReasonLeaseExpired+": relay-disconnected")
	if len(rels) != 1 {
		t.Fatalf("releases = %+v", rels)
	}
	r, ok := s.Released("ACME/widget", 1)
	if !ok || r.Owner != "alice" || r.Relay != "relay-a" || r.By != "hive:test" || !strings.HasPrefix(r.Reason, ReasonLeaseExpired) || !r.At.Equal(c.at) {
		t.Fatalf("release = %+v ok=%v", r, ok)
	}
	if s.Pending("alice") {
		t.Fatal("a released fix is still queued for its owner")
	}

	// The same head nudged again keeps the release; a new head clears it.
	s.Enqueue("alice", red(1, time.Hour, c))
	if _, ok := s.Released("acme/widget", 1); !ok {
		t.Fatal("re-enqueueing the released head cleared the release")
	}
	moved := red(1, time.Hour, c)
	moved.HeadSHA = "h2"
	s.Enqueue("alice", moved)
	if _, ok := s.Released("acme/widget", 1); ok {
		t.Fatal("a new head kept the stale release")
	}
}

func TestRedispatchClearsRelease(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("alice", red(1, time.Hour, c))
	d := s.DispatchAtBoundary("alice", Capacity{Max: 1})
	c.advance(DefaultDispatchLeaseTTL)
	s.ReleaseToHive("alice", s.ExpireLeases()["alice"][0], "hive:test", ReasonLeaseExpired)
	if _, ok := s.Released("acme/widget", 1); !ok {
		t.Fatal("setup: no release")
	}
	s.Enqueue("alice", red(1, time.Hour, c))
	if again := s.DispatchAtBoundary("alice", Capacity{Max: 1}); again == nil || again.ID == d.ID {
		t.Fatalf("redispatch = %+v", again)
	}
	if _, ok := s.Released("acme/widget", 1); ok {
		t.Fatal("a fix back with a relay still reads as released to the hive")
	}
	s.ForgetRelease("acme/widget", 1)
}
