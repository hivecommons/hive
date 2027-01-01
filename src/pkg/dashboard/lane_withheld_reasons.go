package dashboard

// laneWithheldReason is what the contributor surfaces need to know about one
// reason the role-work issue lane adds on top of the admission ladder's own
// codes.
type laneWithheldReason struct {
	// label is the one-line English of withheldReasonLabels.
	label string
	// tag is the column tag of withheldReasonTags.
	tag string
	// short is the clause withheldShortPhrase returns.
	short string
	// filtered is the task_unavailable.filtered key of withheldFilteredKey.
	filtered string
}

// laneWithheldReasons describes each lane reason once. The label and tag maps,
// the filtered key, the short phrase and the convergence scope all read it.
// The Overview places the same reasons in its own files, so a new lane reason
// is one constant, one entry here and one case there;
// TestLaneWithheldReasonsAreCompleteAndReachEverySurface fails if either is
// missing. None of these is a convergence diagnostic.
var laneWithheldReasons = map[string]laneWithheldReason{
	// Standing labels: exclusions, not claims.
	withheldReasonBlocked: {
		label:    "Blocked by the `blocked` workflow label",
		tag:      "Blocked",
		short:    "blocked",
		filtered: filterExcluded,
	},
	withheldReasonNeedsHuman: {
		label:    "Needs a human decision; no agent can act",
		tag:      "Needs a human",
		short:    "needs a human",
		filtered: filterExcluded,
	},
	withheldReasonMetaTracker: {
		label:    "Standing tracker (`meta-tracker`); its children carry the work",
		tag:      "Meta-tracker",
		short:    "meta-tracker",
		filtered: filterExcluded,
	},
	withheldReasonPartiallyAddressed: {
		label:    "Partly done; a person says what is left, or closes it",
		tag:      "Partially addressed",
		short:    "partially addressed",
		filtered: filterExcluded,
	},
	// Outside the asking role's band: the dispatcher's own filtered key, used
	// here as a row reason too.
	withheldReasonRoleMismatch: {
		label:    "Actionable, but not in this role's lane; another role or stage owns it",
		tag:      "Another role's work",
		short:    "role mismatch",
		filtered: filterRoleMismatch,
	},
	// Released after a push: CI/review own the item, the same reason the
	// dispatcher counts an in-flight refusal under.
	withheldReasonSettledAfterPush: {
		label:    "Released after a push; CI or review owns it until its head moves",
		tag:      "Pushed; owned by CI/review",
		short:    "pushed; owned by CI/review",
		filtered: filterInFlight,
	},
	// Accounting rows: counted by the board, not workable.
	withheldReasonClosedRow: {
		label:    "Counted as actionable but its state is closed",
		tag:      "Closed row",
		short:    "closed row",
		filtered: filterExcluded,
	},
	withheldReasonUnreadableRow: {
		label:    "Counted as actionable but the row could not be read",
		tag:      "Unreadable row",
		short:    "unreadable row",
		filtered: filterExcluded,
	},
	withheldReasonDuplicateRow: {
		label:    "Counted as actionable but enumerated twice",
		tag:      "Duplicate row",
		short:    "duplicate row",
		filtered: filterExcluded,
	},
	// The one verdict gives the issue to nobody or to another worker
	// (decisions.worker_verdict: evaluate, #28659).
	withheldReasonVerdict: {
		label:    "The workflow's verdict does not hand it to a contributor",
		tag:      "Not a contributor's",
		short:    "not a contributor's",
		filtered: filterExcluded,
	},
	withheldReasonUnclassified: {
		label:    "Counted as actionable but no admission gate classified it",
		tag:      "Unclassified",
		short:    "unclassified",
		filtered: filterExcluded,
	},
}

// withLaneReasons adds one field of every lane reason to a vocabulary map, so
// the map's readers see the ladder's codes and the lane's codes together.
func withLaneReasons(vocabulary map[string]string, field func(laneWithheldReason) string) map[string]string {
	for reason, spec := range laneWithheldReasons {
		vocabulary[reason] = field(spec)
	}
	return vocabulary
}
