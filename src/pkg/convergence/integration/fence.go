package integration

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrWriterLockBusy reports that another writer held the journal's file lock
// for longer than this store waits. The store's folded state is unchanged and
// a later call may succeed.
var ErrWriterLockBusy = errors.New("integration journal writer lock is held by another writer")

const (
	// defaultWriterLockWait bounds how long one call waits for the file lock.
	// A holder only replays, appends or compacts the journal, so a longer
	// hold means a stuck or dead writer, not a slow one.
	defaultWriterLockWait = 2 * time.Second
	// defaultWriterLockBusyBackoff is how long the store refuses without
	// waiting after a timed-out wait, so callers queued on the store's mutex
	// do not each pay the whole wait in turn.
	defaultWriterLockBusyBackoff = 5 * time.Second
	// writerLockPollInterval is the pause between non-blocking lock attempts.
	writerLockPollInterval = 10 * time.Millisecond
)

// writerLockWait and writerLockBusyBackoff are variables so tests can shorten
// them.
var (
	writerLockWait        = defaultWriterLockWait
	writerLockBusyBackoff = defaultWriterLockBusyBackoff
)

// acquireWriterFlock takes the exclusive lock without ever blocking in the
// kernel: a blocking flock on a shared volume has no timeout, and one stuck
// holder then parks every caller of the store for good.
func acquireWriterFlock(lock *os.File, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		if !time.Now().Before(deadline) {
			return ErrWriterLockBusy
		}
		time.Sleep(writerLockPollInterval)
	}
}

// writerLock fences multiple hub processes and catches up only the appended
// suffix before making a decision. No forge I/O runs while this lock is held.
// It waits at most writerLockWait for the file lock and returns
// ErrWriterLockBusy after that; for writerLockBusyBackoff afterwards it
// returns the same error at once.
func (s *Store) writerLock() (func(), error) {
	if !s.lockBusyUntil.IsZero() && time.Now().Before(s.lockBusyUntil) {
		return nil, ErrWriterLockBusy
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := acquireWriterFlock(lock, writerLockWait); err != nil {
		_ = lock.Close()
		if errors.Is(err, ErrWriterLockBusy) {
			s.lockBusyUntil = time.Now().Add(writerLockBusyBackoff)
		}
		return nil, err
	}
	s.lockBusyUntil = time.Time{}
	unlock := func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); _ = lock.Close() }
	f, err := os.Open(s.path)
	if os.IsNotExist(err) && s.offset == 0 {
		return unlock, nil
	}
	if err != nil {
		unlock()
		return nil, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		unlock()
		return nil, err
	}
	// Another writer compacted: the journal was replaced by a file that
	// starts with a checkpoint, so replay it from its start.
	if s.journal != nil && !os.SameFile(s.journal, stat) {
		s.reset()
	}
	if stat.Size() < s.offset {
		unlock()
		return nil, fmt.Errorf("integration journal truncated; refusing stale writer")
	}
	if stat.Size() > maxJournalBytes {
		unlock()
		return nil, fmt.Errorf("integration journal exceeds bounded replay size")
	}
	if stat.Size() == s.offset {
		s.journal = stat
		return unlock, nil
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], stat.Size()-1); err != nil || last[0] != '\n' {
		unlock()
		return nil, fmt.Errorf("integration journal has an incomplete concurrent record")
	}
	if _, err := f.Seek(s.offset, 0); err != nil {
		unlock()
		return nil, err
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), maxCheckpointBytes)
	for scanner.Scan() {
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			unlock()
			return nil, err
		}
		if event.Checkpoint == nil && len(scanner.Bytes()) >= maxJournalRecordBytes {
			unlock()
			return nil, fmt.Errorf("integration event exceeds journal record bound")
		}
		// Releases are admitted past the index bound by appendLocked, so replay
		// must accept them too; the byte bound above still caps the journal.
		if len(s.seen) > maxJournalRecords && event.Release == "" {
			unlock()
			return nil, fmt.Errorf("integration journal exceeds bounded replay index")
		}
		if err := s.validate(event); err != nil {
			unlock()
			return nil, err
		}
		s.apply(event)
		s.offset += int64(len(scanner.Bytes()) + 1)
		s.records++
		if event.Checkpoint != nil {
			s.checkpointBytes = s.offset
		}
	}
	if err := scanner.Err(); err != nil {
		unlock()
		return nil, err
	}
	s.journal = stat
	return unlock, nil
}
