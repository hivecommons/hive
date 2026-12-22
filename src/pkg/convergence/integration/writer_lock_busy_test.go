package integration

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/filelock"
)

// Bounds the tests below use in place of the production wait, and the ceiling
// a call that must not block is held to.
const (
	testWriterLockWait = 60 * time.Millisecond
	testStaleAfter     = 20 * time.Millisecond
	testCallCeiling    = 10 * time.Second
)

func shortWriterLock(t *testing.T, wait, staleAfter time.Duration) {
	t.Helper()
	oldWait, oldStale := lockWaitNanos.Load(), lockStaleNanos.Load()
	lockWaitNanos.Store(int64(wait))
	lockStaleNanos.Store(int64(staleAfter))
	filelock.ResetForTest()
	t.Cleanup(func() {
		lockWaitNanos.Store(oldWait)
		lockStaleNanos.Store(oldStale)
		filelock.ResetForTest()
	})
}

// holdWriterLock takes the journal's file lock the way another hub process
// (or a lock a dead one left on a shared volume) holds it, and returns the
// holder's file and the release.
func holdWriterLock(t *testing.T, path string) (*os.File, func()) {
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
	return f, release
}

// countWriterLocks counts the acquisitions of the journal lock that reach the
// kernel from here on.
func countWriterLocks(t *testing.T) *atomic.Int64 {
	t.Helper()
	var n atomic.Int64
	t.Cleanup(filelock.SetAcquireHookForTest(func(string) { n.Add(1) }))
	return &n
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

func journalWithIntent(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	putIntent(t, s, testIntent(1))
	return s, path
}

// A journal whose writer lock is held by a live holder (its record is fresh)
// must fail an open and a write with ErrWriterLockBusy inside the wait bound
// instead of blocking, must not replace the lock, must keep refusing at once
// during the backoff, and must work again afterwards with the state it had.
func TestWriterLockHeldElsewhereIsBoundedAndRecovers(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	s, path := journalWithIntent(t)
	holder, release := holdWriterLock(t, path)
	if err := filelock.WriteOwner(holder, filelock.Owner{}); err != nil {
		t.Fatal(err)
	}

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
	if !filelock.StillCurrent(holder, path+".lock") {
		t.Fatal("a lock whose holder is alive must not be replaced")
	}

	// Inside the backoff the store refuses without trying the lock: the lock
	// is free now, and the call still reports busy.
	release()
	if err := s.EnsureIntent(second); !errors.Is(err, ErrWriterLockBusy) {
		t.Fatalf("EnsureIntent inside the backoff = %v, want ErrWriterLockBusy without a new attempt", err)
	}

	// Past the backoff the same store writes again.
	filelock.ResetForTest()
	if err := s.EnsureIntent(second); err != nil {
		t.Fatalf("EnsureIntent after the lock was released: %v", err)
	}
	if s.heldLock != nil {
		t.Fatal("the held lock file must be forgotten on unlock")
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
	shortWriterLock(t, testCallCeiling, time.Hour)
	s, path := journalWithIntent(t)
	_, release := holdWriterLock(t, path)
	released := make(chan struct{})
	go func() { defer close(released); <-time.After(holdFor); release() }()
	if err := s.EnsureIntent(testIntent(2)); err != nil {
		t.Fatalf("EnsureIntent behind a short hold = %v, want it to wait and succeed", err)
	}
	<-released
	if len(filelock.Health()) != 0 {
		t.Fatalf("ordinary contention must not be reported: %+v", filelock.Health())
	}
}

// The stall of 2026-12-22: the lock was kept by the volume for a holder that
// was gone. Such a lock (busy past the stale threshold, holder record as old)
// is replaced by the writer itself, the write goes through in the same call,
// the old file is kept, and the replacement is reported.
func TestStaleWriterLockIsReplacedWithoutAnOperator(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, testStaleAfter)
	s, path := journalWithIntent(t)
	holder, _ := holdWriterLock(t, path)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path+".lock", old, old); err != nil {
		t.Fatal(err)
	}

	var err error
	within(t, "EnsureIntent", func() { err = s.EnsureIntent(testIntent(2)) })
	if err != nil {
		t.Fatalf("EnsureIntent behind a stale lock = %v, want the lock replaced and the write made", err)
	}
	if _, found := s.Intent(testIntent(2).Key); !found {
		t.Fatal("the write behind a replaced lock must be applied")
	}
	if filelock.StillCurrent(holder, path+".lock") {
		t.Fatal("the stale lock file must be replaced by a new one")
	}
	health := filelock.Health()
	if len(health) != 1 || health[0].Takeovers != 1 || health[0].Busy || health[0].File != "ledger.jsonl.lock" {
		t.Fatalf("health after a replaced lock = %+v", health)
	}
	lockFile, openErr := os.Open(path + ".lock")
	if openErr != nil {
		t.Fatal(openErr)
	}
	defer lockFile.Close()
	// The replacement carried the next generation and the taken-over mark;
	// the writer rewrote the journal under it and cleared the mark.
	if owner := filelock.ReadOwner(lockFile); owner.Generation != 2 || owner.TakenOver || owner.PID != os.Getpid() {
		t.Fatalf("lock record after the takeover = %+v, want generation 2 held by this process with the mark cleared", owner)
	}
	if status := s.JournalStatus(); status.LockGeneration != 2 || status.LastCompaction == nil {
		t.Fatalf("the first holder after a takeover must rewrite the journal as a checkpoint: %+v", status)
	}
	if generation := headGeneration(path); generation != 2 {
		t.Fatalf("journal head generation = %d, want 2", generation)
	}
	if live, err := os.Stat(s.liveLinkPath(2)); err != nil {
		t.Fatalf("the rewritten journal must have its live link: %v", err)
	} else if current, _ := os.Stat(path); !os.SameFile(live, current) {
		t.Fatal("the live link must name the journal file")
	}
	// The next write takes the new lock normally.
	if err := s.EnsureIntent(testIntent(3)); err != nil {
		t.Fatal(err)
	}
}

