package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github"
)

// #27736 on the board of 29 December 2026: blocked on #27810, whose pull
// request #27826 nobody touched for over two hours.
func blockedOn27810(work *StageTrackerWork) []StageTrackerItem {
	return []StageTrackerItem{
		{Repo: "hivecommons/hive", Number: 27736, Kind: "issue", Labels: []string{github.BlockedLabel}, Modifiers: []string{modBlocked}, BlockedOn: []string{"hivecommons/hive#27810"},
			DecisionNeeded: &StageTrackerDecision{Question: "x", Options: []StageTrackerDecisionOption{decisionDelegateOption(false, "")}}},
		{Repo: "hivecommons/hive", Number: 27810, Kind: "issue", Stage: 20, Work: work},
	}
}

func TestBlockedRowSaysWhoIsOnItsBlocker(t *testing.T) {
	now := time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { at := now.Add(-d); return &at }
	for _, tc := range []struct {
		name string
		work *StageTrackerWork
		want string
	}{
		{"somebody works on it", &StageTrackerWork{Active: true, Login: "@sam", Since: ago(time.Minute)}, "sam is working on #27810."},
		{"nobody just now", &StageTrackerWork{LastProgressAt: ago(blockerStalledAfter - time.Minute)}, "the last work on it was"},
		{"nobody for longer than the limit", &StageTrackerWork{LastProgressAt: ago(blockerStalledAfter + time.Minute)}, "it is stalled."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestServer()
			s.deps = &Dependencies{Config: testConfigForAskPolicy()}
			resp := StageTrackerResponse{GeneratedAt: now, Items: blockedOn27810(tc.work)}
			s.stageTrackerApplyConsistency(&resp)
			it := resp.Items[0]
			row := it.Simple
			if row.NeedsDecision || row.Marker != simpleMarkerBlocked || !strings.Contains(row.Why, "#27810") || !strings.Contains(row.Why, tc.want) {
				t.Fatalf("row = %+v, want a blocked row that says %q", *row, tc.want)
			}
			// The only possible answer is "it is blocked": not offered.
			if !row.NoDelegate || stageTrackerOffersDelegate(it.DecisionNeeded) {
				t.Fatalf("Let hive decide is still on offer: no_delegate=%v options=%+v", row.NoDelegate, it.DecisionNeeded.Options)
			}
			// Pressed anyway, the answer names the wait and who is on it, in
			// report mode as in enforce.
			for _, mode := range []string{config.OneRuleModeReport, config.OneRuleModeEnforce} {
				s.deps.Config.Decisions.OneRule = &config.OneRuleConfig{Mode: mode}
				s.stageTrackerCacheMu.Lock()
				s.stageTrackerCache.items = resp.Items
				s.stageTrackerCacheMu.Unlock()
				why, refused := s.delegatedDecideRefusal("hivecommons/hive", 27736, "issue")
				if !refused || !strings.Contains(why, "#27810") || !strings.Contains(why, tc.want) {
					t.Fatalf("%s: refused=%v why=%q", mode, refused, why)
				}
			}
		})
	}
}

// A blocked row the hive has to ask about offers the owner's own moves in
// place of a decision the hive cannot make; one whose block may be over keeps
// "Let hive decide".
func TestBlockedAskOffersUnblockNotDelegate(t *testing.T) {
	step := &trackerNextStep{Kind: nextStepBlocked, Why: "Waiting for #5 to be done. It has waited 20 days."}
	open := StageTrackerItem{Kind: "issue", Modifiers: []string{modBlocked}, BlockedOn: []string{"acme/api#5"}, blockedOpenRefs: 1, nextStep: step}
	var row StageTrackerSimple
	stageTrackerApplyNextStep(open, &row)
	if row.Answer != step.Why || len(row.Actions) == 0 || row.Actions[0].Label != "Unblock" {
		t.Fatalf("row = %+v, want the wait and Unblock", row)
	}
	if d := decisionForNextStep(open, row); stageTrackerOffersDelegate(d) {
		t.Fatalf("options = %+v, want no Let hive decide", d.Options)
	}
	merged := StageTrackerItem{Kind: "issue", BlockedOnPR: &StageTrackerBlockedOnPR{Number: 5, State: blockedOnPRStateMerged}, nextStep: step}
	row = StageTrackerSimple{}
	stageTrackerApplyNextStep(merged, &row)
	if row.Answer != "" || !stageTrackerOffersDelegate(decisionForNextStep(merged, row)) {
		t.Fatalf("row = %+v: the hive can lift a block whose pull request merged", row)
	}
}

