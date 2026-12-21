package dashboard

// laneWithheldReason is everything the surfaces need to know about one reason
// the role-work issue lane adds on top of the admission ladder's own codes.
type laneWithheldReason struct {
	// label is the one-line English of withheldReasonLabels.
	label string
	// tag is the column tag of withheldReasonTags.
	tag string
	// short is the clause withheldShortPhrase returns.
	short string
	// filtered is the task_unavailable.filtered key of withheldFilteredKey.
	filtered string
	// band and card are the Overview card's band key and its sentence.
	band string
	card string
}

// laneWithheldReasons is the single place a lane reason is described. The
// label and tag maps, the filtered key, the short phrase, the convergence
// scope and the Overview card band all read it, so a new lane reason is one
// constant and one entry here. None of these is a convergence diagnostic.
var laneWithheldReasons = map[string]laneWithheldReason{
	// Standing labels: exclusions, not claims.
	withheldReasonBlocked: {
		label:    "Blocked by the `blocked` workflow label",
		tag:      "Blocked",
		short:    "blocked",
		filtered: filterExcluded,
		band:     cardBandWaitingOnItem,
		card:     "The `blocked` workflow label keeps it off the queue until the blocker clears.",
	},
	withheldReasonNeedsHuman: {
		label:    "Needs a human decision; no agent can act",
		tag:      "Needs a human",
		short:    "needs a human",
		filtered: filterExcluded,
		band:     cardBandReview,
		card:     "It waits on a person (`needs-human`).",
	},
	withheldReasonMetaTracker: {
		label:    "Standing tracker (`meta-tracker`); its children carry the work",
		tag:      "Meta-tracker",
		short:    "meta-tracker",
		filtered: filterExcluded,
		band:     cardBandNotWork,
		card:     "A standing meta-tracker; its child issues carry the work.",
	},
	withheldReasonPartiallyAddressed: {
		label:    "Marked partially-addressed; the remainder is a person's decision",
		tag:      "Partially addressed",
		short:    "partially addressed",
		filtered: filterExcluded,
		band:     cardBandDecide,
		card:     "It is marked partially-addressed; a person decides what remains.",
	},
	// Released after a push: CI/review own the item, the same reason the
	// dispatcher counts an in-flight refusal under.
	withheldReasonSettledAfterPush: {
		label:    "Released after a push; CI or review owns it until its head moves",
		tag:      "Pushed; owned by CI/review",
		short:    "pushed; owned by CI/review",
		filtered: filterInFlight,
		band:     cardBandWorking,
		card:     "It was released after a push; CI or review owns it until its head moves.",
	},
	// Accounting rows: counted by the board, not workable.
	withheldReasonClosedRow: {
		label:    "Counted as actionable but its state is closed",
		tag:      "Closed row",
		short:    "closed row",
		filtered: filterExcluded,
		band:     cardBandNotWork,
		card:     laneAccountingCardReason,
	},
	withheldReasonUnreadableRow: {
		label:    "Counted as actionable but the row could not be read",
		tag:      "Unreadable row",
		short:    "unreadable row",
		filtered: filterExcluded,
		band:     cardBandNotWork,
		card:     laneAccountingCardReason,
	},
	withheldReasonDuplicateRow: {
		label:    "Counted as actionable but enumerated twice",
		tag:      "Duplicate row",
		short:    "duplicate row",
		filtered: filterExcluded,
		band:     cardBandNotWork,
		card:     laneAccountingCardReason,
	},
	withheldReasonUnclassified: {
		label:    "Counted as actionable but no admission gate classified it",
		tag:      "Unclassified",
		short:    "unclassified",
		filtered: filterExcluded,
		band:     cardBandNotWork,
		card:     laneAccountingCardReason,
	},
}

const laneAccountingCardReason = "The board counted it, but it is not a workable row."

// withLaneReasons adds one field of every lane reason to a vocabulary map, so
// the map's readers see the ladder's codes and the lane's codes together.
func withLaneReasons(vocabulary map[string]string, field func(laneWithheldReason) string) map[string]string {
	for reason, spec := range laneWithheldReasons {
		vocabulary[reason] = field(spec)
	}
	return vocabulary
}
