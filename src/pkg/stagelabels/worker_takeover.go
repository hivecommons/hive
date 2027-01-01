package stagelabels

import "time"

// AdoptForcedByAbandoned is the Record.AdoptForcedBy the dashboard records
// when a worker reported that it may not push to a fork's branch and nobody
// else is on it: the hive opens its own pull request on those commits. A
// GitHub login never contains ':', so it cannot name a person.
const AdoptForcedByAbandoned = "hive:abandoned"

// AdoptForcedByUnwritable is the same mark for a branch of the repository
// itself that no worker may push the fix to, or whose fix is a rewrite of the
// commit messages, while its author did not act (hivecommons/hive#28951).
const AdoptForcedByUnwritable = "hive:unwritable"

// AdoptForcedByGraceElapsed is the Record.AdoptForcedBy the dashboard records
// when the delegate's adopt-now rule ran unattended because the adoption
// grace had already elapsed: the hive opens its own pull request on the pass
// now running, whatever branch the work sits on — not only a fork no worker
// may push to, which takes AdoptForcedByAbandoned. A GitHub login never
// contains ':', so it cannot name a person.
const AdoptForcedByGraceElapsed = "hive:grace-elapsed"

// AdoptForcedByTakeover reports whether by is one of the marks the hive's own
// takeovers record, not an operator's or the person timer's.
func AdoptForcedByTakeover(by string) bool {
	return by == AdoptForcedByAbandoned || by == AdoptForcedByUnwritable || by == AdoptForcedByGraceElapsed
}

// WorkerTakeover is what the hive did by itself with Head after the workers on
// it gave up (hivecommons/hive#28269): how often it went on, and when it last
// did. A new head starts over.
type WorkerTakeover struct {
	Head  string    `json:"head"`
	Count int       `json:"count,omitempty"`
	At    time.Time `json:"at"`
	// TriedAt is when the hive first tried a step on Head that did not go
	// through. Declined is set once it has no step of its own to take there:
	// its answer, for the person who is asked instead.
	TriedAt  time.Time `json:"tried_at,omitzero"`
	Declined string    `json:"declined,omitempty"`
}

// editTakeover applies edit to key's takeover of head, starting it over when
// the record is another head's or from before since (a person's last decision).
// ok is false when the store holds no record for key: what cannot be counted is
// not done.
func (s *Store) editTakeover(key, head string, since, now time.Time, edit func(*WorkerTakeover)) (t WorkerTakeover, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" {
		return WorkerTakeover{}, false
	}
	if t = r.TakeoverOf(head, since); t.Head == "" {
		t = WorkerTakeover{Head: head}
	}
	t.At = now
	edit(&t)
	r.WorkerTakeover = t
	s.items[key] = r
	s.dirty = true
	return t, true
}

// NoteWorkerTakeover counts one takeover of head on key's record.
func (s *Store) NoteWorkerTakeover(key, head string, since, now time.Time) (count int, ok bool) {
	t, ok := s.editTakeover(key, head, since, now, func(t *WorkerTakeover) {
		t.Count, t.TriedAt = t.Count+1, time.Time{}
	})
	return t.Count, ok
}

// NoteTakeoverTried records a step on head that did not go through and returns
// when the first one was.
func (s *Store) NoteTakeoverTried(key, head string, since, now time.Time) time.Time {
	t, _ := s.editTakeover(key, head, since, now, func(t *WorkerTakeover) {
		if t.TriedAt.IsZero() {
			t.TriedAt = now
		}
	})
	return t.TriedAt
}

// NoteTakeoverDeclined records that the hive has no step of its own for head.
func (s *Store) NoteTakeoverDeclined(key, head, why string, since, now time.Time) {
	s.editTakeover(key, head, since, now, func(t *WorkerTakeover) { t.Declined = why })
}

// TakeoverOf is the record's takeover of head since since, zero when it has
// none.
func (r Record) TakeoverOf(head string, since time.Time) WorkerTakeover {
	if t := r.WorkerTakeover; t.Head == head && !t.At.Before(since) {
		return t
	}
	return WorkerTakeover{}
}

// WorkerTakeovers is how many takeovers head had since since.
func (r Record) WorkerTakeovers(head string, since time.Time) int {
	return r.TakeoverOf(head, since).Count
}

// CopyOutcome is the engine's answer to a request to copy Head when it opened no
// copy and asking again changes nothing. A failure that may pass (a read or a
// push GitHub refused) leaves none, so it is tried again.
type CopyOutcome struct {
	Head string `json:"head"`
	// CoveredBy is the pull request that already carries the change.
	CoveredBy int `json:"covered_by,omitempty"`
	// Refused is why there never will be a copy of Head, for the person who is
	// asked. With CoveredBy set, that pull request is merged.
	Refused string `json:"refused,omitempty"`
}

// NoteCopyOutcome records why head was not copied.
func (s *Store) NoteCopyOutcome(key string, o CopyOutcome) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || o.Head == "" {
		return
	}
	r.CopyOutcome = o
	s.items[key] = r
	s.dirty = true
}

// CopyOutcomeOf is the recorded answer for head, zero when there is none.
func (r Record) CopyOutcomeOf(head string) CopyOutcome {
	if head == "" || r.CopyOutcome.Head != head {
		return CopyOutcome{}
	}
	return r.CopyOutcome
}

// ConflictReturnWithin is how soon a conflict that comes back after its branch
// was mergeable again goes on from when it first began (hivecommons/hive#29180).
const ConflictReturnWithin = 24 * time.Hour

// ConflictClock is when a pull request began to conflict with its base. A push
// leaves it alone while the conflict stays; once the branch is mergeable again
// Cleared says since when, and a conflict back within ConflictReturnWithin goes
// on from Since.
type ConflictClock struct {
	Since   time.Time `json:"since,omitzero"`
	Cleared time.Time `json:"cleared,omitzero"`
}

// ConflictingSince is when the pull request's present conflict began, zero
// while it does not conflict.
func (r Record) ConflictingSince() time.Time {
	if !r.Conflict.Cleared.IsZero() {
		return time.Time{}
	}
	return r.Conflict.Since
}

// NoteConflict records whether the pull request conflicts with its base at now,
// and returns when its present conflict began (zero when it does not conflict).
func (s *Store) NoteConflict(key string, conflicting bool, now time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return time.Time{}
	}
	c := r.Conflict
	switch {
	case conflicting && (c.Since.IsZero() || !c.Cleared.IsZero() && now.Sub(c.Cleared) > ConflictReturnWithin):
		c = ConflictClock{Since: now}
	case conflicting:
		c.Cleared = time.Time{} // back within the day: it goes on from Since
	case c.Since.IsZero():
	case c.Cleared.IsZero():
		c.Cleared = now
	case now.Sub(c.Cleared) > ConflictReturnWithin:
		c = ConflictClock{}
	}
	if c != r.Conflict {
		r.Conflict = c
		s.items[key] = r
		s.dirty = true
	}
	return r.ConflictingSince()
}
