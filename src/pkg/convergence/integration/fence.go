package integration

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/filelock"
)

// ErrWriterLockBusy reports that another writer held the journal's file lock
// for longer than this store waits. The store's folded state is unchanged and
// a later call may succeed.
var ErrWriterLockBusy = errors.New("integration journal writer lock is held by another writer")

// errWriterLockReplaced reports that the lock file this writer holds is no
// longer the journal's lock file: another process judged the holder gone and
// replaced it. The write is refused, or, when it had already been made, is
// reported as not recorded; the next call takes the new lock.
var errWriterLockReplaced = errors.New("integration journal writer lock was replaced while held; write not recorded")

// errJournalReplaced reports that the journal file changed between the replay
// this writer made under its lock and its write.
var errJournalReplaced = errors.New("integration journal was replaced during the write; write refused")

// liveLinkInfix names the second hard link every compaction gives the journal
// file it installs: "<journal>.live-g<generation>". A writer whose lock was
// replaced can still rename its own checkpoint over the journal path; the
// link keeps the file it displaced, and replay prefers it.
const liveLinkInfix = ".live-g"

// supersededBase is the head identity recorded for a journal path whose
// content was put there by a writer that had been replaced. Nothing is
// appended to such a file: the next writer rewrites it first.
const supersededBase = "\x00superseded"

// lockWaitNanos and lockStaleNanos hold the two lock settings. They are
// process-wide and read on every lock, so they are atomics: the configuration
// can change them while writers run.
var lockWaitNanos, lockStaleNanos atomic.Int64

func init() {
	lockWaitNanos.Store(int64(config.DefaultIntegrationLockWait))
	lockStaleNanos.Store(int64(config.DefaultIntegrationLockStaleAfter))
}

func writerLockWait() time.Duration       { return time.Duration(lockWaitNanos.Load()) }
func writerLockStaleAfter() time.Duration { return time.Duration(lockStaleNanos.Load()) }

// LockTiming returns the lock wait and stale threshold in effect.
func LockTiming() (wait, staleAfter time.Duration) {
	return writerLockWait(), writerLockStaleAfter()
}

// SetLockTiming sets how long a journal writer waits for the file lock
// (integration_orchestration.lock_wait) and how long the lock must have been
// busy, with a holder record as old, before it is replaced
// (integration_orchestration.lock_stale_after). A value that is not positive
// keeps the current setting; a stale threshold below
// config.MinIntegrationLockStaleAfter is raised to it, because the takeover
// reasoning depends on it (see that constant).
func SetLockTiming(wait, staleAfter time.Duration) {
	if wait > 0 {
		lockWaitNanos.Store(int64(wait))
	}
	if staleAfter > 0 {
		if staleAfter < config.MinIntegrationLockStaleAfter {
			staleAfter = config.MinIntegrationLockStaleAfter
		}
		lockStaleNanos.Store(int64(staleAfter))
	}
}

func (s *Store) lockPath() string { return s.path + ".lock" }

