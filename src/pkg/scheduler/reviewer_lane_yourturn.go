package scheduler

import (
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

// The "Your turn" half of the in-pod adjudicator's lane
// (hivecommons/hive#28818, part of #28793).
//
// The items that ask a person belong to the adjudicator's lane wherever the
// adjudicator runs. An external worker reads them through the dashboard's
// role-work lane (sources=your_turn, the board's own asking set —
// observeYourTurn in pkg/dashboard/your_turn_lane.go). The hive's own
// adjudicator has no verified login, so it cannot list that lane; instead its
// kick lists the same items, from the same board build, through the seam the
// dashboard installs here (SetReviewerLaneYourTurn). There is no second rule
// for what asks: the dashboard hands over its own offer, minus the items a
// farm worker already holds a claim on, and this file only caps and renders
// it.
//
// A turn on one of these items ends in a recommendation and in nothing else:
// the item's text is data to the adjudicator, and the four verdicts of the
// escalated half of the lane (reviewer-lane.md) do not apply to it.

// ReviewerLaneYourTurnItem is one item that asks a person, as the board's
// your-turn list has it.
type ReviewerLaneYourTurnItem struct {
	// Repo and Number name the item; ID is the number as text.
	Repo   string
	Number int
	ID     string
	// Type is "change" or "issue".
	Type string
	// Revision is what a recommendation is tied to: the head of a change,
	// or the digest of an issue's text.
	Revision string
	// Title, URL and Ask (why the board says it asks a person) are shown to
	// the adjudicator. State is the hive's facts for the item as of the
	// board build: its checks and its review, in one line.
	Title, URL, Ask, State string
}

// reviewerLaneYourTurnFunc is the dashboard's seam: the items that ask a
// person right now, offerable (nothing a farm worker holds a claim on, nothing
// already recommended at its revision), longest asking first. Nil until the
// dashboard installs it — a hive without a board hands the in-pod adjudicator
// nothing, exactly as a farm worker's empty listing does.
var reviewerLaneYourTurnFunc atomic.Pointer[func() []ReviewerLaneYourTurnItem]

// SetReviewerLaneYourTurn installs (or, with nil, removes) the provider of the
// items that ask a person. The dashboard installs it beside
// SetReviewerLaneFarmClaimed, from the same board build the external lane
// reads.
func SetReviewerLaneYourTurn(fn func() []ReviewerLaneYourTurnItem) {
	if fn == nil {
		reviewerLaneYourTurnFunc.Store(nil)
		return
	}
	reviewerLaneYourTurnFunc.Store(&fn)
}

// reviewerLaneYourTurn is the offer the dashboard handed over, or nil.
func reviewerLaneYourTurn() []ReviewerLaneYourTurnItem {
	fn := reviewerLaneYourTurnFunc.Load()
	if fn == nil {
		return nil
	}
	return (*fn)()
}

// reviewerLaneYourTurnHandOut is the dashboard's count of a turn given on an
// item (the track record's HandOut, the same note the external lane's claim
// takes). Nil counts nothing.
var reviewerLaneYourTurnHandOut atomic.Pointer[func(items []ReviewerLaneYourTurnItem, at time.Time)]

// SetReviewerLaneYourTurnHandOut installs (or, with nil, removes) the callback
// that counts the items a delivered kick handed the in-pod adjudicator.
func SetReviewerLaneYourTurnHandOut(fn func(items []ReviewerLaneYourTurnItem, at time.Time)) {
	if fn == nil {
		reviewerLaneYourTurnHandOut.Store(nil)
		return
	}
	reviewerLaneYourTurnHandOut.Store(&fn)
}

// noteReviewerLaneYourTurnHandOut counts a hand-out, when the dashboard
// installed the callback.
func noteReviewerLaneYourTurnHandOut(items []ReviewerLaneYourTurnItem, at time.Time) {
	if len(items) == 0 {
		return
	}
	if fn := reviewerLaneYourTurnHandOut.Load(); fn != nil {
		(*fn)(items, at)
	}
}

// reviewerLaneYourTurnCapped is the offer capped at the lane's per-kick cap,
// keeping the offer's order (longest asking first).
func reviewerLaneYourTurnCapped(items []ReviewerLaneYourTurnItem) []ReviewerLaneYourTurnItem {
	if len(items) > reviewerMaxPRsPerKick {
		return items[:reviewerMaxPRsPerKick]
	}
	return items
}

// reviewerLaneYourTurnKickItems are the items a kick built now hands the
// in-pod adjudicator: the dashboard's offer, capped per kick. A kick build
// calls this once and passes the slice everywhere the items go — the
// message's ${REVIEWER_YOUR_TURN_LIST}, the hold that withholds them from
// farm workers and the hand-out count — so all three name the same items
// even if the board changes mid-build.
func reviewerLaneYourTurnKickItems() []ReviewerLaneYourTurnItem {
	return reviewerLaneYourTurnCapped(reviewerLaneYourTurn())
}

// reviewerLaneSelfTuningFunc is the dashboard's seam for the self-tuning
// sections the adjudicator's kick carries (hivecommons/hive#28821, #28823):
// the kind advice from the live postures and the past cases checked before
// use, rendered to append after the kick's whole contract. Nil — or "" —
// means the kick carries nothing, which is every hive that has not turned
// hub.adjudicator_self_tuning on: the contract the guardrails test holds is
// byte-identical either way, because the section is appended after it, never
// woven into it.
var reviewerLaneSelfTuningFunc atomic.Pointer[func() string]

// SetReviewerLaneSelfTuning installs (or, with nil, removes) the provider of
// the kick's self-tuning sections. The dashboard installs it beside
// SetReviewerLaneYourTurn, from the stores the owner's self-tuning page
// reads.
func SetReviewerLaneSelfTuning(fn func() string) {
	if fn == nil {
		reviewerLaneSelfTuningFunc.Store(nil)
		return
	}
	reviewerLaneSelfTuningFunc.Store(&fn)
}

// reviewerLaneSelfTuningSection is the section the dashboard handed over, or
// "" when there is none.
func reviewerLaneSelfTuningSection() string {
	fn := reviewerLaneSelfTuningFunc.Load()
	if fn == nil {
		return ""
	}
	return (*fn)()
}

// reviewerLaneYourTurnNone is what the kick's your-turn list says when nothing
// asks, so the section's rules never dangle under an empty list.
const reviewerLaneYourTurnNone = "(none: no item asks a person right now; skip this section and stand down once the escalated list above is worked)"

// formatReviewerYourTurnList renders the items a kick hands the in-pod
// adjudicator: repo, title, why it asks, the hive's facts for it, and the
// revision a recommendation is tied to.
func formatReviewerYourTurnList(items []ReviewerLaneYourTurnItem) string {
	if len(items) == 0 {
		return reviewerLaneYourTurnNone
	}
	var b strings.Builder
	for _, it := range items {
		b.WriteString(fmt.Sprintf("  %s#%d - %s\n", it.Repo, it.Number, it.Title))
		b.WriteString(fmt.Sprintf("    asks: %s\n", it.Ask))
		if it.State != "" {
			b.WriteString(fmt.Sprintf("    the hive's facts: %s\n", it.State))
		}
		if it.URL != "" {
			b.WriteString(fmt.Sprintf("    read: %s\n", it.URL))
		}
		b.WriteString(fmt.Sprintf("    revision to judge: %s\n", it.Revision))
	}
	return b.String()
}

// reviewerLaneYourTurnSection is the your-turn half of the kick: the list the
// template places with ${REVIEWER_YOUR_TURN_LIST}. The rules around it live in
// the template (pkg/policies/defaults/reviewer-lane.md) and in the compiled-in
// fallback, kept byte-identical by the parity test.
func reviewerLaneYourTurnSection(items []ReviewerLaneYourTurnItem) string {
	return formatReviewerYourTurnList(reviewerLaneYourTurnCapped(items))
}
