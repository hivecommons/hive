package fixqueue

import (
	"testing"
	"time"
)

// hivecommons/hive#25724: "in flight" means a dispatch a LIVE holder is
// working, not merely a record in the scheduler. A dispatch whose holder has
// no live presence must be released back to the global queue on the sweep,
// while one a live holder really is running stays put — the difference is
// what stops duplicate work and a stale record withholding an item.
func TestSweepStaleInFlight(t *testing.T) {
	const grace = time.Minute
	const ttl = DefaultLeaseTTL
	item := func(n int) Item {
		return Item{Repo: "org/r", Number: n, HeadSHA: "abc", Title: "fix", OpenedAt: time.Now().Add(-time.Hour)}
	}
	alive := func(live bool) InFlightHolder {
		return func(string) bool { return live }
	}
	cases := []struct {
		name         string
		holder       string
		leased       bool
		age          time.Duration
		alive        InFlightHolder
		skip         bool
		wantInFlight int
		wantQueued   int
		wantReason   string
	}{
		{
			name:         "in flight with a live holder stays withheld",
			holder:       "alice",
			leased:       true,
			alive:        alive(true),
			wantInFlight: 1,
		},
		{
			name:       "in flight with no holder is released to offerable",
			holder:     "",
			alive:      alive(true),
			wantQueued: 1,
			wantReason: ReasonHolderNotLive,
		},
		{
			name:       "holder presence expired mid-item is released",
			holder:     "alice",
			leased:     true,
			age:        5 * time.Minute, // lease still open
			alive:      alive(false),
			wantQueued: 1,
			wantReason: ReasonHolderNotLive,
		},
		{
			name:       "never leased past the acceptance window is released",
			holder:     "alice",
			age:        2 * grace,
			alive:      alive(true),
			wantQueued: 1,
			wantReason: ReasonHolderNotLive,
		},
		{
			name:         "unleased inside the acceptance window with a live holder stays",
			holder:       "alice",
			age:          grace / 2,
			alive:        alive(true),
			wantInFlight: 1,
		},
		{
			name:         "a dispatch mid-send is never recalled",
			holder:       "",
			skip:         true,
			alive:        alive(true),
			wantInFlight: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at := time.Now()
			s := New(Options{Now: func() time.Time { return at }})
			s.Enqueue("", item(1))
			cap := Capacity{Parallel: true, Max: 1, Holder: tc.holder}
			d := s.DispatchAtBoundary(tc.holder, cap)
			if d == nil {
				t.Fatal("dispatch = nil")
			}
			if tc.leased {
				if !s.SetLease("", d.ID, tc.holder, "relay-1", ttl) {
					t.Fatal("SetLease failed")
				}
			}
			now := at.Add(tc.age)
			skip := func(string) bool { return tc.skip }
			released := s.SweepStaleInFlight(now, grace, tc.alive, skip, nil)

			if got := len(s.InFlight("")); got != tc.wantInFlight {
				t.Fatalf("in flight = %d, want %d (released %+v)", got, tc.wantInFlight, released)
			}
			if got := len(s.Queued("")); got != tc.wantQueued {
				t.Fatalf("queued = %d, want %d", got, tc.wantQueued)
			}
			if tc.wantReason != "" {
				if len(released) != 1 || released[0].Reason != tc.wantReason {
					t.Fatalf("released = %+v, want one with reason %q", released, tc.wantReason)
				}
				// A released row stops claiming coverage: it is no longer
				// live by the scheduler's own reading, so no surface can read
				// it back as in flight.
				if live := s.LiveInFlight(now, grace); len(live) != 0 {
					t.Fatalf("released dispatch still reads live: %+v", live)
				}
			}
		})
	}
}

