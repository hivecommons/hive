package fixqueue

import (
	"testing"
	"time"
)

type clock struct{ at time.Time }

func (c *clock) now() time.Time          { return c.at }
func (c *clock) advance(d time.Duration) { c.at = c.at.Add(d) }
func newClock() *clock                   { return &clock{at: time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)} }
func newSched(c *clock) *Scheduler       { return New(Options{Now: c.now}) }
func red(n int, age time.Duration, c *clock) Item {
	return Item{Repo: "acme/widget", Number: n, HeadSHA: "h", OpenedAt: c.at.Add(-age)}
}

func keys(items []Item) []int {
	out := make([]int, 0, len(items))
	for _, it := range items {
		out = append(out, it.Number)
	}
	return out
}

func eq(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Capacity 3 with 5 red PRs → 2 in flight (spawn), 3 queued; completing one
// auto-refills the freed slot; the primary is never preempted.
func TestSpawnCapacityAndRefill(t *testing.T) {
	c := newClock()
	s := newSched(c)
	cap := Capacity{Parallel: true, Max: 3}
	for i := 1; i <= 5; i++ {
		if !s.Enqueue("Alice", red(i, time.Duration(i)*time.Hour, c)) {
			t.Fatalf("enqueue %d not new", i)
		}
	}
	var got []Dispatch
	for d := s.Dispatch("alice", cap); d != nil; d = s.Dispatch("alice", cap) {
		if d.Mode != ModeSpawn {
			t.Fatalf("mode=%s want spawn", d.Mode)
		}
		got = append(got, *d)
	}
	if len(got) != 2 {
		t.Fatalf("dispatched %d want 2", len(got))
	}
	// Oldest first: PR 5 (5h) then PR 4.
	if got[0].Items[0].Number != 5 || got[1].Items[0].Number != 4 {
		t.Fatalf("order=%d,%d", got[0].Items[0].Number, got[1].Items[0].Number)
	}
	st := s.Status("alice", cap)
	if st.Queued != 3 || st.InFlight != 2 || st.Slots != 2 || st.Mode != "spawn" {
		t.Fatalf("status=%+v", st)
	}
	if !s.Complete("alice", "acme/widget", 5) {
		t.Fatal("complete did not free a slot")
	}
	d := s.Dispatch("alice", cap)
	if d == nil || d.Items[0].Number != 3 {
		t.Fatalf("refill=%+v", d)
	}
	if s.Dispatch("alice", cap) != nil {
		t.Fatal("over capacity")
	}
	st = s.Status("alice", cap)
	if st.Queued != 2 || st.InFlight != 2 || st.FocusUntil != nil {
		t.Fatalf("status after refill=%+v", st)
	}
}

// Unadvertised capacity: one preemption at a time, and after it completes
// the resumed primary gets MinFocusWindow before the next preemption.
func TestPreemptOnceThenFocusWindow(t *testing.T) {
	c := newClock()
	s := New(Options{Now: c.now, MinFocusWindow: 30 * time.Minute})
	cap := Capacity{}
	s.Enqueue("bob", red(1, 2*time.Hour, c))
	s.Enqueue("bob", red(2, time.Hour, c))
	d := s.Dispatch("bob", cap)
	if d == nil || d.Mode != ModePreempt || d.Items[0].Number != 1 {
		t.Fatalf("first=%+v", d)
	}
	if s.Dispatch("bob", cap) != nil {
		t.Fatal("second preemption while one is in flight")
	}
	s.Complete("bob", "acme/widget", 1)
	if s.Dispatch("bob", cap) != nil {
		t.Fatal("preempted again inside the focus window")
	}
	st := s.Status("bob", cap)
	if st.FocusUntil == nil || !st.FocusUntil.Equal(c.at.Add(30*time.Minute)) || st.Mode != "preempt" {
		t.Fatalf("status=%+v", st)
	}
	c.advance(29 * time.Minute)
	if s.Dispatch("bob", cap) != nil {
		t.Fatal("focus window cut short")
	}
	c.advance(time.Minute)
	d = s.Dispatch("bob", cap)
	if d == nil || d.Items[0].Number != 2 {
		t.Fatalf("after focus=%+v", d)
	}
}

// At a task boundary fixes are served before new work regardless of the
// preempt/focus rules, up to the full capacity.
func TestBoundaryServesFixesFirst(t *testing.T) {
	c := newClock()
	s := newSched(c)
	cap := Capacity{}
	if s.DispatchAtBoundary("carol", cap) != nil || s.Pending("carol") {
		t.Fatal("empty queue dispatched")
	}
	s.Enqueue("carol", red(1, time.Hour, c))
	s.Enqueue("carol", red(2, time.Hour, c))
	d := s.DispatchAtBoundary("carol", cap)
	if d == nil || d.Mode != ModeBoundary || d.Items[0].Number != 1 {
		t.Fatalf("boundary=%+v", d)
	}
	if s.DispatchAtBoundary("carol", cap) != nil {
		t.Fatal("boundary exceeded capacity 1")
	}
	if !s.Pending("carol") {
		t.Fatal("PR 2 should still be pending")
	}
	s.Complete("carol", "acme/widget", 1)
	// A boundary dispatch is not a preemption: no focus window.
	if d := s.DispatchAtBoundary("carol", cap); d == nil || d.Items[0].Number != 2 {
		t.Fatalf("second boundary=%+v", d)
	}
	if s.Pending("carol") {
		t.Fatal("queue should be drained")
	}
}

// PR age takes precedence over review status; review breaks an age tie.
func TestFixQueueOrdersByAgeThenHumanChangesRequested(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("dan", red(1, 5*time.Hour, c))
	young := red(2, time.Minute, c)
	young.HumanChangesRequested = true
	s.Enqueue("dan", young)
	sameAge := red(3, 5*time.Hour, c)
	sameAge.HumanChangesRequested = true
	s.Enqueue("dan", sameAge)
	if got := keys(s.Queued("dan")); !eq(got, []int{3, 1, 2}) {
		t.Fatalf("order=%v", got)
	}
}

// PRs red for the same cause ride one dispatch; unknown causes never coalesce.
func TestCoalesceByCause(t *testing.T) {
	c := newClock()
	s := newSched(c)
	cause := Cause{Check: "unit", Signature: "ratchet: TestStyleRatchet"}
	for i := 1; i <= 3; i++ {
		it := red(i, time.Duration(i)*time.Hour, c)
		it.Cause = cause
		s.Enqueue("eve", it)
	}
	other := red(4, 10*time.Hour, c)
	other.Cause = Cause{Check: "lint", Signature: "gofmt"}
	s.Enqueue("eve", other)
	unknown := red(5, 20*time.Hour, c)
	s.Enqueue("eve", unknown)
	unknown2 := red(6, 19*time.Hour, c)
	s.Enqueue("eve", unknown2)

	d := s.DispatchAtBoundary("eve", Capacity{Max: 10})
	if d == nil || !eq(keys(d.Items), []int{5}) {
		t.Fatalf("unknown cause coalesced: %+v", d)
	}
	d = s.DispatchAtBoundary("eve", Capacity{Max: 10})
	if d == nil || !eq(keys(d.Items), []int{6}) {
		t.Fatalf("second unknown: %+v", d)
	}
	d = s.DispatchAtBoundary("eve", Capacity{Max: 10})
	if d == nil || !eq(keys(d.Items), []int{4}) {
		t.Fatalf("lint: %+v", d)
	}
	d = s.DispatchAtBoundary("eve", Capacity{Max: 10})
	if d == nil || !eq(keys(d.Items), []int{3, 2, 1}) {
		t.Fatalf("coalesced=%+v", d)
	}
	st := s.Status("eve", Capacity{Max: 10})
	if st.Queued != 0 || st.InFlight != 6 {
		t.Fatalf("status=%+v", st)
	}
	// Completing any member settles the whole group.
	if !s.Complete("eve", "acme/widget", 2) {
		t.Fatal("group not settled")
	}
	if st := s.Status("eve", Capacity{Max: 10}); st.InFlight != 3 {
		t.Fatalf("inflight after group complete=%d", st.InFlight)
	}
	if len(s.InFlight("eve")) != 3 {
		t.Fatalf("inflight dispatches=%d", len(s.InFlight("eve")))
	}
}

// Overflow past the grace is handed to the hive instead of the human.
func TestOverflowAdoptsAfterGrace(t *testing.T) {
	c := newClock()
	s := newSched(c)
	cap := Capacity{}
	s.Enqueue("fay", red(1, 3*time.Hour, c))
	s.Enqueue("fay", red(2, 2*time.Hour, c))
	s.Dispatch("fay", cap) // PR 1 in flight; PR 2 waits
	c.advance(30 * time.Minute)
	s.Enqueue("fay", red(3, time.Hour, c))
	if got := s.Overflow("fay", time.Hour); got != nil {
		t.Fatalf("overflow too early: %v", keys(got))
	}
	c.advance(30 * time.Minute)
	got := s.Overflow("fay", time.Hour)
	if !eq(keys(got), []int{2}) {
		t.Fatalf("overflow=%v", keys(got))
	}
	if got := keys(s.Queued("fay")); !eq(got, []int{3}) {
		t.Fatalf("queued=%v", got)
	}
	if s.Overflow("nobody", time.Hour) != nil {
		t.Fatal("unknown user overflowed")
	}
}

// Re-observing a red PR refreshes it in place; leaving the stage removes it.
func TestEnqueueIdempotentAndRemove(t *testing.T) {
	c := newClock()
	s := newSched(c)
	cap := Capacity{Parallel: true, Max: 2}
	it := red(1, time.Hour, c)
	if !s.Enqueue("gus", it) {
		t.Fatal("first enqueue not new")
	}
	it.HeadSHA = "h2"
	if s.Enqueue("gus", it) {
		t.Fatal("refresh counted as new")
	}
	if q := s.Queued("gus"); len(q) != 1 || q[0].HeadSHA != "h2" {
		t.Fatalf("queued=%+v", q)
	}
	s.Enqueue("gus", red(2, time.Hour, c))
	if s.Remove("gus", "acme/widget", 2) {
		t.Fatal("removing a queued item freed a slot")
	}
	d := s.Dispatch("gus", cap)
	if d == nil {
		t.Fatal("no dispatch")
	}
	it.HeadSHA = "h3"
	if s.Enqueue("gus", it) {
		t.Fatal("in-flight refresh counted as new")
	}
	if got := s.InFlight("gus"); got[0].Items[0].HeadSHA != "h3" {
		t.Fatalf("inflight not refreshed: %+v", got)
	}
	if !s.Remove("gus", "acme/widget", 1) {
		t.Fatal("removing the in-flight item did not free the slot")
	}
	if s.Remove("gus", "acme/widget", 1) || s.Remove("zed", "acme/widget", 1) {
		t.Fatal("double remove reported a slot")
	}
	if s.Complete("gus", "acme/widget", 1) || s.Complete("zed", "acme/widget", 1) {
		t.Fatal("complete of unknown item freed a slot")
	}
}

// A dispatch the relay failed goes back in the queue with its attempt
// counted, frees the preemption, and is not interrupted back in until the
// backoff elapses; a task boundary may serve it at once (hivecommons/hive#14668).
func TestRequeueFailedDispatchBacksOff(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("ida", red(1, time.Hour, c))
	d := s.Dispatch("", Capacity{Max: 1})
	if d == nil || d.Mode != ModePreempt {
		t.Fatalf("dispatch = %+v", d)
	}
	// Unknown dispatch ID returns nil.
	if s.Requeue("", "nope", time.Minute) != nil {
		t.Fatal("unknown dispatch ID requeued non-nil")
	}
	// Known dispatch ID returns items (user parameter is ignored in global queue).
	got := s.Requeue("", d.ID, time.Minute)
	if got == nil {
		t.Fatal("known dispatch requeued nil")
	}
	if len(got) != 1 || got[0].Attempts != 1 || !got[0].NotBefore.Equal(c.at.Add(time.Minute)) {
		t.Fatalf("requeued = %+v", got)
	}
	if st := s.Status("", Capacity{Max: 1}); st.Queued != 1 || st.InFlight != 0 || st.FocusUntil != nil {
		t.Fatalf("status after requeue = %+v", st)
	}
	if s.Dispatch("", Capacity{Max: 1}) != nil {
		t.Fatal("interrupt re-dispatched inside the backoff")
	}
	if !s.BackingOff("") {
		t.Fatal("BackingOff must report the queue head's backoff")
	}
	// A refreshed nudge keeps the attempt count and the backoff.
	s.Enqueue("ida", red(1, time.Hour, c))
	if q := s.Queued(""); len(q) != 1 || q[0].Attempts != 1 || q[0].NotBefore.IsZero() {
		t.Fatalf("refresh lost the retry state: %+v", q)
	}
	c.advance(time.Minute)
	if s.BackingOff("") {
		t.Fatal("BackingOff still true once the backoff ended")
	}
	d2 := s.Dispatch("", Capacity{Max: 1})
	if d2 == nil || d2.ID == d.ID || d2.Items[0].Attempts != 1 {
		t.Fatalf("retry after backoff = %+v", d2)
	}
	s.Requeue("", d2.ID, time.Hour)
	if b := s.DispatchAtBoundary("", Capacity{Max: 1}); b == nil || b.Items[0].Attempts != 2 {
		t.Fatalf("boundary should serve a backing-off fix: %+v", b)
	}
}

// A dispatch the relay never started because it was not free (busy, or
// polling another hive) goes back like a failed one but keeps its attempt
// count (projectbluefin/utah-packages#972: one such refusal booked
// attempts=1 toward the relay hand-off).
func TestReturnKeepsAttempts(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("ida", red(1, time.Hour, c))
	d := s.Dispatch("", Capacity{Max: 1})
	if d == nil {
		t.Fatal("no dispatch")
	}
	// Unknown dispatch ID returns nil.
	if s.Return("", "nope", time.Minute) != nil {
		t.Fatal("unknown dispatch ID returned non-nil")
	}
	// Known dispatch ID returns items (user parameter is ignored in global queue).
	got := s.Return("", d.ID, time.Minute)
	if got == nil {
		t.Fatal("known dispatch returned nil")
	}
	if len(got) != 1 || got[0].Attempts != 0 || !got[0].NotBefore.Equal(c.at.Add(time.Minute)) {
		t.Fatalf("returned = %+v, want Attempts 0 and the backoff", got)
	}
	if st := s.Status("", Capacity{Max: 1}); st.Queued != 1 || st.InFlight != 0 {
		t.Fatalf("status after return = %+v", st)
	}
	// A real failure after the refusal is still counted from zero.
	c.advance(time.Minute)
	d2 := s.Dispatch("", Capacity{Max: 1})
	if d2 == nil {
		t.Fatal("no retry after the backoff")
	}
	if got := s.Requeue("", d2.ID, time.Minute); len(got) != 1 || got[0].Attempts != 1 {
		t.Fatalf("requeue after a return = %+v, want Attempts 1", got)
	}
}

func TestCompleteDispatchAndPartialRemove(t *testing.T) {
	c := newClock()
	s := newSched(c)
	cause := Cause{Check: "unit", Signature: "x"}
	for i := 1; i <= 2; i++ {
		it := red(i, time.Hour, c)
		it.Cause = cause
		s.Enqueue("hal", it)
	}
	d := s.DispatchAtBoundary("", Capacity{})
	if len(d.Items) != 2 {
		t.Fatalf("items=%d", len(d.Items))
	}
	// One PR of the group goes green: the group stays in flight.
	if s.Remove("", "acme/widget", 1) {
		t.Fatal("partial remove freed the slot")
	}
	if !s.CompleteDispatch("", d.ID) {
		t.Fatal("complete by id failed")
	}
	if s.CompleteDispatch("", d.ID) {
		t.Fatal("double complete by id")
	}
	if len(s.InFlight("")) != 0 || s.Queued("") != nil {
		t.Fatal("stale state")
	}
}

func TestLoggerAndOptions(t *testing.T) {
	c := newClock()
	s := New(Options{Now: c.now, MinFocusWindow: -1})
	var events []string
	s.SetLogger(func(event, user string, d Dispatch, queued int) { events = append(events, event) })
	s.SetMinFocusWindow(0)
	s.SetMinFocusWindow(time.Minute)
	s.Enqueue("ida", red(1, time.Hour, c))
	s.Enqueue("ida", red(2, time.Hour, c))
	s.Dispatch("ida", Capacity{})
	s.Complete("ida", "acme/widget", 1)
	c.advance(time.Minute)
	if s.Dispatch("ida", Capacity{}) == nil {
		t.Fatal("SetMinFocusWindow not applied")
	}
	s.Enqueue("ida", red(3, time.Hour, c))
	c.advance(time.Hour)
	s.Overflow("ida", time.Minute)
	s.Enqueue("ida", red(4, time.Hour, c))
	s.Remove("ida", "acme/widget", 4)
	want := []string{"enqueue", "enqueue", "dispatch", "dequeue", "dispatch", "enqueue", "overflow", "enqueue", "remove"}
	if len(events) != len(want) {
		t.Fatalf("events=%v", events)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("events=%v want %v", events, want)
		}
	}
	if New(Options{}).opts.MinFocusWindow != DefaultMinFocusWindow {
		t.Fatal("default focus window")
	}
}

