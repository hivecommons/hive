package stagelabels

import (
	"slices"
	"strings"
	"time"
)

// FixAttempt is one worker's turn on a pull request that needed a push
// (hivecommons/hive#28269).
type FixAttempt struct {
	At      time.Time `json:"at"`
	EndedAt time.Time `json:"ended_at,omitzero"`
	// By is the worker's login and Model the model it ran, "" when unknown.
	By    string `json:"by,omitempty"`
	Model string `json:"model,omitempty"`
	// Head is the commit it was handed, Pushed the one it left.
	Head   string `json:"head,omitempty"`
	Pushed string `json:"pushed,omitempty"`
	// Outcome is one of the FixAttempt* values, "" while it runs. Note is what
	// it reported, or the check still red on what it pushed.
	Outcome string `json:"outcome,omitempty"`
	Note    string `json:"note,omitempty"`
}

// The outcomes the hive itself writes. A worker's own report keeps its name
// (no_work_needed, not_writable, blocked, superseded).
const (
	FixAttemptNoCommit = "no_commit" // it ended and the head did not move
	FixAttemptPushed   = "pushed"    // it pushed, and CI has not finished
	FixAttemptRed      = "red"       // it pushed, and a check is still red
	FixAttemptReplaced = "replaced"  // another commit came before CI finished
	FixAttemptFixed    = "fixed"     // it pushed, and the checks passed
	// FixAttemptNotTaken ends the turn of a worker that was handed the work
	// and did not pick it up.
	FixAttemptNotTaken = "not_taken"
)

// Failed reports an attempt that left the pull request as broken as it was.
func (a FixAttempt) Failed() bool {
	return !slices.Contains([]string{"", FixAttemptPushed, FixAttemptReplaced, FixAttemptFixed}, a.Outcome)
}

// Open reports an attempt that runs, or whose push CI has not judged yet.
func (a FixAttempt) Open() bool { return a.Outcome == "" || a.Outcome == FixAttemptPushed }

// FixAttemptsMax is how many attempts a record keeps, newest last.
const FixAttemptsMax = 20

// EditFixAttempts replaces key's attempts with what edit returns, cut to the
// newest FixAttemptsMax. edit gets a copy. ok is false when the store holds no
// record for key.
func (s *Store) EditFixAttempts(key string, edit func([]FixAttempt) []FixAttempt) (ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok {
		return false
	}
	next := edit(slices.Clone(r.FixAttempts))
	if slices.Equal(next, r.FixAttempts) {
		return true
	}
	cut := max(len(next)-FixAttemptsMax, 0)
	for _, a := range next[:cut] {
		switch a.Outcome {
		case FixAttemptFixed:
			r.RedDropped, r.RedDroppedAt = 0, time.Time{}
		case FixAttemptRed:
			r.RedDropped++
			if !a.EndedAt.IsZero() {
				r.RedDroppedAt = a.EndedAt
			} else {
				r.RedDroppedAt = a.At
			}
		}
	}
	r.FixAttempts = slices.Clone(next[cut:])
	s.items[key] = r
	s.dirty = true
	return true
}

// FailingAttempts is the unbroken run of failed attempts up to now, oldest
// first, that started after since. An attempt that fixed the head ends it; one
// that still runs or was replaced is passed over.
func (r Record) FailingAttempts(since time.Time) []FixAttempt {
	var run []FixAttempt
	for i := len(r.FixAttempts) - 1; i >= 0; i-- {
		a := r.FixAttempts[i]
		if a.Outcome == FixAttemptFixed || a.At.Before(since) {
			break
		}
		if a.Failed() {
			run = append(run, a)
		}
	}
	slices.Reverse(run)
	return run
}

// RedDroppedSince is how many red pushes were cut from FixAttempts after
// since: the count is left out when since (a person's last decision) is
// newer than the newest red that was cut, so reds that ran before the
// decision do not lengthen the pauses after it.
func (r Record) RedDroppedSince(since time.Time) int {
	if r.RedDroppedAt.Before(since) {
		return 0
	}
	return r.RedDropped
}

// SameWorker reports whether login ran the attempt.
func (a FixAttempt) SameWorker(login string) bool {
	return a.By != "" && strings.EqualFold(a.By, strings.TrimSpace(login))
}