// acquireWriterFlock opens and locks the journal's lock file through the
// shared bounded helper. When the lock has been busy past the stale
// threshold and its holder's record is as old, the lock file is
// replaced once and taken again (see filelock.TakeOverStale).
func (s *Store) acquireWriterFlock() (*os.File, error) {
	replaced := false
	for {
		lock, err := os.OpenFile(s.lockPath(), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		err = filelock.LockExclusive(lock, writerLockWait())
		if err == nil {
			if !filelock.StillCurrent(lock, s.lockPath()) {
				// Locked a file that was replaced between the open and the
				// lock; it excludes no one. Take the current one.
				filelock.Unlock(lock)
				_ = lock.Close()
				continue
			}
			return lock, nil
		}
		_ = lock.Close()
		if !errors.Is(err, filelock.ErrBusy) {
			return nil, err
		}
		if !replaced {
			if again, _ := filelock.TakeOverStale(s.lockPath(), writerLockStaleAfter()); again {
				replaced = true
				continue
			}
		}
		return nil, fmt.Errorf("%w (%s)", ErrWriterLockBusy, filepath.Base(s.lockPath()))
	}
}

// writerLockStillOurs is checked before and after every write made under the
// lock.
func (s *Store) writerLockStillOurs() error {
	if s.heldLock != nil && !filelock.StillCurrent(s.heldLock, s.lockPath()) {
		return errWriterLockReplaced
	}
	return nil
}

// writerLock fences multiple hub processes and catches up only the appended
// suffix before making a decision. No forge I/O runs while this lock is held.
// It waits at most the configured lock wait for the file lock and returns
// ErrWriterLockBusy after that; for filelock.BusyBackoff afterwards it
// returns the same error at once.
//
// The lock file carries a generation that goes up each time the lock is
// replaced as stale. A store that finds a generation other than the one it
// last held may be the writer that was replaced, so it drops what it folded
// and replays the journal from its start. The first holder after a
// replacement, and any holder that finds the journal path occupied by a
// replaced writer's file, rewrites the journal as a checkpoint before it
// appends: from then on the replaced writer's open file is no longer the
// journal, and nothing it still writes can reach the new one.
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
	owner := filelock.ReadOwner(lock)
	if s.lockGen != 0 && owner.Generation != s.lockGen {
		s.reset()
	}
	skippedBefore := s.supersededRecords
	if err := s.catchUp(); err != nil {
		unlock()
		return nil, err
	}
	if s.supersededRecords > skippedBefore {
		slog.Warn("integration journal holds records from a writer whose lock had been replaced; they were not folded",
			"journal", filepath.Base(s.path), "records", s.supersededRecords, "superseded_head", s.supersededHead)
	}
	generation := owner.Generation
	switch {
	case generation == 0:
		// No generation yet: a new lock file, or one an operator removed.
		generation = s.headGen + 1
	case generation < s.headGen:
		// Older than the journal already records (a lock file put back from
		// a copy): start above it and treat it as a change of hands.
		generation, owner.TakenOver = s.headGen+1, true
	}
	s.lockGen = generation
	if owner.TakenOver || s.supersededHead {
		if err := s.compactLocked(); err != nil {
			unlock()
			return nil, fmt.Errorf("integration journal could not be rewritten after its lock changed hands: %w", err)
		}
		s.removeOlderLiveLinks()
	}
	_ = filelock.WriteOwner(lock, filelock.Owner{Generation: generation})
	return unlock, nil
}

// catchUp folds whatever the journal holds beyond what this store has folded.
// Callers hold s.mu and the writer lock.
func (s *Store) catchUp() error {
	f, err := os.Open(s.path)
	if os.IsNotExist(err) && s.offset == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return err
	}
	// Another writer compacted: the journal was replaced by a file that
	// starts with a checkpoint, so replay it from its start.
	if s.journal != nil && !os.SameFile(s.journal, stat) {
		s.reset()
	}
	if stat.Size() < s.offset {
		return fmt.Errorf("integration journal truncated; refusing stale writer")
	}
	if stat.Size() > maxJournalBytes {
		return fmt.Errorf("integration journal exceeds bounded replay size")
	}
	if s.offset == 0 {
		superseded, err := s.foldLiveLinkIfPathSuperseded(stat)
		if err != nil {
			return err
		}
		if superseded {
			s.supersededHead, s.base = true, supersededBase
			s.supersededRecords += countLines(f)
			s.offset, s.journal = stat.Size(), stat
			return nil
		}
	}
	if stat.Size() == s.offset {
		s.journal = stat
		return nil
	}
	var last [1]byte
	if _, err := f.ReadAt(last[:], stat.Size()-1); err != nil || last[0] != '\n' {
		return fmt.Errorf("integration journal has an incomplete concurrent record")
	}
	if _, err := f.Seek(s.offset, 0); err != nil {
		return err
	}
	err = s.foldRecords(f, s.offset, &s.base, s.supersededHead, func(n int64, event Event) {
		s.offset += n
		s.records++
		if event.Checkpoint != nil {
			s.checkpointBytes = s.offset
		}
	})
	if err != nil {
		return err
	}
	s.journal = stat
	return nil
}