// "A person confirms" is followed by the thing to confirm, or not written.
func TestHistoryNamesWhatAPersonConfirms(t *testing.T) {
	entry := func(a OperatorAction) StageTrackerActionHistoryEntry {
		a.Action, a.Outcome = operatorActionLetHiveDecide, operatorActionOutcomeApplied
		return actionHistoryEntry(a, delegatedecision.KindIssue, time.Time{})
	}
	blocked := delegatedecision.CannotDecide(nextStepBlocked, "waiting for #27810 to be done")
	if e := entry(OperatorAction{Verdict: string(blocked.Verdict), Rule: blocked.Rule, Detail: blocked.Text}); e.Note != "not decided: waiting for #27810 to be done" {
		t.Errorf("blocked: %+v", e)
	}
	recommend := string(delegatedecision.VerdictRecommendOnly)
	if e := entry(OperatorAction{Verdict: recommend, Rule: "hive-policy", Ask: "approve #7 as written"}); e.Note != "left to a person: approve #7 as written" {
		t.Errorf("recommended: %+v", e)
	}
	if e := entry(OperatorAction{Verdict: recommend, Rule: "hive-policy"}); strings.Contains(e.Note, "confirms") {
		t.Errorf("a record that names nothing: %+v", e)
	}
	// The ledger keeps it when the decision ends.
	s := newTestServer()
	s.operatorActionStore = newOperatorActionStore("")
	if err := s.operatorActions().Record("acme/api", 7, OperatorAction{Action: operatorActionLetHiveDecide, Outcome: operatorActionOutcomePending}); err != nil {
		t.Fatal(err)
	}
	d := delegatedecision.Decision{Verdict: delegatedecision.VerdictRecommendOnly, Rule: "hive-policy", Text: "hive recommends: approve #7 as written, @sam; owner to confirm", KeepsPark: true}
	s.settleOperatorAction("acme/api", 7, &delegatedDecisionJob{Status: delegatedJobStatusDone, Decision: &d})
	if got := s.operatorActions().List("acme/api", 7)[0].Ask; got != "approve #7 as written, sam" {
		t.Errorf("ledger ask = %q", got)
	}
}

