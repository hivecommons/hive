package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const (
	// compactJournalRecords starts compaction before the index bound refuses
	// observations, so a busy hive never reaches maxJournalRecords (#24590).
	compactJournalRecords = maxJournalRecords * 9 / 10
	// compactJournalBytes compacts once the records appended since the last
	// checkpoint use half the byte bound.
	compactJournalBytes = maxJournalBytes / 2
	// maxCheckpointBytes leaves the other half of the byte bound for records
	// appended after a checkpoint.
	maxCheckpointBytes = maxJournalBytes / 2
	// journalDedupeRecords caps the event identities a checkpoint keeps for
	// redelivery protection; it leaves room for most of the index bound.
	journalDedupeRecords = maxJournalRecords / 4
	// journalDedupeWindow keeps redelivery protection for events this recent
	// (relative to the newest recorded event), up to journalDedupeRecords.
	journalDedupeWindow = 7 * 24 * time.Hour
	// journalHistoryRetention keeps superseded evidence and successful
	// completed jobs this long; every reader of them looks back at most a day.
	journalHistoryRetention = 7 * 24 * time.Hour
	// compactRetryInterval spaces out compaction attempts after a failure.
	compactRetryInterval = 10 * time.Minute
	// compactTempInfix names a compaction's temporary checkpoint file:
	// "<journal>.compact-<pid>-<nanoseconds>". compactTempMaxAge is how old
	// one must be before another compaction deletes it as abandoned.
	compactTempInfix  = ".compact-"
	compactTempMaxAge = time.Hour
)

// seenEvent is the replay index entry for one recorded event identity.
type seenEvent struct {
	Digest string    `json:"digest"`
	At     time.Time `json:"at"`
}

// JournalCheckpoint is the first record of a compacted journal. It carries
// the whole folded state the archived records produced, so replay starts from
// it instead of from the archived history. Only compaction writes it.
type JournalCheckpoint struct {
	Archive         string                        `json:"archive"`
	ArchivedRecords int                           `json:"archived_records"`
	Seen            map[string]seenEvent          `json:"seen"`
	Intents         map[string]Intent             `json:"intents"`
	Evidence        map[string]Evidence           `json:"evidence"`
	Jobs            map[string]Job                `json:"jobs"`
	Coverage        map[string]Coverage           `json:"coverage"`
	Reservations    map[string]Reservation        `json:"reservations"`
	MemberChanges   map[string]Event              `json:"member_changes"`
	GroupChanges    map[string]Event              `json:"group_changes"`
	Policies        *PolicySet                    `json:"policies,omitempty"`
	Drifts          map[string]Drift              `json:"drifts"`
	Integrated      map[string]IntegrationReceipt `json:"integrated"`
	Execution       *executionCheckpoint          `json:"execution,omitempty"`
	// Generation is the lock generation the checkpoint was written under.
	// Replay uses it to tell the journal from a file a replaced writer
	// renamed over the journal path.
	Generation uint64 `json:"generation,omitempty"`
}

type executionCheckpoint struct {
	Plans          map[string]ExecutionPlan          `json:"plans"`
	Proofs         map[string]ExecutionProof         `json:"proofs"`
	Invalidations  map[string]ExecutionInvalidation  `json:"invalidations"`
	Promotions     map[string]ExecutionPromotion     `json:"promotions"`
	Statuses       map[string]ExecutionStatus        `json:"statuses"`
	Eligibility    map[string]ExecutionEligibility   `json:"eligibility"`
	Qualifications map[string]ExecutionQualification `json:"qualifications"`
}

// JournalCompaction describes the checkpoint the current journal starts from.
type JournalCompaction struct {
	At              time.Time `json:"at"`
	Archive         string    `json:"archive"`
	ArchivedRecords int       `json:"archived_records"`
}

