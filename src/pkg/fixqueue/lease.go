package fixqueue

import (
	"slices"
	"strings"
	"time"
)

// Bounded lease on a dispatched fix (hivecommons/hive#24607).
//
// Before this, a fix handed to a contributor's relay stayed booked in flight
// for as long as the scheduler lived: a relay that went offline, turned to
// another hive, or simply never reported kept the slot and the PR, and the
// only release path was that same relay asking for its next task. Every
// dispatch now carries a lease: the contributor identity and relay instance
// that took it, and an expiry. The hub renews the lease while the holding
// relay is live and settles it on completion, failure or decline as before.
// A lease that runs out puts the fix back at the head of its owner's queue
// (ExpireLeases), so another live relay of the same identity can take it; when
// none is live the hub hands it to the hive lane with ReleaseToHive, which
// records who released it and why.

const (
	// DefaultDispatchLeaseTTL is how long a dispatched fix stays booked to
	// its relay without a renewal. The hub renews every live holder on its
	// 30-second lifecycle tick, so this only runs down once the holder stops
	// being live; it is a little longer than the default presence window so
	// a relay that blips is not robbed of the fix it is working.
	DefaultDispatchLeaseTTL = 20 * time.Minute
	// MinDispatchLeaseTTL and MaxDispatchLeaseTTL bound any configured TTL:
	// below the minimum a missed tick or two would steal live work, above
	// the maximum a vanished relay strands the PR for most of a day.
	MinDispatchLeaseTTL = 5 * time.Minute
	MaxDispatchLeaseTTL = 2 * time.Hour

	// ReasonLeaseExpired is the scheduler-side reason on the log line of a
	// dispatch whose lease ran out (event "lease-expired"), and the prefix
	// of the reason recorded on a hive-lane release.
	ReasonLeaseExpired = "lease-expired"
)

// ClampDispatchLeaseTTL returns d bounded to [MinDispatchLeaseTTL,
// MaxDispatchLeaseTTL]; zero or negative means DefaultDispatchLeaseTTL.
func ClampDispatchLeaseTTL(d time.Duration) time.Duration {
	switch {
	case d <= 0:
		return DefaultDispatchLeaseTTL
	case d < MinDispatchLeaseTTL:
		return MinDispatchLeaseTTL
	case d > MaxDispatchLeaseTTL:
		return MaxDispatchLeaseTTL
	}
	return d
}

// Lease is who holds a dispatched fix and until when.
type Lease struct {
	// Owner is the contributor identity the fix was dispatched to
	// (normalized login).
	Owner string `json:"owner"`
	// Relay is the relay instance that took the fix; empty until the hub
	// binds it (BindLease).
	Relay string `json:"relay,omitempty"`
	// Expires is when the lease runs out without a renewal.
	Expires time.Time `json:"expires"`
}

