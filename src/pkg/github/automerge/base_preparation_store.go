package automerge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hivecommons/hive/pkg/filelock"
)

// BasePreparationStore serializes final preparation independently of merge
// train membership. A nonempty directory must be on the hive's durable volume.
// Each destination has its own flock and atomic snapshot, including the
// write-ahead update identity, so overlapping sweeps and restarting pods agree.
type BasePreparationStore struct {
	dir   string
	mu    sync.Mutex
	locks map[string]*sync.Mutex
	items map[string]basePreparation
	// stacks are the merge-train stacks beside this store (trainStacks).
	stacks *mergeTrainStacks
	// lengths is the merge train's length over time, beside this store
	// (trainLengths).
	lengths *trainLengthHistory
}

type preparationCandidate struct {
	Number  int       `json:"number"`
	Head    string    `json:"head"`
	Lane    string    `json:"lane"`
	Repair  bool      `json:"repair,omitempty"`
	Yielded bool      `json:"yielded,omitempty"`
	Since   time.Time `json:"since"`
	// Created is the item's age and Priority its class (mergeOrderOf's
	// Opened and Class): part of the ticket's place in the one order. Zero on a
	// ticket written before hivecommons/hive#26258: such tickets keep their
	// arrival order.
	Created  time.Time `json:"created,omitempty"`
	Priority int       `json:"priority,omitempty"`
	// Ready is when the pull request first asked for the slot at Head, which a
	// lane does only once it is ready: the member that has been ready longest
	// leads (hivecommons/hive#27841). It outlives an expired ticket.
	Ready time.Time `json:"ready,omitempty"`
	// Outside says the pull request is in no merge train: merging it leaves
	// every other pull request in line, and every front, as tested
	// (preparationMarkOutside, worked out each time the line is ordered).
	Outside bool `json:"outside,omitempty"`
	// EndUser says the item is an end user's (mergeOrderOf).
	EndUser bool `json:"end_user,omitempty"`
	// Passed counts the pull requests outside this front's train that
	// merged while it held the slot with its refresh landed, each of which
	// sent it back for another refresh, and PassedAt is when the last one
	// did (auto_merge.merge_train.front_max_passes).
	Passed   int       `json:"passed,omitempty"`
	PassedAt time.Time `json:"passed_at,omitempty"`
}

