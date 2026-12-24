package mutation

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hivecommons/hive/pkg/filelock"
)

// Claim lifecycle states, exactly the accepted #4255 lifecycle.
const (
	// StateActiveMutation: the holder owns the resource at the entry's epoch
	// and consumes one mutation-writer slot. The ONLY state that may
	// authorize an external effect.
	StateActiveMutation = "ActiveMutation"
	// StateWaiting: the holder entered a CI/review/publication/external or
	// human-decision wait. Capacity is released and the epoch is fenced the
	// moment this state is entered; any further mutation requires
	// reacquisition at a strictly higher epoch.
	StateWaiting = "Waiting"
	// StateReleased: complete/abandon/revoke/expiry. The entry is retained
	// with its final epoch for fencing history; the slot is freed.
	StateReleased = "Released"
)

// Sentinel errors; callers match with errors.Is.
var (
	// ErrClaimHeld: an overlapping claim is actively held; the waiter
	// consumes no capacity and simply does not acquire.
	ErrClaimHeld = errors.New("an overlapping mutation claim is actively held")
	// ErrNoCapacity: the writer scope's mutation-writer slots are all
	// consumed (the repository by default; see WriterScope).
	ErrNoCapacity = errors.New("no mutation-writer capacity is available")
	// ErrStaleEpoch: the presented epoch is not the entry's current epoch, or
	// the entry is not in a state that epoch may act in. Every stale-owner
	// mutation, progress, completion, and acknowledgment attempt lands here.
	ErrStaleEpoch = errors.New("stale mutation epoch is fenced")
	// ErrInvalidClaim: the claim fails Validate and can never be held.
	ErrInvalidClaim = errors.New("mutation claim is invalid")
)

// ledgerFileMode matches the outcome/proof/beads persistence idiom.
const ledgerFileMode = 0o660
const ledgerLockFileSuffix = ".lock"

// ledgerFormatVersion is the persisted schema version.
const ledgerFormatVersion = 1

// DefaultMaxWritersPerRepo is the accepted default capacity: one
// mutation-writer slot per canonical repository.
const DefaultMaxWritersPerRepo = 1

// DefaultMaxWritersPerTarget is the default capacity of a TargetWriterScope
// ledger: one mutation-writer slot per target (repo#number).
const DefaultMaxWritersPerTarget = 1

// The ledger is bounded. Every transition rewrites the whole file, and until
// hivecommons/hive#26208 every call (Acquire, ValidateEpoch, Release, Get)
// also re-read and re-parsed it under the one ledger mutex, while Released
// entries were kept forever: one per (repo, kind, issue or PR number) the hive
// had ever written to. On a busy hive the file grew until one call took
// seconds, and since each external write makes five of them (Acquire, two
// epoch checks, the journal's own work, Release), every GitHub write in the
// process queued behind that mutex.
const (
	// DefaultLedgerRetention is how long a Released entry stays in the ledger
	// after its window ended. It is kept for inspection only: fencing history
	// survives pruning through the persisted epoch floor (see pruneLocked).
	DefaultLedgerRetention = time.Hour
	// DefaultLedgerMaxEntries is the ceiling on ledger entries. Past it the
	// oldest Released entries are evicted first; ActiveMutation and Waiting
	// entries are never evicted.
	DefaultLedgerMaxEntries = 4096
	// ledgerSlowCall is how long one ledger call may take, waiting for the
	// mutex included, before it is reported: at that point external writes
	// are queueing on the ledger rather than on GitHub.
	ledgerSlowCall = 5 * time.Second
	// ledgerSlowLogEvery bounds the slow-call warning.
	ledgerSlowLogEvery = time.Minute
)

// WriterScope maps a claim to the capacity bucket its mutation-writer slot is
// counted in. Claims whose scopes differ never compete for capacity (they
// still conflict through Overlaps).
type WriterScope func(Claim) string

// RepoWriterScope counts every claim against its canonical repository: one
// shared pool of slots per repo. It is the OpenLedger default.
func RepoWriterScope(c Claim) string { return c.Repo }

