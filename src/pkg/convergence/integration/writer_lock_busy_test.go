package integration

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

// Bounds the tests below use in place of the production wait and backoff, and
// the ceiling a call that must not block is held to.
const (
	testWriterLockWait    = 60 * time.Millisecond
	testWriterLockBackoff = time.Hour
	testCallCeiling       = 10 * time.Second
)

func shortWriterLock(t *testing.T, wait, backoff time.Duration) {
	t.Helper()
	oldWait, oldBackoff := writerLockWait, writerLockBusyBackoff
	writerLockWait, writerLockBusyBackoff = wait, backoff
	t.Cleanup(func() { writerLockWait, writerLockBusyBackoff = oldWait, oldBackoff })
}

// holdWriterLock takes the journal's file lock the way another hub process
// (or a lock a dead one left on a shared volume) holds it, and returns the
// release.
func holdWriterLock(t *testing.T, path string) func() {
	t.Helper()
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// within fails the test when fn has not returned inside testCallCeiling: the
// defect this file pins is a call that never returns.
func within(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(testCallCeiling):
		t.Fatalf("%s did not return within %s while another writer held the journal lock", what, testCallCeiling)
	}
}

// A journal whose writer lock is held elsewhere must fail an open and a write
// with ErrWriterLockBusy inside the wait bound instead of blocking, must keep
// refusing at once during the backoff, and must work again afterwards with
// the state it had.
func TestWriterLockHeldElsewhereIsBoundedAndRecovers(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, testWriterLockBackoff)
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	putIntent(t, s, testIntent(1))
	release := holdWriterLock(t, path)

	var openErr, appendErr error
	within(t, "Open", func() { _, openErr = Open(path) })
	if !errors.Is(openErr, ErrWriterLockBusy) {
		t.Fatalf("Open under a held lock = %v, want ErrWriterLockBusy", openErr)
	}
	second := testIntent(2)
	within(t, "EnsureIntent", func() { appendErr = s.EnsureIntent(second) })
	if !errors.Is(appendErr, ErrWriterLockBusy) {
		t.Fatalf("EnsureIntent under a held lock = %v, want ErrWriterLockBusy", appendErr)
	}
	if _, found := s.Intent(second.Key); found {
		t.Fatal("a write refused for a busy lock must not change the folded state")
	}
	if _, found := s.Intent(testIntent(1).Key); !found {
		t.Fatal("reads of the folded state must keep working while the lock is busy")
	}

	// Inside the backoff the store refuses without trying the lock: the lock
	// is free now, and the call still reports busy.
	release()
	if err := s.EnsureIntent(second); !errors.Is(err, ErrWriterLockBusy) {
		t.Fatalf("EnsureIntent inside the backoff = %v, want ErrWriterLockBusy without a new attempt", err)
	}

	// Past the backoff the same store writes again.
	s.mu.Lock()
	s.lockBusyUntil = time.Now().Add(-time.Second)
	s.mu.Unlock()
	if err := s.EnsureIntent(second); err != nil {
		t.Fatalf("EnsureIntent after the lock was released: %v", err)
	}
	if !s.lockBusyUntil.IsZero() {
		t.Fatal("a successful lock must clear the busy backoff")
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, intent := range []Intent{testIntent(1), second} {
		if _, found := reopened.Intent(intent.Key); !found {
			t.Fatalf("journal lost %s across the busy period", intent.Key)
		}
	}
}

// A holder that lets go inside the wait bound is waited for: a short hold by
// another writer is ordinary contention, not an error.
func TestWriterLockWaitsForAShortHold(t *testing.T) {
	const holdFor = 80 * time.Millisecond
	shortWriterLock(t, testCallCeiling, testWriterLockBackoff)
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	putIntent(t, s, testIntent(1))
	release := holdWriterLock(t, path)
	timer := time.AfterFunc(holdFor, release)
	defer timer.Stop()
	if err := s.EnsureIntent(testIntent(2)); err != nil {
		t.Fatalf("EnsureIntent behind a short hold = %v, want it to wait and succeed", err)
	}
	if !s.lockBusyUntil.IsZero() {
		t.Fatal("ordinary contention must not start the busy backoff")
	}
}

// An error from flock that is not contention is returned as it is and does
// not start the backoff.
func TestAcquireWriterFlockReturnsOtherErrors(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "lock")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	err = acquireWriterFlock(f, testWriterLockWait)
	if err == nil || errors.Is(err, ErrWriterLockBusy) {
		t.Fatalf("flock on a closed file = %v, want the kernel's error", err)
	}
}
