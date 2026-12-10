package fixqueue

import (
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/cipressure"
)

// While acme/widget is saturated in enforce mode, boundary dispatch hands
// out fixes by closeness to merge, parks the rest, lets the age boost admit
// a parked fix, and releases every parked fix once the level drops.
func TestSaturatedDispatchOrdersByClosenessAndParksRest(t *testing.T) {
	c := newClock()
	gate := &cipressure.Gate{}
	gate.SetAgeBoost(time.Hour)
	s := New(Options{Now: c.now, Pressure: gate})
	gate.SetLevel("acme/widget", cipressure.LevelSaturated, true)

	oldest := red(1, 9*time.Hour, c) // rest tier: parked
	fixMain := red(2, 3*time.Hour, c)
	fixMain.Closeness = cipressure.Closeness{FixMain: true}
	front := red(3, 2*time.Hour, c)
	front.Closeness = cipressure.Closeness{QueueFront: true}
	approved := red(4, time.Hour, c)
	approved.Closeness = cipressure.Closeness{Approved: true, RedChecks: 1}
	carried := red(5, 8*time.Hour, c)
	carried.Closeness = cipressure.Closeness{Approved: true, RedChecks: 1, Carried: true}
	for _, it := range []Item{oldest, fixMain, front, approved, carried} {
		s.Enqueue("alice", it)
	}

	if got := s.Status("alice", Capacity{Max: 1}).Parked; !reflect.DeepEqual(got, []string{"acme/widget#1", "acme/widget#5"}) {
		t.Fatalf("parked = %v", got)
	}
	cap := Capacity{Max: 1}
	var order []int
	for i := 0; i < 3; i++ {
		d := s.DispatchAtBoundary("alice", cap)
		if d == nil {
			t.Fatalf("dispatch %d: nil", i)
		}
		order = append(order, keys(d.Items)...)
		s.CompleteDispatch("alice", d.ID)
	}
	if !eq(order, []int{4, 3, 2}) {
		t.Fatalf("saturated order = %v, want approved-one-red, queue-front, fix-main", order)
	}
	if d := s.DispatchAtBoundary("alice", cap); d != nil {
		t.Fatalf("rest-tier fix dispatched while saturated: %v", keys(d.Items))
	}
	if got := s.Next("alice", cap, true); got != nil {
		t.Fatalf("Next must agree that everything is parked, got %v", keys(got))
	}
	if !s.Pending("alice") {
		t.Fatal("parked fixes must stay queued, not be dropped")
	}

	// Age boost: three hours of waiting lifts the rest tier to the top.
	c.advance(3 * time.Hour)
	d := s.DispatchAtBoundary("alice", cap)
	if d == nil || !eq(keys(d.Items), []int{1}) {
		t.Fatalf("age-boosted dispatch = %v, want #1 (queue order breaks the tie with #5)", d)
	}
	s.CompleteDispatch("alice", d.ID)

	// Level drops: the carried PR is released.
	gate.SetLevel("acme/widget", cipressure.LevelNormal, true)
	d = s.DispatchAtBoundary("alice", cap)
	if d == nil || !eq(keys(d.Items), []int{5}) {
		t.Fatalf("after the level dropped dispatch = %v, want #5", d)
	}
}

// Parked items are released when the level drops before any boost: the
// normal oldest-first order returns.
func TestParkedFixesReleasedWhenLevelDrops(t *testing.T) {
	c := newClock()
	gate := &cipressure.Gate{}
	s := New(Options{Now: c.now, Pressure: gate})
	gate.SetLevel("acme/widget", cipressure.LevelSaturated, true)
	s.Enqueue("bob", red(1, 2*time.Hour, c))
	s.Enqueue("bob", red(2, time.Hour, c))
	if d := s.Dispatch("bob", Capacity{Parallel: true, Max: 3}); d != nil {
		t.Fatalf("dispatched while saturated: %v", keys(d.Items))
	}
	gate.SetLevel("acme/widget", cipressure.LevelSaturated, false) // observe mode gates nothing
	d := s.Dispatch("bob", Capacity{Parallel: true, Max: 3})
	if d == nil || !eq(keys(d.Items), []int{1}) {
		t.Fatalf("released dispatch = %v, want oldest #1", d)
	}
	if got := s.Status("bob", Capacity{}).Parked; got != nil {
		t.Fatalf("parked after release = %v", got)
	}
}

