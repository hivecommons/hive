package filelock

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	testWait       = 40 * time.Millisecond
	testStaleAfter = time.Minute
	testCeiling    = 10 * time.Second
)

// fakeClock replaces the package clock and returns the function that moves it.
func fakeClock(t *testing.T) (advance func(time.Duration)) {
	t.Helper()
	var clockMu sync.Mutex
	current := time.Now()
	previous := now
	now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return current
	}
	ResetForTest()
	t.Cleanup(func() { now = previous; ResetForTest() })
	return func(d time.Duration) {
		clockMu.Lock()
		current = current.Add(d)
		clockMu.Unlock()
	}
}

func openLock(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, lockFileMode)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// hold takes the lock through its own open file, as another process would.
func hold(t *testing.T, path string) *os.File {
	t.Helper()
	f := openLock(t, path)
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestLockExclusiveIsBoundedBacksOffAndRecovers(t *testing.T) {
	advance := fakeClock(t)
	path := filepath.Join(t.TempDir(), "state.lock")
	holder := hold(t, path)
	f := openLock(t, path)

	done := make(chan error, 1)
	go func() { done <- LockExclusive(f, testWait) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "state.lock") {
			t.Fatalf("lock under a held lock = %v, want ErrBusy naming the file", err)
		}
	case <-time.After(testCeiling):
		t.Fatal("LockExclusive blocked past its wait")
	}
	if BusyFor(path) < testWait {
		t.Fatalf("BusyFor = %s, want at least the wait that timed out", BusyFor(path))
	}

	// Inside the backoff the lock is refused without an attempt: it is free
	// now and the call still reports busy, and the hook does not run.
	Unlock(holder)
	attempts := 0
	restore := SetAcquireHookForTest(func(string) { attempts++ })
	defer restore()
	if err := LockExclusive(f, testWait); !errors.Is(err, ErrBusy) {
		t.Fatalf("lock inside the backoff = %v, want ErrBusy", err)
	}
	if attempts != 0 {
		t.Fatalf("a refusal inside the backoff reached the kernel %d times", attempts)
	}
	health := Health()
	if len(health) != 1 || !health[0].Busy || health[0].File != "state.lock" || health[0].Timeouts != 1 || health[0].BusySince == "" {
		t.Fatalf("health while busy = %+v", health)
	}

	advance(BusyBackoff)
	if err := LockExclusive(f, testWait); err != nil {
		t.Fatalf("lock after the backoff with the holder gone: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("hook ran %d times for one acquisition", attempts)
	}
	if BusyFor(path) != 0 || len(Health()) != 0 {
		t.Fatalf("a taken lock must clear the busy state and leave health, got %s %+v", BusyFor(path), Health())
	}
	Unlock(f)
	other := openLock(t, path)
	if err := LockExclusive(other, testWait); err != nil {
		t.Fatalf("Unlock did not release the lock: %v", err)
	}
}

func TestLockExclusiveWaitsForAShortHoldAndReturnsOtherErrors(t *testing.T) {
	fakeClock(t)
	path := filepath.Join(t.TempDir(), "state.lock")
	holder := hold(t, path)
	released := make(chan struct{})
	go func() {
		defer close(released)
		<-time.After(2 * testWait)
		Unlock(holder)
	}()
	f := openLock(t, path)
	if err := LockExclusive(f, testCeiling); err != nil {
		t.Fatalf("lock behind a short hold = %v, want it to wait and succeed", err)
	}
	<-released
	if len(Health()) != 0 {
		t.Fatalf("ordinary contention must not appear in health: %+v", Health())
	}

	closed := openLock(t, filepath.Join(t.TempDir(), "closed.lock"))
	_ = closed.Close()
	if err := LockExclusive(closed, testWait); err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("lock on a closed file = %v, want the kernel's error", err)
	}
}

