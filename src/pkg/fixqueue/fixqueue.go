// Package fixqueue is the global red-PR fix scheduler for rework.
// Once a PR is opened, its rework is lane-agnostic: any free relay (any
// identity), the hive lane, or a human operator may claim it. A claim is a
// short-lived lease that ends when the PR is opened, a fixing commit is
// pushed, the lease expires (backstop for abandoned claims), or the fix is
// completed. The one invariant is atomicity: two lanes must never both work
// the same PR.
package fixqueue

import (
	"crypto/rand"
	"encoding/hex"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/cipressure"
)

// Mode is how a dispatched fix reaches the contributor.
type Mode string

const (
	// ModeSpawn: the relay launches a parallel fix sub-session; the primary
	// session keeps its current task.
	ModeSpawn Mode = "spawn"
	// ModePreempt: the relay parks the primary task (claim kept alive) and
	// runs the fix in its place, resuming afterwards.
	ModePreempt Mode = "preempt"
	// ModeBoundary: handed out at a task boundary (the relay asked for its
	// next task) so nothing is interrupted.
	ModeBoundary Mode = "boundary"
	// ModeComment: no relay interrupt; the PR only carries the GitHub comment
	// (contributor offline/external, capacity exhausted, or focus window).
	ModeComment Mode = "comment"
)

// Cause is why a PR is red; two PRs with the same non-empty Cause fail for
// the same reason and are coalesced into one fix task.
type Cause struct {
	// Check is the failing check name ("" for review asks / conflicts).
	Check string
	// Signature is the error signature (first failing line, ratchet name,
	// "base-moved"...). Empty means the cause is unknown and never coalesces.
	Signature string
}

func (c Cause) coalescable() bool { return c.Check != "" && c.Signature != "" }

// Item is one red PR waiting for a fix.
type Item struct {
	Repo    string
	Number  int
	HeadSHA string
	// HandedHead is the head the task now running this item was handed
	// (NoteHandOut). HeadSHA moves when the PR is enqueued again during the
	// task; HandedHead stays (hivecommons/hive#28094).
	HandedHead string
	// HeadUnread says the head could not be read at hand-out, so HandedHead
	// may be older than the PR's head was then, or empty.
	HeadUnread bool
	Title      string
	URL        string
	OpenedAt   time.Time
	Cause      Cause
	// HumanChangesRequested is true when a human reviewer asked for changes;
	// such PRs outrank CI-red ones in the queue.
	HumanChangesRequested bool
	// Summary is the diagnosis text shipped to the contributor.
	Summary string
	// EnqueuedAt is when the item entered the queue (set by Enqueue; read by
	// Overflow).
	EnqueuedAt time.Time
	// Attempts counts the dispatches of this item the relay reported failed
	// (set by Requeue); NotBefore is when an interrupt may retry it.
	Attempts  int
	NotBefore time.Time
	// RerouteFrom is set when the item is not the queue owner's own PR: an
	// operator (RerouteBy) rerouted RerouteFrom's returned PR to this
	// contributor for RerouteReason. The fix prompt says so and tells the
	// contributor to carry the original commits + sign-off.
	RerouteFrom   string
	RerouteBy     string
	RerouteReason string
	// Owner is the GitHub username the item is bound to (empty: any
	// fix-capable relay may take it). Author-direction items set it to the
	// PR author so the dispatch filter offers a recorded direction to the
	// author's relay alone (hivecommons/hive#24343) even in the global
	// queue.
	Owner string
	// Author is the PR author's login, as the enqueueing path knew it
	// (hivecommons/hive#24967): the rework run record keeps it so the
	// contributor run history can say whose PR each rework reworked. Empty
	// when the enqueueing path did not know it; the dispatch then fills it
	// from the stage record, whose Author field the lane maintains.
	Author string
	// HeadBound is set on a row the lane rework queued. Such a row describes
	// one commit, so it is dropped when the head moves; the lane's next pass
	// queues the new head if that still needs work
	// (hivecommons/hive#27972).
	HeadBound bool
	// ReleasedToQueue is set when the item entered the queue through an
	// operator's release rather than a nudge or a targeted reroute: no lane
	// is addressed, and any fix-capable relay may take it. The dispatch
	// prompt then words the hand-off as unclaimed work instead of work
	// addressed to the taking relay.
	ReleasedToQueue bool
	// Closeness is how close the PR is to merging; it orders and admits the
	// item while its repo's CI is saturated (#22651).
	Closeness cipressure.Closeness
}

// Rerouted reports whether the item is another author's PR rerouted here.
func (it Item) Rerouted() bool { return it.RerouteFrom != "" }

// Key identifies an item.
func (it Item) Key() string { return Key(it.Repo, it.Number) }