// JournalStatus is the operator view of the journal bounds.
type JournalStatus struct {
	Records          int                `json:"records"`
	RecordLimit      int                `json:"record_limit"`
	CompactAtRecords int                `json:"compact_at_records"`
	Bytes            int64              `json:"bytes"`
	ByteLimit        int64              `json:"byte_limit"`
	LastCompaction   *JournalCompaction `json:"last_compaction,omitempty"`
	CompactionError  string             `json:"compaction_error,omitempty"`
	Warning          string             `json:"warning,omitempty"`
	// SupersededRecords counts the records replay did not fold because a
	// writer whose lock had been replaced wrote them, since this process last
	// replayed the journal from its start. SupersededHead is true while the
	// journal path holds such a writer's file and the journal is being read
	// from its live link.
	// TornTailBytes is the size of an incomplete last record (a write cut
	// short) that replay left out and the next append will remove.
	TornTailBytes     int64  `json:"torn_tail_bytes,omitempty"`
	SupersededRecords int    `json:"superseded_records,omitempty"`
	SupersededHead    bool   `json:"superseded_head,omitempty"`
	LockGeneration    uint64 `json:"lock_generation,omitempty"`
	// OwnerWriteFailures counts the times this process took the journal's
	// lock and could not write its holder record into the lock file. The
	// lock was held each time; each one is also a warning in the log.
	OwnerWriteFailures int `json:"owner_write_failures,omitempty"`
}

func (s *Store) JournalStatus() JournalStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := JournalStatus{Records: len(s.seen), RecordLimit: maxJournalRecords, CompactAtRecords: compactJournalRecords,
		Bytes: s.offset, ByteLimit: maxJournalBytes, LastCompaction: s.compaction}
	out.SupersededRecords, out.SupersededHead, out.LockGeneration = s.supersededRecords, s.supersededHead, s.lockGen
	out.TornTailBytes = s.tornTail
	out.OwnerWriteFailures = s.ownerWriteFailures
	if s.compactErr != nil {
		out.CompactionError = s.compactErr.Error()
	}
	switch {
	case len(s.seen) >= maxJournalRecords || s.offset >= maxJournalBytes:
		out.Warning = "integration journal is full; observations are refused until compaction succeeds"
	case s.compactErr != nil:
		out.Warning = "integration journal compaction is failing; observations will be refused once the journal is full"
	case len(s.seen) >= compactJournalRecords || s.offset >= maxJournalBytes*9/10:
		out.Warning = "integration journal is near its limit and has not been compacted yet"
	case s.supersededHead:
		out.Warning = "integration journal path was overwritten by a writer whose lock had been replaced; reading the journal from its live link until it is rewritten"
	case s.tornTail > 0:
		out.Warning = "integration journal ends in an incomplete record from a write that was cut short; it was not replayed and the next append removes it"
	case s.supersededRecords > 0:
		out.Warning = "integration journal holds records from a writer whose lock had been replaced; they were not folded"
	}
	return out
}

func (s *Store) needsCompaction() bool {
	return len(s.seen) >= compactJournalRecords || s.offset-s.checkpointBytes >= compactJournalBytes
}

