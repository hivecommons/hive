package stagelabels

import "time"

// The question governor.labels.stage.adoption.maintainer_policy: ask puts to
// the owner: a maintainer's pull request is due for adoption, take it over?
// It is recorded apart from AdoptBlockedAt, which `never` writes for the same
// reason without asking anybody: a hive switched from never to ask, or
// upgraded with holds already recorded, must ask first and only then count
// (hivecommons/hive#27329).

// NoteAdoptionAsked records that the question stands for head since now. A
// question already recorded for the head keeps its time and its answer.
func (s *Store) NoteAdoptionAsked(key, head string, now time.Time) {
	s.updateAdoptionAsk(key, func(r *Record) bool {
		if head == "" || r.AdoptAskedHead == head {
			return false
		}
		r.AdoptAskedHead, r.AdoptAskedAt, r.AdoptAskAnswered = head, now, false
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