func TestCapacityHelpers(t *testing.T) {
	cases := []struct {
		c               Capacity
		slots, boundary int
		mode            Mode
	}{
		{Capacity{}, 1, 1, ModePreempt},
		{Capacity{Max: 3}, 1, 3, ModePreempt},
		{Capacity{Parallel: true, Max: 1}, 1, 1, ModePreempt},
		{Capacity{Parallel: true, Max: 3}, 2, 3, ModeSpawn},
	}
	for _, tc := range cases {
		if tc.c.Slots() != tc.slots || tc.c.BoundarySlots() != tc.boundary || tc.c.Mode() != tc.mode {
			t.Fatalf("%+v → %d/%d/%s", tc.c, tc.c.Slots(), tc.c.BoundarySlots(), tc.c.Mode())
		}
	}
	if Key(" Acme/Widget ", 7) != "acme/widget#7" {
		t.Fatal(Key(" Acme/Widget ", 7))
	}
	if (Item{Repo: "a/b", Number: 1}).Key() != "a/b#1" {
		t.Fatal("item key")
	}
}

// A dispatch remembers when it left the queue (hivecommons/hive#15280: the
// stage tracker says "clanker picked up the rework 5 min ago" from it).
func TestDispatchAt(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("ida", red(1, time.Hour, c))
	c.advance(7 * time.Minute)
	d := s.Dispatch("ida", Capacity{Max: 1})
	if d == nil || !d.At.Equal(c.at) {
		t.Fatalf("dispatch=%+v, want At=%v", d, c.at)
	}
	c.advance(time.Minute)
	if got := s.InFlight("ida"); len(got) != 1 || !got[0].At.Equal(c.at.Add(-time.Minute)) {
		t.Fatalf("inflight=%+v", got)
	}
}

