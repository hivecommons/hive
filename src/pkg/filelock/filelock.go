// Package filelock is the one way hive code takes an exclusive advisory lock
// on a lock file. It exists because a plain blocking flock has no timeout: on
// a shared network volume the server can keep a lock for a holder that is
// gone, and every caller then parks in the kernel for good. Every lock taken
// here waits a bounded time, fails with ErrBusy after it, and is visible to
// the health surfaces by file name while it is busy.
package filelock

import (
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
	// takeoverMarkerSuffix names the file that makes one process at a time
	// replace a lock file; staleSuffix names where the replaced one is kept.
	takeoverMarkerSuffix = ".takeover"
	staleSuffix          = ".stale"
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
	// now is the clock; a variable so tests can move it.
	now = time.Now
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
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			recordAcquired(path)
			return nil
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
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
		time.Sleep(pollInterval)
	}
}

// recordAcquired clears the busy state of a lock that was just taken. A lock
// file with no history worth reporting is forgotten, so the many per-key lock
// files some stores use do not accumulate here.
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

// Owner is the record a holder writes into its lock file with WriteOwner. It
// is what lets another process tell a lock that is being used from one the
// volume kept for a holder that is gone.
type Owner struct {
	Host       string    `json:"host"`
	PID        int       `json:"pid"`
	AcquiredAt time.Time `json:"acquired_at"`
}

// WriteOwner records the calling process as the holder in the lock file it
// has just locked. A failure is returned for the caller to log; the lock is
// still held.
func WriteOwner(f *os.File) error {
	host, _ := os.Hostname()
	b, err := json.Marshal(Owner{Host: host, PID: os.Getpid(), AcquiredAt: now().UTC()})
	if err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err = f.WriteAt(append(b, '\n'), 0)
	return err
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

// holderAge is how long ago the lock file's holder last took it: from the
// owner record when there is one, else from the file's modification time (a
// lock file written before owner records existed).
func holderAge(path string) (time.Duration, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	at := info.ModTime()
	if b, err := os.ReadFile(path); err == nil {
		var owner Owner
		if json.Unmarshal(b, &owner) == nil && !owner.AcquiredAt.IsZero() {
			at = owner.AcquiredAt
		}
	}
	return now().Sub(at), nil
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
// neither can be true for it. The old file is renamed to path+".stale", not
// deleted. A marker file created exclusively makes one process at a time do
// this.
//
// What it cannot rule out: a holder that is alive but has been stopped inside
// its critical section for longer than staleAfter. Such a holder must check
// StillCurrent before it writes.
func TakeOverStale(path string, staleAfter time.Duration) (bool, error) {
	if BusyFor(path) < staleAfter {
		return false, nil
	}
	age, err := holderAge(path)
	if err != nil || age < staleAfter {
		return false, err
	}
	marker := path + takeoverMarkerSuffix
	m, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, lockFileMode)
	if err != nil {
		// Another process is replacing the file, or died doing so. A marker
		// that is itself old is cleared so the next attempt can proceed.
		if info, statErr := os.Stat(marker); statErr == nil && now().Sub(info.ModTime()) >= staleAfter {
			_ = os.Remove(marker)
		}
		return false, nil
	}
	_ = m.Close()
	defer func() { _ = os.Remove(marker) }()
	// Re-read under the marker: another process may have replaced the file,
	// or the holder may have let go, since the check above.
	if age, err := holderAge(path); err != nil || age < staleAfter {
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
	if err := os.Rename(path, path+staleSuffix); err != nil {
		recordTakeover(path, err)
		return false, err
	}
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
	Timeouts    int     `json:"timeouts"`
	Takeovers   int     `json:"takeovers"`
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
