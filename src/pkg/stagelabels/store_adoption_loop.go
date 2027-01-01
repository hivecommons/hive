package stagelabels

import "time"

// AdoptionOrphanedWithin reports whether an orphan was recorded less than
// window before now: a second closed copy inside it is a loop.
func (r Record) AdoptionOrphanedWithin(now time.Time, window time.Duration) bool {
	return r.AdoptOrphanCount > 0 && !r.AdoptOrphanedAt.IsZero() && now.Sub(r.AdoptOrphanedAt) < window
}

// AdoptionChildClosedTwice reports the loop-guard park: the adoption stands
// on record, escalated at its head for LaneReasonAdoptionChildClosedTwice.
func (r Record) AdoptionChildClosedTwice() bool {
	return r.AdoptEscalatedReason == LaneReasonAdoptionChildClosedTwice && r.AdoptEscalatedHead != "" && r.AdoptEscalatedHead == r.AdoptedHead
}