// Next previews exactly what Dispatch / DispatchAtBoundary would hand out,
// coalesced siblings included, and takes nothing; it is nil whenever they
// would return nil.
func TestNextPreviewsDispatchWithoutTakingIt(t *testing.T) {
	c := newClock()
	s := newSched(c)
	cap := Capacity{Max: 1}
	if got := s.Next("alice", cap, false); got != nil {
		t.Fatalf("empty queue: Next = %v, want nil", keys(got))
	}
	shared := Cause{Check: "lint", Signature: "gofmt"}
	a, b, other := red(1, 3*time.Hour, c), red(2, 2*time.Hour, c), red(3, time.Hour, c)
	a.Cause, b.Cause = shared, shared
	for _, it := range []Item{a, b, other} {
		s.Enqueue("alice", it)
	}
	next := s.Next("alice", cap, false)
	if !eq(keys(next), []int{1, 2}) {
		t.Fatalf("Next = %v, want the head and its coalesced sibling [1 2]", keys(next))
	}
	if st := s.Status("alice", cap); st.Queued != 3 || st.InFlight != 0 {
		t.Fatalf("Next must not take anything: %+v", st)
	}
	d := s.Dispatch("alice", cap)
	if d == nil || !eq(keys(d.Items), keys(next)) {
		t.Fatalf("Dispatch = %+v, want what Next previewed %v", d, keys(next))
	}
	// A preemption is in flight and capacity 1 is used: both previews are nil.
	if got := s.Next("alice", cap, false); got != nil {
		t.Fatalf("preemption in flight: Next = %v, want nil", keys(got))
	}
	if got := s.Next("alice", cap, true); got != nil {
		t.Fatalf("boundary with the only slot busy: Next = %v, want nil", keys(got))
	}
	if got := s.Next("alice", Capacity{Max: 2}, true); !eq(keys(got), []int{3}) {
		t.Fatalf("boundary with a free slot: Next = %v, want [3]", keys(got))
	}
}

