package fixqueue

import (
	"testing"
	"time"
)

// hivecommons/hive#25905: slots belong to the asking relay connection, not to
// the queue and not to the contributor. One contributor can run many relays
// against the one global queue; a fix held by one relay must not fill every
// other relay's slots.
func TestDispatchCountsCapacityHeldPerConnection(t *testing.T) {
	now := time.Now()
	s := New(Options{Now: func() time.Time { return now }})
	for n := 1; n <= 3; n++ {
		s.Enqueue("", Item{
			Repo: "org/r", Number: n, HeadSHA: "head", OpenedAt: now.Add(-time.Duration(n) * time.Minute),
			Cause: Cause{Check: "build", Signature: "unit-" + string(rune('a'+n))},
		})
	}

	// Two connections of the same contributor both report they hold nothing:
	// each is offered work while the other's dispatch is in flight.
	none, none2 := 0, 0
	d1 := s.DispatchAtBoundary("", Capacity{Max: 1, Holder: "alice", Held: &none})
	if d1 == nil {
		t.Fatal("first connection holding no fix should be offered work")
	}
	d2 := s.DispatchAtBoundary("", Capacity{Max: 1, Holder: "alice", Held: &none2})
	if d2 == nil {
		t.Fatal("second connection of the same contributor holding no fix should be offered work")
	}
	if len(d1.Items) == 0 || len(d2.Items) == 0 || d1.Items[0].Key() == d2.Items[0].Key() {
		t.Fatalf("connections must receive different fixes: %v / %v", d1.Items, d2.Items)
	}
	if got := s.HeldBy("alice"); got != 2 {
		t.Fatalf("contributor in-flight = %d, want 2", got)
	}

	// A connection that reports it already holds its one slot is refused,
	// even though the queue still has work.
	one := 1
	if d := s.DispatchAtBoundary("", Capacity{Max: 1, Holder: "alice", Held: &one}); d != nil {
		t.Fatalf("connection at its own limit must not dispatch: %+v", d)
	}

	// Without Held the existing contributor-scoped count still applies.
	if d := s.DispatchAtBoundary("", Capacity{Max: 1, Holder: "alice"}); d != nil {
		t.Fatalf("contributor-scoped capacity must still count all of alice's dispatches: %+v", d)
	}
}
