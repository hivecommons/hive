package integration

import (
	"bufio"
	"bytes"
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
// replaced it. Found before a write, the write is not made. Found after one,
// the outcome is not known to this writer: a write made after the
// replacement went to a file that is no longer the journal, but a write that
// finished before it is in the journal. Either way the next call replays the
// journal from its start and finds out.
var errWriterLockReplaced = errors.New("integration journal writer lock was replaced while held; the write may not have been recorded")

// errJournalViewStale reports that this machine's view of the journal path is
// behind: it still resolves the path to a file a compaction has replaced (the
// file says so itself, in its last record) after looking the directory up
// again several times, or the file turned out to hold more than this writer
// had just replayed. Nothing was written. A network volume's client can be
// behind for as long as its attribute cache lasts; the next call tries again.
var errJournalViewStale = errors.New("this machine's view of the integration journal is behind the journal; nothing written")

const (
	// journalViewRetries and journalViewRetryPause bound how long a catch-up
	// waits for the journal path to resolve to the current file.
	journalViewRetries    = 10
	journalViewRetryPause = 100 * time.Millisecond
)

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
		lock, err := journalFS.openFile(s.lockPath(), os.O_CREATE|os.O_RDWR, 0600)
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
	// Rewrite the journal before appending when the lock changed hands, when
	// the journal path holds a replaced writer's file, and whenever the
	// journal's head generation is not this lock's. The last keeps one rule
	// true for every journal that has a head generation: it equals the lock
	// generation before anything is appended, so a live link of the current
	// generation can only ever be newer than the path if a replaced writer
	// overwrote the path.
	if owner.TakenOver || s.supersededHead || (s.headGen != 0 && s.headGen != generation) {
		rewrite := s.compactLocked
		if len(s.seen) == 0 {
			rewrite = s.replaceUnfoldedJournalLocked
		}
		if err := rewrite(); err != nil {
			unlock()
			return nil, fmt.Errorf("integration journal could not be rewritten after its lock changed hands: %w", err)
		}
		s.removeOlderLiveLinks()
	}
	if err := filelock.WriteOwner(lock, filelock.Owner{Generation: generation}); err != nil {
		// The lock is held and the caller's write goes ahead. Only the record
		// that tells other processes who holds the lock, and since when, is
		// missing. Say so once for this acquisition and count it.
		s.ownerWriteFailures++
		slog.Warn("integration journal lock: holder record could not be written; the lock is held, but other processes cannot see who holds it or since when",
			"lock", filepath.Base(s.lockPath()), "generation", generation, "owner_write_failures", s.ownerWriteFailures, "error", err)
	}
	return unlock, nil
}