func TestFixRevalidationCannotDropOrDispatchAChangedPreview(t *testing.T) {
	s := New(Options{})
	cap := Capacity{Max: 1}
	item := Item{Repo: "org/r", Number: 1, HeadSHA: "old", Cause: Cause{Check: "test", Signature: "check-failing:test"}}
	s.Enqueue("alice", item)
	old := s.Next("alice", cap, true)
	item.HeadSHA = "new"
	s.Enqueue("alice", item)
	if s.RemoveQueued("alice", old[0], "head-moved") || s.DispatchChecked("alice", cap, true, old) != nil {
		t.Fatal("a read of the old head settled the new nudge")
	}
	next := s.Next("alice", cap, true)
	if len(next) != 1 || next[0].HeadSHA != "new" {
		t.Fatalf("new nudge no longer queued: %+v", next)
	}
	item.Number = 2
	s.Enqueue("alice", item)
	if s.DispatchChecked("alice", cap, true, next) != nil {
		t.Fatal("an unchecked coalesced PR was dispatched")
	}
	d := s.DispatchChecked("alice", cap, true, s.Next("alice", cap, true))
	if d == nil || len(d.Items) != 2 {
		t.Fatalf("validated batch not dispatched: %+v", d)
	}
	// The relay declines only #2; the other PR must not disappear with it.
	dropped := s.DropTarget("alice", d.ID, &item)
	pending := s.Next("alice", cap, true)
	if len(dropped) != 1 || dropped[0].Number != 2 || len(pending) != 1 || pending[0].Number != 1 {
		t.Fatalf("drop target: dropped=%+v pending=%+v", dropped, pending)
	}
}