// A released item does not re-enter in flight without a NEW claim: once the
// stale record is gone, no later sweep or LiveInFlight reading resurrects it.
func TestSweepStaleInFlightReleasedItemNeedsNewClaim(t *testing.T) {
	at := time.Now()
	s := New(Options{Now: func() time.Time { return at }})
	s.Enqueue("", Item{Repo: "org/r", Number: 1, OpenedAt: at.Add(-time.Hour)})
	d := s.DispatchAtBoundary("", Capacity{Parallel: true, Max: 1, Holder: "alice"})
	if d == nil {
		t.Fatal("dispatch = nil")
	}
	if !s.SetLease("", d.ID, "alice", "relay-1", DefaultLeaseTTL) {
		t.Fatal("SetLease failed")
	}
	released := s.SweepStaleInFlight(at, time.Minute, func(string) bool { return false }, nil, nil)
	if len(released) != 1 {
		t.Fatalf("released = %+v, want the dead holder's dispatch", released)
	}
	// The holder comes back online, but the record is gone: an online worker
	// alone does not re-claim the item.
	if live := s.LiveInFlight(at, time.Minute); len(live) != 0 {
		t.Fatalf("a released item re-entered in flight without a claim: %+v", live)
	}
	if again := s.SweepStaleInFlight(at, time.Minute, func(string) bool { return true }, nil, nil); len(again) != 0 {
		t.Fatalf("a second sweep released something: %+v", again)
	}
	if q := s.Queued(""); len(q) != 1 || q[0].Number != 1 {
		t.Fatalf("queued = %+v, want the released item offerable", q)
	}
	// Only a new dispatch claims it again.
	nd := s.DispatchAtBoundary("alice", Capacity{Parallel: true, Max: 1, Holder: "alice"})
	if nd == nil {
		t.Fatal("a new claim should hand the item out again")
	}
	if live := s.LiveInFlight(at, time.Minute); len(live) != 1 {
		t.Fatalf("after a new claim in flight = %+v, want 1", live)
	}
	if nd.Holder != "alice" {
		t.Fatalf("new dispatch holder = %q, want alice", nd.Holder)
	}
}

// The sweep's callbacks run WITHOUT the scheduler lock. The dashboard wires
// the liveness predicate to the hub's presence reading, which takes hub and
// connection locks a relay can hold across RenewLease — the AB-BA the review
// of hivecommons/hive#25908 flagged. A predicate that itself takes the
// scheduler lock (RenewLease's own lock) therefore must not deadlock: under
// the single-phase sweep it wedged forever; the three-phase sweep judges
// every callback with s.mu released. The renewal inside the predicate also
// exercises the apply-phase re-check from the other side: the dispatch was
// scheduler-live at the snapshot and stays live, so it is kept.
func TestSweepStaleInFlightCallbacksRunOutsideSchedulerLock(t *testing.T) {
	at := time.Now()
	s := New(Options{Now: func() time.Time { return at }})
	s.Enqueue("", Item{Repo: "org/r", Number: 1, OpenedAt: at.Add(-time.Hour)})
	d := s.DispatchAtBoundary("alice", Capacity{Parallel: true, Max: 1, Holder: "alice"})
	if d == nil {
		t.Fatal("dispatch = nil")
	}
	if !s.SetLease("", d.ID, "alice", "relay-1", DefaultLeaseTTL) {
		t.Fatal("SetLease failed")
	}
	done := make(chan struct{})
	var released []Dispatch
	go func() {
		defer close(done)
		alive := func(holder string) bool {
			// Takes s.mu, exactly what the old sweep held while calling
			// here. This is RenewLease's lock; the hub's presence reading
			// takes the locks a relay holds across that same call.
			s.RenewLease(holder, d.ID, DefaultLeaseTTL)
			return true
		}
		released = s.SweepStaleInFlight(at, time.Minute, alive, nil, nil)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("SweepStaleInFlight deadlocked calling its liveness callback under the scheduler lock")
	}
	if len(released) != 0 {
		t.Fatalf("released = %+v, want none: the holder is live and the dispatch renewed", released)
	}
	if inFlight := s.InFlight(""); len(inFlight) != 1 {
		t.Fatalf("in flight = %+v, want the live holder's dispatch", inFlight)
	}
}

