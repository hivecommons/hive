package dashboard

import (
	"strconv"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// healthCountBoard has a row of every kind the health line can meet: each
// question, a step only a person can take, a park on GitHub with and without a
// question, a blocker, a moving, a stuck, a held, a checking and a finished
// row, a question on a pull request under an issue that asks nothing, and two
// issues that share one pull request's question.
func healthCountBoard() *StageTrackerResponse {
	n := 0
	row := func(kind string, state askpolicy.State, asks bool, edit func(*StageTrackerItem)) StageTrackerItem {
		n++
		it := StageTrackerItem{Kind: kind, Repo: "acme/api", Number: n,
			Simple: &StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: asks, Outcome: &StageTrackerOutcome{State: string(state)}}}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	ask := func(kind askpolicy.AskKind) func(*StageTrackerItem) {
		return func(it *StageTrackerItem) { it.Simple.Outcome.Ask = string(kind) }
	}
	items := []StageTrackerItem{}
	for _, k := range askpolicy.AskKinds {
		items = append(items, row("pr", askpolicy.StateAsks, true, ask(k)))
	}
	items = append(items,
		row("issue", askpolicy.StateOwnerWait, false, func(it *StageTrackerItem) { it.Simple.Outcome.ownerWait = askpolicy.WaitOwnerOnlyStep }),
		row("issue", askpolicy.StateParked, true, nil),
		row("issue", askpolicy.StateParked, false, nil),
		row("issue", askpolicy.StateParked, false, nil),
		row("issue", askpolicy.StateOutsideWait, false, nil),
		row("pr", askpolicy.StateMoving, false, nil),
		row("pr", askpolicy.StateStuck, false, nil),
		row("pr", askpolicy.StateHeld, false, nil),
		row("pr", askpolicy.StateDone, false, nil),
		row("pr", askpolicy.StateMoving, false, func(it *StageTrackerItem) { it.Simple.Outcome, it.Simple.Checking = nil, true }),
	)
	issue := row("issue", askpolicy.StateMoving, false, func(it *StageTrackerItem) { it.Simple.Own = true })
	items = append(items, issue, row("pr", askpolicy.StateAsks, true, func(it *StageTrackerItem) {
		ask(askpolicy.AskPRSecurity)(it)
		it.NestedUnder = issue.Number
	}))
	first, second := row("issue", askpolicy.StateAsks, true, ask(askpolicy.AskPRSecurity)), row("issue", askpolicy.StateAsks, true, ask(askpolicy.AskPRSecurity))
	shared := row("pr", askpolicy.StateAsks, true, func(it *StageTrackerItem) {
		ask(askpolicy.AskPRSecurity)(it)
		it.NestedUnder = first.Number
	})
	first.Simple.PR, second.Simple.PR = shared.Number, shared.Number
	return &StageTrackerResponse{Health: &askpolicy.Health{}, Items: append(items, first, second, shared)}
}

// TestHealthLineYourTurnIsTheButtonsCount: the health line, the Flow card and
// the "Your turn" list have one number, and every row is in one count
// (hivecommons/hive#28903).
func TestHealthLineYourTurnIsTheButtonsCount(t *testing.T) {
	resp := healthCountBoard()
	stageTrackerAlignWaiting(resp)
	stageTrackerCountHealth(resp, true)
	h := resp.Health
	want := len(askpolicy.AskKinds) + 3 // the parked question, the nested one and the shared one
	if h.YourTurn != want || resp.YourTurn.Count != want || flowStages(resp).Person != want {
		t.Fatalf("health line %d, Your turn list %d, Flow card %d; want %d on all", h.YourTurn, resp.YourTurn.Count, flowStages(resp).Person, want)
	}
	if line := "Moving 2 · Your turn " + strconv.Itoa(want) + " · Waiting on something else 4 · Stuck 1"; h.Line != line {
		t.Errorf("line = %q\nwant   %q", h.Line, line)
	}
	sum := h.Parked
	for _, n := range h.Decisions {
		sum += n
	}
	if sum != h.YourTurn || h.Parked != 1 || h.ParkedOutside != 2 || h.OwnerWaits[askpolicy.WaitOwnerOnlyStep] != 1 || h.Checking != 1 || h.Held != 1 {
		t.Errorf("breakdown = %+v", h)
	}
	groups, rows := map[askpolicy.Group]int{}, stageTrackerRowIndices(resp.Items)
	for _, i := range rows {
		groups[resp.Items[i].HealthGroup]++
	}
	// The two issues that share a pull request are two rows with one question.
	if groups[askpolicy.GroupYourTurn] != want+1 || groups[askpolicy.GroupMoving] != h.Moving || groups[askpolicy.GroupWaitingOutside] != h.WaitingOutside ||
		groups[askpolicy.GroupStuck] != h.Stuck || groups[askpolicy.GroupHeld] != h.Held || groups[askpolicy.GroupNone] != 1 {
		t.Errorf("rows by group = %v, health = %+v: only the finished row is in no count", groups, h)
	}
}

// TestHealthLineLeavesUnreadRowsOut: while the board shows what the hive had
// before a restart, rows still to be read are not said to move.
func TestHealthLineLeavesUnreadRowsOut(t *testing.T) {
	resp := healthCountBoard()
	stageTrackerAlignWaiting(resp)
	stageTrackerCountHealth(resp, false)
	if resp.Health.Moving != 1 || resp.Health.Checking != 0 {
		t.Fatalf("health = %+v", resp.Health)
	}
}

// TestFoldedReviewNoteCountsOnItsPullRequestsRow: a question on something
// folded into another row puts that row under Your turn.
func TestFoldedReviewNoteCountsOnItsPullRequestsRow(t *testing.T) {
	note := StageTrackerItem{Kind: "issue", Repo: "acme/api", Number: 9, ReviewNoteOf: 4, WaitingOnYou: true}
	pr := StageTrackerItem{Kind: "pr", Repo: "acme/api", Number: 4}
	if got := stageTrackerYourTurnRows([]StageTrackerItem{pr, note}); len(got) != 1 || !got[0] {
		t.Fatalf("rows = %v, want the pull request's", got)
	}
	later := note
	later.Number, note.WaitingOnYou = 10, false
	if got := stageTrackerYourTurnRows([]StageTrackerItem{note, later}); len(got) != 1 || !got[0] {
		t.Fatalf("rows = %v, want the first note's", got)
	}
}