// Release puts an in-flight dispatch back without an attempt or a backoff:
// the relay never reported on it, so the PR is immediately dispatchable.
func TestReleaseReturnsDispatchWithoutAttempt(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("ida", red(1, time.Hour, c))
	d := s.Dispatch("", Capacity{Max: 1})
	if d == nil {
		t.Fatal("dispatch expected")
	}
	// Unknown dispatch ID returns nil.
	if s.Release("", "nope") != nil {
		t.Fatal("unknown dispatch ID released non-nil")
	}
	// Known dispatch ID returns items (user parameter is ignored in global queue).
	got := s.Release("", d.ID)
	if got == nil {
		t.Fatal("known dispatch released nil")
	}
	if len(got) != 1 || got[0].Attempts != 0 || !got[0].NotBefore.IsZero() {
		t.Fatalf("released = %+v", got)
	}
	if st := s.Status("", Capacity{Max: 1}); st.Queued != 1 || st.InFlight != 0 || st.FocusUntil != nil {
		t.Fatalf("status after release = %+v", st)
	}
	if s.Dispatch("", Capacity{Max: 1}) == nil {
		t.Fatal("released item must be dispatchable at once")
	}
}

// hivecommons/hive#22175: a hub restart builds a new scheduler whose
// per-contributor sequence starts again at zero while the relay still runs a
// fix it was handed before the restart. The new scheduler's first dispatch,
// for a different PR, must not reuse that ID, and the old fix's completion
// must not settle it.
func TestDispatchIDsSurviveSchedulerRecreation(t *testing.T) {
	c := newClock()
	before := newSched(c)
	before.Enqueue("Dana", red(22145, time.Hour, c))
	old := before.Dispatch("dana", Capacity{Parallel: true, Max: 2})
	if old == nil {
		t.Fatal("no dispatch before the restart")
	}

	after := newSched(c) // the restarted hub; the relay child for old survives
	if before.Epoch() == "" || before.Epoch() == after.Epoch() {
		t.Fatalf("schedulers share epoch %q / %q", before.Epoch(), after.Epoch())
	}
	after.Enqueue("dana", red(22094, 2*time.Hour, c))
	next := after.Dispatch("dana", Capacity{Parallel: true, Max: 2})
	if next == nil {
		t.Fatal("no dispatch after the restart")
	}
	if next.ID == old.ID {
		t.Fatalf("restarted scheduler reused dispatch ID %q for another PR", next.ID)
	}
	if after.CompleteDispatch("dana", old.ID) {
		t.Fatalf("the pre-restart completion %q settled the new dispatch %q", old.ID, next.ID)
	}
	if inf := after.InFlight("dana"); len(inf) != 1 || inf[0].ID != next.ID || inf[0].Items[0].Number != 22094 {
		t.Fatalf("in flight after stale completion = %+v", inf)
	}
	if !after.CompleteDispatch("dana", next.ID) {
		t.Fatal("the new dispatch's own completion was not accepted")
	}

	// A pinned epoch is used verbatim, so the same scheduler instance still
	// hands out stable, distinct IDs.
	pinned := New(Options{Now: c.now, Epoch: " e1 "})
	pinned.Enqueue("dana", red(1, time.Hour, c))
	pinned.Enqueue("dana", red(2, time.Minute, c))
	a := pinned.Dispatch("", Capacity{Parallel: true, Max: 3})
	b := pinned.Dispatch("", Capacity{Parallel: true, Max: 3})
	if a == nil || b == nil || a.ID != "fix-e1-1" || b.ID != "fix-e1-2" {
		t.Fatalf("pinned-epoch IDs = %+v / %+v", a, b)
	}
}

// Global queue: items from different users are in one queue.
func TestGlobalQueue(t *testing.T) {
	c := newClock()
	s := newSched(c)
	// Enqueue from different "users" - they all go to the same queue.
	s.Enqueue("alice", red(1, 3*time.Hour, c))
	s.Enqueue("bob", red(2, 2*time.Hour, c))
	s.Enqueue("carol", red(3, time.Hour, c))

	// Dispatch serves oldest first regardless of user. Use DispatchAtBoundary
	// which uses BoundarySlots (3 for Max=3).
	d := s.DispatchAtBoundary("any", Capacity{Parallel: true, Max: 3})
	if d == nil || d.Items[0].Number != 1 {
		t.Fatalf("first dispatch=%+v", d)
	}
	d = s.DispatchAtBoundary("any", Capacity{Parallel: true, Max: 3})
	if d == nil || d.Items[0].Number != 2 {
		t.Fatalf("second dispatch=%+v", d)
	}
	d = s.DispatchAtBoundary("any", Capacity{Parallel: true, Max: 3})
	if d == nil || d.Items[0].Number != 3 {
		t.Fatalf("third dispatch=%+v", d)
	}
	if s.DispatchAtBoundary("any", Capacity{Parallel: true, Max: 3}) != nil {
		t.Fatal("queue should be empty")
	}
}