func TestOwnerRecordAndStillCurrent(t *testing.T) {
	fakeClock(t)
	path := filepath.Join(t.TempDir(), "state.lock")
	f := openLock(t, path)
	if owner := ReadOwner(f); owner != (Owner{}) {
		t.Fatalf("an empty lock file has no owner, got %+v", owner)
	}
	if _, err := f.WriteAt([]byte(strings.Repeat("x", 512)), 0); err != nil {
		t.Fatal(err)
	}
	if owner := ReadOwner(f); owner != (Owner{}) {
		t.Fatalf("a lock file that holds no record has no owner, got %+v", owner)
	}
	if err := WriteOwner(f, Owner{Generation: 7, TakenOver: true, PID: 1, Host: "elsewhere"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded Owner
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("owner record %q is not one JSON value: %v", raw, err)
	}
	owner := ReadOwner(f)
	if owner != decoded || owner.PID != os.Getpid() || owner.Host == "elsewhere" || owner.AcquiredAt.IsZero() || owner.Generation != 7 || !owner.TakenOver {
		t.Fatalf("owner record = %+v, want this process with generation 7 and the taken-over mark kept", owner)
	}
	if !StillCurrent(f, path) {
		t.Fatal("the lock file is still the one at its path")
	}
	moved := path + ".moved"
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if StillCurrent(f, path) {
		t.Fatal("a renamed-away lock file with nothing at its path is not current")
	}
	openLock(t, path)
	if StillCurrent(f, path) {
		t.Fatal("a replaced lock file is not current")
	}
	_ = f.Close()
	if StillCurrent(f, path) {
		t.Fatal("a closed lock file is not current")
	}
}

// makeBusy drives path into the timed-out state through a real timeout.
func makeBusy(t *testing.T, path string) {
	t.Helper()
	if err := LockExclusive(openLock(t, path), testWait); !errors.Is(err, ErrBusy) {
		t.Fatalf("expected a timeout, got %v", err)
	}
}

func setAge(t *testing.T, path string, age time.Duration) {
	t.Helper()
	at := now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestTakeOverStaleNeedsBothAnOldHolderAndAContinuousBusyPeriod(t *testing.T) {
	advance := fakeClock(t)
	path := filepath.Join(t.TempDir(), "state.lock")
	holder := hold(t, path)

	// Never seen busy by this process: nothing happens, whatever the age.
	setAge(t, path, 2*testStaleAfter)
	if took, err := TakeOverStale(path, testStaleAfter); took || err != nil {
		t.Fatalf("takeover without a busy period = %v %v", took, err)
	}
	makeBusy(t, path)
	// Busy, but not for long enough yet.
	if took, _ := TakeOverStale(path, testStaleAfter); took {
		t.Fatal("takeover before the lock was busy for staleAfter")
	}
	advance(testStaleAfter)
	// Busy for long enough, but the holder's record is fresh: a live holder.
	if err := WriteOwner(holder, Owner{Generation: 4}); err != nil {
		t.Fatal(err)
	}
	if took, _ := TakeOverStale(path, testStaleAfter); took {
		t.Fatal("takeover from a holder whose record is fresh")
	}
	if !StillCurrent(holder, path) {
		t.Fatal("a refused takeover must not replace the lock file")
	}

	// Both true: the file is replaced in one step by a new one that carries
	// the next generation and the taken-over mark, and the path is free for
	// a new lock.
	advance(testStaleAfter)
	took, err := TakeOverStale(path, testStaleAfter)
	if !took || err != nil {
		t.Fatalf("takeover of a stale lock = %v %v", took, err)
	}
	if StillCurrent(holder, path) {
		t.Fatal("the old holder must be able to see it was replaced")
	}
	if _, err := os.Stat(path + takeoverMarkerSuffix); !os.IsNotExist(err) {
		t.Fatal("the takeover marker must have become the lock file")
	}
	fresh := openLock(t, path)
	if err := LockExclusive(fresh, testWait); err != nil {
		t.Fatalf("lock after takeover: %v", err)
	}
	if owner := ReadOwner(fresh); owner.Generation != 5 || !owner.TakenOver || owner.AcquiredAt.IsZero() {
		t.Fatalf("replacement lock record = %+v, want generation 5 with the taken-over mark", owner)
	}
	health := Health()
	if len(health) != 1 || health[0].Busy || health[0].Takeovers != 1 || health[0].LastTakeover == "" || health[0].LastTakeoverAt.IsZero() {
		t.Fatalf("health after takeover = %+v", health)
	}
}

func TestTakeOverStaleUsesModTimeWithoutARecordAndLeavesAFreedLock(t *testing.T) {
	advance := fakeClock(t)
	path := filepath.Join(t.TempDir(), "state.lock")
	holder := hold(t, path)
	makeBusy(t, path)
	advance(2 * testStaleAfter)

	// A lock file with no owner record is aged by its modification time.
	setAge(t, path, testStaleAfter/2)
	if took, _ := TakeOverStale(path, testStaleAfter); took {
		t.Fatal("takeover of a recordless lock file modified recently")
	}
	setAge(t, path, 2*testStaleAfter)

	// The holder lets go before the takeover looks: nothing is replaced, the
	// caller is told to try again, and no takeover is counted.
	Unlock(holder)
	took, err := TakeOverStale(path, testStaleAfter)
	if !took || err != nil {
		t.Fatalf("takeover of a freed lock = %v %v, want a retry signal", took, err)
	}
	if !StillCurrent(holder, path) {
		t.Fatal("a freed lock must not be replaced")
	}
	if _, err := os.Stat(path + takeoverMarkerSuffix); !os.IsNotExist(err) {
		t.Fatal("an unused takeover marker must be removed")
	}
	if health := Health(); len(health) != 1 || health[0].Takeovers != 0 {
		t.Fatalf("a freed lock must not count as a takeover: %+v", health)
	}
	if err := LockExclusive(openLock(t, path), testWait); err != nil {
		t.Fatalf("retry after a freed lock must not be refused by the backoff: %v", err)
	}
}

func TestTakeOverStaleIsSerializedByItsMarkerAndReportsFailure(t *testing.T) {
	advance := fakeClock(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "state.lock")
	hold(t, path)
	makeBusy(t, path)
	advance(2 * testStaleAfter)
	setAge(t, path, 2*testStaleAfter)

	// Another process is mid-takeover: stand back.
	marker := path + takeoverMarkerSuffix
	if err := os.WriteFile(marker, nil, lockFileMode); err != nil {
		t.Fatal(err)
	}
	setAge(t, marker, 0)
	if took, err := TakeOverStale(path, testStaleAfter); took || err != nil {
		t.Fatalf("takeover beside a live marker = %v %v", took, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("a recent marker belongs to someone else and must stay")
	}
	// A marker left by a process that died is cleared, and the next attempt
	// goes through.
	setAge(t, marker, 2*testStaleAfter)
	if took, _ := TakeOverStale(path, testStaleAfter); took {
		t.Fatal("the attempt that clears an old marker does not itself take over")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("an old marker must be cleared")
	}

	// A replacement that cannot be installed is reported and shown in health,
	// and leaves no marker behind. Here the lock path stops being a file
	// between the checks and the rename.
	renameErr := errors.New("rename refused")
	installHook = func() error { return renameErr }
	took, err := TakeOverStale(path, testStaleAfter)
	installHook = nil
	if took || !errors.Is(err, renameErr) {
		t.Fatalf("takeover with a failed install = %v %v, want the error", took, err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatal("a failed takeover must remove its marker")
	}
	health := Health()
	if len(health) != 1 || health[0].TakeoverError == "" || !health[0].Busy {
		t.Fatalf("health after a failed takeover = %+v", health)
	}

	// A missing lock file is an error from the age read, not a takeover.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if took, err := TakeOverStale(path, testStaleAfter); took || err == nil {
		t.Fatalf("takeover of a missing lock file = %v %v", took, err)
	}
}

func TestMarkBusyForTestRefusesAtOnce(t *testing.T) {
	fakeClock(t)
	path := filepath.Join(t.TempDir(), "state.lock")
	MarkBusyForTest(path)
	if err := LockExclusive(openLock(t, path), testCeiling); !errors.Is(err, ErrBusy) {
		t.Fatalf("lock on a marked file = %v, want ErrBusy", err)
	}
}

// An interrupted lock call is retried at once, but the deadline is checked
// before every retry: a call that keeps being interrupted returns ErrBusy at
// the end of the wait instead of spinning.
func TestLockExclusiveBoundsAnInterruptedCall(t *testing.T) {
	fakeClock(t)
	f := openLock(t, filepath.Join(t.TempDir(), "state.lock"))
	calls := 0
	interruptions := 2
	flock = func(fd int, how int) error {
		calls++
		if calls <= interruptions {
			return syscall.EINTR
		}
		return syscall.Flock(fd, how)
	}
	t.Cleanup(func() { flock = syscall.Flock })
	if err := LockExclusive(f, testCeiling); err != nil || calls != interruptions+1 {
		t.Fatalf("lock after %d interruptions = %v in %d calls, want success on the next call", interruptions, err, calls)
	}
	Unlock(f)

	flock = func(int, int) error { return syscall.EINTR }
	done := make(chan error, 1)
	go func() { done <- LockExclusive(f, testWait) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrBusy) {
			t.Fatalf("a call interrupted for the whole wait = %v, want ErrBusy", err)
		}
	case <-time.After(testCeiling):
		t.Fatal("a call that keeps being interrupted must stop at the deadline")
	}
}

// The holder record is replaced in place: a shorter record leaves nothing of
// a longer one behind, and the file is never empty between the two.
func TestWriteOwnerReplacesALongerRecordCompletely(t *testing.T) {
	fakeClock(t)
	path := filepath.Join(t.TempDir(), "state.lock")
	f := openLock(t, path)
	if _, err := f.WriteAt([]byte(`{"host":"`+strings.Repeat("h", 900)+`","pid":1,"generation":9}`+"\n"), 0); err != nil {
		t.Fatal(err)
	}
	if owner := ReadOwner(f); owner.Generation != 9 {
		t.Fatalf("premise: the long record reads back, got %+v", owner)
	}
	if err := WriteOwner(f, Owner{Generation: 2}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(raw, []byte("\n")) != 1 || len(raw) > 300 {
		t.Fatalf("the file must hold exactly the new record, has %d bytes: %q", len(raw), raw)
	}
	if owner := ReadOwner(f); owner.Generation != 2 || owner.PID != os.Getpid() {
		t.Fatalf("record after the rewrite = %+v", owner)
	}
	_ = f.Close()
	if err := WriteOwner(f, Owner{}); err == nil {
		t.Fatal("writing the record to a closed file must fail")
	}
}

// The record is read through a new open of the lock file. When the name no
// longer leads to the held file (it was replaced or removed), the held file
// is what is read.
func TestReadOwnerReadsTheHeldFileEvenAfterItsNameChanged(t *testing.T) {
	fakeClock(t)
	path := filepath.Join(t.TempDir(), "state.lock")
	held := openLock(t, path)
	if err := WriteOwner(held, Owner{Generation: 4}); err != nil {
		t.Fatal(err)
	}
	// Replaced: another file now has the name.
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	replacement := openLock(t, path)
	if err := WriteOwner(replacement, Owner{Generation: 5, TakenOver: true}); err != nil {
		t.Fatal(err)
	}
	if owner := ReadOwner(held); owner.Generation != 4 {
		t.Fatalf("a replaced lock file must still read its own record, got %+v", owner)
	}
	if owner := ReadOwner(replacement); owner.Generation != 5 || !owner.TakenOver {
		t.Fatalf("the replacement reads its record, got %+v", owner)
	}
	// Removed: nothing has the name.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if owner := ReadOwner(replacement); owner.Generation != 5 {
		t.Fatalf("a removed lock file must still read its own record, got %+v", owner)
	}
	// A record longer than the bound is not read as a record.
	long := openLock(t, filepath.Join(t.TempDir(), "long.lock"))
	if _, err := long.WriteAt([]byte(`{"host":"`+strings.Repeat("h", 2*maxOwnerBytes)+`","generation":7}`), 0); err != nil {
		t.Fatal(err)
	}
	if owner := ReadOwner(long); owner != (Owner{}) {
		t.Fatalf("an over-long record must read as none, got generation %d", owner.Generation)
	}
	if _, owner, err := holderAge(long.Name()); err != nil || owner != (Owner{}) {
		t.Fatalf("holderAge of an over-long record = %+v %v", owner, err)
	}
}
