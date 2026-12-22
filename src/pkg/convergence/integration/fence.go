package integration

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/hivecommons/hive/pkg/filelock"
)

// ErrWriterLockBusy reports that another writer held the journal's file lock
// for longer than this store waits. The store's folded state is unchanged and
// a later call may succeed.
var ErrWriterLockBusy = errors.New("integration journal writer lock is held by another writer")

// errWriterLockReplaced reports that the lock file this writer holds is no
// longer the journal's lock file: another process judged the holder gone and
// replaced it. The write is refused; the next call takes the new lock.
var errWriterLockReplaced = errors.New("integration journal writer lock was replaced while held; write refused")

// defaultWriterLockWait bounds how long one call waits for the file lock. A
// holder only replays, appends or compacts the journal, so a longer hold
// means a stuck or dead writer, not a slow one.
const defaultWriterLockWait = 2 * time.Second

// writerLockWait and writerLockStaleAfter are variables so tests can shorten
// them.
var (
	writerLockWait       = defaultWriterLockWait
	writerLockStaleAfter = filelock.DefaultStaleAfter
)

func (s *Store) lockPath() string { return s.path + ".lock" }

// acquireWriterFlock opens and locks the journal's lock file through the
// shared bounded helper and records this process as its holder. When the lock
// has been busy past writerLockStaleAfter and its holder's record is as old,
// the lock file is replaced once and taken again (see filelock.TakeOverStale).
func (s *Store) acquireWriterFlock() (*os.File, error) {
	replaced := false
	for {
		lock, err := os.OpenFile(s.lockPath(), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		err = filelock.LockExclusive(lock, writerLockWait)
		if err == nil {
			if !filelock.StillCurrent(lock, s.lockPath()) {
				// Locked a file that was replaced between the open and the
				// lock; it excludes no one. Take the current one.
				filelock.Unlock(lock)
				_ = lock.Close()
				continue
			}
			_ = filelock.WriteOwner(lock)
			return lock, nil
		}
		_ = lock.Close()
		if !errors.Is(err, filelock.ErrBusy) {
			return nil, err
		}
		if !replaced {
			if again, _ := filelock.TakeOverStale(s.lockPath(), writerLockStaleAfter); again {
				replaced = true
				continue
			}
		}
		return nil, fmt.Errorf("%w (%s)", ErrWriterLockBusy, filepath.Base(s.lockPath()))
	}
}

// writerLockStillOurs is checked before every write made under the lock.
func (s *Store) writerLockStillOurs() error {
	if s.heldLock != nil && !filelock.StillCurrent(s.heldLock, s.lockPath()) {
		return errWriterLockReplaced
	}
	return nil
}

// writerLock fences multiple hub processes and catches up only the appended
// suffix before making a decision. No forge I/O runs while this lock is held.
// It waits at most writerLockWait for the file lock and returns
// ErrWriterLockBusy after that; for filelock.BusyBackoff afterwards it
// returns the same error at once.
func (s *Store) writerLock() (func(), error) {
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return nil, err
	}
	lock, err := s.acquireWriterFlock()
	if err != nil {
		return nil, err
	}
	s.heldLock = lock
	unlock := func() { s.heldLock = nil; filelock.Unlock(lock); _ = lock.Close() }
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
