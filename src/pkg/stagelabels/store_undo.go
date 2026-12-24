package stagelabels

// UndoSuppressedMove puts key back at stage, the stage its label still has,
// after the flap guard refused to move it.
func (s *Store) UndoSuppressedMove(key string, stage Stage, reason string) {
	s.ObserveProgress(key, stage, reason, false)
}