// The dialog lists every way to answer, the one the hive recommends named with
// its evidence.
func TestDelegatedPlanListsTheChoices(t *testing.T) {
	s := newTestServer()
	options := delegatedecision.Input{Repo: "acme/api", Number: 7, Kind: delegatedecision.KindIssue, Question: "Which store?",
		Options: []delegatedecision.Option{{Label: "A", Summary: "keep SQLite"}, {Label: "B", Summary: "move to Postgres"}}, RecommendedOption: "B"}
	d := delegatedecision.Run(options)
	plan := &delegatedDecisionPlan{Type: "issue", Rationale: d.Rationale}
	s.delegatedPlanChoose(plan, options, d)
	if plan.Question != "Which store?" || len(plan.Choices) != 2 || plan.Choices[0].Recommended || !plan.Choices[1].Recommended || plan.Choices[1].Evidence == "" || plan.Choices[0].Evidence != "" ||
		!strings.Contains(plan.Choices[1].Text, "move to Postgres") {
		t.Fatalf("plan = %+v (decision %+v)", plan, d)
	}
	// A reviewer's question for the owner on a pull request is the same kind
	// of choice: its options are listed, and nothing goes to the author.
	pr := delegatedecision.Input{Repo: "testorg/testrepo", Kind: delegatedecision.KindPR, Number: 8, HeadSHA: "abc1234", ContributorOnline: true, CIGreen: true, HumanAuthor: true, TrustedAuthor: true, Author: "sam",
		ReviewerRequiresHuman: true, Question: "Which default should ship?\n- **A.** on for everybody\n- **B.** off until asked for"}
	asked := delegatedecision.Run(pr)
	srv := newDelegatedServer(t, &repoItemDecisionMock{})
	owner := srv.delegatedPlanFromInput(context.Background(), pr, nil, func() ([]*gh.IssueComment, error) { return nil, nil },
		func(context.Context, delegatedecision.Input) (delegatedecision.Decision, []string) { return asked, nil }, "pr", false, delegatedDecisionRequest{})
	if asked.Rule != delegatedecision.RuleOwnerQuestion || !owner.Cannot || owner.OwnerAction.Label != "Answer the question" || strings.Contains(owner.Summary, "back to its author") || owner.Question != pr.Question {
		t.Fatalf("plan = %+v (decision %+v)", owner, asked)
	}
	if len(owner.Choices) != 2 || !strings.Contains(owner.Choices[0].Text, "on for everybody") || !strings.Contains(owner.Choices[1].Text, "off until asked for") {
		t.Fatalf("choices = %+v, want the reviewer's two options", owner.Choices)
	}
	// None recommended: none is named, and nothing is invented.
	options.RecommendedOption = ""
	none := &delegatedDecisionPlan{Type: "issue"}
	s.delegatedPlanChoose(none, options, delegatedecision.Run(options))
	for _, c := range none.Choices {
		if c.Recommended || c.Evidence != "" {
			t.Fatalf("choices = %+v, want none recommended", none.Choices)
		}
	}
	// An item with no options of its own: the dialog's own ways to answer.
	plain := &delegatedDecisionPlan{Type: "issue", Rationale: "every task is done", Alternatives: []StageTrackerDecisionOption{decisionOption(decisionActionDirection, "Give direction", true, "")}}
	s.delegatedPlanChoose(plain, delegatedecision.Input{Repo: "acme/api", Number: 8, Kind: delegatedecision.KindIssue, Question: "Close it?"}, delegatedecision.Decision{})
	if len(plain.Choices) != 2 || plain.Choices[0].Text != delegatedChoiceDelegate || !plain.Choices[0].Recommended || plain.Choices[0].Evidence != "every task is done" || plain.Choices[1].Text != "Give direction" {
		t.Fatalf("choices = %+v", plain.Choices)
	}
}

// No ask falls back to a line that says nothing: it states its own question,
// names what parked it, or does not ask.
func TestNoAskIsGeneric(t *testing.T) {
	ask := StageTrackerSimple{NeedsDecision: true, Why: simpleAskUnknown}
	if got := simpleWhySentence(StageTrackerItem{Kind: "pr", DecisionNeeded: &StageTrackerDecision{Question: "Keep the flag, @sam?"}}, ask); got != "Keep the flag, sam?" {
		t.Errorf("own question = %q", got)
	}
	if got := simpleWhySentence(StageTrackerItem{Kind: "pr", Reason: "something-new"}, ask); !strings.Contains(got, "something-new") {
		t.Errorf("named park = %q", got)
	}
	items := []StageTrackerItem{{Kind: "pr", Repo: "acme/api", Number: 1, Simple: &ask}}
	stageTrackerShortWhys(items)
	if s := items[0].Simple; s.NeedsDecision || s.Approve != "" || !s.NoDelegate || s.Fact != simpleFactStuckHive || !strings.HasPrefix(s.Why, "Stuck: ") {
		t.Errorf("a row that cannot say what it asks = %+v, want %s", *s, askpolicy.StateStuck)
	}
}