// Release records a fix whose lease ran out with no live relay of its
// owner's identity to take it, so it was handed to the hive lane.
type Release struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	HeadSHA string `json:"head_sha,omitempty"`
	// Owner and Relay are the lease holder the fix was taken from.
	Owner string `json:"owner"`
	Relay string `json:"relay,omitempty"`
	// By is who released it; Reason is why.
	By     string    `json:"by"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

// leaseTTL is the scheduler's clamped lease TTL.
func (s *Scheduler) leaseTTL() time.Duration { return ClampDispatchLeaseTTL(s.opts.LeaseTTL) }

// SetLeaseTTL updates the lease TTL (config reload); it is clamped and
// applies from the next dispatch or renewal.
func (s *Scheduler) SetLeaseTTL(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opts.LeaseTTL = ClampDispatchLeaseTTL(d)
}

func (s *Scheduler) inflightLocked(user, id string) *dispatch {
	c, ok := s.by[norm(user)]
	if !ok {
		return nil
	}
	for _, d := range c.inflight {
		if d.id == id {
			return d
		}
	}
	return nil
}

// BindLease records relay as the instance holding dispatch id and renews
// its lease, whoever held it before: the hub calls it when it sends the fix
// and when a relay resumes it on a new connection. It reports whether id is
// in flight for user.
func (s *Scheduler) BindLease(user, id, relay string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.inflightLocked(user, id)
	if d == nil {
		return false
	}
	d.lease.Relay = strings.TrimSpace(relay)
	d.lease.Expires = s.opts.Now().Add(s.leaseTTL())
	return true
}

// RenewLease extends dispatch id's lease while relay, its holder, is live.
// A relay that does not hold the lease cannot renew it; an unbound lease is
// bound to relay. It reports whether the lease was renewed.
func (s *Scheduler) RenewLease(user, id, relay string) bool {
	relay = strings.TrimSpace(relay)
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.inflightLocked(user, id)
	if d == nil || (d.lease.Relay != "" && d.lease.Relay != relay) {
		return false
	}
	d.lease.Relay = relay
	d.lease.Expires = s.opts.Now().Add(s.leaseTTL())
	return true
}

// ExpireLeases settles every in-flight dispatch whose lease has run out and
// puts its items back at the head of its owner's queue, without counting an
// attempt or booking a backoff: nothing about the PR failed, its holder went
// away. It returns the expired dispatches (with their Lease) by normalized
// owner, so the caller can offer them to another live relay of the same
// identity or, failing that, ReleaseToHive.
func (s *Scheduler) ExpireLeases() map[string][]Dispatch {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now()
	var out map[string][]Dispatch
	for user, c := range s.by {
		var expired []*dispatch
		c.inflight = slices.DeleteFunc(c.inflight, func(d *dispatch) bool {
			if d.lease.Expires.IsZero() || now.Before(d.lease.Expires) {
				return false
			}
			expired = append(expired, d)
			return true
		})
		for _, d := range expired {
			if d.mode == ModePreempt {
				// The holder is gone; the primary it parked is not ours to
				// protect with a focus window.
				c.preempted = false
			}
			pub := d.public()
			c.queue = append(c.queue, pub.Items...)
			sortQueue(c.queue)
			pub.Reason = ReasonLeaseExpired
			s.log("lease-expired", user, pub, len(c.queue))
			if out == nil {
				out = map[string][]Dispatch{}
			}
			out[user] = append(out[user], pub)
		}
	}
	return out
}

// ReleaseToHive takes the queued items of user's expired dispatch d out of
// the queue and records the release (by, reason) so the hive lane can adopt
// them and anyone can later see who released each PR and why. Items no
// longer queued (resolved or re-dispatched meanwhile) are skipped. It
// returns the releases recorded.
func (s *Scheduler) ReleaseToHive(user string, d Dispatch, by, reason string) []Release {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.by[norm(user)]
	if !ok {
		return nil
	}
	want := make(map[string]bool, len(d.Items))
	for _, it := range d.Items {
		want[it.Key()] = true
	}
	now := s.opts.Now()
	var out []Release
	var released []Item
	c.queue = slices.DeleteFunc(c.queue, func(q Item) bool {
		if !want[q.Key()] {
			return false
		}
		out = append(out, Release{Repo: q.Repo, Number: q.Number, HeadSHA: q.HeadSHA,
			Owner: norm(user), Relay: d.Lease.Relay, By: by, Reason: reason, At: now})
		released = append(released, q)
		return true
	})
	if len(out) == 0 {
		return nil
	}
	if s.releases == nil {
		s.releases = map[string]Release{}
	}
	for _, r := range out {
		s.releases[Key(r.Repo, r.Number)] = r
	}
	s.log("release-to-hive", user, Dispatch{ID: d.ID, Mode: d.Mode, Items: released, Reason: reason, Lease: d.Lease}, len(c.queue))
	return out
}

// Released returns the hive-lane release recorded for repo#number, if any.
func (s *Scheduler) Released(repo string, number int) (Release, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.releases[Key(repo, number)]
	return r, ok
}

// ForgetRelease drops the release recorded for repo#number (the PR left the
// fix stage).
func (s *Scheduler) ForgetRelease(repo string, number int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.releases, Key(repo, number))
}

// clearReleaseLocked drops a recorded release once its PR is back with a
// relay (dispatched again) or carries a new head the release did not see.
func (s *Scheduler) clearReleaseLocked(it Item, dispatched bool) {
	r, ok := s.releases[it.Key()]
	if !ok {
		return
	}
	if dispatched || (it.HeadSHA != "" && r.HeadSHA != "" && !strings.EqualFold(it.HeadSHA, r.HeadSHA)) {
		delete(s.releases, it.Key())
	}
}
