package stagelabels

import (
	"slices"
	"time"
)

// UndoSuppressedMove puts key back at stage, the stage its label still has,
// after the flap guard refused to move it. The sweep may have recorded the
// refused move already. That move never reached the label, so it is taken out
// of the record instead of being answered with a second move: the stall
// budget (pkg/stallfallback) counts the history, and the dampener would
// refuse the way back after a few passes. When the last history entry is not
// a move away from stage, this is ObserveProgress.
func (s *Store) UndoSuppressedMove(key string, stage Stage, reason string) {
	if !s.undoLastMove(key, stage, reason) {
		s.ObserveProgress(key, stage, reason, false)
	}
}

// undoLastMove drops key's last history entry when it is a move from stage
// to the recorded stage, and reports whether it did.
func (s *Store) undoLastMove(key string, stage Stage, reason string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.items[key]
	n := len(r.History)
	if n < 2 || r.Stage == stage {
		return false
	}
	refused, entered := r.History[n-1], r.History[n-2]
	if refused.From != stage || refused.Stage != r.Stage || entered.Stage != stage {
		return false
	}
	now := s.now()
	r.Stage, r.Reason, r.LastSeen = stage, reason, now
	r.EnteredAt, r.ReasonChangedAt = entered.At, entered.At
	r.History = slices.Clone(r.History[:n-1])
	s.noteMoveLocked(Move{Key: key, From: refused.Stage, To: stage, At: now, Undone: true})
	r.RegressedFrom, r.RegressedAt = None, time.Time{}
	if entered.Regressed {
		r.RegressedFrom, r.RegressedAt = entered.From, entered.At
	}
	r.notePushStageChange(now)
	if moves := s.dampener[key]; len(moves) > 0 {
		if last := moves[len(moves)-1]; last.from == stage && last.to == refused.Stage {
			s.dampener[key] = moves[:len(moves)-1]
		}
	}
	s.items[key] = r
	s.dirty = true
	return true
}