// Key renders the canonical repo#number key.
func Key(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// Capacity is what the contributor's relay advertised about parallel work.
type Capacity struct {
	// Parallel is true when the relay can run fix sub-sessions beside the
	// primary session (advertised `parallel_sessions`).
	Parallel bool
	// Max is the relay's max_parallel_fixes (sessions including the primary
	// when Parallel). Zero/unadvertised reads as 1.
	Max int
	// Holder is the asking contributor. When set, only the dispatches that
	// contributor holds count against its slots; empty counts every in-flight
	// dispatch (hivecommons/hive#24841).
	Holder string
	// Held, when non-nil, is how many fix tasks occupy the asking connection's
	// slots, and replaces the scheduler's in-flight count in the slot test.
	// One contributor can run several relays against the one global queue, so
	// contributor-scoped counting still let one relay's fix fill every other
	// relay's slots (hivecommons/hive#25905). A pointer keeps "holds none" (0)
	// distinct from "not supplied" (nil).
	Held *int
}

func (c Capacity) spawns() bool { return c.Parallel && c.Max >= 2 }

// Slots returns how many fix tasks may be in flight while a primary task
// runs: capacity−1 sub-sessions in spawn mode, one preemption otherwise.
func (c Capacity) Slots() int {
	if c.spawns() {
		return c.Max - 1
	}
	return 1
}

// BoundarySlots returns how many fix tasks may be in flight when the primary
// session is idle (task boundary): the whole capacity.
func (c Capacity) BoundarySlots() int {
	if c.Max < 1 {
		return 1
	}
	return c.Max
}

// Mode is the interrupt mode this capacity implies.
func (c Capacity) Mode() Mode {
	if c.spawns() {
		return ModeSpawn
	}
	return ModePreempt
}

// Dispatch is one fix task handed to a contributor: one or more PRs that
// share a cause.
type Dispatch struct {
	ID    string
	Mode  Mode
	Items []Item
	// Holder is the contributor the dispatch was booked for (the relay's
	// login, lower-cased by the caller that booked it), empty for a
	// holder-less dispatch. Callers deciding whether somebody is actually
	// working the dispatch read it together with LiveInFlight: raw InFlight
	// entries outlive the relay that never leased them
	// (hivecommons/hive#25724).
	Holder string
	// At is when the dispatch was handed out (the contributor's relay took
	// the fix task); the stage tracker reads it as when the rework began.
	At time.Time
	// Reason is why the scheduler logged this event when it took items out
	// of a queue or a dispatch (remove, dequeue, requeue, return, release,
	// overflow): a RemoveFor caller's cause, or the scheduler's own. Empty
	// on a dispatch handed out to a relay.
	Reason string
	// Lease is the lease held on this dispatch (nil if no lease or released).
	Lease *Lease
}

// Scheduler-side reasons on the log lines of events that move items out of
// a queue or a dispatch; RemoveFor callers pass their own.
const (
	ReasonFixFinished       = "fix-finished"
	ReasonRelayFailed       = "relay-failed"
	ReasonRelayNotFree      = "relay-not-free"
	ReasonRelayNeverReplied = "relay-never-reported"
	ReasonRelayDeclined     = "relay-declined"
	ReasonOverflow          = "overflow-grace-elapsed"
	// ReasonUnspecified marks a removal through the plain Remove, whose
	// caller gave no cause.
	ReasonUnspecified = "unspecified"
	// ReasonHolderNotLive is the sweep's reason for releasing a dispatch whose
	// holder has no live presence: the item was booked in flight for a worker
	// that is no longer reporting, so it is nobody's work and returns to the
	// queue (hivecommons/hive#25724).
	ReasonHolderNotLive = "holder-not-live"
)

// Status is the global view exposed on the profile API.
type Status struct {
	Queued   int      `json:"queued"`
	InFlight int      `json:"in_flight"`
	Slots    int      `json:"slots"`
	Mode     string   `json:"mode"`
	Pending  []string `json:"pending,omitempty"`
	// Parked lists the queued items held back because their repo's CI is
	// saturated (#22651); they are dispatched once the level drops.
	Parked []string `json:"parked,omitempty"`
	// FocusUntil is set in preempt mode while the contributor's resumed
	// primary task is protected from a second interruption.
	FocusUntil *time.Time `json:"focus_until,omitempty"`
}

// Options tunes the scheduler.
type Options struct {
	// MinFocusWindow is the minimum uninterrupted time a preempted primary
	// task must run after resuming before it may be preempted again.
	MinFocusWindow time.Duration
	Now            func() time.Time
	// Epoch is folded into every dispatch ID this scheduler hands out. A hub
	// restart builds a new scheduler whose per-contributor sequence starts
	// again at zero while a relay may still hold a fix it was handed before
	// the restart; without the epoch the first new dispatch reuses that ID
	// for a different PR (hivecommons/hive#22175). Empty means a fresh
	// random epoch, so two schedulers never share an ID space.
	Epoch string
	// Pressure is the CI pressure gate consulted on every dispatch; nil
	// means cipressure.Default.
	Pressure *cipressure.Gate
	// Closeness fills an enqueued item's Closeness from the caller's
	// published facts (#22651); nil leaves the caller's value alone, which
	// reads as the rest tier. The scheduler never reports the facts itself,
	// so it stays free of I/O.
	Closeness func(repo string, number int) cipressure.Closeness
}

// DefaultMinFocusWindow is contribute.min_focus_window's default.
const DefaultMinFocusWindow = 30 * time.Minute

// LeaseTTL is the time-to-live for a fix dispatch lease. A relay that takes a
// fix must complete the fix or push a fixing commit before it expires. The
// lease is clamped to [LeaseTTLMin, LeaseTTLMax] when set.
const (
	LeaseTTLMin     = 5 * time.Minute
	LeaseTTLMax     = 60 * time.Minute
	DefaultLeaseTTL = 15 * time.Minute
)

// Lease holds the lease information for a dispatched fix task.
type Lease struct {
	// Owner is the identity that took the lease (contributor username).
	Owner string
	// RelayID is the relay instance that took the lease (connection ID).
	RelayID string
	// ExpiresAt is when the lease expires.
	ExpiresAt time.Time
	// Reason is why the lease was released (empty while active).
	Reason string
	// ReleasedAt is when the lease was released (zero while active).
	ReleasedAt time.Time
	// ReleasedBy is who released the lease (empty while active).
	ReleasedBy string
}

// IsExpired reports whether the lease has expired.
func (l *Lease) IsExpired(now time.Time) bool {
	return !l.ExpiresAt.IsZero() && now.After(l.ExpiresAt)
}

// IsActive reports whether the lease is currently active (not released, not expired).
func (l *Lease) IsActive(now time.Time) bool {
	return l.ReleasedAt.IsZero() && !l.IsExpired(now)
}

type dispatch struct {
	id    string
	mode  Mode
	items map[string]Item
	at    time.Time
	lease *Lease
	// holder is the contributor that holds the dispatch, set at booking and
	// when a lease is taken.
	holder string

	// armedAt is when the lease was last set or re-armed; progressAt is when
	// the relay last reported progress on this dispatch (RenewLease). The
	// hub's expiry sweep re-arms an expired lease a live connection still
	// holds only while progressAt stays ahead of armedAt, so a relay that
	// has gone quiet cannot hold its dispatch forever
	// (hivecommons/hive#24852).
	armedAt    time.Time
	progressAt time.Time
	// releasedAt is when the dispatch's lease was released (zero if never).
	// The lease pointer itself is cleared on release, so this stamp is what
	// keeps liveAt from reading the dispatch as a fresh unleased handout
	// inside the acceptance window after ReleaseLease.
	releasedAt time.Time
}

// LogFunc receives one line per enqueue/dispatch/dequeue/overflow.
type LogFunc func(event, user string, d Dispatch, queued int)

// Scheduler is the global fix queue. Safe for concurrent use.
type Scheduler struct {
	mu   sync.Mutex
	opts Options
	// Global queue (not per-contributor).
	queue    []Item
	inflight []*dispatch
	// preempted is true while a preemption is in flight (preempt mode allows one).
	preempted bool
	// focusUntil protects the resumed primary after a preemption completes.
	focusUntil time.Time
	seq        int
	onLog      LogFunc
}

// New returns an empty scheduler.
func New(opts Options) *Scheduler {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.MinFocusWindow <= 0 {
		opts.MinFocusWindow = DefaultMinFocusWindow
	}
	if opts.Epoch = strings.TrimSpace(opts.Epoch); opts.Epoch == "" {
		opts.Epoch = newEpoch(opts.Now)
	}
	if opts.Pressure == nil {
		opts.Pressure = cipressure.Default
	}
	return &Scheduler{opts: opts}
}

// newEpoch returns a short random scheduler epoch. Should the system's
// random source fail, the clock still separates one hub process from the
// next.
func newEpoch(now func() time.Time) string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return strconv.FormatInt(now().UnixNano(), 36)
}

