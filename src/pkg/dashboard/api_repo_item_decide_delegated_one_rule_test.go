package dashboard

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// The "Let hive decide" dialog reads the answer the row was drawn from
// (hivecommons/hive#27736): where the one rule does not ask about an item
// there is nothing to decide, and the dialog says what the hive is doing.
func TestDelegatedPlanReadsTheRowsOutcome(t *testing.T) {
	const repo = "acme/api"
	row := func(number int, kind string, state askpolicy.State, line string) StageTrackerItem {
		return StageTrackerItem{Repo: repo, Number: number, Kind: kind,
			Simple: &StageTrackerSimple{Stage: simpleStagePR, Outcome: &StageTrackerOutcome{State: string(state), Line: line}}}
	}
	s := newTestServer()
	s.deps = &Dependencies{Config: testConfigForAskPolicy()}
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache.items = []StageTrackerItem{
		row(1, "pr", askpolicy.StateMoving, "The hive is re-running CI: CI is red"),
		row(2, "pr", askpolicy.StateStuck, "Stuck: CI is red (tried re-ran CI 3 times)"),
		row(3, "pr", askpolicy.StateOutsideWait, "Waiting: waiting for the CI fix: docker (hive)"),
		row(4, "issue", askpolicy.StateOwnerWait, "Waiting for you: set the secret, @sam"),
		row(5, "pr", askpolicy.StateAsks, "An outside contributor wrote this"),
		row(6, "pr", askpolicy.StateParked, "Still parked on GitHub"),
		row(7, "pr", askpolicy.StateHeld, ""),
	}
	s.stageTrackerCacheMu.Unlock()

	for _, tc := range []struct {
		number int
		kind   string
		says   string
	}{
		{1, "pr", "The hive is re-running CI"},
		{2, "pr", "Stuck: CI is red"},
		{3, "pr", "waiting for the CI fix"},
		{4, "issue", "Waiting for you: set the secret, sam"},
	} {
		plan := s.delegatedPlanFromOutcome(repo, tc.number, tc.kind)
		if plan == nil || plan.Would != delegatedWouldNothing || !plan.Cannot || plan.Rule != delegatedRuleOneRule {
			t.Fatalf("#%d: plan = %+v, want nothing to decide", tc.number, plan)
		}
		if !strings.HasPrefix(plan.Summary, delegatedNothingLead) || !strings.Contains(plan.Summary, tc.says) || strings.Contains(plan.Summary, "@") {
			t.Fatalf("#%d: summary = %q", tc.number, plan.Summary)
		}
	}
	// A row that asks, one GitHub still parks, a held one, a row of another
	// kind and an item the board does not list go to the delegate's policy.
	for _, tc := range []struct {
		number int
		kind   string
	}{{5, "pr"}, {6, "pr"}, {7, "pr"}, {1, "issue"}, {99, "pr"}} {
		if plan := s.delegatedPlanFromOutcome(repo, tc.number, tc.kind); plan != nil {
			t.Fatalf("#%d %s: plan = %+v, want the delegate's own policy to run", tc.number, tc.kind, plan)
		}
	}
	// The decide endpoint refuses with the same sentence, and runs for a row
	// that asks.
	if why, refused := s.delegatedDecideRefusal(repo, 1, "pr"); !refused || !strings.Contains(why, "The hive is re-running CI") {
		t.Fatalf("deciding a row the hive is moving: refused=%v why=%q", refused, why)
	}
	if why, refused := s.delegatedDecideRefusal(repo, 5, "pr"); refused || why != "" {
		t.Fatalf("deciding a row that asks: refused=%v why=%q", refused, why)
	}
	// A direct approval is refused only where the hive is moving the item.
	if why, refused := s.approveRefusal(repo, 1, "pr"); !refused || !strings.Contains(why, "The hive is re-running CI") {
		t.Fatalf("approving a row the hive is moving: refused=%v why=%q", refused, why)
	}
	for _, number := range []int{2, 3, 5, 6, 7, 99} {
		if why, refused := s.approveRefusal(repo, number, "pr"); refused {
			t.Fatalf("#%d: an approval was refused: %q", number, why)
		}
	}
	// With the rule off the dialog answers as before.
	upstreamOfTheOneRule(s)
	if plan := s.delegatedPlanFromOutcome(repo, 1, "pr"); plan != nil {
		t.Fatalf("with the rule off: %+v", plan)
	}
}

func TestDialogPlanCarriesNoAtMention(t *testing.T) {
	cached := &delegatedDecisionPlan{
		Summary: "Leave the choice to you: a later comment by @alice recommends option A", Why: "@bob asked", Primary: "Ask @carol",
		Rationale: "asked by @lee", RulePlain: "@dan's rule", Unchecked: "@erin's review was not read", SentinelFinding: "@frank pushed a workflow",
		Consequences: []string{"@gina is told"}, Notes: []string{"@hal answered"},
		Ladder: &delegatedecision.Ladder{Decision: "wait for @ivy", Reason: "@jo requested changes", RuledOut: []string{"merge: @kim objects"}},
		Saw:    []delegatedecision.Fact{{Label: "Author", Value: "@liz"}},
		WhyNot: []delegatedecision.WhyNot{{Option: "Close", Because: "@max still works on it"}},
	}
	out := cached.plain()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "@") {
		t.Fatalf("the dialog's plan carries an at-mention: %s", raw)
	}
	for _, login := range []string{"alice", "bob", "carol", "lee", "dan", "erin", "frank", "gina", "hal", "ivy", "jo", "kim", "liz", "max"} {
		if !strings.Contains(string(raw), login) {
			t.Errorf("the plan lost the name %q: %s", login, raw)
		}
	}
	if cached.Summary == out.Summary || cached.Ladder.Reason == out.Ladder.Reason || cached.Saw[0].Value == out.Saw[0].Value || cached.WhyNot[0].Because == out.WhyNot[0].Because {
		t.Fatal("the cached plan was written to, or the copy was not cleaned")
	}
	if bare := (&delegatedDecisionPlan{}).plain(); bare.Ladder != nil || bare.Saw != nil || bare.Consequences != nil {
		t.Fatalf("an empty plan grew fields: %+v", bare)
	}
}

// The lane a direction went to is named in the dialog and in the hive's
// follow-up without an at-mention, for an agent's and for a person's pull
// request.
func TestDirectionLaneCarriesNoAtMention(t *testing.T) {
	for _, tc := range []struct {
		author string
		labels []string
		want   string
	}{
		{"sam", []string{"author/clanker"}, "sam's clanker"},
		{"@sam", []string{"author/clanker"}, "sam's clanker"},
		{"sam", nil, "sam"},
		{"@sam", nil, "sam"},
	} {
		in := delegatedecision.Input{Kind: delegatedecision.KindPR, Author: tc.author, Labels: tc.labels}
		if lane, reached := delegatedDirectionLane(in); !reached || lane != tc.want {
			t.Errorf("author %q labels %v: lane = %q reached %v, want %q", tc.author, tc.labels, lane, reached, tc.want)
		}
	}
}
