package atomicfile

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// A second locker on the same lock file must fail while the first holds it,
// and succeed again once the first releases.
func TestLockExcludesSecondLocker(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json.lock")

	unlock := Lock(path, 0)
	if unlock == nil {
		t.Fatal("first Lock failed")
	}
	if second := Lock(path, 0); second != nil {
		second()
		t.Fatal("second Lock succeeded while the first was held")
	}
	unlock()
	if third := Lock(path, 0); third == nil {
		t.Fatal("Lock failed after the first was released")
	} else {
		third()
	}
}

// The lock is per open file description, not per goroutine: two goroutines
// of one process serialize on it exactly like two pods do, so a store's
// read-merge-write cycles serialize within a process too (tests rely on
// this, and so do the two store instances a process may build over one
// file).
func TestLockSerializesConcurrentSections(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json.lock")

	const rounds = 50
	var mu sync.Mutex
	counter := 0
	inside := 0
	maxInside := 0
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < rounds; i++ {
				unlock := Lock(path, 5*time.Second)
				if unlock == nil {
					t.Error("Lock failed under contention")
					return
				}
				mu.Lock()
				inside++
				if inside > maxInside {
					maxInside = inside
				}
				counter++
				inside--
				mu.Unlock()
				unlock()
			}
		}()
	}
	wg.Wait()
	if counter != 4*rounds {
		t.Fatalf("counter = %d, want %d", counter, 4*rounds)
	}
	if maxInside != 1 {
		t.Fatalf("critical section entered by %d goroutines at once, want 1", maxInside)
	}
}

// A lock path whose file cannot be created degrades to nil, never to a
// panic or a block.
func TestLockUnwritablePathReturnsNil(t *testing.T) {
	dir := t.TempDir()
	// A directory occupying the lock file's name makes OpenFile fail.
	path := filepath.Join(dir, "state.json.lock")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if unlock := Lock(path, 0); unlock != nil {
		unlock()
		t.Fatal("Lock succeeded on a path that cannot be a file")
	}
}

// The lock file's parent directory is created when missing, like
// WriteFile's callers expect of a store booting on a fresh volume.
func TestLockCreatesMissingDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "deeper", "state.json.lock")
	unlock := Lock(path, 0)
	if unlock == nil {
		t.Fatal("Lock failed on a path in a missing directory")
	}
	unlock()
}