// Lease is set on dispatch and includes owner, relay ID, and expiry.
func TestLeaseSetOnDispatch(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("alice", red(1, time.Hour, c))
	d := s.Dispatch("any", Capacity{Max: 1})
	if d == nil {
		t.Fatal("no dispatch")
	}
	// Set the lease as the hub would do.
	ok := s.SetLease("", d.ID, "alice", "relay-1", DefaultLeaseTTL)
	if !ok {
		t.Fatal("SetLease failed")
	}
	inFlight := s.InFlight("")
	if len(inFlight) != 1 || inFlight[0].Lease == nil {
		t.Fatalf("lease not set: %+v", inFlight)
	}
	lease := inFlight[0].Lease
	if lease.Owner != "alice" || lease.RelayID != "relay-1" {
		t.Fatalf("lease owner/relay mismatch: %+v", lease)
	}
	if lease.ExpiresAt.IsZero() || lease.ExpiresAt.Before(c.at) {
		t.Fatalf("lease expiry not set: %+v", lease)
	}
	if lease.Reason != "" || !lease.ReleasedAt.IsZero() {
		t.Fatalf("lease should be active: %+v", lease)
	}
}

// Lease TTL is clamped to [LeaseTTLMin, LeaseTTLMax].
func TestLeaseTTLClamped(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("bob", red(1, time.Hour, c))
	d := s.Dispatch("any", Capacity{Max: 1})
	if d == nil {
		t.Fatal("no dispatch")
	}
	// Too short TTL should be clamped to LeaseTTLMin.
	s.SetLease("", d.ID, "bob", "relay-1", time.Second)
	lease := s.InFlight("")[0].Lease
	expectedMin := c.at.Add(LeaseTTLMin)
	if !lease.ExpiresAt.Equal(expectedMin) {
		t.Fatalf("too-short TTL not clamped: got %v, want %v", lease.ExpiresAt, expectedMin)
	}

	// Too long TTL should be clamped to LeaseTTLMax.
	s.SetLease("", d.ID, "bob", "relay-1", 2*time.Hour)
	lease = s.InFlight("")[0].Lease
	expectedMax := c.at.Add(LeaseTTLMax)
	if !lease.ExpiresAt.Equal(expectedMax) {
		t.Fatalf("too-long TTL not clamped: got %v, want %v", lease.ExpiresAt, expectedMax)
	}
}

// Lease can be renewed by the owner while active.
func TestLeaseRenew(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("carol", red(1, time.Hour, c))
	d := s.Dispatch("any", Capacity{Max: 1})
	s.SetLease("", d.ID, "carol", "relay-1", DefaultLeaseTTL)
	originalExpiry := s.InFlight("")[0].Lease.ExpiresAt

	c.advance(5 * time.Minute)
	ok := s.RenewLease("", d.ID, DefaultLeaseTTL)
	if !ok {
		t.Fatal("RenewLease failed")
	}
	renewedExpiry := s.InFlight("")[0].Lease.ExpiresAt
	expected := c.at.Add(DefaultLeaseTTL)
	if !renewedExpiry.Equal(expected) {
		t.Fatalf("lease not renewed: got %v, want %v", renewedExpiry, expected)
	}
	if renewedExpiry.Before(originalExpiry) {
		t.Fatal("renewed expiry should be after original")
	}
}

// RenewLease fails for expired or released lease.
func TestLeaseRenewFailsForExpired(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("dave", red(1, time.Hour, c))
	d := s.Dispatch("any", Capacity{Max: 1})
	s.SetLease("", d.ID, "dave", "relay-1", DefaultLeaseTTL)

	// Advance past lease expiry.
	c.advance(DefaultLeaseTTL + time.Minute)
	ok := s.RenewLease("", d.ID, DefaultLeaseTTL)
	if ok {
		t.Fatal("RenewLease should fail for expired lease")
	}

	// Release the lease and try to renew.
	s.ReleaseLease("", d.ID, "test", "tester")
	ok = s.RenewLease("", d.ID, DefaultLeaseTTL)
	if ok {
		t.Fatal("RenewLease should fail for released lease")
	}
}

// ExpiredLeases returns expired leases.
func TestExpiredLeases(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("eve", red(1, time.Hour, c))
	s.Enqueue("eve", red(2, time.Hour, c))
	d1 := s.DispatchAtBoundary("any", Capacity{Parallel: true, Max: 3})
	d2 := s.DispatchAtBoundary("any", Capacity{Parallel: true, Max: 3})
	if d1 == nil || d2 == nil {
		t.Fatal("dispatches should not be nil")
	}
	s.SetLease("", d1.ID, "eve", "relay-1", DefaultLeaseTTL)
	s.SetLease("", d2.ID, "eve", "relay-2", DefaultLeaseTTL)

	// No expired leases yet.
	expired := s.ExpiredLeases("")
	if len(expired) != 0 {
		t.Fatalf("no leases should be expired yet: %v", expired)
	}

	// Advance past lease expiry.
	c.advance(DefaultLeaseTTL + time.Minute)

	expired = s.ExpiredLeases("")
	if len(expired) != 2 {
		t.Fatalf("both leases should be expired: got %d", len(expired))
	}
	for _, d := range expired {
		if d.Lease == nil || !d.Lease.IsExpired(c.at) {
			t.Fatalf("dispatch should have expired lease: %+v", d)
		}
	}
}

