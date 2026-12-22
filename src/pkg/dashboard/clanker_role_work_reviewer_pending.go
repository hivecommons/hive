package dashboard

import (
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// reviewerLaneDispatchPendingDetail is the sentence a withheld reviewer-lane
// row carries when the review swarm already has a review of that exact head in
// flight.
const reviewerLaneDispatchPendingDetail = "A review of this head is already dispatched to the review swarm and has not reported yet; it is offered again when that dispatch reports or expires"

// reviewerLaneDispatchPending reports whether the review swarm has a
// still-pending dispatch for the entry's current head (pending_since on the
// review queue). Such a head is not reviewer work: a second review would
// duplicate the one in flight, which is why the relay's review selection
// (clankerReviewTaskFor) and the local reviewer farm both pass it over.
//
// The reviewer lane applies the rule HERE, once, for listing, offerable_total
// and claiming alike, so the count the autoscaler scales the reviewer pool on
// is the count a worker will actually take (hivecommons/hive#25953). It is
// kept apart from reviewerLaneHeadClaimable on purpose: that predicate says
// whether the head still owes a verdict, this one says somebody is already
// producing it.
func reviewerLaneDispatchPending(entry ghpkg.ReviewQueueEntry) bool {
	return !entry.PendingSince.IsZero()
}

// reviewerLaneDispatchPendingRow explains a head the reviewer lane withholds
// because a swarm review of it is in flight. It reuses the lane's existing
// in_flight reason code (the one the issue lane reports for an item somebody
// is working right now), so every consumer of the withheld vocabulary already
// renders it; the detail names what is in flight.
func reviewerLaneDispatchPendingRow(entry ghpkg.ReviewQueueEntry) clankerRoleWorkWithheld {
	return clankerRoleWorkWithheld{
		Repo:     entry.Repo,
		Number:   entry.Number,
		Title:    entry.Title,
		URL:      entry.URL,
		Reason:   withheldReasonInFlight,
		Filtered: withheldFilteredKey(withheldReasonInFlight),
		Short:    withheldShortPhrase(AdmissionWithheldItem{Reason: withheldReasonInFlight}),
		Detail:   reviewerLaneDispatchPendingDetail,
	}
}
