package stagelabels

import (
	"strings"
	"time"
)

// Outcomes of the relay run a released PR was handed to
// (QueueRelease.Outcome).
const (
	// QueueReleasePushed: GitHub shows a commit from that run on the PR.
	QueueReleasePushed = "pushed"
	// QueueReleaseNotPushed: GitHub shows no commit from that run on the PR.
	QueueReleaseNotPushed = "not_pushed"
	// QueueReleaseUnknown: the run ended and the push could not be confirmed
	// either way.
	QueueReleaseUnknown = "unknown"
	// QueueReleaseDropped: the item left the queue before any relay took it
	// because what it was released for no longer applies (QueueRelease.Why).
	QueueReleaseDropped = "dropped"
)

// QueueRelease is an operator's "Release to the fix queue" on a PR and what
// became of it (hivecommons/hive#26254). The fix queue lives in memory, so
// before this record a release left nothing behind: a hub restart dropped
// the released item with the queue, and a relay run that took the item and
// ended without pushing left a row that still read "waiting for the hive to
// pick it up". The release and its follow-through are kept here so both
// survive a restart and the row can say what happened.
type QueueRelease struct {
	// Head is the PR head the release was issued for. A new head ends the
	// release: somebody pushed, which is what it asked for.
	Head string `json:"head,omitempty"`
	// By is the operator; At is when they released it.
	By string    `json:"by,omitempty"`
	At time.Time `json:"at,omitzero"`
	// Reason / Check / HumanChangesRequested are the facts the queue item
	// was built from, kept so the item can be rebuilt after a restart.
	Reason                string `json:"reason,omitempty"`
	Check                 string `json:"check,omitempty"`
	HumanChangesRequested bool   `json:"human_changes_requested,omitempty"`
	// TakenBy / TakenAt / Task are the last hand-out: the contributor whose
	// relay was given the fix-pr task, when, and the task's ID.
	TakenBy string    `json:"taken_by,omitempty"`
	TakenAt time.Time `json:"taken_at,omitzero"`
	Task    string    `json:"task,omitempty"`
	// EndedAt / Outcome are how that hand-out's run ended (one of the
	// QueueRelease* outcomes). Zero while the run is in flight or when it
	// ended without a report.
	EndedAt time.Time `json:"ended_at,omitzero"`
	Outcome string    `json:"outcome,omitempty"`
	// Why is the queue's reason for a QueueReleaseDropped outcome
	// ("head-moved", "conflict-cleared", "pr-closed", ...).
	Why string `json:"why,omitempty"`
}

// QueueReleased returns the release standing on the record for head. ok is
// false when nothing was released, or the head has moved since.
func (r Record) QueueReleased(head string) (QueueRelease, bool) {
	q := r.QueueRelease
	if q.At.IsZero() {
		return QueueRelease{}, false
	}
	if head != "" && q.Head != "" && !strings.EqualFold(q.Head, head) {
		return QueueRelease{}, false
	}
	return q, true
}

// NoteQueueRelease records a release on key, replacing any earlier one and
// its follow-through. It reports whether the store holds a record for key.
func (s *Store) NoteQueueRelease(key string, q QueueRelease) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return false
	}
	q.TakenBy, q.TakenAt, q.Task, q.EndedAt, q.Outcome, q.Why = "", time.Time{}, "", time.Time{}, "", ""
	r.QueueRelease = q
	s.items[key] = r
	s.dirty = true
	return true
}

// NoteQueueReleaseTaken records that key's released work was handed to by's
// relay as task. It reports whether a release was standing.
func (s *Store) NoteQueueReleaseTaken(key, by, task string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.QueueRelease.At.IsZero() {
		return false
	}
	r.QueueRelease.TakenBy, r.QueueRelease.TakenAt, r.QueueRelease.Task = by, now, task
	r.QueueRelease.EndedAt, r.QueueRelease.Outcome, r.QueueRelease.Why = time.Time{}, "", ""
	s.items[key] = r
	s.dirty = true
	return true
}

// NoteQueueReleaseEnded records how the run of task ended. A report for a
// task other than the last hand-out is ignored: a later hand-out owns the
// record. It reports whether the outcome was recorded.
func (s *Store) NoteQueueReleaseEnded(key, task, outcome string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.QueueRelease.At.IsZero() || r.QueueRelease.Task == "" || r.QueueRelease.Task != task {
		return false
	}
	r.QueueRelease.EndedAt, r.QueueRelease.Outcome = now, outcome
	s.items[key] = r
	s.dirty = true
	return true
}

// NoteQueueReleaseDropped records that key's released item left the queue
// for why before any relay took it. It reports whether a release was
// standing.
func (s *Store) NoteQueueReleaseDropped(key, why string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.QueueRelease.At.IsZero() {
		return false
	}
	r.QueueRelease.EndedAt, r.QueueRelease.Outcome, r.QueueRelease.Why = now, QueueReleaseDropped, why
	s.items[key] = r
	s.dirty = true
	return true
}

// ClearQueueRelease drops key's release record.
func (s *Store) ClearQueueRelease(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.QueueRelease.At.IsZero() {
		return
	}
	r.QueueRelease = QueueRelease{}
	s.items[key] = r
	s.dirty = true
}