// A dispatch judged dead by the scheduler's own reading is released only if
// it is STILL not live when the verdict is applied: a lease taken or re-armed
// between the snapshot and the apply means somebody just started working it,
// and the sweep must not recall it (the next sweep judges that state
// instead). The liveness predicate re-arms the second dispatch's expired
// lease while judging the first, which is exactly the interleave the
// three-phase sweep allows and the single-pass sweep could not see.
func TestSweepStaleInFlightKeepsDispatchLeasedAfterSnapshot(t *testing.T) {
	at := time.Now()
	s := New(Options{Now: func() time.Time { return at }})
	s.Enqueue("alice", Item{Repo: "org/r", Number: 1, OpenedAt: at.Add(-2 * time.Hour)})
	s.Enqueue("bob", Item{Repo: "org/r", Number: 2, OpenedAt: at.Add(-time.Hour)})
	d1 := s.DispatchAtBoundary("alice", Capacity{Parallel: true, Max: 1, Holder: "alice"})
	d2 := s.DispatchAtBoundary("bob", Capacity{Parallel: true, Max: 1, Holder: "bob"})
	if d1 == nil || d2 == nil {
		t.Fatalf("dispatches = %v, %v, want two", d1, d2)
	}
	if !s.SetLease("", d1.ID, "alice", "relay-1", LeaseTTLMax) {
		t.Fatal("SetLease d1 failed")
	}
	if !s.SetLease("", d2.ID, "bob", "relay-2", LeaseTTLMin) {
		t.Fatal("SetLease d2 failed")
	}
	// Ten minutes on: d1's lease (60m) is open, d2's (5m) has expired, so the
	// snapshot books d2 as not scheduler-live — but the predicate re-arms
	// d2's lease while judging d1, before the verdicts are applied.
	now := at.Add(10 * time.Minute)
	released := s.SweepStaleInFlight(now, time.Minute, func(holder string) bool {
		if holder == "alice" && !s.SetLease("", d2.ID, "bob", "relay-2", LeaseTTLMax) {
			t.Error("re-arming d2's lease inside the liveness predicate failed")
		}
		return true
	}, nil, nil)
	if len(released) != 0 {
		t.Fatalf("released = %+v, want none: d2 was re-armed before the verdict applied", released)
	}
	if inFlight := s.InFlight(""); len(inFlight) != 2 {
		t.Fatalf("in flight = %+v, want both dispatches kept", inFlight)
	}
	if q := s.Queued(""); len(q) != 0 {
		t.Fatalf("queued = %+v, want nothing re-offered", q)
	}
}

// A dispatch whose worker took the lease and then vanished is counted as an
// attempt and backed off, exactly as an expired lease is: without that, a PR
// that takes its worker down every time would be released and handed out
// again on every sweep forever. A dispatch nobody ever leased is different -
// no worker started it, so nothing is counted and it is offerable at once.
func TestSweepStaleInFlightCountsAnAttemptOnlyForALeasedDispatch(t *testing.T) {
	const grace = time.Minute
	dead := func(string) bool { return false }
	cases := []struct {
		name         string
		leased       bool
		wantAttempts int
		wantBackoff  bool
	}{
		{name: "leased, holder vanished: one attempt and the retry backoff", leased: true, wantAttempts: 1, wantBackoff: true},
		{name: "never leased: nothing counted, no backoff"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at := time.Now()
			s := New(Options{Now: func() time.Time { return at }})
			s.Enqueue("", Item{Repo: "org/r", Number: 1, HeadSHA: "abc", OpenedAt: at.Add(-time.Hour)})
			d := s.DispatchAtBoundary("alice", Capacity{Parallel: true, Max: 1, Holder: "alice"})
			if d == nil {
				t.Fatal("dispatch = nil")
			}
			if tc.leased && !s.SetLease("", d.ID, "alice", "relay-1", DefaultLeaseTTL) {
				t.Fatal("SetLease failed")
			}
			released := s.SweepStaleInFlight(at, grace, dead, nil, nil)
			if len(released) != 1 || len(released[0].Items) != 1 {
				t.Fatalf("released = %+v, want the one dispatch", released)
			}
			queued := s.Queued("")
			if len(queued) != 1 {
				t.Fatalf("queued = %+v, want the item back", queued)
			}
			for _, it := range []Item{queued[0], released[0].Items[0]} {
				if it.Attempts != tc.wantAttempts {
					t.Fatalf("attempts = %d, want %d", it.Attempts, tc.wantAttempts)
				}
				wantNotBefore := time.Time{}
				if tc.wantBackoff {
					wantNotBefore = at.Add(fixTaskRetryBackoff)
				}
				if !it.NotBefore.Equal(wantNotBefore) {
					t.Fatalf("not_before = %v, want %v", it.NotBefore, wantNotBefore)
				}
			}
		})
	}
}
