package stagelabels

import "time"

// The question governor.labels.stage.adoption.maintainer_policy: ask puts to
// the owner: a maintainer's pull request is due for adoption, take it over?
// It is recorded apart from AdoptBlockedAt, which `never` writes for the same
// reason without asking anybody: a hive switched from never to ask, or
// upgraded with holds already recorded, must ask first and only then count
// (hivecommons/hive#27329).

// NoteAdoptionAsked records that the question stands for head since now. A
// question already recorded for the head keeps its time and its answer; a
// new head drops the author's noted progress with the old question's answer.
func (s *Store) NoteAdoptionAsked(key, head string, now time.Time) {
	s.updateAdoptionAsk(key, func(r *Record) bool {
		if head == "" || r.AdoptAskedHead == head {
			return false
		}
		r.AdoptAskedHead, r.AdoptAskedAt, r.AdoptAskAnswered = head, now, false
		r.AdoptAskProgressAt = time.Time{}
		return true
	})
}

// NoteAdoptionAskProgress records that the PR's author said something on it
// at now while the question stands: an ask_wait "0" question whose relay is
// connected but idle counts its bounded wait from the later of that word and
// the question, so an author who keeps talking keeps their pull request
// (hivecommons/hive#29407).
func (s *Store) NoteAdoptionAskProgress(key string, at time.Time) {
	s.updateAdoptionAsk(key, func(r *Record) bool {
		if r.AdoptAskedHead == "" || r.AdoptAskedAt.IsZero() || !at.After(r.AdoptAskedAt) || !at.After(r.AdoptAskProgressAt) {
			return false
		}
		r.AdoptAskProgressAt = at
		return true
	})
}

// AnswerAdoptionAsk records that the owner answered the question standing on
// the record with something other than Adopt, so the hive does not take that
// head over on its own.
func (s *Store) AnswerAdoptionAsk(key string) {
	s.updateAdoptionAsk(key, func(r *Record) bool {
		if r.AdoptAskedHead == "" || r.AdoptAskAnswered {
			return false
		}
		r.AdoptAskAnswered = true
		return true
	})
}

// DropAdoptionAsk forgets the question: the policy no longer asks it.
func (s *Store) DropAdoptionAsk(key string) {
	s.updateAdoptionAsk(key, func(r *Record) bool {
		if r.AdoptAskedHead == "" {
			return false
		}
		r.AdoptAskedHead, r.AdoptAskedAt, r.AdoptAskAnswered = "", time.Time{}, false
		r.AdoptAskProgressAt = time.Time{}
		return true
	})
}

func (s *Store) updateAdoptionAsk(key string, change func(*Record) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || !change(&r) {
		return
	}
	s.items[key] = r
	s.dirty = true
}

// AdoptionAskOpen is when the unanswered question on head was put; ok is
// false when none was, or the owner answered it. Rerouting the work to
// another contributor is an answer too.
func (r Record) AdoptionAskOpen(head string) (since time.Time, ok bool) {
	if head == "" || r.AdoptAskedHead != head || r.AdoptAskedAt.IsZero() || r.AdoptAskAnswered || r.ReroutedAt.After(r.AdoptAskedAt) {
		return time.Time{}, false
	}
	return r.AdoptAskedAt, true
}

// AdoptionAskSince is where a question's bounded wait counts from: the later
// of when it was put and the author's last word on the pull request while it
// stands (NoteAdoptionAskProgress, hivecommons/hive#29407).
func (r Record) AdoptionAskSince(head string) (since time.Time, ok bool) {
	since, ok = r.AdoptionAskOpen(head)
	if ok && r.AdoptAskProgressAt.After(since) {
		since = r.AdoptAskProgressAt
	}
	return since, ok
}
