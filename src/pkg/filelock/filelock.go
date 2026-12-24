// Package filelock is the one way hive code takes an exclusive advisory lock
// on a lock file. It exists because a plain blocking flock has no timeout: on
// a shared network volume the server can keep a lock for a holder that is
// gone, and every caller then parks in the kernel for good. Every lock taken
// here waits a bounded time, fails with ErrBusy after it, and is visible to
// the health surfaces by file name while it is busy.
package filelock

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"
)

// ErrBusy reports that the lock was held by another holder for the whole
// wait. Nothing was locked.
var ErrBusy = errors.New("file lock is held by another holder")

const (
	// DefaultWait is how long LockExclusive waits when the caller has no
	// tighter bound of its own. A holder keeps one of these locks for a read
	// and a write of a small file, so a wait this long means a stuck or dead
	// holder.
	DefaultWait = 10 * time.Second
	// BusyBackoff is how long a lock file that timed out is refused without
	// waiting again, so callers queued behind a mutex do not each pay the
	// whole wait in turn.
	BusyBackoff = 5 * time.Second
	// DefaultStaleAfter is how old a holder's record must be, and how long
	// this process must have seen the lock busy without a break, before
	// TakeOverStale replaces the lock file.
	DefaultStaleAfter = 2 * time.Minute
	// pollInterval is the pause between non-blocking attempts.
	pollInterval = 10 * time.Millisecond
	// takeoverMarkerSuffix names the file a replacement lock file is built
	// under before it is renamed over the stale one. The marker is created
	// exclusively, so it also makes one process at a time replace a lock
	// file. It exists only while a replacement is in progress: the rename
	// consumes it, a failed replacement removes it, and one older than the
	// stale threshold (its maker died mid-replacement) is removed by the
	// next attempt.
	takeoverMarkerSuffix = ".takeover"
	lockFileMode         = 0o600
)

// lockState is what this process knows about one lock file.
type lockState struct {
	busySince     time.Time
	refuseUntil   time.Time
	timeouts      int
	takeovers     int
	lastTakeover  time.Time
	takeoverError string
}

var (
	mu     sync.Mutex
	states = map[string]*lockState{}
	// acquireHook, when set by a test, runs at the start of every acquisition
	// that reaches the kernel.
	acquireHook func(path string)
	// now is the clock for every time this package records or compares:
	// busy periods, backoffs, owner records, holder ages and takeovers. It is
	// a variable so tests can move it. The one exception is the deadline of
	// the wait in LockExclusive, which uses time.Now directly; see there.
	now = time.Now
	// flock is the system call; a variable so a test can interrupt it.
	flock = syscall.Flock
	// installHook, when set by a test, runs before a replacement lock file is
	// renamed into place and can fail the replacement.
	installHook func() error
)

func stateFor(path string) *lockState {
	st := states[path]
	if st == nil {
		st = &lockState{}
		states[path] = st
	}
	return st
}

// SetAcquireHookForTest installs fn to run at the start of every acquisition
// that reaches the kernel and returns the function that removes it. Tests use
// it to count acquisitions and to make them slow.
func SetAcquireHookForTest(fn func(path string)) (restore func()) {
	mu.Lock()
	previous := acquireHook
	acquireHook = fn
	mu.Unlock()
	return func() {
		mu.Lock()
		acquireHook = previous
		mu.Unlock()
	}
}

// MarkBusyForTest records the lock file at path as having just timed out, so
// the next LockExclusive on it returns ErrBusy at once. Tests of the callers
// use it instead of waiting out a real timeout.
func MarkBusyForTest(path string) {
	mu.Lock()
	defer mu.Unlock()
	st := stateFor(path)
	st.busySince, st.refuseUntil = now(), now().Add(BusyBackoff)
	st.timeouts++
}

// ResetBackoffForLocktest lets the next LockExclusive on path try the lock at
// once after a timeout, without forgetting how long it has been busy. The
// multi-process lock harness uses it to probe a held lock once a second.
func ResetBackoffForLocktest(path string) {
	mu.Lock()
	defer mu.Unlock()
	if st := states[path]; st != nil {
		st.refuseUntil = time.Time{}
	}
}