// Another repo's saturation leaves this repo's fixes in queue order ahead of
// admitted pressured fixes.
func TestUnsaturatedRepoKeepsQueueOrder(t *testing.T) {
	c := newClock()
	gate := &cipressure.Gate{}
	s := New(Options{Now: c.now, Pressure: gate})
	gate.SetLevel("acme/busy", cipressure.LevelSaturated, true)
	hot := Item{Repo: "acme/busy", Number: 7, OpenedAt: c.at.Add(-5 * time.Hour), Closeness: cipressure.Closeness{QueueFront: true}}
	s.Enqueue("carol", hot)
	s.Enqueue("carol", red(8, time.Hour, c))
	d := s.DispatchAtBoundary("carol", Capacity{Max: 1})
	if d == nil || !eq(keys(d.Items), []int{8}) {
		t.Fatalf("dispatch = %v, want the unsaturated repo's #8", d)
	}
}

// A parked fix sharing the admitted head's cause is not coalesced into the
// head's task: it stays queued (and parked) in both Next and the dispatch.
func TestParkedFixNotCoalescedIntoAdmittedHead(t *testing.T) {
	c := newClock()
	gate := &cipressure.Gate{}
	gate.SetAgeBoost(time.Hour)
	s := New(Options{Now: c.now, Pressure: gate})
	gate.SetLevel("acme/widget", cipressure.LevelSaturated, true)

	cause := Cause{Check: "lint", Signature: "x"}
	approved := red(1, time.Hour, c)
	approved.Cause = cause
	approved.Closeness = cipressure.Closeness{Approved: true, RedChecks: 1}
	parked := red(2, 2*time.Hour, c) // rest tier, same cause
	parked.Cause = cause
	other := Item{Repo: "acme/calm", Number: 3, HeadSHA: "h", OpenedAt: c.at.Add(-3 * time.Hour), Cause: cause}
	for _, it := range []Item{approved, parked, other} {
		s.Enqueue("dana", it)
	}

	cap := Capacity{Max: 1}
	if got := s.Next("dana", cap, true); !eq(keys(got), []int{3, 1}) {
		t.Fatalf("Next = %v, want unsaturated #3 coalescing admitted #1 only", keys(got))
	}
	d := s.DispatchAtBoundary("dana", cap)
	if d == nil || !eq(keys(d.Items), []int{1, 3}) && !eq(keys(d.Items), []int{3, 1}) {
		t.Fatalf("dispatch = %v, want #1 and #3 without parked #2", d)
	}
	if got := s.Status("dana", cap).Parked; !reflect.DeepEqual(got, []string{"acme/widget#2"}) {
		t.Fatalf("parked = %v, want acme/widget#2 still queued", got)
	}
}

// Enqueue fills the item's closeness from the installed lookup, so a
// producer that only knows repo and number still ranks by the published
// facts (#22651). Without a lookup the caller's value stays.
func TestEnqueueFillsClosenessFromLookup(t *testing.T) {
	c := newClock()
	gate := &cipressure.Gate{}
	gate.SetLevel("acme/widget", cipressure.LevelSaturated, true)
	s := New(Options{Now: c.now, Pressure: gate, Closeness: func(repo string, number int) cipressure.Closeness {
		if repo == "acme/widget" && number == 5 {
			return cipressure.Closeness{QueueFront: true}
		}
		return cipressure.Closeness{}
	}})
	rest := red(1, 2*time.Hour, c)
	front := red(5, time.Hour, c)
	s.Enqueue("alice", rest)
	s.Enqueue("alice", front)
	if got := s.Status("alice", Capacity{Max: 1}).Parked; !reflect.DeepEqual(got, []string{"acme/widget#1"}) {
		t.Fatalf("parked = %v, want the lookup's rest-tier item only", got)
	}
	d := s.DispatchAtBoundary("alice", Capacity{Max: 1})
	if d == nil || !reflect.DeepEqual(keys(d.Items), []int{5}) {
		t.Fatalf("dispatch = %+v, want the queue-front item", d)
	}

	explicit := New(Options{Now: c.now, Pressure: gate})
	explicit.Enqueue("alice", Item{Repo: "acme/widget", Number: 6, Closeness: cipressure.Closeness{FixMain: true}})
	if got := explicit.Status("alice", Capacity{Max: 1}).Parked; len(got) != 0 {
		t.Fatalf("parked = %v, want none: no lookup means the caller's closeness stands", got)
	}
}