// Epoch is the scheduler's dispatch-ID epoch (see Options.Epoch).
func (s *Scheduler) Epoch() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opts.Epoch
}

// SetLogger installs the enqueue/dequeue hook.
func (s *Scheduler) SetLogger(fn LogFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onLog = fn
}

// SetMinFocusWindow updates the focus window (config reload); d <= 0 is ignored.
func (s *Scheduler) SetMinFocusWindow(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d > 0 {
		s.opts.MinFocusWindow = d
	}
}

// Enqueue adds (or refreshes) a red PR to the global queue. It returns true
// when the item was new. An item already queued or in flight is refreshed in
// place (new head, same fix session) and keeps its place.
func (s *Scheduler) Enqueue(user string, it Item) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.opts.Closeness != nil {
		it.Closeness = s.opts.Closeness(it.Repo, it.Number)
	}
	key := it.Key()
	for _, d := range s.inflight {
		if old, ok := d.items[key]; ok {
			it.EnqueuedAt, it.Attempts, it.NotBefore = old.EnqueuedAt, old.Attempts, old.NotBefore
			it.HandedHead, it.HeadUnread = old.HandedHead, old.HeadUnread
			d.items[key] = it
			return false
		}
	}
	for i, q := range s.queue {
		if q.Key() == key {
			it.EnqueuedAt, it.Attempts, it.NotBefore = q.EnqueuedAt, q.Attempts, q.NotBefore
			s.queue[i] = it
			sortQueue(s.queue)
			return false
		}
	}
	it.EnqueuedAt = s.opts.Now()
	s.queue = append(s.queue, it)
	sortQueue(s.queue)
	s.log("enqueue", "", Dispatch{Items: []Item{it}}, len(s.queue))
	return true
}

// NoteHandOut keeps on in-flight dispatch id the head each of items was handed
// out at (Item.HandedHead and Item.HeadUnread), for a caller that rebuilds the
// task from the dispatch.
func (s *Scheduler) NoteHandOut(id string, items []Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.inflight {
		if d.id != id {
			continue
		}
		for _, it := range items {
			if old, ok := d.items[it.Key()]; ok {
				old.HandedHead, old.HeadUnread = it.HandedHead, it.HeadUnread
				d.items[it.Key()] = old
			}
		}
	}
}

// sortQueue orders the queue the way the lane offers it: the OLDEST PR first,
// whether it failed CI or review. Age is the operator's priority signal, so a
// review-requested PR is no longer lifted above an older CI-red one — it only
// breaks a tie between two items of the same age. A PR's age is its own
// creation age (OpenedAt), not the age of its failing head: the head moves on
// every push, including an attempted fix, and would keep resetting the age.
// The same comparator is mirrored by the lane's unclaimed order
// (pkg/dashboard/unclaimed_order.go).
func sortQueue(q []Item) {
	sort.SliceStable(q, func(i, j int) bool {
		if !q[i].OpenedAt.Equal(q[j].OpenedAt) {
			return q[i].OpenedAt.Before(q[j].OpenedAt)
		}
		if q[i].HumanChangesRequested != q[j].HumanChangesRequested {
			return q[i].HumanChangesRequested
		}
		return q[i].Number < q[j].Number
	})
}

// Remove drops a PR from the global queue or in-flight set (it went green, was
// closed, or left stage 072). It returns true when a slot was freed. The
// log line says "unspecified"; callers that know why use RemoveFor.
func (s *Scheduler) Remove(user, repo string, number int) bool {
	return s.RemoveFor(user, repo, number, ReasonUnspecified)
}

// RemoveQueued drops only the previewed item. A nudge can replace it or a
// concurrent dispatch can take it while the hub is reading the PR.
func (s *Scheduler) RemoveQueued(user string, checked Item, reason string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.queue, checked); i >= 0 {
		s.queue = slices.Delete(s.queue, i, i+1)
		s.log("remove", "", Dispatch{Items: []Item{checked}, Reason: reason}, len(s.queue))
		return true
	}
	return false
}

