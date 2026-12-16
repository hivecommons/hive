// Package fixqueue is the per-contributor red-PR fix scheduler behind
// stage/072-returned-to-contributor (hivecommons/hive#12436).
//
// The governing rule, in the operator's words: "contributors should clean up
// their mess before taking on new stuff". Every ordering decision the relay
// makes for a contributor — at a task boundary, on a dequeue, on a new-issue
// claim — asks this scheduler first. The scheduler only decides; it performs
// no I/O, so the dashboard hub (which owns the relay sockets) and the
// automerge stage engine (which owns the GitHub comments) stay the writers.
//
// Backpressure: a contributor with twenty PRs of which nineteen are red must
// not be interrupted beyond their advertised capacity for parallel work. At
// most Capacity.Slots() fix tasks are in flight per contributor; the rest wait
// in a per-contributor FIFO ordered by PR age (oldest first), with a human
// changes_requested outranking CI-red. Overflow that waits past its grace is
// handed back to the hive (Overflow) instead of interrupting the human.
//
// CI pressure (hivecommons/hive#22651): while an item's repo is saturated in
// enforce mode, the queue head is the item closest to merge (see
// pkg/cipressure) rather than the oldest, and items not admitted are parked
// in place until the level drops or the age boost admits them.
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

// Item is one red PR waiting for its author.
type Item struct {
	Repo     string
	Number   int
	HeadSHA  string
	Title    string
	URL      string
	OpenedAt time.Time
	Cause    Cause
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
	// At is when the dispatch was handed out (the contributor's relay took
	// the fix task); the stage tracker reads it as when the rework began.
	At time.Time
	// Reason is why the scheduler logged this event when it took items out
	// of a queue or a dispatch (remove, dequeue, requeue, return, release,
	// overflow): a RemoveFor caller's cause, or the scheduler's own. Empty
	// on a dispatch handed out to a relay.
	Reason string
	// Lease is who holds an in-flight dispatch and until when
	// (hivecommons/hive#24607); zero outside the in-flight set.
	Lease Lease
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
)

// Status is the per-contributor view exposed on the profile API.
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
	// LeaseTTL is how long a dispatched fix stays booked to its relay
	// without a renewal (hivecommons/hive#24607); clamped by
	// ClampDispatchLeaseTTL, zero means DefaultDispatchLeaseTTL.
	LeaseTTL time.Duration
}

// DefaultMinFocusWindow is contribute.min_focus_window's default.
const DefaultMinFocusWindow = 30 * time.Minute

type dispatch struct {
	id    string
	mode  Mode
	items map[string]Item
	at    time.Time
	lease Lease
}

type contributor struct {
	queue    []Item
	inflight []*dispatch
	// preempted is true while a preemption is in flight (preempt mode allows one).
	preempted bool
	// focusUntil protects the resumed primary after a preemption completes.
	focusUntil time.Time
	seq        int
}

// LogFunc receives one line per enqueue/dispatch/dequeue/overflow.
type LogFunc func(event, user string, d Dispatch, queued int)

// Scheduler is the per-contributor fix queue. Safe for concurrent use.
type Scheduler struct {
	mu    sync.Mutex
	opts  Options
	by    map[string]*contributor
	onLog LogFunc
	// releases are the hive-lane releases of expired leases, by item key
	// (ReleaseToHive).
	releases map[string]Release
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
	opts.LeaseTTL = ClampDispatchLeaseTTL(opts.LeaseTTL)
	return &Scheduler{opts: opts, by: map[string]*contributor{}}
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

func norm(user string) string { return strings.ToLower(strings.TrimSpace(user)) }

func (s *Scheduler) get(user string) *contributor {
	c := s.by[norm(user)]
	if c == nil {
		c = &contributor{}
		s.by[norm(user)] = c
	}
	return c
}

// Enqueue adds (or refreshes) a red PR for user. It returns true when the
// item was new. An item already queued or in flight is refreshed in place
// (new head, same fix session) and keeps its place.
func (s *Scheduler) Enqueue(user string, it Item) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.get(user)
	if s.opts.Closeness != nil {
		it.Closeness = s.opts.Closeness(it.Repo, it.Number)
	}
	s.clearReleaseLocked(it, false)
	key := it.Key()
	for _, d := range c.inflight {
		if old, ok := d.items[key]; ok {
			it.EnqueuedAt, it.Attempts, it.NotBefore = old.EnqueuedAt, old.Attempts, old.NotBefore
			d.items[key] = it
			return false
		}
	}
	for i, q := range c.queue {
		if q.Key() == key {
			it.EnqueuedAt, it.Attempts, it.NotBefore = q.EnqueuedAt, q.Attempts, q.NotBefore
			c.queue[i] = it
			sortQueue(c.queue)
			return false
		}
	}
	it.EnqueuedAt = s.opts.Now()
	c.queue = append(c.queue, it)
	sortQueue(c.queue)
	s.log("enqueue", user, Dispatch{Items: []Item{it}}, len(c.queue))
	return true
}

