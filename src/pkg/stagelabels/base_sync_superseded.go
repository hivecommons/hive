package stagelabels

// BaseSyncSupersededBy returns the number of the hive adoption copy that
// supersedes repo#number, or 0 when there is none. A PR the hive adopted by
// supersession hands its work to the copy on hive/adopt-<n>; the copy
// starts at the original's head, so every base merge the hive pushes onto
// the original makes the original's head contain the copy's again and
// keeps the original looking alive (hivecommons/hive#23328: the hive App
// kept pushing "Merge branch 'master'" commits onto the originals of
// exult#577 and appbox#253). Every unsolicited base sync (the stale-red
// and missing-check base refresh, the automerge behind-refresh, adoption
// recovery, prfollowup's owner-gated sync) leaves such a branch alone.
// A copy closed unmerged clears the adoption (ClearAdoption), so the
// original becomes syncable again; an attempt that opened no copy never
// blocks the sync. A nil store reads as no supersession.
func (s *Store) BaseSyncSupersededBy(repo string, number int) int {
	if s == nil || number <= 0 {
		return 0
	}
	rec, ok := s.Get(Key(repo, number))
	if !ok {
		return 0
	}
	if copyPR, superseded := rec.SupersedingCopy(); superseded && copyPR > 0 {
		return copyPR
	}
	return 0
}