// compactLocked replaces the journal with one checkpoint record holding the
// current state. The replaced journal is hard-linked to an archive first, so
// the audit history is kept, and the checkpoint is written to a temporary
// file, synced and renamed over the journal, so a crash leaves either the old
// or the new journal. Callers hold s.mu and the writer lock, and the state is
// caught up with the file.
func (s *Store) compactLocked() error {
	var ref time.Time
	for _, seen := range s.seen {
		if seen.At.After(ref) {
			ref = seen.At
		}
	}
	if ref.IsZero() {
		return nil
	}
	archive := fmt.Sprintf("%s.%s-%d.archive", s.path, ref.UTC().Format("20060102T150405.000000000Z"), s.offset)
	// The name is derived from the journal's content, so a retry after a
	// failed compaction reuses its link. A different file already under that
	// name was put there by another writer (one whose lock was replaced, or
	// the one that replaced it, having folded the same records): take a name
	// of this compaction's own instead of failing every compaction on it.
	if taken, err := os.Stat(archive); err == nil && (s.journal == nil || !os.SameFile(taken, s.journal)) {
		archive = fmt.Sprintf("%s.%s-%d.g%d-%d.archive", s.path, ref.UTC().Format("20060102T150405.000000000Z"), s.offset, s.lockGen, time.Now().UnixNano())
	}
	c := s.checkpoint(ref)
	c.Archive, c.ArchivedRecords, c.Generation = filepath.Base(archive), s.records, s.lockGen
	e := Event{Version: SchemaVersion, ID: "checkpoint/" + c.Archive, At: ref, Checkpoint: &c}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if len(b) >= maxCheckpointBytes {
		return fmt.Errorf("integration journal checkpoint exceeds its byte bound")
	}
	if err := s.writerLockStillOurs(); err != nil {
		return err
	}
	if journalWriteHook != nil {
		journalWriteHook(s, "compact")
	}
	// The temporary file has a name of its own. A fixed name would be shared
	// with every other writer, and a writer whose lock was replaced, resuming
	// in the middle of the current holder's compaction, would overwrite the
	// checkpoint the holder is about to install.
	s.removeAbandonedCompactTemps()
	tmp := fmt.Sprintf("%s%s%d-%d", s.path, compactTempInfix, os.Getpid(), time.Now().UnixNano())
	if err := writeSynced(tmp, append(b, '\n')); err != nil {
		_ = journalFS.remove(tmp)
		return err
	}
	if err := journalFS.link(s.path, archive); err != nil {
		if previous, statErr := os.Stat(archive); statErr != nil || s.journal == nil || !os.SameFile(previous, s.journal) {
			_ = journalFS.remove(tmp)
			return fmt.Errorf("archiving integration journal: %w", err)
		}
	}
	// The file at the journal path must still be the one this writer folded.
	// If it is not, the journal was rewritten by a writer that took the lock
	// over, and this checkpoint describes a journal that no longer exists.
	if s.journal == nil {
		_ = journalFS.remove(tmp)
		return errJournalReplaced
	}
	old, err := s.openForRetirement()
	if err != nil {
		_ = journalFS.remove(tmp)
		if os.IsNotExist(err) {
			return errJournalReplaced
		}
		return err
	}
	retire := old
	defer func() {
		if retire != nil {
			_ = retire.Close()
		}
	}()
	// Give the new journal file a second name that carries the generation
	// before it takes the journal path. The rename below cannot be made
	// conditional on the lock, so a writer stopped between the check above
	// and the rename can still overwrite the path later; the file it would
	// displace then stays reachable under its own generation's name, and
	// replay prefers the newer generation (foldLiveLinkIfPathSuperseded).
	if err := s.linkLive(tmp); err != nil {
		_ = journalFS.remove(tmp)
		return fmt.Errorf("linking integration journal checkpoint: %w", err)
	}
	if journalWriteHook != nil {
		journalWriteHook(s, "compact-rename")
	}
	if err := journalFS.rename(tmp, s.path); err != nil {
		_ = journalFS.remove(tmp)
		// The checkpoint did not become the journal: its live link must not
		// outlive it, or it would name a file the journal then grows past.
		_ = journalFS.remove(s.liveLinkPath(s.lockGen))
		if lockErr := s.writerLockStillOurs(); lockErr != nil {
			return lockErr
		}
		return err
	}
	retire = nil
	if journalWriteHook != nil {
		journalWriteHook(s, "compact-retire")
	}
	retireErr := retireJournalFile(old, e.ID)
	syncErr := syncDir(filepath.Dir(s.path))
	generation, skipped := s.lockGen, s.supersededRecords
	s.reset()
	s.apply(e)
	s.base, s.headGen, s.supersededRecords = e.ID, generation, skipped
	s.offset, s.records = int64(len(b)+1), 1
	s.checkpointBytes = s.offset
	s.pinJournalAtPath()
	// A writer whose lock was replaced before the rename has put a stale
	// checkpoint on the journal path. It reports that; the journal the new
	// holder wrote is still there under its live link.
	if err := s.writerLockStillOurs(); err != nil {
		return err
	}
	if syncErr != nil {
		return syncErr
	}
	return retireErr
}

// removeAbandonedCompactTemps deletes the temporary checkpoint files of
// compactions that never finished (a crash, or a writer that was replaced),
// once they are older than any compaction that could still be running.
func (s *Store) removeAbandonedCompactTemps() {
	matches, _ := journalFS.glob(s.path + compactTempInfix + "*")
	for _, match := range matches {
		if info, err := os.Stat(match); err == nil && !info.IsDir() && time.Since(info.ModTime()) > compactTempMaxAge {
			_ = journalFS.remove(match)
		}
	}
}

// linkLive points this generation's live link at the checkpoint file about
// to become the journal.
func (s *Store) linkLive(checkpoint string) error {
	live := s.liveLinkPath(s.lockGen)
	staging := live + ".tmp"
	_ = journalFS.remove(staging)
	if err := journalFS.link(checkpoint, staging); err != nil {
		return err
	}
	if err := journalFS.rename(staging, live); err != nil {
		_ = journalFS.remove(staging)
		return err
	}
	return nil
}