// RemoveQueuedFor is RemoveFor that touches the pending queue only: an
// in-flight dispatch carrying repo#number keeps its items and settles on its
// own, so a caller withdrawing queued work (an operator's release to the
// unclaimed queue, hivecommons/hive#25040) never recalls mid-run work. It
// returns true when a queued item was removed.
func (s *Scheduler) RemoveQueuedFor(user, repo string, number int, reason string) bool {
	if reason = strings.TrimSpace(reason); reason == "" {
		reason = ReasonUnspecified
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := Key(repo, number)
	for i, q := range s.queue {
		if q.Key() == key {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			s.log("remove", "", Dispatch{Items: []Item{q}, Reason: reason}, len(s.queue))
			return true
		}
	}
	return false
}

// RemoveFor is Remove with the cause logged on the "remove" line (and on the
// "dequeue" line when it empties a dispatch), so no removal is silent.
func (s *Scheduler) RemoveFor(user, repo string, number int, reason string) bool {
	if reason = strings.TrimSpace(reason); reason == "" {
		reason = ReasonUnspecified
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := Key(repo, number)
	for i, q := range s.queue {
		if q.Key() == key {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			s.log("remove", "", Dispatch{Items: []Item{q}, Reason: reason}, len(s.queue))
			return false
		}
	}
	for i, d := range s.inflight {
		if it, ok := d.items[key]; ok {
			delete(d.items, key)
			s.log("remove", "", Dispatch{ID: d.id, Mode: d.mode, Items: []Item{it}, Reason: reason}, len(s.queue))
			if len(d.items) == 0 {
				s.inflight = append(s.inflight[:i], s.inflight[i+1:]...)
				s.settle(d, reason)
				return true
			}
			return false
		}
	}
	return false
}

// settle records a finished dispatch: a completed preemption starts the
// focus window for the resumed primary task. reason goes on the "dequeue"
// line.
func (s *Scheduler) settle(d *dispatch, reason string) {
	if d.mode == ModePreempt {
		s.preempted = false
		s.focusUntil = s.opts.Now().Add(s.opts.MinFocusWindow)
	}
	out := d.public()
	out.Reason = reason
	s.log("dequeue", "", out, len(s.queue))
}

// Complete marks the fix session covering repo#number done (the relay
// reported task_complete/failed). The whole coalesced dispatch is settled.
// It returns true when a slot was freed.
func (s *Scheduler) Complete(user, repo string, number int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := Key(repo, number)
	for i, d := range s.inflight {
		if _, ok := d.items[key]; ok {
			s.inflight = append(s.inflight[:i], s.inflight[i+1:]...)
			s.settle(d, ReasonFixFinished)
			return true
		}
	}
	return false
}

// CompleteDispatch settles a dispatch by id.
func (s *Scheduler) CompleteDispatch(user, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, d := range s.inflight {
		if d.id == id {
			s.inflight = append(s.inflight[:i], s.inflight[i+1:]...)
			s.settle(d, ReasonFixFinished)
			return true
		}
	}
	return false
}

// Requeue settles a dispatch the relay reported failed and puts its items
// back in the queue (keeping their place by age) with Attempts incremented
// and NotBefore = now+backoff, so an interrupt does not hand the same fix
// straight back to a relay that just refused it. It returns the requeued
// items; nil when id is not in flight.
func (s *Scheduler) Requeue(user, id string, backoff time.Duration) []Item {
	return s.unwind(id, backoff, true, true, "requeue", ReasonRelayFailed)
}

// Return is Requeue for a dispatch the relay never started because it was
// not free to take it (busy, or polling another hive): the items go back
// with the same backoff but Attempts unchanged, so a refusal that says
// nothing about the fix never moves a PR toward the relay hand-off limit.
func (s *Scheduler) Return(user, id string, backoff time.Duration) []Item {
	return s.unwind(id, backoff, false, true, "return", ReasonRelayNotFree)
}

// Release puts an in-flight dispatch back at the head of the global queue
// without counting an attempt or booking a backoff: the relay never reported
// on it (its socket dropped, or it asked for new work while the dispatch was
// still booked), so nothing about the PR itself failed. nil when id is not
// in flight.
func (s *Scheduler) Release(user, id string) []Item {
	return s.unwind(id, 0, false, false, "release", ReasonRelayNeverReplied)
}

// Drop settles an in-flight dispatch the relay declined before starting it
// (task_declined, hivecommons/hive#22629) and leaves its items out of the
// queue: a decline such as out_of_contributor_scope says the work does not
// belong on this contributor, so putting it back would hand it straight to the
// same relay again. No attempt is counted and no focus window is started.
// The PR's stage engine re-nudges it if it still needs a fix, which can reach
// the same relay again (Drop records no per-relay decline). It returns the
// dropped items; nil when id is not in flight.
func (s *Scheduler) Drop(user, id string) []Item {
	return s.DropTarget(user, id, nil)
}

// DropTarget settles a declined assignment, but requeues its other PRs and
// any changed head or cause for the declined PR. Nil drops the whole batch.
func (s *Scheduler) DropTarget(user, id string, target *Item) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, d := range s.inflight {
		if d.id != id {
			continue
		}
		s.inflight = append(s.inflight[:i], s.inflight[i+1:]...)
		if d.mode == ModePreempt {
			// The primary was never parked: no focus window.
			s.preempted = false
		}
		out := d.public()
		if target != nil {
			out.Items = slices.DeleteFunc(out.Items, func(it Item) bool {
				if it.Key() == target.Key() && it.Cause == target.Cause && (it.HeadSHA == "" || strings.EqualFold(it.HeadSHA, target.HeadSHA)) {
					return false
				}
				s.queue = append(s.queue, it)
				return true
			})
			sortQueue(s.queue)
		}
		out.Reason = ReasonRelayDeclined
		s.log("drop", "", out, len(s.queue))
		return out.Items
	}
	return nil
}

func (s *Scheduler) unwind(id string, backoff time.Duration, countAttempt, backOff bool, event, reason string) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, d := range s.inflight {
		if d.id != id {
			continue
		}
		s.inflight = append(s.inflight[:i], s.inflight[i+1:]...)
		if d.mode == ModePreempt {
			// The primary was never parked for long: no focus window.
			s.preempted = false
		}
		out := d.public().Items
		notBefore := s.opts.Now().Add(backoff)
		for j := range out {
			if countAttempt {
				out[j].Attempts++
			}
			if backOff {
				out[j].NotBefore = notBefore
			}
			s.queue = append(s.queue, out[j])
		}
		sortQueue(s.queue)
		s.log(event, "", Dispatch{ID: d.id, Mode: d.mode, Items: out, Reason: reason}, len(s.queue))
		return out
	}
	return nil
}

// Dispatch tries to hand out the next fix while a primary task is running.
// It returns nil when nothing may be dispatched now: empty queue, all slots
// busy, a preemption still in flight, the resumed primary's focus window
// has not elapsed, or the queue head is backing off after a failed dispatch.
// The returned Dispatch's Mode is spawn or preempt.
func (s *Scheduler) Dispatch(user string, cap Capacity) *Dispatch {
	return s.DispatchChecked(user, cap, false, nil)
}

// Accept reports whether the asking relay may be offered it. It runs with the
// scheduler's lock held: no I/O, and no call back into the scheduler. nil
// accepts everything (hivecommons/hive#25016).
type Accept func(it Item) bool

// takes reports whether accept admits it; a nil Accept takes everything.
func (a Accept) takes(it Item) bool { return a == nil || a(it) }