// ResetForTest forgets everything this process recorded about lock files.
func ResetForTest() {
	mu.Lock()
	states = map[string]*lockState{}
	mu.Unlock()
}

// LockExclusive takes the exclusive lock on f, waiting at most wait. It never
// blocks in the kernel. After a timed-out wait it returns ErrBusy at once for
// BusyBackoff, then tries again. Release with Unlock, or by closing f.
func LockExclusive(f *os.File, wait time.Duration) error {
	path := f.Name()
	mu.Lock()
	if st := states[path]; st != nil && now().Before(st.refuseUntil) {
		mu.Unlock()
		return busyError(path)
	}
	hook := acquireHook
	mu.Unlock()
	if hook != nil {
		hook(path)
	}
	// The deadline bounds a real poll loop, so it is measured on the real
	// clock, not on now: a test that moves now must not stretch or cut short
	// a wait that really sleeps.
	deadline := time.Now().Add(wait)
	for {
		err := flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			recordAcquired(path)
			return nil
		}
		interrupted := errors.Is(err, syscall.EINTR)
		if !interrupted && !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		// The deadline is checked before every retry, an interrupted call
		// included, so a call that keeps being interrupted cannot spin past
		// the wait either.
		if !time.Now().Before(deadline) {
			mu.Lock()
			st := stateFor(path)
			if st.busySince.IsZero() {
				st.busySince = now().Add(-wait)
			}
			st.refuseUntil = now().Add(BusyBackoff)
			st.timeouts++
			mu.Unlock()
			return busyError(path)
		}
		if !interrupted {
			time.Sleep(pollInterval)
		}
	}
}

// recordAcquired clears the busy state of a lock that was just taken. A lock
// file with no history worth reporting is forgotten, so the many per-key lock
// files some stores use do not accumulate here. Forgetting it also resets its
// timeout count: a lock that timed out and was then taken normally leaves the
// health surfaces with no trace. A lock file this process has replaced, or
// failed to replace, is kept, and its timeout count keeps adding up.
func recordAcquired(path string) {
	mu.Lock()
	defer mu.Unlock()
	st := states[path]
	if st == nil {
		return
	}
	st.busySince, st.refuseUntil = time.Time{}, time.Time{}
	if st.takeovers == 0 && st.takeoverError == "" {
		delete(states, path)
	}
}

func busyError(path string) error {
	return fmt.Errorf("%s: %w", filepath.Base(path), ErrBusy)
}

