package delegatedecision

import "strings"

// The adjudicator's hand-off (hivecommons/hive#28783).
//
// The reviewer lane's HAND-OFF verdict is the one case where the lane
// itself says a pull request cannot move without a person: the change may
// be fine, but the step the verdict names — a job only a maintainer can
// re-run, an advisory that also hits main and belongs in its own pull
// request, a workflow dispatch — is not any worker's to take. "Let hive
// decide" answered such a head with fix-then-merge ("make CI green"),
// sometimes minutes after the adjudicator had explained why no worker can
// make that head green, and the direction lifted needs-human, so the head
// went to a worker that could only park it again.
//
// The delegate now answers the hand-off in the verdict's own terms: the
// named step is shown and left to a person, and the park stays. The one
// exception is the step that is the maintainer's confirmation of the
// adjudicator's own repair or de-escalation (a verdict that kept
// needs-human): once nothing else is owed on the head, the delegate
// carries that confirmation out itself, with the same label transition a
// trusted merger's /hive approve performs — which lifts only the
// needs-human the hive itself applied, so the caller marks the step
// confirmable only for a kept hold the ruling does not name a person's and
// the gather attributes to the hive; a person's hold stays a person's, as
// the verdict's own comment promises. The confirmation is also never
// carried out on an adopted head whose reviewer swarm still requires a
// person, a call the adopted branch keeps out of the delegate's reach, nor
// on a sentinel-alert head, whose label only a person clears. The
// caller sets Input.ReviewerHandoff only while the recorded ruling — or,
// for the in-pod adjudicator's hand-off, the relayed verdict review —
// covers the head, so a new head leaves the hand-off void and the ordinary
// rules apply again.

const (
	// RuleReviewerHandoff: the adjudicator's hand-off stands on this head
	// and names a person's step; the delegate shows the step and keeps the
	// park instead of directing a worker at the head.
	RuleReviewerHandoff = "reviewer-handoff-maintainer"
	// RuleReviewerHandoffConfirmed: the hand-off's step was the
	// maintainer's confirmation of the adjudicator's repair or
	// de-escalation, and nothing else is owed on the head, so the delegate
	// carries the confirmation out and releases the head.
	RuleReviewerHandoffConfirmed = "reviewer-handoff-confirmed"
)

// The adjudicator's verdict labels, mirroring
// scheduler.ReviewerHandoffLabel and escalation.ReviewerPassedLabel
// (neither package is imported here): the transition a trusted merger's
// /hive approve performs on a hand-off, which the confirmed release
// performs too.
const (
	LabelReviewerHandoff = "reviewer-handoff" // mirrors pkg/scheduler
	LabelReviewerPassed  = "reviewer-passed"  // mirrors pkg/escalation
)

// reviewerHandoffStep is the named step, with the words the dashboard's
// your-turn reason uses when the record predates the step being recorded.
func reviewerHandoffStep(in Input) string {
	if step := strings.TrimSpace(in.ReviewerHandoffStep); step != "" {
		return step
	}
	return "the step in its \"Next step for a maintainer\" comment"
}

// decideReviewerHandoff answers a pull request whose adjudicator's
// hand-off still stands on its head. The named step is a person's, so the
// park stays and no worker is sent to the head — unless the step is the
// confirmation of the adjudicator's own repair and the head is green with
// nothing else owed, in which case the delegate releases it with the
// /hive approve label transition.
func decideReviewerHandoff(in Input, ref string) (Decision, bool) {
	if in.Kind != KindPR || !in.ReviewerHandoff {
		return Decision{}, false
	}
	step := reviewerHandoffStep(in)
	if reviewerHandoffConfirmEarned(in) {
		text := "approve " + ref + ": the adjudicator's step for this head was to confirm its own repair, and nothing else is owed on it"
		return Decision{
			Verdict: VerdictApprove, Rule: RuleReviewerHandoffConfirmed, Text: text,
			Rationale: "the hand-off's only step was the maintainer's confirmation of the adjudicator's own repair, the head is green with nothing owed and the hold it lifts is the hive's own, so the delegate carries the confirmation out — the same transition a trusted merger's /hive approve performs — and the merge still waits on every ordinary gate",
			Actions: []Action{
				decisionComment(text),
				{Kind: ActionLabelsAdd, Labels: []string{LabelReviewerPassed}},
				{Kind: ActionLabelsRemove, Labels: []string{LabelReviewerHandoff}},
				{Kind: ActionApproveReview},
			},
		}, true
	}
	return recommendOnly(RuleReviewerHandoff,
		"the adjudicator handed "+ref+" to a maintainer for this head — "+step+" — and that step is not the hive's to take, so no worker is sent to make the head green",
		"do the step the adjudicator named for "+ref+" ("+step+"), then reply /hive approve or remove the reviewer-handoff and needs-human labels"), true
}

// reviewerHandoffConfirmEarned reports whether the delegate may carry the
// hand-off's confirmation out itself: the step is the maintainer's
// confirmation of the adjudicator's own repair, the head is green, and
// nothing else is owed on it. The caller marks the step confirmable only
// for a kept hold the ruling does not name a person's and the gather
// attributed to the hive, so the confirmation never lifts a hold a trusted
// merger's /hive approve would leave standing. An adopted pull request
// whose reviewer swarm still requires a person on the current head never
// earns it, so the confirmation stays with the maintainer the hand-off
// named. A sentinel-alert head never earns it either: the sentinel label
// is cleared only by a person, and the executor defers a confirmation's
// approval on such a head while its label actions would still run —
// voiding the hand-off with no release and no retry — so the step defers
// to the maintainer instead. Because decidePR evaluates a standing
// hand-off before the sentinel, adopted-by-hive and competing-PR rules,
// such a pull request is answered with reviewer-handoff-maintainer rather
// than the wording of RuleAdoptedSecurityFinding, sentinel-untrusted or
// the survivor rule; the park and every merge gate still stand either way.
func reviewerHandoffConfirmEarned(in Input) bool {
	if !in.ReviewerHandoffConfirm || in.SentinelAlert || !in.CIGreen || len(fixList(in)) != 0 {
		return false
	}
	return !(in.AdoptedByHive && in.ReviewerRequiresHuman)
}
