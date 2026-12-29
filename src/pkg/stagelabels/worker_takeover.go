package stagelabels

import "time"

// AdoptForcedByAbandoned is the Record.AdoptForcedBy the dashboard records
// when a worker reported that it may not push to a fork's branch and nobody
// else is on it: the hive opens its own pull request on those commits. A
// GitHub login never contains ':', so it cannot name a person.
const AdoptForcedByAbandoned = "hive:abandoned"

// WorkerTakeover counts how often the hive took Head over after the workers on
// it gave up, and when it last did (hivecommons/hive#28269). A new head starts
// over.
type WorkerTakeover struct {
	Head  string    `json:"head"`
	Count int       `json:"count"`
	At    time.Time `json:"at"`
}

// NoteWorkerTakeover counts one takeover of head on key's record. Takeovers
// before since (a person's last decision) no longer count. ok is false when the
// store holds no record for key: a takeover that cannot be counted is not made.
func (s *Store) NoteWorkerTakeover(key, head string, since, now time.Time) (count int, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || head == "" {
		return 0, false
	}
	count = r.WorkerTakeovers(head, since) + 1
	r.WorkerTakeover = WorkerTakeover{Head: head, Count: count, At: now}
	s.items[key] = r
	s.dirty = true
	return count, true
}

// WorkerTakeovers is how many takeovers head had since since.
func (r Record) WorkerTakeovers(head string, since time.Time) int {
	if t := r.WorkerTakeover; t.Head == head && !t.At.Before(since) {
		return t.Count
	}
	return 0
}