// A writer whose lock file was replaced under it (it was judged gone while
// stopped inside its critical section) must refuse to append and to compact,
// leaving the journal and its own state alone.
func TestWriterRefusesToWriteAfterItsLockWasReplaced(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	s, path := journalWithIntent(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	s.mu.Lock()
	unlock, err := s.writerLock()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".lock", path+".lock.stale"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".lock", nil, 0600); err != nil {
		t.Fatal(err)
	}
	second := testIntent(2)
	appendErr := s.appendLocked(Event{Version: SchemaVersion, ID: "intent/replaced", At: second.ObservedAt, Intent: &second})
	compactErr := s.compactLocked()
	unlock()
	s.mu.Unlock()

	if !errors.Is(appendErr, errWriterLockReplaced) {
		t.Fatalf("append under a replaced lock = %v, want errWriterLockReplaced", appendErr)
	}
	if !errors.Is(compactErr, errWriterLockReplaced) {
		t.Fatalf("compaction under a replaced lock = %v, want errWriterLockReplaced", compactErr)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("a writer whose lock was replaced must not touch the journal")
	}
	if _, found := s.Intent(second.Key); found {
		t.Fatal("a refused append must not change the folded state")
	}
	if _, statErr := os.Stat(path + ".compact"); !os.IsNotExist(statErr) {
		t.Fatal("a refused compaction must not leave its temp file")
	}
	// Without a held lock there is nothing to check.
	if err := s.writerLockStillOurs(); err != nil {
		t.Fatalf("writerLockStillOurs with no lock held = %v", err)
	}
	// The next call takes the lock file now at the path and writes.
	if err := s.EnsureIntent(second); err != nil {
		t.Fatalf("EnsureIntent on the replacement lock: %v", err)
	}
}

// A lock file replaced between the open and the lock excludes no one: the
// writer must notice and take the file now at the path instead.
func TestWriterLockRetakesWhenItsFileWasReplacedBeforeLocking(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	s, path := journalWithIntent(t)
	var swapped atomic.Bool
	t.Cleanup(filelock.SetAcquireHookForTest(func(lockPath string) {
		if swapped.CompareAndSwap(false, true) {
			if err := os.Rename(lockPath, lockPath+".stale"); err != nil {
				t.Error(err)
			}
		}
	}))
	s.mu.Lock()
	unlock, err := s.writerLock()
	if err != nil {
		s.mu.Unlock()
		t.Fatal(err)
	}
	current := filelock.StillCurrent(s.heldLock, path+".lock")
	unlock()
	s.mu.Unlock()
	if !current {
		t.Fatal("the writer holds a lock file that is not the one at the journal's lock path")
	}
}

