package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// The park half of the ask policy: rows GitHub still parks on a person even
// though the one rule (pkg/askpolicy) asks nobody (hivecommons/hive#29211).
// While a park holds, no lane moves the item, so a row that keeps its question
// says why it is parked and what the hive would do once the park is lifted.

// stageTrackerStillParked reports an item GitHub still parks on a person: it
// wears a label that parks it, or stands at a decision stage. While that is
// so no lane moves it, whatever the rule says should happen.
func stageTrackerStillParked(it StageTrackerItem) bool {
	if it.Stage == trackerNumberNeedsDecision || it.Stage == trackerNumberIssueDecision {
		return true
	}
	return slices.ContainsFunc(it.Labels, askpolicy.IsParkLabel)
}

// stageTrackerParkIsHandOff reports a park that is only the gate's hand-off to
// the adjudicator: the ruling lifts it, so nobody is asked to.
func stageTrackerParkIsHandOff(it StageTrackerItem) bool {
	handedOff := slices.ContainsFunc(it.Labels, func(label string) bool {
		return strings.EqualFold(strings.TrimSpace(label), askpolicy.LabelAdjudicating)
	})
	return handedOff && !slices.ContainsFunc(it.Labels, func(label string) bool {
		return askpolicy.IsParkLabel(label) && !strings.EqualFold(strings.TrimSpace(label), askpolicy.LabelNeedsHuman)
	})
}

// stageTrackerPersonHeld reports a hold somebody put on the item, as opposed to
// a park label the rule only reads as one: a row that asks under such a label
// has a question, and nobody asked for it to be left alone.
func stageTrackerPersonHeld(it StageTrackerItem) bool {
	return stageTrackerHeldAside(it) || it.Simple != nil && it.Simple.Marker == simpleMarkerHold
}

// stageTrackerPark reports a row the rule asks nobody about though GitHub still
// parks it, and whether the row keeps the question it was parked with. Only a
// finished review keeps one, or an issue at stage/045 or one a worker left an
// open question on: an approval leaves that issue at its earlier stage. A
// worker's note that names its next step keeps none. A pull request in
// progress, or one whose review has not passed, is never such a row: it says
// what the hive does next, and the stage pass sends it on.
func stageTrackerPark(it StageTrackerItem, o askpolicy.Outcome) (parked, asks bool) {
	row := it.Simple
	if !stageTrackerStillParked(it) || stageTrackerParkIsHandOff(it) {
		return false, false
	}
	switch o.State {
	case askpolicy.StateMoving, askpolicy.StateOutsideWait:
	case askpolicy.StateHeld:
		if !row.NeedsDecision || stageTrackerPersonHeld(it) {
			return false, false
		}
	default:
		return false, false
	}
	if it.Kind == "pr" || row.PR != 0 && !row.Own {
		reviewed := row.Stage == simpleStageReview && (row.Fact == simpleFactPassed || row.Fact == simpleFactFixPushed || row.reviewAsks)
		return reviewed, reviewed
	}
	return true, it.Stage == trackerNumberIssueDecision || stageTrackerWorkerQuestion(it)
}

// stageTrackerWorkerQuestion reports a worker's report that is still an open
// question: the worker named no preferred option, so what happens next is a
// person's to say, and a park at an earlier stage than stage/045 keeps the
// question (hivecommons/hive#27251). A note that names its next step
// ("…; recommended: …") is not a choice for a person, and the park it left
// behind is the hive's to clear (hivecommons/hive#26111).
func stageTrackerWorkerQuestion(it StageTrackerItem) bool {
	return it.workerFinding != "" && parkRecommendation(it.workerFinding) == ""
}

// stageTrackerParkedLine says why a row still asks though the rule does not:
// what parks it, and what the hive would do once the park is lifted.
func stageTrackerParkedLine(it StageTrackerItem, o askpolicy.Outcome) string {
	why := strings.TrimSpace(it.Reason)
	if d := it.DecisionNeeded; d != nil && strings.TrimSpace(d.BlockerReason) != "" {
		why = strings.TrimSpace(d.BlockerReason)
	}
	line := "Still parked on GitHub"
	if why != "" {
		line += " (" + why + ")"
	}
	if next := o.Line(); next != "" && o.State != askpolicy.StateHeld {
		line += ". Once the park is lifted: " + next
	}
	return askpolicy.PlainLogins(line)
}