func writeSynced(path string, b []byte) error {
	f, err := journalFS.openFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, err = journalFS.write(f, b)
	if err == nil {
		err = journalFS.sync(f)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

func syncDir(dir string) error {
	d, err := journalFS.open(dir)
	if err != nil {
		return err
	}
	err = journalFS.sync(d)
	if closeErr := d.Close(); err == nil {
		err = closeErr
	}
	return err
}

// checkpoint folds the current state into a checkpoint relative to ref, the
// newest recorded event. It keeps redelivery protection for recent events
// only, and drops superseded evidence and successful completed jobs older
// than journalHistoryRetention. Failed jobs stay: they block exhausted heads.
func (s *Store) checkpoint(ref time.Time) JournalCheckpoint {
	ids := make([]string, 0, len(s.seen))
	for id, seen := range s.seen {
		if !seen.At.Before(ref.Add(-journalDedupeWindow)) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(a, b int) bool {
		x, y := s.seen[ids[a]], s.seen[ids[b]]
		if !x.At.Equal(y.At) {
			return x.At.After(y.At)
		}
		return ids[a] < ids[b]
	})
	if len(ids) > journalDedupeRecords {
		ids = ids[:journalDedupeRecords]
	}
	c := JournalCheckpoint{Seen: make(map[string]seenEvent, len(ids)), Intents: s.intents, Evidence: map[string]Evidence{},
		Jobs: map[string]Job{}, Coverage: s.coverage, Reservations: s.reservations, MemberChanges: s.memberChanges,
		GroupChanges: s.groupChanges, Policies: s.policies, Drifts: s.drifts, Integrated: s.integrated}
	for _, id := range ids {
		c.Seen[id] = s.seen[id]
	}
	cutoff := ref.Add(-journalHistoryRetention)
	for id, receipt := range s.evidence {
		if receipt.State != Superseded || !receipt.ObservedAt.Before(cutoff) {
			c.Evidence[id] = receipt
		}
	}
	for key, job := range s.jobs {
		finished := job.Status == "completed" && job.Conclusion != "failure" && job.Conclusion != "cancelled" && job.Conclusion != "timed_out"
		if !finished || !job.ObservedAt.Before(cutoff) {
			c.Jobs[key] = job
		}
	}
	if x := s.execution; x != nil {
		c.Execution = &executionCheckpoint{Plans: x.plans, Proofs: x.proofs, Invalidations: x.invalidations, Promotions: x.promotions,
			Statuses: x.statuses, Eligibility: x.eligibility, Qualifications: x.qualifications}
	}
	return c
}

// applyCheckpoint replaces the folded state with a checkpoint's; it is valid
// only as the first record of a journal.
func (s *Store) applyCheckpoint(e Event) {
	c := e.Checkpoint
	s.seen, s.intents, s.evidence, s.jobs = nonNil(c.Seen), nonNil(c.Intents), nonNil(c.Evidence), nonNil(c.Jobs)
	s.coverage, s.reservations, s.memberChanges = nonNil(c.Coverage), nonNil(c.Reservations), nonNil(c.MemberChanges)
	s.groupChanges, s.drifts, s.integrated = nonNil(c.GroupChanges), nonNil(c.Drifts), nonNil(c.Integrated)
	s.policies, s.execution = c.Policies, nil
	if x := c.Execution; x != nil {
		s.execution = &executionState{plans: nonNil(x.Plans), proofs: nonNil(x.Proofs), invalidations: nonNil(x.Invalidations),
			promotions: nonNil(x.Promotions), statuses: nonNil(x.Statuses), eligibility: nonNil(x.Eligibility), qualifications: nonNil(x.Qualifications)}
	}
	// No digest: re-marshalling the whole state is costly, and a checkpoint
	// identity can never be appended again, so any reuse is refused.
	s.seen[e.ID] = seenEvent{At: e.At}
	s.compaction = &JournalCompaction{At: e.At, Archive: c.Archive, ArchivedRecords: c.ArchivedRecords}
	s.headGen = c.Generation
}

func nonNil[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return map[K]V{}
	}
	return m
}