// foldRecords folds the records read from r, which start at byte offset at of
// a journal file whose head identity is *base. A record that carries a
// position (every record appended since positions exist) is folded only when
// the position is where the record actually sits in this file: a writer that
// had not replayed the journal up to that point, which is what a writer whose
// lock was replaced is, stamps a different one, and its record is counted and
// skipped. With skipAll every record is counted and skipped. A line that is
// not a record, and a record that fails validation, still fail the replay:
// a damaged journal is refused, not guessed at.
func (s *Store) foldRecords(r io.Reader, at int64, base *string, skipAll bool, consumed func(n int64, event Event)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), maxCheckpointBytes)
	for scanner.Scan() {
		n := int64(len(scanner.Bytes()) + 1)
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return err
		}
		if event.Checkpoint == nil && len(scanner.Bytes()) >= maxJournalRecordBytes {
			return fmt.Errorf("integration event exceeds journal record bound")
		}
		// Releases are admitted past the index bound by appendLocked, so replay
		// must accept them too; the byte bound above still caps the journal.
		if len(s.seen) > maxJournalRecords && event.Release == "" {
			return fmt.Errorf("integration journal exceeds bounded replay index")
		}
		position := event.Pos
		event.Pos = nil
		misplaced := position != nil && (position.Base != *base || position.Offset != at)
		if event.Checkpoint == nil && (skipAll || misplaced) {
			s.supersededRecords++
		} else {
			if event.Checkpoint != nil && at != 0 {
				return fmt.Errorf("integration journal checkpoint is valid only as the first record")
			}
			if err := s.validate(event); err != nil {
				return err
			}
			s.apply(event)
			if event.Checkpoint != nil {
				*base = event.ID
			}
		}
		at += n
		if consumed != nil {
			consumed(n, event)
		}
	}
	return scanner.Err()
}

// liveLinkPath is the second name of the journal file installed under the
// given lock generation.
func (s *Store) liveLinkPath(generation uint64) string {
	return s.path + liveLinkInfix + strconv.FormatUint(generation, 10)
}

// newestLiveLink returns the live link with the highest generation in its
// name, or "" when there is none.
func (s *Store) newestLiveLink() (string, uint64) {
	matches, _ := filepath.Glob(s.path + liveLinkInfix + "*")
	best, bestGen := "", uint64(0)
	for _, match := range matches {
		generation, err := strconv.ParseUint(strings.TrimPrefix(match, s.path+liveLinkInfix), 10, 64)
		if err == nil && generation > bestGen {
			best, bestGen = match, generation
		}
	}
	return best, bestGen
}

// removeOlderLiveLinks drops the live links of generations below the current
// one once the journal has been rewritten under it.
func (s *Store) removeOlderLiveLinks() {
	matches, _ := filepath.Glob(s.path + liveLinkInfix + "*")
	for _, match := range matches {
		generation, err := strconv.ParseUint(strings.TrimPrefix(match, s.path+liveLinkInfix), 10, 64)
		if err == nil && generation < s.lockGen {
			_ = os.Remove(match)
		}
	}
}

// headGeneration reads the lock generation recorded in the checkpoint a
// journal file starts with; zero when it starts with anything else.
func headGeneration(path string) uint64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	var head struct {
		Checkpoint *struct {
			Generation uint64 `json:"generation"`
		} `json:"checkpoint"`
	}
	if json.NewDecoder(f).Decode(&head) != nil || head.Checkpoint == nil {
		return 0
	}
	return head.Checkpoint.Generation
}

// foldLiveLinkIfPathSuperseded decides, at the start of a replay, whether the
// file at the journal path is the journal. Every compaction leaves the file
// it installs with a second name carrying its lock generation. If the newest
// such file is a different file from the one at the journal path and was
// written under a later generation than the path's head, the path was
// overwritten by a writer whose lock had been replaced (its rename cannot be
// stopped, only outlived). The live file is then the journal: it is folded,
// and true is returned so the caller skips the path's content.
func (s *Store) foldLiveLinkIfPathSuperseded(pathInfo os.FileInfo) (bool, error) {
	live, _ := s.newestLiveLink()
	if live == "" {
		return false, nil
	}
	liveInfo, err := os.Stat(live)
	if err != nil || os.SameFile(liveInfo, pathInfo) {
		return false, nil
	}
	if headGeneration(live) <= headGeneration(s.path) {
		return false, nil
	}
	f, err := os.Open(live)
	if err != nil {
		return false, err
	}
	defer f.Close()
	base := ""
	if err := s.foldRecords(f, 0, &base, false, nil); err != nil {
		return false, fmt.Errorf("replaying the journal kept at %s: %w", filepath.Base(live), err)
	}
	return true, nil
}

// countLines counts the records of a file that is being skipped whole.
func countLines(f *os.File) int {
	if _, err := f.Seek(0, 0); err != nil {
		return 0
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), maxCheckpointBytes)
	n := 0
	for scanner.Scan() {
		n++
	}
	return n
}
