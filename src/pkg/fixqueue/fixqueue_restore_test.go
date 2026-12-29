package fixqueue

import (
	"testing"
	"time"
)

// A new scheduler books a dispatch of an earlier one again: under its own ID,
// with a fresh lease, and without a queued copy that a second relay could take.
func TestRestoreBooksAnEarlierDispatch(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("", red(1, time.Hour, c))
	s.Enqueue("", red(2, time.Hour, c))
	at := c.at.Add(-14 * time.Minute)
	d := Dispatch{ID: "fix-old-33", Holder: "Alice", Mode: ModePreempt, At: at, Items: []Item{red(1, time.Hour, c)}}
	if !s.Restore(d, "relay-1", DefaultLeaseTTL) {
		t.Fatal("the dispatch was not restored")
	}
	if got := keys(s.Queued("")); !eq(got, []int{2}) {
		t.Fatalf("queued = %v, want only PR 2", got)
	}
	in := s.InFlight("alice")
	if len(in) != 1 || in[0].ID != d.ID || !in[0].At.Equal(at) || !eq(keys(in[0].Items), []int{1}) {
		t.Fatalf("in flight = %+v, want the restored dispatch", in)
	}
	if l := in[0].Lease; l == nil || l.RelayID != "relay-1" || !l.ExpiresAt.Equal(c.at.Add(DefaultLeaseTTL)) {
		t.Fatalf("lease = %+v, want a fresh one for relay-1", l)
	}
	if got := s.Dispatch("alice", Capacity{}); got != nil {
		t.Fatalf("a second preemption was dispatched beside the restored one: %+v", got)
	}
	if !s.CompleteDispatch("alice", d.ID) || len(s.InFlight("alice")) != 0 {
		t.Fatal("the restored dispatch could not be completed")
	}
}

func TestRestoreRefusesWhatItCannotBook(t *testing.T) {
	c := newClock()
	s := newSched(c)
	pr1, pr2 := []Item{red(1, time.Hour, c)}, []Item{red(2, time.Hour, c)}
	if !s.Restore(Dispatch{ID: "fix-old-1", Holder: "alice", Mode: ModeSpawn, Items: pr1}, "relay-1", DefaultLeaseTTL) {
		t.Fatal("setup: the first dispatch was not restored")
	}
	for name, d := range map[string]Dispatch{
		"no ID":                  {Holder: "bob", Items: pr2},
		"no holder":              {ID: "fix-old-2", Holder: " ", Items: pr2},
		"no items":               {ID: "fix-old-2", Holder: "bob"},
		"already in flight":      {ID: "fix-old-1", Holder: "alice", Items: pr2},
		"PR of another dispatch": {ID: "fix-old-2", Holder: "bob", Items: pr1},
	} {
		if s.Restore(d, "relay-2", DefaultLeaseTTL) {
			t.Errorf("%s: the dispatch was restored", name)
		}
	}
	if in := s.InFlight(""); len(in) != 1 || in[0].Lease.RelayID != "relay-1" {
		t.Fatalf("in flight = %+v, want the first dispatch unchanged", in)
	}
}