// headLocked returns the index of the item the next dispatch hands out.
// Without CI pressure that is the queue head. Items whose repo is saturated
// compete by closeness to merge (age-boosted from EnqueuedAt); a parked item
// is skipped, and items of unsaturated repos keep their queue order ahead of
// any admitted pressured item. An item accept rejects is skipped too, so a
// PR one relay cannot take never hides the PRs behind it from that relay.
// ok is false when every item is parked or rejected.
func (s *Scheduler) headLocked(accept Accept) (idx int, ok bool) {
	now, boost := s.opts.Now(), s.opts.Pressure.AgeBoost()
	best, bestTier := -1, cipressure.Tier(-1)
	for i, q := range s.queue {
		if !accept.takes(q) {
			continue
		}
		tier := cipressure.Tier(-1) // unsaturated: ahead of every tier
		if s.opts.Pressure.Saturated(q.Repo) {
			if s.parkedItemLocked(q) {
				continue
			}
			tier = cipressure.Effective(q.Closeness, now.Sub(q.EnqueuedAt), boost)
		}
		if best < 0 || tier < bestTier {
			best, bestTier = i, tier
		}
	}
	return best, best >= 0
}

// parkedItemLocked reports whether q is held back under CI pressure: its
// repo is saturated and q is not admitted. A parked item is never handed
// out, neither as the dispatch head nor coalesced into another's task.
func (s *Scheduler) parkedItemLocked(q Item) bool {
	return s.opts.Pressure.Saturated(q.Repo) &&
		!cipressure.Admitted(q.Closeness, s.opts.Now().Sub(q.EnqueuedAt), s.opts.Pressure.AgeBoost())
}

// parkedLocked lists the keys headLocked skips as parked.
func (s *Scheduler) parkedLocked() []string {
	var out []string
	for _, q := range s.queue {
		if s.parkedItemLocked(q) {
			out = append(out, q.Key())
		}
	}
	return out
}

// heldLocked counts the in-flight dispatches that occupy cap's slots: the
// count the asking connection supplied, else the asking contributor's own,
// else all of them when cap names no holder (hivecommons/hive#25905).
func (s *Scheduler) heldLocked(cap Capacity) int {
	if cap.Held != nil {
		return max(*cap.Held, 0)
	}
	if cap.Holder == "" {
		return len(s.inflight)
	}
	n := 0
	for _, d := range s.inflight {
		if d.holder == cap.Holder {
			n++
		}
	}
	return n
}

// HeldBy returns how many in-flight dispatches the contributor holds.
func (s *Scheduler) HeldBy(holder string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heldLocked(Capacity{Holder: holder})
}

// dispatchableLocked holds the guards of Dispatch (boundary=false) and
// DispatchAtBoundary (boundary=true). The NotBefore test reads the head the
// accept-filtered queue would hand this relay, so another relay's backing-off
// PR does not hold this one up.
func (s *Scheduler) dispatchableLocked(cap Capacity, boundary bool, accept Accept) bool {
	h, ok := s.headLocked(accept)
	if !ok {
		return false
	}
	if boundary {
		return s.heldLocked(cap) < cap.BoundarySlots()
	}
	if s.heldLocked(cap) >= cap.Slots() || s.opts.Now().Before(s.queue[h].NotBefore) {
		return false
	}
	return cap.Mode() != ModePreempt || (!s.preempted && !s.opts.Now().Before(s.focusUntil))
}

// Next returns the items the next Dispatch (boundary=false) or
// DispatchAtBoundary (boundary=true) would hand out, without taking them:
// the caller can check them before they leave the queue. nil when that call
// would return nil.
func (s *Scheduler) Next(user string, cap Capacity, boundary bool) []Item {
	return s.NextFor(cap, boundary, nil)
}

// NextFor is Next with an Accept filter: only items the asking relay may be
// offered are previewed, as the dispatch head and as coalesced partners
// (hivecommons/hive#25016).
func (s *Scheduler) NextFor(cap Capacity, boundary bool, accept Accept) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nextLocked(cap, boundary, accept)
}

func (s *Scheduler) nextLocked(cap Capacity, boundary bool, accept Accept) []Item {
	if !s.dispatchableLocked(cap, boundary, accept) {
		return nil
	}
	h, _ := s.headLocked(accept)
	head := s.queue[h]
	out := []Item{head}
	for i, q := range s.queue {
		if i != h && coalesces(head, q) && !s.parkedItemLocked(q) && accept.takes(q) {
			out = append(out, q)
		}
	}
	return out
}

// coalesces reports whether queued item q joins head's fix task. A rerouted
// PR (another author's) never shares a task with the owner's own PRs: its
// prompt differs.
func coalesces(head, q Item) bool {
	return head.Cause.coalescable() && q.Cause == head.Cause && !head.Rerouted() && !q.Rerouted()
}

// DispatchAtBoundary hands out the next fix when a relay asked for its
// next task (nothing is running, so nothing is interrupted). Fixes are
// served before any new issue; preemption rules do not apply. nil when the
// queue is empty or the whole capacity is busy.
func (s *Scheduler) DispatchAtBoundary(user string, cap Capacity) *Dispatch {
	return s.DispatchChecked(user, cap, true, nil)
}

// DispatchChecked books the items from Next only if the preview still
// matches, including coalesced PRs and their heads. Nil skips the comparison.
func (s *Scheduler) DispatchChecked(user string, cap Capacity, boundary bool, checked []Item) *Dispatch {
	return s.DispatchCheckedFor(user, cap, boundary, checked, nil)
}

// DispatchCheckedFor is DispatchChecked with an Accept filter: the preview
// and the pop both see only items the asking relay may be offered
// (hivecommons/hive#25016). The checked slice must come from NextFor with
// the same filter.
func (s *Scheduler) DispatchCheckedFor(user string, cap Capacity, boundary bool, checked []Item, accept Accept) *Dispatch {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.nextLocked(cap, boundary, accept)
	if len(next) == 0 || (checked != nil && !slices.Equal(checked, next)) {
		return nil
	}
	mode := cap.Mode()
	if boundary {
		mode = ModeBoundary
	}
	return s.pop(user, mode, cap.Holder, next)
}