// Unlock releases a lock taken with LockExclusive. It does not close f.
func Unlock(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

// BusyFor reports how long this process has seen the lock file at path busy
// without one successful acquisition in between; zero when it is not busy.
func BusyFor(path string) time.Duration {
	mu.Lock()
	defer mu.Unlock()
	st := states[path]
	if st == nil || st.busySince.IsZero() {
		return 0
	}
	return now().Sub(st.busySince)
}

// Owner is the record a holder keeps in its lock file. It is what lets
// another process tell a lock that is being used from one the volume kept for
// a holder that is gone, and what tells a holder that the lock changed hands
// behind its back.
type Owner struct {
	Host       string    `json:"host"`
	PID        int       `json:"pid"`
	AcquiredAt time.Time `json:"acquired_at"`
	// Generation counts the times the lock file was replaced as stale. Every
	// holder of one lock file carries the same generation; TakeOverStale
	// writes the next one into the file it installs. Zero means the file has
	// no generation yet.
	Generation uint64 `json:"generation,omitempty"`
	// TakenOver is set by TakeOverStale in the file it installs and stays set
	// until a holder clears it: the first holder after a replacement has to
	// assume the previous holder may still be alive.
	TakenOver bool `json:"taken_over,omitempty"`
}

// maxOwnerBytes bounds the read of an owner record.
const maxOwnerBytes = 4096

// ReadOwner returns the record in the lock file f, or the zero Owner when it
// has none. It reads through a new open of the same file, not through f: on a
// network volume a descriptor opened before another client wrote the record
// may answer from what it cached then, while an open looks the file up again.
// When the file at f's name is no longer f, or cannot be opened, it reads f.
func ReadOwner(f *os.File) Owner {
	if fresh, err := os.Open(f.Name()); err == nil {
		defer fresh.Close()
		held, heldErr := f.Stat()
		current, currentErr := fresh.Stat()
		if heldErr == nil && currentErr == nil && os.SameFile(held, current) {
			return readOwnerFrom(fresh)
		}
	}
	return readOwnerFrom(f)
}

func readOwnerFrom(f *os.File) Owner {
	buf := make([]byte, maxOwnerBytes)
	n, _ := f.ReadAt(buf, 0)
	return parseOwner(buf[:n])
}

func parseOwner(raw []byte) Owner {
	var owner Owner
	if json.Unmarshal(bytes.TrimSpace(raw), &owner) != nil {
		return Owner{}
	}
	return owner
}

// WriteOwner records the calling process as the holder of the lock file it
// has just locked, keeping the generation and taken-over mark given. The
// record replaces the old one in place and is synced before this returns:
// the next holder may be on another machine and must read this record, not
// an empty file and not the one before it. A failure is returned for the
// caller to act on; the lock is still held.
func WriteOwner(f *os.File, owner Owner) error {
	owner.Host, _ = os.Hostname()
	owner.PID, owner.AcquiredAt = os.Getpid(), now().UTC()
	b, err := json.Marshal(owner)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	// Write over the old record first and cut the file to length after, so
	// the file is never empty in between.
	if _, err := f.WriteAt(b, 0); err != nil {
		return err
	}
	if err := f.Truncate(int64(len(b))); err != nil {
		return err
	}
	return f.Sync()
}

// StillCurrent reports whether f is still the file at path. A holder checks
// it before each write made under the lock: after TakeOverStale replaced the
// lock file, the old holder's lock no longer excludes anyone and it must not
// write.
func StillCurrent(f *os.File, path string) bool {
	held, err := f.Stat()
	if err != nil {
		return false
	}
	current, err := os.Stat(path)
	if err != nil {
		return false
	}
	return os.SameFile(held, current)
}

// holderAge is how long ago the lock file's holder last took it, and the
// holder's record: the age is from the record when it has a time, else from
// the file's modification time (a lock file written before owner records
// existed).
func holderAge(path string) (time.Duration, Owner, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, Owner{}, err
	}
	at := info.ModTime()
	var owner Owner
	if b, err := os.ReadFile(path); err == nil {
		if len(b) > maxOwnerBytes {
			b = b[:maxOwnerBytes]
		}
		owner = parseOwner(b)
		if !owner.AcquiredAt.IsZero() {
			at = owner.AcquiredAt
		}
	}
	return now().Sub(at), owner, nil
}

