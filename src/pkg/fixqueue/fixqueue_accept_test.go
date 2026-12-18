package fixqueue

import (
	"testing"
	"time"
)

// hivecommons/hive#25016: a relay whose contributor cannot push to a PR's
// branch must be offered the PRs behind it, not nothing. The Accept filter
// runs inside the scheduler (head, coalesced partners, backoff head), so the
// preview and the pop see the same filtered set and DispatchCheckedFor does
// not refuse its own preview.

// oddOnly is an Accept that takes the odd-numbered PRs.
func oddOnly(it Item) bool { return it.Number%2 == 1 }

// NextFor skips the items accept rejects, as the head and as coalesced
// partners; with nil it previews exactly what Next does.
func TestNextForFiltersHeadAndPartners(t *testing.T) {
	c := newClock()
	s := newSched(c)
	cap := Capacity{Max: 1}
	cause := Cause{Check: "build", Signature: "sig"}
	for _, it := range []Item{
		{Repo: "acme/widget", Number: 4, HeadSHA: "h", OpenedAt: c.at.Add(-4 * time.Hour), Cause: cause},
		{Repo: "acme/widget", Number: 3, HeadSHA: "h", OpenedAt: c.at.Add(-3 * time.Hour), Cause: cause},
		{Repo: "acme/widget", Number: 2, HeadSHA: "h", OpenedAt: c.at.Add(-2 * time.Hour), Cause: cause},
	} {
		s.Enqueue("alice", it)
	}
	// Unfiltered: the head is #4 (oldest) with #3 and #2 coalesced in.
	if got := keys(s.Next("alice", cap, false)); !eq(got, []int{4, 3, 2}) {
		t.Fatalf("Next = %v, want [4 3 2]", got)
	}
	if got := keys(s.NextFor(cap, false, nil)); !eq(got, []int{4, 3, 2}) {
		t.Fatalf("NextFor(nil) = %v, want the same as Next", got)
	}
	// oddOnly: the head is #3, and no even partner joins it.
	if got := keys(s.NextFor(cap, false, oddOnly)); !eq(got, []int{3}) {
		t.Fatalf("NextFor(oddOnly) = %v, want [3]", got)
	}
	// An accept that rejects everything previews nothing.
	if got := s.NextFor(cap, false, func(it Item) bool { return false }); got != nil {
		t.Fatalf("NextFor(reject all) = %v, want nil", keys(got))
	}
}

// DispatchCheckedFor books the filtered preview: a partner accept rejects
// stays queued, and the endless preview-refusal loop of filtering after Next
// cannot happen.
func TestDispatchCheckedForBooksFilteredPreview(t *testing.T) {
	c := newClock()
	s := newSched(c)
	cap := Capacity{Max: 1}
	cause := Cause{Check: "build", Signature: "sig"}
	for _, it := range []Item{
		{Repo: "acme/widget", Number: 4, HeadSHA: "h", OpenedAt: c.at.Add(-4 * time.Hour), Cause: cause},
		{Repo: "acme/widget", Number: 3, HeadSHA: "h", OpenedAt: c.at.Add(-3 * time.Hour), Cause: cause},
		{Repo: "acme/widget", Number: 2, HeadSHA: "h", OpenedAt: c.at.Add(-2 * time.Hour), Cause: cause},
	} {
		s.Enqueue("alice", it)
	}
	next := s.NextFor(cap, false, oddOnly)
	if !eq(keys(next), []int{3}) {
		t.Fatalf("preview = %v, want [3]", keys(next))
	}
	d := s.DispatchCheckedFor("alice", cap, false, next, oddOnly)
	if d == nil {
		t.Fatal("DispatchCheckedFor refused its own filtered preview")
	}
	if !eq(keys(d.Items), []int{3}) {
		t.Fatalf("dispatch = %v, want [3]", keys(d.Items))
	}
	if queued := s.Queued(""); !eq(keys(queued), []int{4, 2}) {
		t.Fatalf("queued = %v, want the rejected PRs [4 2]", keys(queued))
	}
	// nil accept behaves as DispatchChecked does: the head and its partner go
	// once #3 frees the single slot. Settling a preemption opens the minimum
	// focus window for the resumed primary, so the clock must move past it
	// before the next dispatch may interrupt again.
	if !s.CompleteDispatch("alice", d.ID) {
		t.Fatal("CompleteDispatch(#3) = false")
	}
	c.advance(DefaultMinFocusWindow)
	d = s.DispatchCheckedFor("alice", cap, false, nil, nil)
	if d == nil || !eq(keys(d.Items), []int{4, 2}) {
		t.Fatalf("DispatchCheckedFor(nil) = %+v, want [4 2]", d)
	}
}

// BackingOffFor reads the head the filtered queue would hand out: another
// relay's backing-off PR does not hold this one up.
func TestBackingOffForUsesFilteredHead(t *testing.T) {
	c := newClock()
	s := newSched(c)
	cap := Capacity{Max: 1}
	// #4 is dispatched and fails: it goes back with a backoff.
	s.Enqueue("alice", Item{Repo: "acme/widget", Number: 4, HeadSHA: "h", OpenedAt: c.at.Add(-4 * time.Hour)})
	d := s.DispatchChecked("alice", cap, false, nil)
	if d == nil || d.Items[0].Number != 4 {
		t.Fatalf("setup dispatch = %+v, want #4", d)
	}
	if items := s.Requeue("alice", d.ID, time.Minute); len(items) != 1 || items[0].Number != 4 {
		t.Fatalf("setup requeue = %+v, want #4 with backoff", items)
	}
	// #3 waits behind it without a backoff.
	s.Enqueue("alice", Item{Repo: "acme/widget", Number: 3, HeadSHA: "h", OpenedAt: c.at.Add(-3 * time.Hour)})
	if !s.BackingOff("") {
		t.Fatal("unfiltered head must be backing off")
	}
	if s.BackingOffFor(func(it Item) bool { return it.Number == 3 }) {
		t.Fatal("a relay offered only #3 must not be held back by #4's backoff")
	}
	if !s.BackingOffFor(nil) {
		t.Fatal("BackingOffFor(nil) must equal BackingOff")
	}
	// A relay offered nothing is not held back either.
	if s.BackingOffFor(func(it Item) bool { return false }) {
		t.Fatal("a relay offered nothing must not read a backoff")
	}
}
