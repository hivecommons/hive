package stagelabels

import (
	"slices"
	"time"
)

// NoteDCO caches the commit check for head on an existing record:
// unsignedHive is the hive's share of the unsigned commits (App bot or a
// hive identity), the rest is recorded as other. hiveIdentity says the split
// was computed with a hive identity configured; an App-only split leaves the
// marker unset so configuring one later triggers the one-time re-read.
func (s *Store) NoteDCO(key, head string, total, unsigned, unsignedHive, squashUnsafeHive int, hiveIdentity bool) {
	if head == "" {
		return
	}
	unsignedHive = max(0, min(unsignedHive, unsigned))
	squashUnsafeHive = max(0, squashUnsafeHive)
	other := unsigned - unsignedHive
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.DCOHead == head && r.DCOTotal == total && r.DCOUnsigned == unsigned && r.DCOUnsignedHive == unsignedHive && r.DCOUnsignedOther == other && r.DCOSquashUnsafeHive == squashUnsafeHive && r.DCOSquashUnsafeKnown && (r.DCOSplitHiveIdentity || !hiveIdentity)) {
		return
	}
	headChanged := r.DCOHead != head
	r.DCOHead, r.DCOTotal, r.DCOUnsigned, r.DCOUnsignedHive, r.DCOUnsignedOther, r.DCOSquashUnsafeHive = head, total, unsigned, unsignedHive, other, squashUnsafeHive
	r.DCOSquashUnsafeKnown = true
	if headChanged || hiveIdentity {
		r.DCOSplitHiveIdentity = hiveIdentity
	}
	s.items[key] = r
	s.dirty = true
}

// NoteDCOUnsignedCommits caches which commits of head are unsigned on an
// existing record (see Record.DCOUnsignedCommitsFor).
func (s *Store) NoteDCOUnsignedCommits(key, head string, commits []string) {
	if head == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.DCOUnsignedHead == head && slices.Equal(r.DCOUnsignedCommits, commits)) {
		return
	}
	r.DCOUnsignedHead, r.DCOUnsignedCommits = head, slices.Clone(commits)
	s.items[key] = r
	s.dirty = true
}

// DCOUnsignedCommitsFor returns the SHAs of head's unsigned commits, oldest
// first, and whether they were recorded for this head at all.
func (r Record) DCOUnsignedCommitsFor(head string) ([]string, bool) {
	if head == "" || r.DCOUnsignedHead != head {
		return nil, false
	}
	return slices.Clone(r.DCOUnsignedCommits), true
}

// NoteDCOSignoff caches the sign-off attribution split for head on an
// existing record (see Record.DCOSignoffHead): squashUnsafeOther commits
// self-signed by an author other than the PR author, mismatched commits
// signed by neither the PR author nor their own author. Written beside
// NoteDCO in the same pass; the head marker keeps a record cached before
// the split existed unknown rather than wrong.
func (s *Store) NoteDCOSignoff(key, head string, squashUnsafeOther, mismatched int) {
	if head == "" {
		return
	}
	squashUnsafeOther, mismatched = max(0, squashUnsafeOther), max(0, mismatched)
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.DCOSignoffHead == head && r.DCOSquashUnsafeOther == squashUnsafeOther && r.DCOMismatchedSignoff == mismatched) {
		return
	}
	r.DCOSignoffHead, r.DCOSquashUnsafeOther, r.DCOMismatchedSignoff = head, squashUnsafeOther, mismatched
	s.items[key] = r
	s.dirty = true
}

// NoteDCOHiveCommits caches the hive-signed commits of head on an existing
// record (see Record.DCOHiveCommitsFor); a head with none clears them.
func (s *Store) NoteDCOHiveCommits(key, head string, commits []string, first bool) {
	if head == "" {
		return
	}
	if len(commits) == 0 {
		head, commits, first = "", nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || (r.DCOHiveCommitsHead == head && r.DCOHiveCommitsFirst == first && slices.Equal(r.DCOHiveCommits, commits)) {
		return
	}
	r.DCOHiveCommitsHead, r.DCOHiveCommits, r.DCOHiveCommitsFirst = head, slices.Clone(commits), first
	s.items[key] = r
	s.dirty = true
}

// NoteFirstCommit caches when the PR's earliest commit was authored on an
// existing record; a zero time (nothing was read this pass) changes nothing.
func (s *Store) NoteFirstCommit(key string, at time.Time) {
	if at.IsZero() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.items[key]
	if !ok || r.FirstCommitAt.Equal(at) {
		return
	}
	r.FirstCommitAt = at
	s.items[key] = r
	s.dirty = true
}
