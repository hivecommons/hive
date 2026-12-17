package dashboard

import (
	"testing"
	"time"
)

// The verbs a row offers depend on its state, not on a fixed list.
// A row reading "CI 73/77 · 4 failing" still
// offered "Approve as-is" and a vague "Let hive decide". These pin the
// server side of the matrix — the state field and the narrowed decision
// options — that the SPA's gate/menu (stage_tracker_state_verbs.test.js)
// and the widget's letters (activity_detail_letters.test.js) run on.

func ciStatePR(head, state string) StageTrackerItem {
	return StageTrackerItem{
		Repo: "acme/api", Number: 73, Kind: "pr", Stage: 85, Head: head,
		Modifiers: []string{modNeedsDecision}, NeedsHuman: true, AuthorKind: authorKindClanker,
		CIActivity: &StageTrackerActivity{Head: head, State: state, ChecksPassed: 73, ChecksTotal: 77},
	}
}

func optionActions(opts []StageTrackerDecisionOption) []string {
	out := make([]string, 0, len(opts))
	for _, o := range opts {
		out = append(out, o.Action)
	}
	return out
}

func hasAction(opts []StageTrackerDecisionOption, action string) bool {
	for _, o := range opts {
		if o.Action == action {
			return true
		}
	}
	return false
}

func TestStageTrackerCIGateState(t *testing.T) {
	cases := []struct {
		state string
		want  string
	}{
		{"passing", gateCIGreen},
		{"failing", gateCIRed},
		{"missing", gateCIInconclusive},
		{"unknown", gateCIInconclusive},
		{"running", gateCIRunning},
		{"queued", gateCIRunning},
		{"", ""},
	}
	for _, tc := range cases {
		if got := stageTrackerHumanGateCIState(ciStatePR("abc1234", tc.state)); got != tc.want {
			t.Fatalf("state %q: got %q, want %q", tc.state, got, tc.want)
		}
	}
	// No CI evidence at all is not a failure.
	if got := stageTrackerHumanGateCIState(StageTrackerItem{Kind: "pr", Stage: 85}); got != "" {
		t.Fatalf("no ci_activity: got %q", got)
	}
	// A stale head's CI says nothing about this head.
	stale := ciStatePR("abc1234", "failing")
	stale.CIActivity.Head = "older00"
	if got := stageTrackerHumanGateCIState(stale); got != "" {
		t.Fatalf("stale head: got %q", got)
	}
	// An issue row reads the CI of the one parked nested PR it decides.
	issue := StageTrackerItem{Repo: "acme/api", Number: 9, Kind: "issue", Stage: 45,
		LinkedPRs: []StageTrackerLinkedPR{{Number: 73, Stage: 85, Modifiers: []string{modNeedsDecision}, CIActivity: &StageTrackerActivity{State: "failing"}}}}
	if got := stageTrackerHumanGateCIState(issue); got != gateCIRed {
		t.Fatalf("issue row: got %q", got)
	}
}

func TestStageTrackerCIGateBlocksVerbs(t *testing.T) {
	red := ciStatePR("abc1234", "failing")
	for _, verb := range []string{decisionActionApprove, decisionActionMergeNow, decisionActionQueueMerge} {
		if !stageTrackerCIGateBlocksVerb(red, verb) {
			t.Fatalf("%s should be blocked on a red head", verb)
		}
	}
	for _, verb := range []string{decisionActionDelegate, decisionActionDirection, decisionActionRelease} {
		if stageTrackerCIGateBlocksVerb(red, verb) {
			t.Fatalf("%s must stay on a red head", verb)
		}
	}
	green := ciStatePR("abc1234", "passing")
	if stageTrackerCIGateBlocksVerb(green, decisionActionApprove) {
		t.Fatal("a green head keeps Approve")
	}
}

func TestStageTrackerHumanGateCIField(t *testing.T) {
	now := time.Now()
	red := ciStatePR("abc1234", "failing")
	g := stageTrackerHumanGateFor(red, now)
	if g == nil || g.CI != gateCIRed {
		t.Fatalf("human_gate.ci = %+v, want red", g)
	}
	if hasAction(actionsOfGate(g), decisionActionApprove) {
		t.Fatalf("a red head must not offer approve: %v", g.Actions)
	}
	if !hasAction(actionsOfGate(g), decisionActionDelegate) {
		t.Fatalf("the nudge verb stays: %v", g.Actions)
	}

	green := ciStatePR("abc1234", "passing")
	gg := stageTrackerHumanGateFor(green, now)
	if gg == nil || gg.CI != gateCIGreen || !hasAction(actionsOfGate(gg), decisionActionApprove) {
		t.Fatalf("a green decision row keeps approve: %+v", gg)
	}
}

// actionsOfGate adapts the server gate's action ids to the option helpers.
func actionsOfGate(g *StageTrackerHumanGate) []StageTrackerDecisionOption {
	out := make([]StageTrackerDecisionOption, 0, len(g.Actions))
	for _, a := range g.Actions {
		out = append(out, StageTrackerDecisionOption{Action: a})
	}
	return out
}

