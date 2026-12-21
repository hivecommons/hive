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