// BackingOff reports whether the dispatch head (see headLocked) is still
// waiting out the backoff of a failed or returned dispatch (Item.NotBefore).
// DispatchAtBoundary ignores the backoff, since a relay that asked for work
// is free to take it; a caller that pushes a fix to an idle relay that did
// not ask checks it first, as Dispatch does (hivecommons/hive#22732).
func (s *Scheduler) BackingOff(user string) bool {
	return s.BackingOffFor(nil)
}

// BackingOffFor is BackingOff for the head the accept-filtered queue would
// hand this relay: another relay's backing-off PR does not hold this one up
// (hivecommons/hive#25016).
func (s *Scheduler) BackingOffFor(accept Accept) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.headLocked(accept)
	return ok && s.opts.Now().Before(s.queue[h].NotBefore)
}

// pop takes the dispatch head (see headLocked) plus every queued item
// sharing its cause that is not parked.
func (s *Scheduler) pop(user string, mode Mode, holder string, next []Item) *Dispatch {
	d := &dispatch{mode: mode, holder: holder, items: make(map[string]Item, len(next)), at: s.opts.Now()}
	for _, q := range next {
		d.items[q.Key()] = q
	}
	s.queue = slices.DeleteFunc(s.queue, func(q Item) bool {
		_, taken := d.items[q.Key()]
		return taken
	})
	s.seq++
	d.id = "fix-" + s.opts.Epoch + "-" + strconv.Itoa(s.seq)
	if mode == ModePreempt {
		s.preempted = true
	}
	s.inflight = append(s.inflight, d)
	out := d.public()
	s.log("dispatch", user, out, len(s.queue))
	return &out
}

// Restore books d, which an earlier scheduler handed out and whose relay is
// still working on it, as in flight under its own ID, with a new lease for
// relayID. Queued copies of its PRs leave the queue. It refuses a dispatch
// without an ID, holder or items, one that is already in flight, and one with
// a PR another dispatch is working on.
func (s *Scheduler) Restore(d Dispatch, relayID string, ttl time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if d.ID == "" || strings.TrimSpace(d.Holder) == "" || len(d.Items) == 0 {
		return false
	}
	items := make(map[string]Item, len(d.Items))
	for _, it := range d.Items {
		items[it.Key()] = it
	}
	for _, f := range s.inflight {
		if f.id == d.ID {
			return false
		}
		for key := range items {
			if _, taken := f.items[key]; taken {
				return false
			}
		}
	}
	s.queue = slices.DeleteFunc(s.queue, func(q Item) bool {
		_, taken := items[q.Key()]
		return taken
	})
	now := s.opts.Now()
	r := &dispatch{
		id: d.ID, mode: d.Mode, items: items, at: d.At, armedAt: now,
		holder: strings.ToLower(d.Holder),
		lease:  &Lease{Owner: d.Holder, RelayID: relayID, ExpiresAt: now.Add(ttl)},
	}
	if d.Mode == ModePreempt {
		s.preempted = true
	}
	s.inflight = append(s.inflight, r)
	s.log("restore", d.Holder, r.public(), len(s.queue))
	return true
}

func (d *dispatch) public() Dispatch {
	items := make([]Item, 0, len(d.items))
	for _, it := range d.items {
		items = append(items, it)
	}
	sortQueue(items)
	return Dispatch{ID: d.id, Mode: d.mode, Items: items, Holder: d.holder, At: d.at, Lease: d.lease}
}

// Overflow removes and returns queued items that have waited longer
// than grace: pressure relief, the hive adopts them (stage 074) instead of
// interrupting the contributor.
func (s *Scheduler) Overflow(user string, grace time.Duration) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now()
	var out []Item
	rest := s.queue[:0:0]
	for _, q := range s.queue {
		if now.Sub(q.EnqueuedAt) >= grace {
			out = append(out, q)
			continue
		}
		rest = append(rest, q)
	}
	s.queue = rest
	if len(out) > 0 {
		s.log("overflow", "", Dispatch{Items: out, Reason: ReasonOverflow}, len(s.queue))
	}
	return out
}

// Pending reports whether there are queued fixes (so new work must wait).
func (s *Scheduler) Pending(user string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queue) > 0
}

// Status returns the global queue depth and in-flight count.
func (s *Scheduler) Status(user string, cap Capacity) Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{Slots: cap.Slots(), Mode: string(cap.Mode())}
	st.Queued = len(s.queue)
	for _, q := range s.queue {
		st.Pending = append(st.Pending, q.Key())
	}
	st.Parked = s.parkedLocked()
	for _, d := range s.inflight {
		st.InFlight += len(d.items)
	}
	if s.opts.Now().Before(s.focusUntil) {
		fu := s.focusUntil
		st.FocusUntil = &fu
	}
	return st
}

// Queued returns the global queued items in dispatch order.
func (s *Scheduler) Queued(user string) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Item(nil), s.queue...)
}

// InFlight returns the dispatches currently running.
func (s *Scheduler) InFlight(user string) []Dispatch {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Dispatch, 0, len(s.inflight))
	for _, d := range s.inflight {
		out = append(out, d.public())
	}
	return out
}

// LiveInFlight returns the dispatches somebody is actually working at now:
// one whose lease is live, or one handed out within unleasedGrace that its
// relay has not leased yet. InFlight is the raw scheduler view; this is the
// honest one, and the difference matters because an entry is not removed
// when it dies. ReleaseExpiredLeases has no caller (an expired lease is
// reported, never settled), so a relay that dropped its socket, died, or
// never came back left its dispatch in s.inflight for the life of the
// process. Read raw, that dispatch kept answering "the lane holds the
// rework" for hours, and every takeover surface — Adopt now, Reroute,
// Release to the fix queue — stayed disabled on a PR nobody was working
// (hivecommons/hive#25168: a dispatch handed out at 10:51, never leased and
// never pushed, held PR #25168's adoption until an operator was paged).
//
// unleasedGrace is the acceptance window: how long a relay has to take a
// dispatch it was handed before it counts as unattended. The dashboard's
// call sites pass the hub.rework_accept_window_s window (default 60s), the same
// knob that times the claims rework call. A non-positive value, which is what
// the knob's "off" setting 0 resolves to, falls back to DefaultLeaseTTL so a
// zero window cannot resurrect the forever hold.
func (s *Scheduler) LiveInFlight(now time.Time, unleasedGrace time.Duration) []Dispatch {
	if unleasedGrace <= 0 {
		unleasedGrace = DefaultLeaseTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Dispatch, 0, len(s.inflight))
	for _, d := range s.inflight {
		if !d.liveAt(now, unleasedGrace) {
			continue
		}
		out = append(out, d.public())
	}
	return out
}