func TestStageTrackerDecisionOptionsCIGate(t *testing.T) {
	now := time.Now()

	// 085 decision, CI red: no approve, no merge. Needs-human rows always
	// offer "Let hive decide" (invariant: hivecommons/hive#24311, #24406,
	// #24389). The blocker explains the CI state; the delegate is not the
	// author nudge.
	red := stageTrackerDecisionNeededAt(ciStatePR("abc1234", "failing"), nil, "", now)
	if red == nil {
		t.Fatal("no decision on the parked red row")
	}
	for _, action := range []string{decisionActionApprove, decisionActionMergeNow, decisionActionQueueMerge} {
		if hasAction(red.Options, action) {
			t.Fatalf("red head offered %s: %v", action, optionActions(red.Options))
		}
	}
	delegate := decisionOptionByAction(t, red, decisionActionDelegate)
	if delegate.Label != decisionDelegateLabel {
		t.Fatalf("delegate label = %q, want %q", delegate.Label, decisionDelegateLabel)
	}
	if !containsText(red.Blocker, "failing") && !containsText(red.Blocker, "red") {
		t.Fatalf("the reason line must name the failing CI, blocker = %q", red.Blocker)
	}

	// 085 decision, CI green: the present set stands.
	green := stageTrackerDecisionNeededAt(ciStatePR("abc1234", "passing"), nil, "", now)
	if !hasAction(green.Options, decisionActionApprove) {
		t.Fatalf("green head lost approve: %v", optionActions(green.Options))
	}
	if got := decisionOptionByAction(t, green, decisionActionDelegate).Label; got != "Let hive decide" {
		t.Fatalf("green delegate label = %q", got)
	}

	// 090 human merge, CI red: neither merge is offered. Needs-human rows
	// always offer "Let hive decide".
	merge := ciStatePR("abc1234", "failing")
	merge.Stage = 90
	merge.Modifiers = nil
	merge.ManualMerge = true
	merge.Reason = "untrusted-author"
	d := stageTrackerDecisionNeededAt(merge, nil, "", now)
	if d == nil {
		t.Fatal("no decision on the 090 row")
	}
	for _, action := range []string{decisionActionQueueMerge, decisionActionMergeNow, decisionActionApprove} {
		if hasAction(d.Options, action) {
			t.Fatalf("red 090 offered %s: %v", action, optionActions(d.Options))
		}
	}
	if got := decisionOptionByAction(t, d, decisionActionDelegate).Label; got != decisionDelegateLabel {
		t.Fatalf("090 delegate label = %q", got)
	}
	if !containsText(d.Blocker, "failing") && !containsText(d.Blocker, "red") {
		t.Fatalf("the reason line must name the failing CI, blocker = %q", d.Blocker)
	}

	// 090, CI green: both merges stay, lead intact.
	merge.CIActivity.State = "passing"
	dg := stageTrackerDecisionNeededAt(merge, nil, "", now)
	if !hasAction(dg.Options, decisionActionQueueMerge) || !hasAction(dg.Options, decisionActionMergeNow) {
		t.Fatalf("green 090 lost a merge: %v", optionActions(dg.Options))
	}

	// CI running is not a CI failure: the options are not narrowed here (the
	// mid-flight rule disables them with its own reason).
	running := ciStatePR("abc1234", "running")
	dr := stageTrackerDecisionNeededAt(running, nil, "", now)
	if !hasAction(dr.Options, decisionActionApprove) {
		t.Fatalf("running head lost approve: %v", optionActions(dr.Options))
	}
}

// The widget row carries the same CI state, so its letters can apply the
// matrix without re-deriving it from a payload it does not receive: on a
// PR row it is the lead's head state.
func TestWidgetActivityDetailCIField(t *testing.T) {
	now := time.Now()
	pr := StageTrackerItem{Repo: "acme/api", Number: 73, Kind: "pr", Stage: 85, Head: "abc1234",
		Modifiers: []string{modNeedsDecision}, NeedsHuman: true,
		CIActivity: &StageTrackerActivity{Head: "abc1234", State: "failing"}}
	items := widgetActivityDetailRows(&StageTrackerResponse{Items: []StageTrackerItem{pr}}, now)
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	if items[0].CI != gateCIRed {
		t.Fatalf("widget ci = %q, want %q", items[0].CI, gateCIRed)
	}
	pr.CIActivity.State = "passing"
	if got := widgetActivityDetailRows(&StageTrackerResponse{Items: []StageTrackerItem{pr}}, now)[0].CI; got != gateCIGreen {
		t.Fatalf("green widget ci = %q", got)
	}
	// No CI evidence: the field is omitted rather than guessed.
	pr.CIActivity = nil
	if got := widgetActivityDetailRows(&StageTrackerResponse{Items: []StageTrackerItem{pr}}, now)[0].CI; got != "" {
		t.Fatalf("unknown widget ci = %q", got)
	}
}