// TakeOverStale replaces the lock file at path when its holder is gone. It
// reports whether the caller should open and lock path again now: true after
// it replaced the file (path is then a new file no one holds), and true
// without replacing anything when the holder had let go by itself.
//
// It acts only when both are true: this process has seen the lock busy
// without a break for staleAfter, and the holder's record (or, without one,
// the file's modification time) is older than staleAfter. A holder that is
// alive takes the lock for milliseconds and rewrites its record each time, so
// neither can be true for it.
//
// The replacement is one rename: a new lock file, already carrying the next
// generation and the taken-over mark, is renamed over the old one. There is
// no moment at which the path names no file, and the old file is unlinked, so
// a holder that still has it open can tell (StillCurrent). The new file is
// built under a name created exclusively, which makes one process at a time
// do this.
//
// What it cannot rule out is a holder that is alive but has been stopped
// inside its critical section for longer than staleAfter. Such a holder must
// check StillCurrent before it writes, and whatever the lock protects must
// tolerate one write from it after that check; see the integration journal
// for how.
func TakeOverStale(path string, staleAfter time.Duration) (bool, error) {
	if BusyFor(path) < staleAfter {
		return false, nil
	}
	age, _, err := holderAge(path)
	if err != nil || age < staleAfter {
		return false, err
	}
	marker := path + takeoverMarkerSuffix
	m, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_RDWR, lockFileMode)
	if err != nil {
		// Another process is replacing the file, or died doing so. A marker
		// that is itself old is cleared so the next attempt can proceed.
		if info, statErr := os.Stat(marker); statErr == nil && now().Sub(info.ModTime()) >= staleAfter {
			_ = os.Remove(marker)
		}
		return false, nil
	}
	installed := false
	defer func() {
		_ = m.Close()
		if !installed {
			_ = os.Remove(marker)
		}
	}()
	// Re-read under the marker: another process may have replaced the file,
	// or the holder may have let go, since the check above.
	age, previous, err := holderAge(path)
	if err != nil || age < staleAfter {
		return false, err
	}
	probe, err := os.OpenFile(path, os.O_RDWR, lockFileMode)
	if err != nil {
		return false, err
	}
	free := syscall.Flock(int(probe.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
	if free {
		Unlock(probe)
	}
	_ = probe.Close()
	if free {
		// The holder let go on its own. Nothing to replace; let the caller's
		// next attempt through without the backoff.
		mu.Lock()
		stateFor(path).refuseUntil = time.Time{}
		mu.Unlock()
		return true, nil
	}
	err = WriteOwner(m, Owner{Generation: previous.Generation + 1, TakenOver: true})
	if err == nil {
		err = m.Sync()
	}
	if err == nil && installHook != nil {
		err = installHook()
	}
	if err == nil {
		err = os.Rename(marker, path)
	}
	if err != nil {
		recordTakeover(path, err)
		return false, err
	}
	installed = true
	recordTakeover(path, nil)
	return true, nil
}

func recordTakeover(path string, err error) {
	mu.Lock()
	defer mu.Unlock()
	st := stateFor(path)
	if err != nil {
		st.takeoverError = err.Error()
		return
	}
	st.takeovers++
	st.lastTakeover = now()
	st.takeoverError = ""
	st.busySince, st.refuseUntil = time.Time{}, time.Time{}
}

// Status is one lock file's entry on the health surfaces.
type Status struct {
	File string `json:"file"`
	Path string `json:"path"`
	// Busy is true while the lock is held by another holder past the wait.
	Busy        bool    `json:"busy"`
	BusySeconds float64 `json:"busy_seconds,omitempty"`
	BusySince   string  `json:"busy_since,omitempty"`
	// Timeouts counts the waits that timed out since this process last took
	// the lock. A successful acquisition resets it, except for a lock file
	// this process has replaced or failed to replace, whose count is kept for
	// as long as the entry is (see recordAcquired).
	Timeouts  int `json:"timeouts"`
	Takeovers int `json:"takeovers"`
	// LastTakeover is when this process last replaced the lock file.
	LastTakeover  string `json:"last_takeover,omitempty"`
	TakeoverError string `json:"takeover_error,omitempty"`
	// LastTakeoverAt is LastTakeover as a time, for callers that age it.
	LastTakeoverAt time.Time `json:"-"`
}

// Health lists the lock files that are busy now, or that this process has
// replaced or failed to replace, sorted by path. A lock that is being taken
// normally is not listed.
func Health() []Status {
	mu.Lock()
	defer mu.Unlock()
	out := []Status{}
	for path, st := range states {
		busy := !st.busySince.IsZero()
		entry := Status{File: filepath.Base(path), Path: path, Busy: busy, Timeouts: st.timeouts,
			Takeovers: st.takeovers, TakeoverError: st.takeoverError}
		if busy {
			entry.BusySeconds = now().Sub(st.busySince).Round(time.Second).Seconds()
			entry.BusySince = st.busySince.UTC().Format(time.RFC3339)
		}
		if !st.lastTakeover.IsZero() {
			entry.LastTakeover = st.lastTakeover.UTC().Format(time.RFC3339)
			entry.LastTakeoverAt = st.lastTakeover
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}