// InFlightHolder is the liveness predicate a stale-in-flight sweep applies to
// a dispatch's holder: true means the named worker still has live presence.
// A nil predicate disables the presence leg (a scheduler with no hub to ask).
type InFlightHolder func(holder string) bool

// SweepStaleInFlight releases every dispatch nobody is working and returns
// what it released. "Being worked" is the same reading LiveInFlight uses —
// a live lease, or a dispatch handed out inside unleasedGrace — PLUS a live
// holder: the dispatch names a holder and, when alive is non-nil, that holder
// still has live presence. Anything else is not in flight (hivecommons/hive#25724):
//
//   - a lease that lapsed while its holder was absent (the existing expired
//     lease sweep handles the lease, this handles the record);
//   - a dispatch handed out and never leased past the acceptance window;
//   - a dispatch whose lease is still open but whose holder's presence
//     expired mid-item (a dropped relay whose socket teardown has not run).
//
// The released items go back to the global queue. A dispatch nobody ever
// leased goes back with no attempt counted and no backoff: no worker started
// it, nothing about the PR failed, and the next dispatch may offer it
// immediately. Neither does a dispatch whose holder is still present and only
// lost the relay lane that owned it (a dropped socket it reconnected from):
// that was never an attempt. A dispatch whose lease WAS taken and whose
// holder has no live presence is different: a worker accepted the fix and
// then vanished mid-item. That is counted exactly as an
// expired lease is (ReleaseExpiredLeases): Attempts is incremented and
// NotBefore set to now plus the retry backoff, so a PR that takes its worker
// down every time is not handed out again every sweep forever - the caller
// gives up on relay delivery at its attempt cap, as it does for a fix the
// relay reported failed. A dispatch that IS being worked — live by the scheduler's
// reading AND held by a live worker — is kept, so the sweep never opens the
// duplicate-work hole it exists to close. skip, when non-nil, names dispatch
// IDs a caller knows are mid-send and must not be recalled. owned, when
// non-nil, answers whether a live relay lane still owns the dispatch (by ID
// and by the relay the lease was bound to): presence is per-holder, and one
// login can run several relay lanes, so a holder that is online through one
// lane must not keep a dispatch the dropped lane owned (a nil owned keeps the
// holder-presence reading alone).
//
// The callbacks are never invoked while the scheduler mutex is held. alive and
// owned read the hub's presence and connection state (the hub lock, then each
// connection's own mutex), while a relay reporting task_progress holds its
// connection's mutex across RenewLease, which takes the scheduler mutex —
// calling either callback under s.mu is the AB-BA that wedges the scheduler
// and the hub together. The sweep therefore runs in three phases: it
// snapshots the candidates under the lock, judges them with the callbacks
// outside it, and applies the verdicts under the lock again, re-validating
// each one so a dispatch that became scheduler-live between the judgment and
// the apply (its relay took or re-armed the lease) is kept, never recalled.
func (s *Scheduler) SweepStaleInFlight(now time.Time, unleasedGrace time.Duration, alive InFlightHolder, skip func(id string) bool, owned func(id, relayID string) bool) []Dispatch {
	if unleasedGrace <= 0 {
		unleasedGrace = DefaultLeaseTTL
	}
	// Phase 1 — scheduler lock only: snapshot what needs judging. The
	// dispatch IDs are unique for the scheduler's life (epoch + sequence), so
	// a verdict keyed on an ID can only name the dispatch it was made for.
	type sweepCandidate struct {
		id        string
		holder    string
		relayID   string
		schedLive bool
	}
	s.mu.Lock()
	candidates := make([]sweepCandidate, 0, len(s.inflight))
	for _, d := range s.inflight {
		relayID := ""
		if d.lease != nil {
			relayID = d.lease.RelayID
		}
		candidates = append(candidates, sweepCandidate{
			id:        d.id,
			holder:    d.holder,
			relayID:   relayID,
			schedLive: d.liveAt(now, unleasedGrace) && strings.TrimSpace(d.holder) != "",
		})
	}
	s.mu.Unlock()

	// Phase 2 — no scheduler lock held: judge. A dispatch mid-send is never
	// recalled (#24085); one that is not live by the scheduler's own reading
	// needs no callback; the rest are worked only while their holder is live
	// and a live relay lane owns them.
	wasSchedLive := map[string]bool{}
	holderGone := map[string]bool{}
	release := map[string]bool{}
	for _, c := range candidates {
		if skip != nil && skip(c.id) {
			continue
		}
		if !c.schedLive {
			release[c.id] = true
			continue
		}
		holderLive := alive == nil || alive(c.holder)
		if holderLive && (owned == nil || owned(c.id, c.relayID)) {
			continue
		}
		wasSchedLive[c.id] = true
		holderGone[c.id] = !holderLive
		release[c.id] = true
	}

	// Phase 3 — scheduler lock again: apply. A dispatch the sweep did not
	// judge dead is kept; one judged dead only by the callbacks (its lease
	// was open and its holder absent) is released; one judged dead by the
	// scheduler's own reading is released only if it is STILL not live — a
	// lease taken or re-armed since the judgment means somebody just started
	// working it, and the next sweep judges that state instead.
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Dispatch
	kept := s.inflight[:0:0]
	for _, d := range s.inflight {
		if !release[d.id] {
			kept = append(kept, d)
			continue
		}
		if !wasSchedLive[d.id] && d.liveAt(now, unleasedGrace) && strings.TrimSpace(d.holder) != "" {
			kept = append(kept, d)
			continue
		}
		if d.lease != nil && holderGone[d.id] {
			// A worker took this dispatch and then vanished: one attempt,
			// with the backoff an expired lease books. A holder that is
			// still present and only lost the relay lane that owned the
			// dispatch (a dropped socket it reconnected from) is not
			// counted, as it never was.
			notBefore := now.Add(fixTaskRetryBackoff)
			for k, it := range d.items {
				it.Attempts++
				it.NotBefore = notBefore
				d.items[k] = it
			}
		}
		pub := d.public()
		pub.Reason = ReasonHolderNotLive
		if d.lease != nil && d.lease.ReleasedAt.IsZero() {
			d.lease.Reason = ReasonHolderNotLive
			d.lease.ReleasedAt = now
			d.lease.ReleasedBy = "scheduler"
		}
		pub.Lease = d.lease
		if d.mode == ModePreempt {
			// The primary was never parked: no focus window.
			s.preempted = false
		}
		for _, it := range d.items {
			s.queue = append(s.queue, it)
		}
		sortQueue(s.queue)
		// Same event word the relay-message Release uses: the dispatch leaves
		// in flight, and ReasonHolderNotLive says why.
		s.log("release", "", pub, len(s.queue))
		out = append(out, pub)
	}
	s.inflight = kept
	return out
}

