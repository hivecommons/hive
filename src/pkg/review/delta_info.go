// delta_info.go — DeltaReviewInfo, the record a delta re-review or a
// carried verdict leaves on an aggregate, so the cost dashboard and the
// verdict reader can tell a delta from a full review and find the head it
// was judged against. Moved out of delta.go; the delta computation itself
// stays there.
package review

import "time"

// DeltaReviewInfo is recorded on an aggregate produced by a delta re-review,
// so the cost dashboard and the verdict reader can tell a delta from a full
// review and find the head it was judged against.
type DeltaReviewInfo struct {
	PreviousHead string `json:"previous_head"`
	// Trivial is true when no model call was made: the previous verdict was
	// re-stamped onto the new head because the delta was empty, the PR has
	// no diff against its base, or (previous approve only) the delta was
	// under review.delta_trivial_lines in files the previous verdict passed.
	// Nothing is published for the new head; the verdict, findings and
	// perspectives are the previous head's.
	Trivial bool `json:"trivial,omitempty"`
	// BaseSync is true when the re-stamp crossed a hive merge of the base
	// into the PR whose changes miss every PR file (projectbluefin/fsdk-containers#482),
	// at any delta size.
	BaseSync bool `json:"base_sync,omitempty"`
	// SamePatch is true when the re-stamp crossed a head move that left the
	// PR's three-dot diff against its base identical (a rebase or a re-push):
	// the verdict answers the same effective change, so it was carried rather
	// than re-earned. No reviewer read the new head (hivecommons/hive#25873).
	SamePatch bool `json:"same_patch,omitempty"`
	// BaseDelta names the base's own changed paths between the two
	// merge-bases for a SamePatch carry, so a reader sees what moved under
	// the PR while its change did not.
	BaseDelta []string `json:"base_delta,omitempty"`
	// CarriedAt is when this verdict was carried onto the head; the
	// aggregate's RecordedAt is the same instant. Named here so a reader of
	// the carry record does not have to infer it. omitzero, not omitempty:
	// omitempty never drops a zero time.Time, so it would write
	// 0001-01-01T00:00:00Z into every record the field does not apply to
	// (the clean-base-merge carry, every ordinary re-stamp).
	CarriedAt time.Time `json:"carried_at,omitzero"`
	// PreviousRecordedAt is when the source verdict was recorded at
	// PreviousHead, so the board and any person can see how old the judgement
	// being carried is. omitzero for the same reason as CarriedAt.
	PreviousRecordedAt time.Time `json:"previous_recorded_at,omitzero"`
	// NotePosted is true when the PR note a SamePatch carry owes
	// (CarriedReviewNotice) was posted on the PR. Recording writes the
	// aggregate before the note is posted, so the flag starts false and is
	// set by a second record only after the post succeeded: a reader (the
	// stage tracker) must never be told a note is on the PR when posting
	// failed.
	NotePosted bool `json:"note_posted,omitempty"`
	// CleanBaseMerge is true when the re-stamp crossed one or more clean
	// merges of the base branch into the PR: the only commits between the two
	// heads are merge commits whose base side is not a PR commit, and the PR's
	// patch against its merge-base is unchanged (patch-id compared, the same
	// test ReviewHoldSince applies to a hold). The verdict was carried, not
	// re-earned; no reviewer read the new head.
	CleanBaseMerge bool `json:"clean_base_merge,omitempty"`
	// DerivedConflictMerge is true when the re-stamp crossed the hive's own
	// mechanical derived-conflict merge (hivecommons/hive#28957): a merge of
	// the previous head and the base tip whose tree the hive reproduced from
	// the resolver's deterministic steps, read back from GitHub. Unlike
	// CleanBaseMerge the PR's patch may have changed (that is what resolving
	// a derived file is); the proof carried is the reproduction, not the
	// patch. The verdict was carried, not re-earned; no reviewer read the
	// new head.
	DerivedConflictMerge bool   `json:"derived_conflict_merge,omitempty"`
	ChangedLines         int    `json:"changed_lines,omitempty"`
	Note                 string `json:"note,omitempty"`
	// CarriedPerspectives are the perspectives a scoped delta carry kept
	// from the previous head without a session: the delta touched only
	// files those perspectives provably cannot judge (deltaScopedCarry).
	// Every other perspective of the set is reviewed on the new head, so
	// the record says exactly which counts were carried and why. A head
	// with no CarriedPerspectives is an ordinary re-stamp (Trivial) or an
	// ordinary review.
	CarriedPerspectives []Perspective `json:"carried_perspectives,omitempty"`
	// OwedPerspectives are the perspectives the carry did NOT take: the ones
	// the delta moves, which must report on the new head before the carried
	// verdicts may be folded in. Recorded here because the aggregate's own
	// Owed is unioned forward and cannot say which reports are still
	// missing from the fresh collect.
	OwedPerspectives []Perspective `json:"owed_perspectives,omitempty"`
	// CarriedFromMergeEligible records that the aggregate this carry was
	// taken from was a merge-eligible approve. The carry aggregate itself is
	// incomplete and therefore not merge-eligible until the perspectives the
	// delta moved report; this is the fact the collect uses to settle the
	// head once they do (foldScopedDeltaCarry).
	CarriedFromMergeEligible bool `json:"carried_from_merge_eligible,omitempty"`
}