// TargetWriterScope counts a claim against the issue or pull request it
// mutates ("owner/repo#N"), so a label write on one item never waits behind a
// review, merge or comment on another (hivecommons/hive#14645). It
// understands both the plain work key ("owner/repo#N") and the boundary's
// "owner/repo#<kind>/<target>" subject; a claim with no numeric target
// (branch pushes, issue/PR creation, repo claims, "!" keys) falls back to the
// repository scope.
func TargetWriterScope(c Claim) string {
	if c.Type != ClaimTypeTask || len(c.Subject) <= len(c.Repo)+1 || c.Subject[len(c.Repo)] != '#' {
		return c.Repo
	}
	rest := c.Subject[len(c.Repo)+1:]
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rest = rest[i+1:]
	}
	if !isDecimal(rest) {
		return c.Repo
	}
	return c.Repo + "#" + rest
}

func isDecimal(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Entry is one durable claim record: the canonical claim, its holder, its
// monotonic epoch (per key, never reused — it survives Released and Waiting
// so a reacquisition is ALWAYS strictly higher), its lifecycle state, and its
// window.
type Entry struct {
	Claim  Claim  `json:"claim"`
	Holder string `json:"holder"`
	// Epoch increases monotonically per claim key on every acquisition and
	// reacquisition. It is the C2 fencing token.
	Epoch      uint64    `json:"epoch"`
	State      string    `json:"state"`
	AcquiredAt time.Time `json:"acquired_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// persistedLedger is the on-disk shape.
type persistedLedger struct {
	Version int `json:"version"`
	// EpochFloor is the highest epoch any pruned entry carried. A key with no
	// entry is acquired at EpochFloor+1, so pruning a Released entry can never
	// hand out an epoch the key has carried before.
	EpochFloor uint64  `json:"epoch_floor,omitempty"`
	Entries    []Entry `json:"entries"`
}

// ledgerStamp identifies the snapshot a ledger holds in memory. Every persist
// replaces the file by rename, so another process's write always shows as a
// new inode (and, for a writer that rewrites in place, a new size or mtime).
type ledgerStamp struct {
	known   bool
	size    int64
	modTime time.Time
	inode   uint64
}

func stampOf(path string) ledgerStamp {
	fi, err := os.Stat(path)
	if err != nil {
		return ledgerStamp{}
	}
	st := ledgerStamp{known: true, size: fi.Size(), modTime: fi.ModTime()}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		st.inode = uint64(sys.Ino)
	}
	return st
}

func (a ledgerStamp) same(b ledgerStamp) bool {
	return a.known && b.known && a.size == b.size && a.inode == b.inode && a.modTime.Equal(b.modTime)
}

// LedgerStats is the ledger's load picture for health surfaces.
type LedgerStats struct {
	// Entries is the number of claim entries held (and rewritten on every
	// transition).
	Entries int `json:"entries"`
	// Waiters is the number of calls waiting for the ledger right now.
	Waiters int `json:"waiters"`
	// LastCallMs is how long the most recent call took, its wait included;
	// MaxCallMs is the longest since the process started.
	LastCallMs int64 `json:"last_call_ms"`
	MaxCallMs  int64 `json:"max_call_ms"`
	// Reloads counts the calls that had to re-read the file because another
	// writer changed it; Pruned counts the Released entries dropped.
	Reloads int64 `json:"reloads"`
	Pruned  int64 `json:"pruned"`
	// EpochFloor is the persisted floor new keys are acquired above.
	EpochFloor uint64 `json:"epoch_floor"`
	// Slow is true while the most recent call took ledgerSlowCall or longer:
	// external writes are queueing on the ledger.
	Slow bool `json:"slow"`
}

// Ledger is the durable claim/lease owner: an in-memory index over one JSON
// file, reloaded on boot, rewritten atomically on every accepted transition.
// Process memory is never authority — restart reconstruction IS the file.
// Every transition is a CAS on {key, expected epoch, expected state} under
// the ledger mutex, which is the accepted serialization rule for racing
// acquirers: one deterministic winner, no interleaved bytes.
type Ledger struct {
	path       string
	maxWriters int
	scope      WriterScope
	// retention and maxEntries bound the Released entries kept (pruneLocked).
	retention  time.Duration
	maxEntries int

	waiters  atomic.Int64
	lastCall atomic.Int64
	maxCall  atomic.Int64
	reloads  atomic.Int64
	pruned   atomic.Int64

	mu         sync.Mutex
	entries    map[string]*Entry
	epochFloor uint64
	// loaded is the stamp of the file the in-memory index mirrors; a call
	// whose stat matches it skips the re-read.
	loaded      ledgerStamp
	lastSlowLog time.Time
}

// OpenLedger loads the claim ledger at path, creating an empty one when the
// file does not exist. maxWritersPerRepo <= 0 selects the accepted default.
// A file that exists but cannot be parsed or validated is a REFUSAL: the
// bytes are left exactly as found for inspection and no handle exists through
// which a write could replace them — corrupt durable ownership must be
// visible and can never silently reset (the accepted #4249/#4251 failure
// behavior).
//
// Restart reconciliation: an entry read back in ActiveMutation whose window
// expired while the process was down reconciles to Waiting — fenced, never
// silently Released, never re-authorized at the old epoch.
func OpenLedger(path string, maxWritersPerRepo int) (*Ledger, error) {
	if maxWritersPerRepo <= 0 {
		maxWritersPerRepo = DefaultMaxWritersPerRepo
	}
	return OpenLedgerScoped(path, maxWritersPerRepo, RepoWriterScope)
}

// OpenLedgerScoped is OpenLedger with an explicit writer scope: maxWriters
// slots are available per scope bucket rather than per repository. A nil
// scope selects RepoWriterScope; maxWriters <= 0 selects
// DefaultMaxWritersPerTarget for TargetWriterScope-style scoping and
// DefaultMaxWritersPerRepo otherwise (both are 1).
func OpenLedgerScoped(path string, maxWriters int, scope WriterScope) (*Ledger, error) {
	if scope == nil {
		scope = RepoWriterScope
	}
	if maxWriters <= 0 {
		maxWriters = DefaultMaxWritersPerTarget
	}
	l := &Ledger{path: path, maxWriters: maxWriters, scope: scope, entries: make(map[string]*Entry),
		retention: DefaultLedgerRetention, maxEntries: DefaultLedgerMaxEntries}
	if err := l.reloadLocked(); err != nil {
		return nil, err
	}
	return l, nil
}

// Stats reports the ledger's load without taking the ledger mutex for longer
// than a field read, so a health probe never joins the queue it reports on.
func (l *Ledger) Stats() LedgerStats {
	if l == nil {
		return LedgerStats{}
	}
	out := LedgerStats{
		Waiters:    int(l.waiters.Load()),
		LastCallMs: l.lastCall.Load(),
		MaxCallMs:  l.maxCall.Load(),
		Reloads:    l.reloads.Load(),
		Pruned:     l.pruned.Load(),
	}
	out.Slow = out.LastCallMs >= ledgerSlowCall.Milliseconds()
	if l.mu.TryLock() {
		out.Entries, out.EpochFloor = len(l.entries), l.epochFloor
		l.mu.Unlock()
	} else {
		out.Entries = -1
	}
	return out
}

// enter takes the ledger mutex and returns the func that releases it. It
// counts the caller as a waiter while it queues and records how long the call
// took, so a ledger that has become the bottleneck of every external write is
// visible (Stats) and logged instead of showing up only as deadline errors in
// its callers.
func (l *Ledger) enter(call string) func() {
	started := time.Now()
	l.waiters.Add(1)
	l.mu.Lock()
	l.waiters.Add(-1)
	waited := time.Since(started)
	return func() {
		took := time.Since(started)
		ms := took.Milliseconds()
		l.lastCall.Store(ms)
		if ms > l.maxCall.Load() {
			l.maxCall.Store(ms)
		}
		warn := took >= ledgerSlowCall && time.Since(l.lastSlowLog) >= ledgerSlowLogEvery
		entries := len(l.entries)
		if warn {
			l.lastSlowLog = time.Now()
		}
		l.mu.Unlock()
		if warn {
			slog.Warn("mutation claim ledger is slow: external writes are queueing on it",
				"call", call, "took", took.Round(time.Millisecond), "waited", waited.Round(time.Millisecond),
				"entries", entries, "waiters", l.waiters.Load(), "path", l.path)
		}
	}
}

func (l *Ledger) reloadLocked() error {
	stamp := stampOf(l.path)
	data, err := os.ReadFile(l.path)
	if errors.Is(err, os.ErrNotExist) {
		l.entries = make(map[string]*Entry)
		l.epochFloor = 0
		l.loaded = ledgerStamp{}
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading mutation claim ledger %s: %w", l.path, err)
	}
	var persisted persistedLedger
	if err := json.Unmarshal(data, &persisted); err != nil {
		return fmt.Errorf("mutation claim ledger %s is unparseable and is left untouched for inspection: %w", l.path, err)
	}
	entries := make(map[string]*Entry, len(persisted.Entries))
	for i := range persisted.Entries {
		e := persisted.Entries[i]
		if err := e.Claim.Validate(); err != nil {
			return fmt.Errorf("mutation claim ledger %s holds an invalid claim: %w", l.path, err)
		}
		key := e.Claim.Key()
		if _, dup := entries[key]; dup {
			return fmt.Errorf("mutation claim ledger %s holds conflicting entries for %s", l.path, key)
		}
		cp := e
		entries[key] = &cp
	}
	l.entries = entries
	l.epochFloor = persisted.EpochFloor
	l.loaded = stamp
	return nil
}

// refreshLocked brings the in-memory index up to date with the file. The
// file is re-read only when it is not the snapshot this ledger last read or
// wrote: the caller holds the cross-process lock, every writer replaces the
// file under that lock, so an unchanged stamp means memory already IS the
// file.
func (l *Ledger) refreshLocked() error {
	current := stampOf(l.path)
	if l.loaded.known && l.loaded.same(current) {
		return nil
	}
	if current.known {
		l.reloads.Add(1)
	}
	return l.reloadLocked()
}

func (l *Ledger) lockAndRefreshLocked() (func(), error) {
	lockPath := l.path + ledgerLockFileSuffix
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o770); err != nil {
		return nil, fmt.Errorf("creating mutation claim ledger lock directory: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, ledgerFileMode)
	if err != nil {
		return nil, fmt.Errorf("opening mutation claim ledger lock %s: %w", lockPath, err)
	}
	if err := filelock.LockExclusive(f, filelock.DefaultWait); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("locking mutation claim ledger %s: %w", lockPath, err)
	}
	if err := l.refreshLocked(); err != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// reconcileExpiredLocked fences an ActiveMutation entry whose window has
// passed: it moves to Waiting at its OWN epoch (retained for history), so the
// old owner is fenced and the slot is freed, but ownership is never silently
// released. Callers hold l.mu.
func (l *Ledger) reconcileExpiredLocked(now time.Time) bool {
	changed := false
	for _, e := range l.entries {
		if e.State == StateActiveMutation && now.After(e.ExpiresAt) {
			e.State = StateWaiting
			changed = true
		}
	}
	return changed
}

func (l *Ledger) writerScope(c Claim) string {
	if l.scope == nil {
		return c.Repo
	}
	return l.scope(c)
}

// activeWritersLocked counts consumed mutation-writer slots in one writer
// scope (the repo under RepoWriterScope, repo#number under
// TargetWriterScope): ONLY ActiveMutation consumes; Waiting and Released are
// structural zeros.
func (l *Ledger) activeWritersLocked(scope string) int {
	n := 0
	for _, e := range l.entries {
		if e.State == StateActiveMutation && l.writerScope(e.Claim) == scope {
			n++
		}
	}
	return n
}

// Acquire takes (or retakes) a claim for holder, minting a strictly higher
// epoch than the key has ever carried. The rules, in order:
//
//  1. An invalid claim can never be held.
//  2. Any actively held overlapping claim refuses acquisition (ErrClaimHeld):
//     exactly one owner per overlap set. The refused acquirer consumes no
//     capacity — it simply does not acquire.
//  3. A writer scope (the repo by default, repo#number under
//     TargetWriterScope) with all writer slots consumed refuses
//     (ErrNoCapacity), unless the acquisition is the reacquisition of this
//     exact key (its own prior hold is the one being replaced).
//  4. Otherwise the entry moves to ActiveMutation at epoch prev+1, persisted
//     before the grant is returned (durable-before-authoritative).
func (l *Ledger) Acquire(c Claim, holder string, ttl time.Duration, now time.Time) (Entry, error) {
	if err := c.Validate(); err != nil {
		return Entry{}, fmt.Errorf("%w: %v", ErrInvalidClaim, err)
	}
	if holder == "" {
		return Entry{}, fmt.Errorf("%w: a claim requires a holder identity", ErrInvalidClaim)
	}
	key := c.Key()
	defer l.enter("acquire")()
	unlock, err := l.lockAndRefreshLocked()
	if err != nil {
		return Entry{}, err
	}
	defer unlock()
	if l.reconcileExpiredLocked(now) {
		if err := l.persistLocked(); err != nil {
			return Entry{}, err
		}
	}

	for otherKey, e := range l.entries {
		if e.State != StateActiveMutation {
			continue
		}
		if otherKey == key {
			return Entry{}, fmt.Errorf("%s is actively held by %s at epoch %d: %w", key, e.Holder, e.Epoch, ErrClaimHeld)
		}
		if e.Claim.Overlaps(c) {
			return Entry{}, fmt.Errorf("%s overlaps active %s (held by %s at epoch %d): %w",
				key, otherKey, e.Holder, e.Epoch, ErrClaimHeld)
		}
	}
	if scope := l.writerScope(c); l.activeWritersLocked(scope) >= l.maxWriters {
		if scope == c.Repo {
			return Entry{}, fmt.Errorf("repo %s writers exhausted (max %d): %w", c.Repo, l.maxWriters, ErrNoCapacity)
		}
		return Entry{}, fmt.Errorf("target %s writers exhausted (max %d): %w", scope, l.maxWriters, ErrNoCapacity)
	}

	// A key with no entry may have had one pruned: the floor is at least the
	// epoch it carried, so the new epoch is still strictly higher.
	prevEpoch := l.epochFloor
	if prior, ok := l.entries[key]; ok && prior.Epoch > prevEpoch {
		prevEpoch = prior.Epoch
	}
	next := &Entry{
		Claim:      c,
		Holder:     holder,
		Epoch:      prevEpoch + 1,
		State:      StateActiveMutation,
		AcquiredAt: now,
		ExpiresAt:  now.Add(ttl),
	}
	prior, hadPrior := l.entries[key]
	l.entries[key] = next
	undoPrune := l.pruneLocked(now)
	if err := l.persistLocked(); err != nil {
		undoPrune()
		if hadPrior {
			l.entries[key] = prior
		} else {
			delete(l.entries, key)
		}
		return Entry{}, err
	}
	return *next, nil
}

// transitionLocked applies one CAS state transition for key at expectedEpoch.
func (l *Ledger) transition(key string, expectedEpoch uint64, from map[string]bool, to string, now time.Time) (Entry, error) {
	defer l.enter("transition")()
	unlock, err := l.lockAndRefreshLocked()
	if err != nil {
		return Entry{}, err
	}
	defer unlock()
	if l.reconcileExpiredLocked(now) {
		if err := l.persistLocked(); err != nil {
			return Entry{}, err
		}
	}
	e, ok := l.entries[key]
	if !ok || e.Epoch != expectedEpoch || !from[e.State] {
		return Entry{}, fmt.Errorf("%s: expected epoch %d in %v: %w", key, expectedEpoch, keysOf(from), ErrStaleEpoch)
	}
	priorState := e.State
	e.State = to
	// The entry is copied before pruning: one released long after its window
	// ended is itself past retention and leaves the ledger in this persist.
	out := *e
	undoPrune := l.pruneLocked(now)
	if err := l.persistLocked(); err != nil {
		undoPrune()
		e.State = priorState
		return Entry{}, err
	}
	return out, nil
}

// Wait moves an active hold into the Waiting state: the writer slot is freed
// and the epoch is fenced — before another mutation the holder MUST
// reacquire, which mints a strictly higher epoch.
func (l *Ledger) Wait(key string, expectedEpoch uint64, now time.Time) (Entry, error) {
	return l.transition(key, expectedEpoch, map[string]bool{StateActiveMutation: true}, StateWaiting, now)
}

// Release retires a hold on any release path (complete, abandon, revoke).
// The entry is retained with its final epoch for fencing history.
func (l *Ledger) Release(key string, expectedEpoch uint64, now time.Time) (Entry, error) {
	return l.transition(key, expectedEpoch,
		map[string]bool{StateActiveMutation: true, StateWaiting: true}, StateReleased, now)
}

// ValidateEpoch reports whether epoch is the CURRENT authorized epoch for
// key: the entry exists, is in ActiveMutation, is unexpired, and carries
// exactly this epoch. This is the check the executor applies at the actual
// mutation boundary and again before acknowledgment. Duplicate or
// out-of-order commands cannot manufacture authority: the answer is computed
// from current durable state, never from the caller's history.
func (l *Ledger) ValidateEpoch(key string, epoch uint64, now time.Time) error {
	defer l.enter("validate")()
	unlock, err := l.lockAndRefreshLocked()
	if err != nil {
		return err
	}
	defer unlock()
	if l.reconcileExpiredLocked(now) {
		if err := l.persistLocked(); err != nil {
			return err
		}
	}
	e, ok := l.entries[key]
	if !ok {
		return fmt.Errorf("%s has no claim entry: %w", key, ErrStaleEpoch)
	}
	if e.State != StateActiveMutation {
		return fmt.Errorf("%s is %s, not actively held: %w", key, e.State, ErrStaleEpoch)
	}
	if e.Epoch != epoch {
		return fmt.Errorf("%s current epoch is %d, presented %d: %w", key, e.Epoch, epoch, ErrStaleEpoch)
	}
	return nil
}

// Get returns a copy of the entry stored under key.
func (l *Ledger) Get(key string) (Entry, bool) {
	defer l.enter("get")()
	unlock, err := l.lockAndRefreshLocked()
	if err == nil {
		defer unlock()
	}
	e, ok := l.entries[key]
	if !ok {
		return Entry{}, false
	}
	return *e, true
}

// pruneClock picks the instant retention is measured from. The caller's
// instant is clamped to the wall clock so a skewed or forged future timestamp
// cannot age other entries out early (the journal applies the same rule).
func pruneClock(supplied time.Time) time.Time {
	if own := time.Now(); supplied.After(own) {
		return own
	}
	return supplied
}

// pruneLocked bounds the index before a persist: Released entries whose
// window ended more than retention ago are dropped, then the oldest Released
// entries are evicted until the count fits maxEntries. ActiveMutation and
// Waiting entries are always kept: they still hold or fence ownership.
//
// Dropping an entry would forget the epoch its key reached, and the next
// acquisition of that key would start again at 1, an epoch a stale owner may
// still hold. So the epoch floor is raised to the highest epoch dropped and
// persisted with the entries: a key with no entry is acquired above it.
//
// It returns the func that undoes the prune when the persist fails. Callers
// hold l.mu and the cross-process lock.
func (l *Ledger) pruneLocked(now time.Time) (undo func()) {
	now = pruneClock(now)
	priorFloor := l.epochFloor
	var dropped []*Entry
	drop := func(key string, e *Entry) {
		if e.Epoch > l.epochFloor {
			l.epochFloor = e.Epoch
		}
		dropped = append(dropped, e)
		delete(l.entries, key)
	}
	if l.retention > 0 {
		cutoff := now.Add(-l.retention)
		for key, e := range l.entries {
			if e.State == StateReleased && e.ExpiresAt.Before(cutoff) {
				drop(key, e)
			}
		}
	}
	if l.maxEntries > 0 && len(l.entries) > l.maxEntries {
		type keyed struct {
			key string
			e   *Entry
		}
		released := make([]keyed, 0, len(l.entries))
		for key, e := range l.entries {
			if e.State == StateReleased {
				released = append(released, keyed{key, e})
			}
		}
		sort.Slice(released, func(i, j int) bool {
			if !released[i].e.ExpiresAt.Equal(released[j].e.ExpiresAt) {
				return released[i].e.ExpiresAt.Before(released[j].e.ExpiresAt)
			}
			return released[i].key < released[j].key
		})
		for _, r := range released {
			if len(l.entries) <= l.maxEntries {
				break
			}
			drop(r.key, r.e)
		}
	}
	if len(dropped) == 0 {
		return func() {}
	}
	l.pruned.Add(int64(len(dropped)))
	return func() {
		for _, e := range dropped {
			l.entries[e.Claim.Key()] = e
		}
		l.epochFloor = priorFloor
		l.pruned.Add(-int64(len(dropped)))
	}
}

func (l *Ledger) persistLocked() (persistErr error) {
	// Memory mirrors the file only after a completed replacement: any failure
	// below forces the next call to re-read.
	l.loaded = ledgerStamp{}
	defer func() {
		if persistErr == nil {
			l.loaded = stampOf(l.path)
		}
	}()
	keys := make([]string, 0, len(l.entries))
	for key := range l.entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	all := make([]Entry, 0, len(keys))
	for _, key := range keys {
		all = append(all, *l.entries[key])
	}
	data, err := json.MarshalIndent(persistedLedger{Version: ledgerFormatVersion, EpochFloor: l.epochFloor, Entries: all}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling mutation claim ledger: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o770); err != nil {
		return fmt.Errorf("creating mutation claim ledger directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(l.path), filepath.Base(l.path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("writing tmp mutation claim ledger: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing tmp mutation claim ledger: %w", err)
	}
	if err := tmp.Chmod(ledgerFileMode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod tmp mutation claim ledger: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("syncing tmp mutation claim ledger: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing tmp mutation claim ledger: %w", err)
	}
	if err := os.Rename(tmpPath, l.path); err != nil {
		return fmt.Errorf("renaming tmp mutation claim ledger: %w", err)
	}
	cleanup = false
	if dir, err := os.Open(filepath.Dir(l.path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