// ReleaseExpiredLeases releases expired leases and requeues items.
func TestReleaseExpiredLeases(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("fay", red(1, time.Hour, c))
	s.Enqueue("fay", red(2, time.Hour, c))
	d1 := s.DispatchAtBoundary("any", Capacity{Parallel: true, Max: 3})
	d2 := s.DispatchAtBoundary("any", Capacity{Parallel: true, Max: 3})
	if d1 == nil || d2 == nil {
		t.Fatal("dispatches should not be nil")
	}
	s.SetLease("", d1.ID, "fay", "relay-1", DefaultLeaseTTL)
	s.SetLease("", d2.ID, "fay", "relay-2", DefaultLeaseTTL)

	// Advance past lease expiry.
	c.advance(DefaultLeaseTTL + time.Minute)

	released := s.ReleaseExpiredLeases("")
	if len(released) != 2 {
		t.Fatalf("both leases should be released: got %d", len(released))
	}
	for _, lease := range released {
		if lease.Reason != "lease-expired" || lease.ReleasedBy != "scheduler" {
			t.Fatalf("release reason/by not set: %+v", lease)
		}
	}
	// Items should be requeued with incremented attempts and backoff.
	queued := s.Queued("")
	if len(queued) != 2 {
		t.Fatalf("items should be requeued: got %d", len(queued))
	}
	for _, it := range queued {
		if it.Attempts != 1 {
			t.Fatalf("attempts should be incremented: got %d", it.Attempts)
		}
		if it.NotBefore.Before(c.at) {
			t.Fatalf("NotBefore should be set to now+backoff: %v", it.NotBefore)
		}
	}
	// In-flight should be empty.
	if len(s.InFlight("")) != 0 {
		t.Fatal("in-flight should be empty after release")
	}
}

// Completed fix does not have its lease stolen.
func TestCompletedFixLeaseNotStolen(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("heidi", red(1, time.Hour, c))
	d := s.Dispatch("any", Capacity{Max: 1})
	s.SetLease("", d.ID, "heidi", "relay-1", DefaultLeaseTTL)

	// Complete the fix.
	s.Complete("", "acme/widget", 1)

	// Advance past what would have been the lease expiry.
	c.advance(DefaultLeaseTTL + time.Minute)

	// ExpiredLeases should not return the completed dispatch.
	expired := s.ExpiredLeases("")
	if len(expired) != 0 {
		t.Fatalf("completed dispatch should not appear in expired leases: %v", expired)
	}
	// ReleaseExpiredLeases should not release it.
	released := s.ReleaseExpiredLeases("")
	if len(released) != 0 {
		t.Fatalf("completed dispatch should not be released: %v", released)
	}
}

// Declined fix (Drop) releases lease but does not requeue items (out of scope).
func TestDeclinedFixLeaseReleased(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("ivan", red(1, time.Hour, c))
	d := s.DispatchAtBoundary("any", Capacity{Parallel: true, Max: 3})
	if d == nil {
		t.Fatal("no dispatch")
	}
	s.SetLease("", d.ID, "ivan", "relay-1", DefaultLeaseTTL)

	// Drop the fix (decline) - items are NOT requeued for Drop.
	dropped := s.Drop("", d.ID)
	if len(dropped) != 1 {
		t.Fatalf("drop should return the items: %v", dropped)
	}

	// The lease should be released.
	inFlight := s.InFlight("")
	if len(inFlight) != 0 {
		t.Fatal("in-flight should be empty after drop")
	}
	// Items should NOT be requeued for Drop (out of scope).
	queued := s.Queued("")
	if len(queued) != 0 {
		t.Fatalf("items should NOT be requeued for Drop: %v", queued)
	}
}

// hivecommons/hive#24841: a dispatch held by one contributor does not count against
// another contributor's slots.
func TestBoundarySlotsAreCountedPerContributor(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("", red(1, time.Hour, c))
	s.Enqueue("", red(2, time.Hour, c))
	a, b := Capacity{Max: 1, Holder: "alice"}, Capacity{Max: 1, Holder: "bob"}
	if d := s.DispatchAtBoundary("", a); d == nil || d.Items[0].Number != 1 {
		t.Fatalf("contributor A dispatch = %+v", d)
	}
	if s.DispatchAtBoundary("", a) != nil {
		t.Fatal("contributor A exceeded its own slot")
	}
	if d := s.DispatchAtBoundary("", b); d == nil || d.Items[0].Number != 2 {
		t.Fatalf("contributor B should not be blocked by contributor A's fix: %+v", d)
	}
	if s.HeldBy("alice") != 1 || s.HeldBy("bob") != 1 {
		t.Fatalf("held = %d/%d, want 1/1", s.HeldBy("alice"), s.HeldBy("bob"))
	}
}

