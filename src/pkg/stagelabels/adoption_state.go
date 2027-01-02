package stagelabels

import "time"

// The record's adoption ownership state (stage 074): which head an in-place
// adoption must keep its diff against, whether the hive currently owns the
// pull request, and when the adopted head last moved.

// IntentBaseHead is the head whose PR diff a hive push on an in-place
// adoption must keep: the contributor's head at adoption, or AdoptedHead for
// a record written before AdoptedIntentHead existed.
func (r Record) IntentBaseHead() string {
	if r.AdoptedIntentHead != "" {
		return r.AdoptedIntentHead
	}
	return r.AdoptedHead
}

// AdoptionLive reports whether the hive currently owns this PR (stage 074):
// an in-place adoption that was not yielded, or a superseding adoption of
// exactly this head. Adoption is an ownership state, not a CI state — it
// holds across CI going green or a verdict arriving, until the adoption is
// released (ClearAdoption / MarkYielded) or the PR reaches the merge gate
// (Stage.YieldsToAdoption; hivecommons/hive#12736).
func (r Record) AdoptionLive(head string) bool {
	return r.AdoptedInPlace() || r.Adopted(head)
}

// AdoptedHeadSince is when the adopted head last moved: the hive's last
// recorded push under an in-place adoption, else the adoption itself. Zero
// when the record carries no adoption.
func (r Record) AdoptedHeadSince() time.Time {
	if !r.AdoptedHeadAt.IsZero() {
		return r.AdoptedHeadAt
	}
	return r.AdoptedAt
}