// An intent that is already recorded is answered from memory: no file lock,
// even while the lock is held elsewhere. A new intent, and a changed plan
// binding, take it exactly once each.
func TestEnsureIntentTakesTheFileLockOnlyToWrite(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	path := filepath.Join(t.TempDir(), "ledger.jsonl")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	enumerated := Intent{Version: SchemaVersion, Key: "o/r#7", Repo: "o/r", Base: "v5", Generation: 1, Plan: "unresolved",
		PlanNode: "o/r#7", Confidence: "unknown", Provenance: "dispatch-enumerator", ObservedAt: epoch}
	locks := countWriterLocks(t)
	if err := s.EnsureIntent(enumerated); err != nil {
		t.Fatal(err)
	}
	if locks.Load() != 1 {
		t.Fatalf("recording a new intent took the lock %d times, want 1", locks.Load())
	}

	holder, release := holdWriterLock(t, path)
	if err := filelock.WriteOwner(holder, filelock.Owner{}); err != nil {
		t.Fatal(err)
	}
	const repeats = 500
	for range repeats {
		if err := s.EnsureIntent(enumerated); err != nil {
			t.Fatalf("an already recorded intent must be answered from memory, got %v", err)
		}
	}
	if locks.Load() != 1 {
		t.Fatalf("%d repeats of a recorded intent took the lock %d more times, want 0", repeats, locks.Load()-1)
	}
	release()

	replanned := enumerated
	replanned.Plan, replanned.PlanNode, replanned.PlanRevision = "plan-a", "node-7", 2
	replanned.ObservedAt = epoch.Add(time.Hour)
	if err := s.EnsureIntent(replanned); err != nil {
		t.Fatal(err)
	}
	stored, _ := s.Intent(enumerated.Key)
	if locks.Load() != 2 || stored.Generation != 2 || stored.Plan != "plan-a" || !stored.ObservedAt.Equal(epoch) {
		t.Fatalf("a changed plan binding must take the lock once and record generation 2 keeping the first-seen time; locks=%d intent=%+v", locks.Load(), stored)
	}
	if err := s.EnsureIntent(replanned); err != nil || locks.Load() != 2 {
		t.Fatalf("the re-recorded binding must be answered from memory: err=%v locks=%d", err, locks.Load())
	}

	// A declared intent is never replaced by the enumerator, and asking costs
	// no lock either.
	declared := testIntent(9)
	putIntent(t, s, declared)
	base := locks.Load()
	other := declared
	other.Plan, other.Provenance = "unresolved", "dispatch-enumerator"
	if err := s.EnsureIntent(other); err != nil || locks.Load() != base {
		t.Fatalf("a declared intent must stand without a lock: err=%v locks=%d", err, locks.Load()-base)
	}
	if kept, _ := s.Intent(declared.Key); kept.Provenance != declared.Provenance {
		t.Fatalf("the enumerator replaced a declared intent: %+v", kept)
	}
}

// A decision that cannot append a reservation is a read: it takes no file
// lock and still answers while the lock is held elsewhere. Only an enforced
// reservation takes the lock, and it is refused when the lock is busy.
func TestDecideTakesTheFileLockOnlyToReserve(t *testing.T) {
	shortWriterLock(t, testWriterLockWait, time.Hour)
	s, path := journalWithIntent(t)
	key := testIntent(1).Key
	in := Input{Key: key, Repo: "o/r", Base: "v5", Now: epoch.Add(time.Minute)}
	holder, release := holdWriterLock(t, path)
	if err := filelock.WriteOwner(holder, filelock.Owner{}); err != nil {
		t.Fatal(err)
	}
	locks := countWriterLocks(t)

	for _, mode := range []string{config.IntegrationAdvisory, config.IntegrationEnforce} {
		if _, err := s.Decide(configFor(mode), in); err != nil {
			t.Fatalf("%s check under a held lock = %v, want an answer from memory", mode, err)
		}
	}
	reserving := in
	reserving.Reserve, reserving.Claim, reserving.ClaimGeneration, reserving.ClaimExpiresAt = true, "holder", 1, in.Now.Add(time.Hour)
	if _, err := s.Decide(configFor(config.IntegrationAdvisory), reserving); err != nil {
		t.Fatalf("an advisory reservation request appends nothing and must not need the lock: %v", err)
	}
	if locks.Load() != 0 {
		t.Fatalf("decisions that write nothing took the file lock %d times", locks.Load())
	}

	decision, err := s.Decide(configFor(config.IntegrationEnforce), reserving)
	if !errors.Is(err, ErrWriterLockBusy) || decision.Allowed || !decision.WouldBlock || decision.Reason != "durable admission fencing unavailable" {
		t.Fatalf("enforced reservation under a held lock = %+v %v, want a refusal for unavailable fencing", decision, err)
	}
	if locks.Load() != 1 {
		t.Fatalf("an enforced reservation must take the lock once, took %d", locks.Load())
	}
	release()
	filelock.ResetForTest()
	if _, err := s.Decide(configFor(config.IntegrationEnforce), reserving); err != nil {
		t.Fatalf("enforced reservation with the lock free: %v", err)
	}
}