// sortQueue orders human changes_requested first, then oldest PR first.
func sortQueue(q []Item) {
	sort.SliceStable(q, func(i, j int) bool {
		if q[i].HumanChangesRequested != q[j].HumanChangesRequested {
			return q[i].HumanChangesRequested
		}
		if !q[i].OpenedAt.Equal(q[j].OpenedAt) {
			return q[i].OpenedAt.Before(q[j].OpenedAt)
		}
		return q[i].Number < q[j].Number
	})
}

// Remove drops a PR from user's queue or in-flight set (it went green, was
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
	if c := s.by[norm(user)]; c != nil {
		if i := slices.Index(c.queue, checked); i >= 0 {
			c.queue = slices.Delete(c.queue, i, i+1)
			s.log("remove", user, Dispatch{Items: []Item{checked}, Reason: reason}, len(c.queue))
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
	c, ok := s.by[norm(user)]
	if !ok {
		return false
	}
	key := Key(repo, number)
	for i, q := range c.queue {
		if q.Key() == key {
			c.queue = append(c.queue[:i], c.queue[i+1:]...)
			s.log("remove", user, Dispatch{Items: []Item{q}, Reason: reason}, len(c.queue))
			return false
		}
	}
	for i, d := range c.inflight {
		if it, ok := d.items[key]; ok {
			delete(d.items, key)
			s.log("remove", user, Dispatch{ID: d.id, Mode: d.mode, Items: []Item{it}, Reason: reason}, len(c.queue))
			if len(d.items) == 0 {
				c.inflight = append(c.inflight[:i], c.inflight[i+1:]...)
				s.settle(user, c, d, reason)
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
func (s *Scheduler) settle(user string, c *contributor, d *dispatch, reason string) {
	if d.mode == ModePreempt {
		c.preempted = false
		c.focusUntil = s.opts.Now().Add(s.opts.MinFocusWindow)
	}
	out := d.public()
	out.Reason = reason
	s.log("dequeue", user, out, len(c.queue))
}

// Complete marks the fix session covering repo#number done (the relay
// reported task_complete/failed). The whole coalesced dispatch is settled.
// It returns true when a slot was freed.
func (s *Scheduler) Complete(user, repo string, number int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.by[norm(user)]
	if !ok {
		return false
	}
	key := Key(repo, number)
	for i, d := range c.inflight {
		if _, ok := d.items[key]; ok {
			c.inflight = append(c.inflight[:i], c.inflight[i+1:]...)
			s.settle(user, c, d, ReasonFixFinished)
			return true
		}
	}
	return false
}

// CompleteDispatch settles a dispatch by id.
func (s *Scheduler) CompleteDispatch(user, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.by[norm(user)]
	if !ok {
		return false
	}
	for i, d := range c.inflight {
		if d.id == id {
			c.inflight = append(c.inflight[:i], c.inflight[i+1:]...)
			s.settle(user, c, d, ReasonFixFinished)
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
	return s.unwind(user, id, backoff, true, true, "requeue", ReasonRelayFailed)
}

// Return is Requeue for a dispatch the relay never started because it was
// not free to take it (busy, or polling another hive): the items go back
// with the same backoff but Attempts unchanged, so a refusal that says
// nothing about the fix never moves a PR toward the relay hand-off limit.
func (s *Scheduler) Return(user, id string, backoff time.Duration) []Item {
	return s.unwind(user, id, backoff, false, true, "return", ReasonRelayNotFree)
}

// Release puts an in-flight dispatch back at the head of user's queue
// without counting an attempt or booking a backoff: the relay never reported
// on it (its socket dropped, or it asked for new work while the dispatch was
// still booked), so nothing about the PR itself failed. nil when id is not
// in flight.
func (s *Scheduler) Release(user, id string) []Item {
	return s.unwind(user, id, 0, false, false, "release", ReasonRelayNeverReplied)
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
	c, ok := s.by[norm(user)]
	if !ok {
		return nil
	}
	for i, d := range c.inflight {
		if d.id != id {
			continue
		}
		c.inflight = append(c.inflight[:i], c.inflight[i+1:]...)
		if d.mode == ModePreempt {
			// The primary was never parked: no focus window.
			c.preempted = false
		}
		out := d.public()
		if target != nil {
			out.Items = slices.DeleteFunc(out.Items, func(it Item) bool {
				if it.Key() == target.Key() && it.Cause == target.Cause && (it.HeadSHA == "" || strings.EqualFold(it.HeadSHA, target.HeadSHA)) {
					return false
				}
				c.queue = append(c.queue, it)
				return true
			})
			sortQueue(c.queue)
		}
		out.Reason = ReasonRelayDeclined
		s.log("drop", user, out, len(c.queue))
		return out.Items
	}
	return nil
}

func (s *Scheduler) unwind(user, id string, backoff time.Duration, countAttempt, backOff bool, event, reason string) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.by[norm(user)]
	if !ok {
		return nil
	}
	for i, d := range c.inflight {
		if d.id != id {
			continue
		}
		c.inflight = append(c.inflight[:i], c.inflight[i+1:]...)
		if d.mode == ModePreempt {
			// The primary was never parked for long: no focus window.
			c.preempted = false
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
			c.queue = append(c.queue, out[j])
		}
		sortQueue(c.queue)
		s.log(event, user, Dispatch{ID: d.id, Mode: d.mode, Items: out, Reason: reason}, len(c.queue))
		return out
	}
	return nil
}

// Dispatch tries to hand user the next fix while a primary task is running.
// It returns nil when nothing may be dispatched now: empty queue, all slots
// busy, a preemption still in flight, the resumed primary's focus window
// has not elapsed, or the queue head is backing off after a failed dispatch.
// The returned Dispatch's Mode is spawn or preempt.
func (s *Scheduler) Dispatch(user string, cap Capacity) *Dispatch {
	return s.DispatchChecked(user, cap, false, nil)
}

// headLocked returns the index of the item the next dispatch hands out.
// Without CI pressure that is the queue head. Items whose repo is saturated
// compete by closeness to merge (age-boosted from EnqueuedAt); a parked item
// is skipped, and items of unsaturated repos keep their queue order ahead of
// any admitted pressured item. ok is false when every item is parked.
func (s *Scheduler) headLocked(c *contributor) (idx int, ok bool) {
	now, boost := s.opts.Now(), s.opts.Pressure.AgeBoost()
	best, bestTier := -1, cipressure.Tier(-1)
	for i, q := range c.queue {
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
func (s *Scheduler) parkedLocked(c *contributor) []string {
	var out []string
	for _, q := range c.queue {
		if s.parkedItemLocked(q) {
			out = append(out, q.Key())
		}
	}
	return out
}

// dispatchableLocked holds the guards of Dispatch (boundary=false) and
// DispatchAtBoundary (boundary=true).
func (s *Scheduler) dispatchableLocked(c *contributor, cap Capacity, boundary bool) bool {
	h, ok := s.headLocked(c)
	if !ok {
		return false
	}
	if boundary {
		return len(c.inflight) < cap.BoundarySlots()
	}
	if len(c.inflight) >= cap.Slots() || s.opts.Now().Before(c.queue[h].NotBefore) {
		return false
	}
	return cap.Mode() != ModePreempt || (!c.preempted && !s.opts.Now().Before(c.focusUntil))
}

// Next returns the items the next Dispatch (boundary=false) or
// DispatchAtBoundary (boundary=true) would hand out, without taking them:
// the caller can check them before they leave the queue. nil when that call
// would return nil.
func (s *Scheduler) Next(user string, cap Capacity, boundary bool) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nextLocked(s.by[norm(user)], cap, boundary)
}

func (s *Scheduler) nextLocked(c *contributor, cap Capacity, boundary bool) []Item {
	if c == nil || !s.dispatchableLocked(c, cap, boundary) {
		return nil
	}
	h, _ := s.headLocked(c)
	head := c.queue[h]
	out := []Item{head}
	for i, q := range c.queue {
		if i != h && coalesces(head, q) && !s.parkedItemLocked(q) {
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

// DispatchAtBoundary hands user the next fix when their relay asked for its
// next task (nothing is running, so nothing is interrupted). Fixes are
// served before any new issue; preemption rules do not apply. nil when the
// queue is empty or the whole capacity is busy.
func (s *Scheduler) DispatchAtBoundary(user string, cap Capacity) *Dispatch {
	return s.DispatchChecked(user, cap, true, nil)
}

// DispatchChecked books the items from Next only if the preview still
// matches, including coalesced PRs and their heads. Nil skips the comparison.
func (s *Scheduler) DispatchChecked(user string, cap Capacity, boundary bool, checked []Item) *Dispatch {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.by[norm(user)]
	next := s.nextLocked(c, cap, boundary)
	if len(next) == 0 || (checked != nil && !slices.Equal(checked, next)) {
		return nil
	}
	mode := cap.Mode()
	if boundary {
		mode = ModeBoundary
	}
	return s.pop(user, c, mode, next)
}

// BackingOff reports whether user's dispatch head (see headLocked) is still
// waiting out the backoff of a failed or returned dispatch (Item.NotBefore).
// DispatchAtBoundary ignores the backoff, since a relay that asked for work
// is free to take it; a caller that pushes a fix to an idle relay that did
// not ask checks it first, as Dispatch does (hivecommons/hive#22732).
func (s *Scheduler) BackingOff(user string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.by[norm(user)]
	if !ok {
		return false
	}
	h, ok := s.headLocked(c)
	return ok && s.opts.Now().Before(c.queue[h].NotBefore)
}

// pop takes the dispatch head (see headLocked) plus every queued item
// sharing its cause that is not parked.
func (s *Scheduler) pop(user string, c *contributor, mode Mode, next []Item) *Dispatch {
	d := &dispatch{mode: mode, items: make(map[string]Item, len(next)), at: s.opts.Now(),
		lease: Lease{Owner: norm(user), Expires: s.opts.Now().Add(s.leaseTTL())}}
	for _, q := range next {
		d.items[q.Key()] = q
		s.clearReleaseLocked(q, true)
	}
	c.queue = slices.DeleteFunc(c.queue, func(q Item) bool {
		_, taken := d.items[q.Key()]
		return taken
	})
	c.seq++
	d.id = "fix-" + norm(user) + "-" + s.opts.Epoch + "-" + strconv.Itoa(c.seq)
	if mode == ModePreempt {
		c.preempted = true
	}
	c.inflight = append(c.inflight, d)
	out := d.public()
	s.log("dispatch", user, out, len(c.queue))
	return &out
}

func (d *dispatch) public() Dispatch {
	items := make([]Item, 0, len(d.items))
	for _, it := range d.items {
		items = append(items, it)
	}
	sortQueue(items)
	return Dispatch{ID: d.id, Mode: d.mode, Items: items, At: d.at, Lease: d.lease}
}

// Overflow removes and returns user's queued items that have waited longer
// than grace: pressure relief, the hive adopts them (stage 074) instead of
// interrupting the contributor.
func (s *Scheduler) Overflow(user string, grace time.Duration) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.by[norm(user)]
	if !ok {
		return nil
	}
	now := s.opts.Now()
	var out []Item
	rest := c.queue[:0:0]
	for _, q := range c.queue {
		if now.Sub(q.EnqueuedAt) >= grace {
			out = append(out, q)
			continue
		}
		rest = append(rest, q)
	}
	c.queue = rest
	if len(out) > 0 {
		s.log("overflow", user, Dispatch{Items: out, Reason: ReasonOverflow}, len(c.queue))
	}
	return out
}

// Pending reports whether user has queued fixes (so new work must wait).
func (s *Scheduler) Pending(user string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.by[norm(user)]
	return ok && len(c.queue) > 0
}

// Status returns user's queue depth and in-flight count.
func (s *Scheduler) Status(user string, cap Capacity) Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{Slots: cap.Slots(), Mode: string(cap.Mode())}
	c, ok := s.by[norm(user)]
	if !ok {
		return st
	}
	st.Queued = len(c.queue)
	for _, q := range c.queue {
		st.Pending = append(st.Pending, q.Key())
	}
	st.Parked = s.parkedLocked(c)
	for _, d := range c.inflight {
		st.InFlight += len(d.items)
	}
	if s.opts.Now().Before(c.focusUntil) {
		fu := c.focusUntil
		st.FocusUntil = &fu
	}
	return st
}

// Queued returns user's queued items in dispatch order.
func (s *Scheduler) Queued(user string) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.by[norm(user)]
	if !ok {
		return nil
	}
	return append([]Item(nil), c.queue...)
}

// InFlight returns the dispatches currently running for user.
func (s *Scheduler) InFlight(user string) []Dispatch {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.by[norm(user)]
	if !ok {
		return nil
	}
	out := make([]Dispatch, 0, len(c.inflight))
	for _, d := range c.inflight {
		out = append(out, d.public())
	}
	return out
}

func (s *Scheduler) log(event, user string, d Dispatch, queued int) {
	if s.onLog != nil {
		s.onLog(event, user, d, queued)
	}
}