// hivecommons/hive#24852: RenewLease records progress on the dispatch even
// when the lease can no longer be extended, and LeaseProgressSinceArm flips
// only for progress reported after the last arm — the two facts the hub's
// expiry sweep gates its re-arm on.
func TestLeaseProgressSinceArm(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("lena", red(1, time.Hour, c))
	d := s.DispatchAtBoundary("any", Capacity{Parallel: true, Max: 3})
	if d == nil {
		t.Fatal("no dispatch")
	}
	s.SetLease("", d.ID, "lena", "relay-1", DefaultLeaseTTL)

	// No progress since the arm.
	if s.LeaseProgressSinceArm("", d.ID) {
		t.Fatal("no task_progress since the arm must read as no progress")
	}

	// Progress inside the window renews the lease and reads as progress.
	c.advance(5 * time.Minute)
	if !s.RenewLease("", d.ID, DefaultLeaseTTL) {
		t.Fatal("RenewLease failed on an active lease")
	}
	if !s.LeaseProgressSinceArm("", d.ID) {
		t.Fatal("task_progress since the arm must read as progress")
	}

	// A re-arm resets the baseline: progress from before it no longer
	// counts, so a relay that goes quiet is not re-armed forever.
	c.advance(DefaultLeaseTTL + time.Minute) // past the renewed expiry
	if !s.SetLease("", d.ID, "lena", "relay-1", DefaultLeaseTTL) {
		t.Fatal("re-arm failed")
	}
	if s.LeaseProgressSinceArm("", d.ID) {
		t.Fatal("progress older than the re-arm must not count")
	}

	// Progress that raced the expiry cannot extend the lease but is still
	// recorded, so the sweep re-arms a relay that is demonstrably alive.
	c.advance(DefaultLeaseTTL + time.Minute)
	if s.RenewLease("", d.ID, DefaultLeaseTTL) {
		t.Fatal("RenewLease should fail on an expired lease")
	}
	if !s.LeaseProgressSinceArm("", d.ID) {
		t.Fatal("progress reported after the expiry must still be recorded")
	}

	// An unknown dispatch reads as no progress.
	if s.LeaseProgressSinceArm("", "fix-none") {
		t.Fatal("unknown dispatch must read as no progress")
	}
}

// hivecommons/hive#25168: InFlight is the raw scheduler view and keeps a
// dispatch forever when nothing settles it (ReleaseExpiredLeases has no
// caller). LiveInFlight is the honest view the takeover gates need: a
// dispatch is being worked only while its lease is live, or inside the
// acceptance window after it was handed out if no relay leased it.
func TestLiveInFlightDropsDeadDispatches(t *testing.T) {
	c := newClock()
	s := newSched(c)
	cap := Capacity{Parallel: true, Max: 3}
	for i := 1; i <= 3; i++ {
		s.Enqueue("", red(i, time.Duration(i)*time.Hour, c))
	}
	d1 := s.DispatchAtBoundary("any", cap)
	d2 := s.DispatchAtBoundary("any", cap)
	d3 := s.DispatchAtBoundary("any", cap)
	if d1 == nil || d2 == nil || d3 == nil {
		t.Fatal("three dispatches expected")
	}
	// d1: leased and renewed (live). d2: leased, lease never renewed (dies).
	// d3: handed out, never leased (dies with the acceptance window).
	s.SetLease("", d1.ID, "carol", "relay-1", DefaultLeaseTTL)
	s.SetLease("", d2.ID, "carol", "relay-2", DefaultLeaseTTL)

	// Inside the acceptance window an unleased dispatch still counts: the
	// relay may be about to take it.
	c.advance(30 * time.Second)
	live := s.LiveInFlight(c.at, 60*time.Second)
	if len(live) != 3 {
		t.Fatalf("inside the window all three are live: got %d", len(live))
	}

	// Past the window d3 was never taken; d2's lease is still valid.
	c.advance(45 * time.Second) // 75s after dispatch
	live = s.LiveInFlight(c.at, 60*time.Second)
	if ids := dispatchIDs(live); !containsID(ids, d1.ID) || !containsID(ids, d2.ID) || containsID(ids, d3.ID) {
		t.Fatalf("past the acceptance window only the leased dispatches are live: got %v", ids)
	}

	// Past the lease TTL every dispatch is dead — that is the #25168 shape:
	// handed out at 10:51, nothing leased, nothing pushed.
	c.advance(DefaultLeaseTTL + time.Minute)
	if live := s.LiveInFlight(c.at, 60*time.Second); len(live) != 0 {
		t.Fatalf("expired leases must not read as live: got %d", len(live))
	}
	// The raw view still reports them, which is the bug this guards.
	if raw := s.InFlight(""); len(raw) != 3 {
		t.Fatalf("raw InFlight is unchanged (3), got %d", len(raw))
	}
}

// A released lease is not work in progress even while its dispatch is young.
func TestLiveInFlightDropsReleasedLease(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("", red(1, time.Hour, c))
	d := s.DispatchAtBoundary("any", Capacity{Parallel: true, Max: 1})
	if d == nil {
		t.Fatal("dispatch expected")
	}
	s.SetLease("", d.ID, "dave", "relay-1", DefaultLeaseTTL)
	if live := s.LiveInFlight(c.at, 60*time.Second); len(live) != 1 {
		t.Fatalf("a fresh lease is live: got %d", len(live))
	}
	s.ReleaseLease("", d.ID, "relay-finished", "scheduler")
	if live := s.LiveInFlight(c.at, 60*time.Second); len(live) != 0 {
		t.Fatalf("a released lease must not read as live: got %d", len(live))
	}
}

// A non-positive grace falls back to DefaultLeaseTTL rather than reinstating
// the forever hold.
func TestLiveInFlightNonPositiveGraceFallsBack(t *testing.T) {
	c := newClock()
	s := newSched(c)
	s.Enqueue("", red(1, time.Hour, c))
	if d := s.DispatchAtBoundary("any", Capacity{Parallel: true, Max: 1}); d == nil {
		t.Fatal("dispatch expected")
	}
	c.advance(DefaultLeaseTTL - time.Minute)
	if live := s.LiveInFlight(c.at, 0); len(live) != 1 {
		t.Fatalf("inside the fallback window the dispatch is live: got %d", len(live))
	}
	c.advance(2 * time.Minute)
	if live := s.LiveInFlight(c.at, -time.Second); len(live) != 0 {
		t.Fatalf("past the fallback window the dispatch is dead: got %d", len(live))
	}
}

func dispatchIDs(ds []Dispatch) []string {
	out := make([]string, 0, len(ds))
	for _, d := range ds {
		out = append(out, d.ID)
	}
	return out
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}
