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
}

func (s *Store) JournalStatus() JournalStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := JournalStatus{Records: len(s.seen), RecordLimit: maxJournalRecords, CompactAtRecords: compactJournalRecords,
		Bytes: s.offset, ByteLimit: maxJournalBytes, LastCompaction: s.compaction}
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
	c := s.checkpoint(ref)
	c.Archive, c.ArchivedRecords = filepath.Base(archive), s.records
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
	tmp := s.path + ".compact"
	if err := writeSynced(tmp, append(b, '\n')); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Link(s.path, archive); err != nil {
		if previous, statErr := os.Stat(archive); statErr != nil || s.journal == nil || !os.SameFile(previous, s.journal) {
			_ = os.Remove(tmp)
			return fmt.Errorf("archiving integration journal: %w", err)
		}
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	syncErr := syncDir(filepath.Dir(s.path))
	s.reset()
	s.apply(e)
	s.offset, s.records = int64(len(b)+1), 1
	s.checkpointBytes = s.offset
	if stat, err := os.Stat(s.path); err == nil {
		s.journal = stat
	}
	return syncErr
}

func writeSynced(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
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
}

func nonNil[K comparable, V any](m map[K]V) map[K]V {
	if m == nil {
		return map[K]V{}
	}
	return m
}