// preparationYield records that a front gave up the refresh slot: at which
// head, why and when. While the head is unchanged the member rejoins behind
// the ready members (hivecommons/hive#26258): all of them while the yield is
// recent, and after that the ones opened before it yielded, whatever its
// priority class (preparationTurn).
type preparationYield struct {
	Head   string    `json:"head"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

type preparationAttempt struct {
	Head              string    `json:"head"`
	Base              string    `json:"base"`
	At                time.Time `json:"at"`
	AuthoritativeBase bool      `json:"authoritative_base,omitempty"`
	// Landed is the head this refresh made, once a pass verified it: CI on it
	// is the front's own re-check before it merges.
	Landed string `json:"landed,omitempty"`
}

// preparationReady is since when a pull request has been ready at Head.
type preparationReady struct {
	Head  string    `json:"head"`
	Since time.Time `json:"since"`
}

type basePreparation struct {
	Owner    preparationCandidate       `json:"owner"`
	Waiting  []preparationCandidate     `json:"waiting,omitempty"`
	Attempts map[int]preparationAttempt `json:"attempts,omitempty"`
	// Parallel are the fronts of other merge trains refreshing beside
	// Owner: at most auto_merge.merge_train.max_concurrent_refreshes minus
	// one, each with files disjoint from every other front, and only on a
	// base GitHub itself does not require up-to-date branches for
	// (hivecommons/hive#26258). Owner is always set while Parallel is not
	// empty.
	Parallel []preparationCandidate `json:"parallel,omitempty"`
	// Yields are the recent yields by pull request number.
	Yields map[int]preparationYield `json:"yields,omitempty"`
	// ReadySince is when each member became ready, by pull request number.
	ReadySince map[int]preparationReady `json:"ready_since,omitempty"`
}

// noteReady returns since when number has been ready at head, starting the
// clock on a head not seen before, and forgets members not seen for
// preparationYieldMemory.
func (st *basePreparation) noteReady(number int, head string, now time.Time) time.Time {
	for n, r := range st.ReadySince {
		if n != number && now.Sub(r.Since) >= preparationYieldMemory {
			delete(st.ReadySince, n)
		}
	}
	if r, ok := st.ReadySince[number]; ok && r.Head == head {
		return r.Since
	}
	if st.ReadySince == nil {
		st.ReadySince = map[int]preparationReady{}
	}
	st.ReadySince[number] = preparationReady{Head: head, Since: now}
	return now
}

// front returns the refresh-slot record number holds, as the first front or
// a parallel one.
func (st *basePreparation) front(number int) (preparationCandidate, bool) {
	if number <= 0 {
		return preparationCandidate{}, false
	}
	if st.Owner.Number == number {
		return st.Owner, true
	}
	for _, p := range st.Parallel {
		if p.Number == number {
			return p, true
		}
	}
	return preparationCandidate{}, false
}

// fronts lists every pull request holding a refresh slot, the first front
// leading.
func (st *basePreparation) fronts() []preparationCandidate {
	if st.Owner.Number == 0 {
		return nil
	}
	return append([]preparationCandidate{st.Owner}, st.Parallel...)
}

// releaseFront takes number's refresh slot away. When the first front
// leaves, the earliest parallel front takes its place, so Owner names a
// front whenever any pull request holds a slot.
func (st *basePreparation) releaseFront(number int) {
	if st.Owner.Number == number {
		st.Owner = preparationCandidate{}
		if len(st.Parallel) > 0 {
			st.Owner = st.Parallel[0]
			st.Parallel = append([]preparationCandidate(nil), st.Parallel[1:]...)
		}
		if len(st.Parallel) == 0 {
			st.Parallel = nil
		}
		return
	}
	for i, p := range st.Parallel {
		if p.Number == number {
			st.Parallel = append(append([]preparationCandidate(nil), st.Parallel[:i]...), st.Parallel[i+1:]...)
			break
		}
	}
	if len(st.Parallel) == 0 {
		st.Parallel = nil
	}
}

// NewBasePreparationStore accepts an empty directory for isolated, in-memory
// tests. Production uses a directory beside the durable stage store.
func NewBasePreparationStore(dir string) *BasePreparationStore {
	return &BasePreparationStore{dir: dir, items: map[string]basePreparation{}, locks: map[string]*sync.Mutex{}}
}

func preparationKey(owner, repo, base string) string {
	// GitHub repository names are case insensitive; refs are not.
	return strings.ToLower(strings.TrimSpace(owner)+"/"+strings.TrimSpace(repo)) + ":" + strings.TrimSpace(base)
}

func (s *BasePreparationStore) statePath(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:]))
}

func (s *BasePreparationStore) destinationLock(key string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock := s.locks[key]
	if lock == nil {
		lock = &sync.Mutex{}
		s.locks[key] = lock
	}
	return lock
}

func (s *BasePreparationStore) readState(key string) (basePreparation, bool, error) {
	var st basePreparation
	data, err := os.ReadFile(s.statePath(key) + ".json")
	if errors.Is(err, os.ErrNotExist) {
		return st, false, nil
	}
	if err != nil {
		return st, false, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return basePreparation{}, false, err
	}
	return st, true, nil
}

type preparationOwnerSnapshot struct {
	Present      bool
	Owner        preparationCandidate
	Attempt      preparationAttempt
	Waiting      int
	WaitingSince time.Time
	Waiters      []preparationCandidate
	// Parallel are the other fronts refreshing beside Owner, and
	// ParallelAttempts their recorded refreshes by pull request number.
	Parallel         []preparationCandidate
	ParallelAttempts map[int]preparationAttempt
}

// front returns the slot record and refresh attempt of number when it holds
// a refresh slot in this snapshot.
func (s preparationOwnerSnapshot) front(number int) (preparationCandidate, preparationAttempt, bool) {
	if number > 0 && s.Owner.Number == number {
		return s.Owner, s.Attempt, true
	}
	for _, p := range s.Parallel {
		if number > 0 && p.Number == number {
			return p, s.ParallelAttempts[number], true
		}
	}
	return preparationCandidate{}, preparationAttempt{}, false
}

// ownerSnapshot reads the existing atomic snapshot without creating or
// rewriting state. Only values escape the lock; no remote reads run here.
func (s *BasePreparationStore) ownerSnapshot(key string) (preparationOwnerSnapshot, error) {
	var st basePreparation
	present := false
	if s.dir == "" {
		lock := s.destinationLock(key)
		lock.Lock()
		defer lock.Unlock()
		s.mu.Lock()
		st, present = s.items[key]
		s.mu.Unlock()
	} else {
		var err error
		st, present, err = s.readState(key)
		if err != nil {
			return preparationOwnerSnapshot{}, err
		}
	}
	out := preparationOwnerSnapshot{Present: present, Owner: st.Owner, Attempt: st.Attempts[st.Owner.Number], Waiting: len(st.Waiting),
		Waiters: append([]preparationCandidate(nil), st.Waiting...)}
	if len(st.Waiting) > 0 {
		out.WaitingSince = st.Waiting[0].Since
	}
	for _, p := range st.Parallel {
		out.Parallel = append(out.Parallel, p)
		if out.ParallelAttempts == nil {
			out.ParallelAttempts = map[int]preparationAttempt{}
		}
		out.ParallelAttempts[p.Number] = st.Attempts[p.Number]
	}
	return out, nil
}

func (s *BasePreparationStore) change(key string, fn func(*basePreparation) error) error {
	lockMu := s.destinationLock(key)
	lockMu.Lock()
	defer lockMu.Unlock()
	if s.dir == "" {
		s.mu.Lock()
		st := s.items[key]
		s.mu.Unlock()
		if err := fn(&st); err != nil {
			return err
		}
		s.mu.Lock()
		s.items[key] = st
		s.mu.Unlock()
		return nil
	}
	const directoryMode = 0o755
	const fileMode = 0o644
	if err := os.MkdirAll(s.dir, directoryMode); err != nil {
		return err
	}
	// MkdirAll applies the mode only on creation; tighten a directory left wider by earlier code.
	if info, err := os.Stat(s.dir); err == nil {
		if perm := info.Mode().Perm(); perm&^directoryMode != 0 {
			if err := os.Chmod(s.dir, perm&directoryMode); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	path := s.statePath(key)
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, fileMode)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := filelock.LockExclusive(lock, filelock.DefaultWait); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) // process death also releases the lock
	st, _, err := s.readState(key)
	if err != nil {
		return err // corrupt or unreadable ownership must fail closed
	}
	if err := fn(&st); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	// The separate lock inode remains stable while the snapshot is replaced.
	f, err := os.OpenFile(path+".next", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, fileMode)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(path+".next", path+".json"); err != nil {
		return err
	}
	dir, err := os.Open(s.dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
