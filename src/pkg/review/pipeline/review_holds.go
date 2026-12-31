package pipeline

import (
	"fmt"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// Review-swarm hold kinds: why the review pipeline, not a label or a person,
// put a PR in human_hold.
const (
	// ReviewHoldRequiresHuman: a requires_human verdict on the current head,
	// or one on an earlier head that no approving verdict has cleared since,
	// that no person has released since either (#12962).
	ReviewHoldRequiresHuman = "requires_human"
	// ReviewHoldReject: a reject verdict, read the same way.
	ReviewHoldReject = "reject"
	// ReviewHoldDispatch: the review dispatcher parked the current head for a
	// person (dispatch exhausted, fix cap reached, no fixer, requires_human).
	ReviewHoldDispatch = "dispatch"
	// ReviewHoldLoopCap: the PR would be fixing or changes_requested with its
	// fix-cycle counter at or over the cap.
	ReviewHoldLoopCap = "loop_cap"
)

// ReviewHold is one reason the review swarm holds a PR for a person.
type ReviewHold struct {
	Kind   string    `json:"kind"`
	Reason string    `json:"reason"`
	Since  time.Time `json:"since,omitzero"`
}

// ReviewHolds returns the review-swarm reasons Derive would place the PR in
// human_hold for, ignoring its labels, the queue's held flag, the escalation
// ledger and its merge state, which the caller decides by its own rules.
// /api/review/pipeline and the dashboard's your-turn decision both read it, so
// a review-swarm human_hold card is never "not your turn" (#12377).
func ReviewHolds(in Inputs) []ReviewHold {
	in.PR.Labels = nil
	in.PR.Held = false
	in.Escalation = nil
	in.Merge = MergeState{}
	_, holds := derive(in)
	return holds
}

// reviewSwarmHolds are the verdict and dispatch holds on the PR: a reject or
// requires_human verdict on the current head; failing that, a hold carried
// from an earlier verdict no approving verdict has cleared since (a fix push
// does not clear it, #12374); and the dispatcher's hold for the current head.
//
// A person's release recorded after the verdict (ghpkg.ReleasesRecordedReviewHold,
// the rule the self-merge sweep applies, including its earlier start for a
// verdict a base-branch merge redrew on unchanged content, #13086) lifts the verdict hold, and with a
// blocking verdict on the current head also the dispatcher's hold, which that
// verdict placed (#12962).
//
// While the current head owes changes no verdict asks anybody: not this head's,
// and not one carried from an earlier head (hivecommons/hive#28794). The
// self-merge sweep still holds on them (review.LatestVerdictHold). What the
// dispatcher parked for another reason (no fixer, its fix cap) stays.
func reviewSwarmHolds(in Inputs, current *review.Aggregate, hold *review.HumanReviewHold) []ReviewHold {
	var out []ReviewHold
	var heldHead string
	changesOwed := current != nil && current.Verdict == review.VerdictChangesRequested
	if changesOwed && hold != nil && current.PersonQuestionWaits && hold.PlacedByVerdict(*current) {
		hold = nil
	}
	if current != nil {
		heldHead = current.HeadSHA
		switch {
		case current.Verdict == review.VerdictReject:
			out = append(out, ReviewHold{Kind: ReviewHoldReject, Reason: "review verdict rejects the current head", Since: current.FirstRecorded()})
		case RequiresHuman(current):
			out = append(out, ReviewHold{Kind: ReviewHoldRequiresHuman, Reason: "review verdict requires a human", Since: current.FirstRecorded()})
		}
	}
	if len(out) == 0 && !changesOwed {
		if carried, head, ok := carriedVerdictHold(in.Verdicts, in.PR); ok {
			out = append(out, carried)
			heldHead = head
		}
	}
	if len(out) > 0 && in.HoldRelease != nil && ghpkg.ReleasesRecordedReviewHold(heldHead, out[0].Since, *in.HoldRelease) {
		out = nil
		if blocksOnHead(current) && hold != nil && hold.PlacedByVerdict(*current) {
			hold = nil
		}
	}
	if hold != nil {
		out = append(out, ReviewHold{Kind: ReviewHoldDispatch, Reason: "review dispatch parked for a human: " + nonEmpty(hold.Reason, "no reason recorded"), Since: hold.UpdatedAt})
	}
	return out
}

// blocksOnHead reports whether the current head's verdict requires a human or
// rejects the PR.
func blocksOnHead(current *review.Aggregate) bool {
	return current != nil && (current.Verdict == review.VerdictReject || RequiresHuman(current))
}

// carriedVerdictHold is review.LatestVerdictHold over the PR's verdicts: the
// hold the self-merge sweep enforces, so the board shows what blocks a merge.
// It also returns the head the holding verdict was recorded on. Each verdict
// is normalized before it is judged (hivecommons/hive#28794), so a verdict
// recorded before the changes-first rule carries the same hold — or, with a
// question waiting behind its change request, no hold at all — as a fresh one.
func carriedVerdictHold(items []review.Aggregate, pr ghpkg.ReviewQueueEntry) (ReviewHold, string, bool) {
	var mine []review.Aggregate
	for _, a := range items {
		if samePR(a.Repo, a.Number, pr) {
			mine = append(mine, a.Normalize())
		}
	}
	h, ok := review.LatestVerdictHold(mine)
	if !ok || h.ChangesOwed {
		// ChangesOwed: the changes were pushed and the new head has no verdict
		// yet. Its review asks again if the question still stands.
		return ReviewHold{}, "", false
	}
	kind, what := ReviewHoldRequiresHuman, "required a human"
	if h.Verdict == review.VerdictReject {
		kind, what = ReviewHoldReject, "rejected the pull request"
	}
	where := "the current head"
	if !sameHead(h.HeadSHA, pr.HeadSHA) {
		where = "an earlier head (" + shortSHA(h.HeadSHA) + ")"
	}
	return ReviewHold{Kind: kind, Reason: fmt.Sprintf("review verdict on %s %s; no approving verdict or person's approval since", where, what), Since: h.RecordedAt}, h.HeadSHA, true
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
