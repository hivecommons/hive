package escalation

// RedHeadRef returns the head branch the ledger last observed red for the
// PR, "" when it has tracked none. A caller that knows only the PR — the
// merge watcher's re-engagement hook, which receives repo and number — reads
// it so a forward-merge sync branch can be refused before a fixer is kicked
// at it with checkout-and-push instructions (hivecommons/hive#29094). The
// eval cycle's ObserveRed keeps it current on every red pass.
func (s *Store) RedHeadRef(repo string, number int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[Key(repo, number)]; e != nil {
		return e.CurRedHeadRef
	}
	return ""
}