// replaceUnfoldedJournalLocked is the takeover rewrite of a journal from which
// nothing has been folded (it is empty, or holds only a replaced writer's
// records): there is no state to checkpoint, but the replaced writer may
// still have the file open, so the path gets a new, empty file. What the old
// file held is kept under an archive name.
func (s *Store) replaceUnfoldedJournalLocked() error {
	current, err := os.Stat(s.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.writerLockStillOurs(); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s%s%d-%d", s.path, compactTempInfix, os.Getpid(), time.Now().UnixNano())
	if err := writeSynced(tmp, nil); err != nil {
		_ = journalFS.remove(tmp)
		return err
	}
	if current.Size() > 0 {
		archive := fmt.Sprintf("%s.%s-%d.archive", s.path, time.Now().UTC().Format("20060102T150405.000000000Z"), current.Size())
		if err := journalFS.link(s.path, archive); err != nil {
			_ = journalFS.remove(tmp)
			return fmt.Errorf("archiving integration journal: %w", err)
		}
	}
	old, err := s.openForRetirement()
	if err != nil {
		_ = journalFS.remove(tmp)
		return err
	}
	if err := journalFS.rename(tmp, s.path); err != nil {
		_ = old.Close()
		_ = journalFS.remove(tmp)
		return err
	}
	retireErr := retireJournalFile(old, "empty")
	skipped := s.supersededRecords
	s.reset()
	s.supersededRecords = skipped
	s.pinJournalAtPath()
	if err := s.writerLockStillOurs(); err != nil {
		return err
	}
	return retireErr
}

// openForRetirement opens the file at the journal path for the retirement
// record a rewrite appends to it once it has been replaced. The file must be
// the one this store folded, when it folded one.
func (s *Store) openForRetirement() (*os.File, error) {
	old, err := journalFS.openFile(s.path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	if s.journal != nil {
		if opened, statErr := old.Stat(); statErr != nil || !os.SameFile(opened, s.journal) {
			_ = old.Close()
			return nil, errJournalReplaced
		}
	}
	return old, nil
}

// retireJournalFile appends the retirement record to a journal file that has
// just been replaced, and closes it. Another machine may keep resolving the
// journal path to that file for a while; the record is how it finds out, the
// moment it reads the file under the lock, instead of appending to it.
func retireJournalFile(old *os.File, successor string) error {
	defer old.Close()
	b, err := json.Marshal(Event{Version: SchemaVersion, ID: "retired/" + successor, At: time.Now().UTC(), Retired: &JournalRetirement{Successor: successor}})
	if err != nil {
		return err
	}
	if _, err := journalFS.write(old, append(b, '\n')); err != nil {
		return fmt.Errorf("marking the replaced integration journal file retired: %w", err)
	}
	if err := journalFS.sync(old); err != nil {
		return fmt.Errorf("marking the replaced integration journal file retired: %w", err)
	}
	return nil
}

// pinJournal records stat as the journal file this store has folded and
// keeps that file open. The open descriptor is what makes the identity
// usable: a file is recognized by its inode number, and a filesystem gives
// the number of a deleted file to the next file created. Without the
// descriptor, a journal that was replaced twice could come back under the
// number this store remembers, and the store would read the new file from
// its old offset. With it the remembered inode cannot be freed, so no other
// file can take its number. The caller has stat from a file it holds open.
func (s *Store) pinJournal(stat os.FileInfo) {
	if s.journalPin != nil && s.journal != nil && os.SameFile(s.journal, stat) {
		s.journal = stat
		return
	}
	s.unpinJournal()
	s.journal = stat
	pin, err := os.Open(s.path)
	if err != nil {
		s.journal, s.journalUnpinned = nil, true
		return
	}
	if pinned, err := pin.Stat(); err != nil || !os.SameFile(pinned, stat) {
		// The path changed hands between the caller's stat and this open.
		// The identity cannot be vouched for, so the next catch-up replays.
		_ = pin.Close()
		s.journal, s.journalUnpinned = nil, true
		return
	}
	s.journalPin = pin
}

// pinJournalAtPath pins whatever file is at the journal path now, for a
// writer that has just installed it.
func (s *Store) pinJournalAtPath() {
	f, err := os.Open(s.path)
	if err != nil {
		s.unpinJournal()
		s.journalUnpinned = true
		return
	}
	defer f.Close()
	if stat, err := f.Stat(); err == nil {
		s.pinJournal(stat)
	}
}

func (s *Store) unpinJournal() {
	if s.journalPin != nil {
		_ = s.journalPin.Close()
		s.journalPin = nil
	}
	s.journal, s.journalUnpinned = nil, false
}

// catchUp folds whatever the journal holds beyond what this store has folded.
// Callers hold s.mu and the writer lock. When the file it finds at the
// journal path turns out to be one a compaction replaced, it looks again a
// few times and gives up with errJournalViewStale rather than use it.
func (s *Store) catchUp() error {
	for attempt := 0; ; attempt++ {
		if err := s.catchUpOnce(); err != nil || !s.retired {
			return err
		}
		if attempt == journalViewRetries {
			return errJournalViewStale
		}
		time.Sleep(journalViewRetryPause)
	}
}

func (s *Store) catchUpOnce() error {
	journalFS.refreshDir(filepath.Dir(s.path))
	f, err := journalFS.open(s.path)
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
	if s.retired && s.journal != nil && os.SameFile(s.journal, stat) {
		// Still the replaced file; there is nothing more to read in it.
		return nil
	}
	if s.journalUnpinned || s.journal != nil && !os.SameFile(s.journal, stat) {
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
			s.offset = stat.Size()
			s.pinJournal(stat)
			return nil
		}
	}
	if stat.Size() == s.offset {
		s.tornTail = 0
		s.pinJournal(stat)
		return nil
	}
	complete, err := completeLength(f, stat.Size())
	if err != nil {
		return err
	}
	if complete == 0 {
		// Not one complete record: nothing vouches for this file being a
		// journal cut short, so it is refused like any damaged journal.
		return fmt.Errorf("integration journal has an incomplete record and no complete one")
	}
	if complete < s.offset {
		return fmt.Errorf("integration journal truncated; refusing stale writer")
	}
	// A last record with no newline is a write that was cut short (a crash
	// or a full volume): it was never acknowledged, because an append is
	// acknowledged only after the whole record and its newline are synced.
	// It is left out of the replay and removed by the next append.
	s.tornTail = stat.Size() - complete
	if complete == s.offset {
		s.pinJournal(stat)
		return nil
	}
	if _, err := f.Seek(s.offset, 0); err != nil {
		return err
	}
	retired, err := s.foldRecords(io.LimitReader(f, complete-s.offset), s.offset, &s.base, s.supersededHead, func(n int64, event Event) {
		s.offset += n
		s.records++
		if event.Checkpoint != nil {
			s.checkpointBytes = s.offset
		}
	})
	s.retired = s.retired || retired
	if err != nil {
		return err
	}
	s.pinJournal(stat)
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
func (s *Store) foldRecords(r io.Reader, at int64, base *string, skipAll bool, consumed func(n int64, event Event)) (retired bool, err error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), maxCheckpointBytes)
	for scanner.Scan() {
		n := int64(len(scanner.Bytes()) + 1)
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return retired, err
		}
		if event.Checkpoint == nil && len(scanner.Bytes()) >= maxJournalRecordBytes {
			return retired, fmt.Errorf("integration event exceeds journal record bound")
		}
		if event.Retired != nil || retired {
			// The file was replaced at this point. Whatever follows was
			// written by someone who had not noticed.
			if event.Retired == nil {
				s.supersededRecords++
			}
			retired = true
			at += n
			if consumed != nil {
				consumed(n, event)
			}
			continue
		}
		// Releases are admitted past the index bound by appendLocked, so replay
		// must accept them too; the byte bound above still caps the journal.
		if len(s.seen) > maxJournalRecords && event.Release == "" {
			return retired, fmt.Errorf("integration journal exceeds bounded replay index")
		}
		position := event.Pos
		event.Pos = nil
		misplaced := position != nil && (position.Base != *base || position.Offset != at)
		if event.Checkpoint == nil && (skipAll || misplaced) {
			s.supersededRecords++
		} else {
			if event.Checkpoint != nil && at != 0 {
				return retired, fmt.Errorf("integration journal checkpoint is valid only as the first record")
			}
			if err := s.validate(event); err != nil {
				return retired, err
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
	return retired, scanner.Err()
}

// liveLinkPath is the second name of the journal file installed under the
// given lock generation.
func (s *Store) liveLinkPath(generation uint64) string {
	return s.path + liveLinkInfix + strconv.FormatUint(generation, 10)
}

// newestLiveLink returns the live link with the highest generation in its
// name, or "" when there is none.
func (s *Store) newestLiveLink() (string, uint64) {
	matches, _ := journalFS.glob(s.path + liveLinkInfix + "*")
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
	matches, _ := journalFS.glob(s.path + liveLinkInfix + "*")
	for _, match := range matches {
		generation, err := strconv.ParseUint(strings.TrimPrefix(match, s.path+liveLinkInfix), 10, 64)
		if err == nil && generation < s.lockGen {
			_ = journalFS.remove(match)
		}
	}
}

// headGeneration reads the lock generation recorded in the checkpoint a
// journal file starts with; zero when it starts with anything else.
func headGeneration(path string) uint64 {
	f, err := journalFS.open(path)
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
	// A path whose head carries no generation was not written by a replaced
	// writer of this code: it is a journal from before generations existed,
	// or one an older build compacted after a rollback. It is the journal,
	// and the live link is a leftover.
	pathGeneration := headGeneration(s.path)
	if pathGeneration == 0 || headGeneration(live) <= pathGeneration {
		return false, nil
	}
	f, err := journalFS.open(live)
	if err != nil {
		return false, err
	}
	defer f.Close()
	liveSize := liveInfo.Size()
	complete, err := completeLength(f, liveSize)
	if err != nil {
		return false, err
	}
	if _, err := f.Seek(0, 0); err != nil {
		return false, err
	}
	base := ""
	if _, err := s.foldRecords(io.LimitReader(f, complete), 0, &base, false, nil); err != nil {
		return false, fmt.Errorf("replaying the journal kept at %s: %w", filepath.Base(live), err)
	}
	return true, nil
}

// completeLength returns how many leading bytes of a journal file of the given
// size are whole records: the offset just past its last newline.
func completeLength(f *os.File, size int64) (int64, error) {
	const chunk = 64 << 10
	buf := make([]byte, chunk)
	for end := size; end > 0; {
		start := end - chunk
		if start < 0 {
			start = 0
		}
		n, err := f.ReadAt(buf[:end-start], start)
		if err != nil && err != io.EOF {
			return 0, err
		}
		if i := bytes.LastIndexByte(buf[:n], '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return 0, nil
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