// liveAt reports whether d is being worked at now. A lease is the relay's
// contract: released or expired means nobody holds the work. A dispatch
// whose lease was released is dead for good — without the releasedAt stamp
// it would fall through to the acceptance-window branch and read as live
// again while still young, resurrecting the hold ReleaseLease ended. A
// dispatch with no lease at all is live only inside the acceptance window
// after it was handed out — after that nobody took it.
func (d *dispatch) liveAt(now time.Time, unleasedGrace time.Duration) bool {
	if d.lease != nil {
		return d.lease.ReleasedAt.IsZero() && !d.lease.IsExpired(now)
	}
	if !d.releasedAt.IsZero() {
		// The lease was released: the relay finished or handed the work
		// back, so nobody is working this dispatch however young it is.
		return false
	}
	if d.at.IsZero() {
		// No handed-out stamp to age: refuse to hide work this scheduler
		// cannot date.
		return true
	}
	return !d.at.After(now) && now.Sub(d.at) <= unleasedGrace
}

// SetLease sets or renews the lease on a dispatch. It clamps the TTL to
// [LeaseTTLMin, LeaseTTLMax]. Returns true if the dispatch was found and the
// lease was set.
func (s *Scheduler) SetLease(user, dispatchID, owner, relayID string, ttl time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ttl < LeaseTTLMin {
		ttl = LeaseTTLMin
	}
	if ttl > LeaseTTLMax {
		ttl = LeaseTTLMax
	}
	for _, d := range s.inflight {
		if d.id == dispatchID {
			now := s.opts.Now()
			d.holder = strings.ToLower(owner)
			d.lease = &Lease{
				Owner:     owner,
				RelayID:   relayID,
				ExpiresAt: now.Add(ttl),
			}
			d.armedAt = now
			d.releasedAt = time.Time{}
			return true
		}
	}
	return false
}

// RenewLease records progress on a dispatch and renews its lease by
// extending its expiry. Returns true if the dispatch was found and the lease
// was renewed. Progress is recorded even when the lease can no longer be
// extended (expired or released): a report that raced the expiry is still
// proof the relay is alive, which the hub's expiry sweep reads through
// LeaseProgressSinceArm before re-arming (hivecommons/hive#24852).
func (s *Scheduler) RenewLease(user, dispatchID string, ttl time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ttl < LeaseTTLMin {
		ttl = LeaseTTLMin
	}
	if ttl > LeaseTTLMax {
		ttl = LeaseTTLMax
	}
	for _, d := range s.inflight {
		if d.id != dispatchID {
			continue
		}
		d.progressAt = s.opts.Now()
		if d.lease != nil && d.lease.IsActive(s.opts.Now()) {
			d.lease.ExpiresAt = s.opts.Now().Add(ttl)
			return true
		}
		return false
	}
	return false
}

// LeaseProgressSinceArm reports whether the relay reported progress on
// dispatchID since its lease was last set or re-armed. The hub's expiry
// sweep re-arms an expired lease a live connection still holds only while
// this stays true; a holder that has gone quiet is released instead of
// re-armed forever (hivecommons/hive#24852).
func (s *Scheduler) LeaseProgressSinceArm(user, dispatchID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.inflight {
		if d.id == dispatchID {
			return d.progressAt.After(d.armedAt)
		}
	}
	return false
}

// ReleaseLease releases the lease on a dispatch with the given reason and
// releaser identity. Returns the released lease, or nil if not found.
func (s *Scheduler) ReleaseLease(user, dispatchID, reason, releasedBy string) *Lease {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.inflight {
		if d.id == dispatchID && d.lease != nil {
			now := s.opts.Now()
			d.lease.Reason = reason
			d.lease.ReleasedAt = now
			d.lease.ReleasedBy = releasedBy
			released := d.lease
			d.lease = nil
			d.releasedAt = now
			return released
		}
	}
	return nil
}

// ExpiredLeases returns all expired leases. The caller should
// call ReleaseExpiredLeases to actually release them and requeue the items.
func (s *Scheduler) ExpiredLeases(user string) []*Dispatch {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now()
	var out []*Dispatch
	for _, d := range s.inflight {
		if d.lease != nil && d.lease.IsExpired(now) {
			pub := d.public()
			out = append(out, &pub)
		}
	}
	return out
}

// ReleaseExpiredLeases releases all expired leases and requeues
// their items. It returns the released leases with their items.
func (s *Scheduler) ReleaseExpiredLeases(user string) []*Lease {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.opts.Now()
	var released []*Lease
	var remaining []*dispatch
	for _, d := range s.inflight {
		if d.lease != nil && d.lease.IsExpired(now) {
			d.lease.Reason = "lease-expired"
			d.lease.ReleasedAt = now
			d.lease.ReleasedBy = "scheduler"
			released = append(released, d.lease)
			// Requeue items
			notBefore := now.Add(fixTaskRetryBackoff)
			for _, it := range d.items {
				it.NotBefore = notBefore
				it.Attempts++
				s.queue = append(s.queue, it)
			}
			sortQueue(s.queue)
			s.log("release-expired", "", Dispatch{ID: d.id, Mode: d.mode, Items: d.public().Items, Reason: "lease-expired"}, len(s.queue))
		} else {
			remaining = append(remaining, d)
		}
	}
	s.inflight = remaining
	return released
}

// fixTaskRetryBackoff is the backoff used when requeuing after lease expiry.
const fixTaskRetryBackoff = 5 * time.Minute

func (s *Scheduler) log(event, user string, d Dispatch, queued int) {
	if s.onLog != nil {
		s.onLog(event, user, d, queued)
	}
}
