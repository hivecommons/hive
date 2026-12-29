package dashboard

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// "I will do it" is recorded (review of hivecommons/hive#27826): press it,
// build the row again, and it asks nothing and says who it waits for.
func TestOwnerWillDoIsRecordedAndEndsTheAsk(t *testing.T) {
	const line = "Waiting for you: you said you will do this"
	for _, mode := range []string{config.OneRuleModeOff, config.OneRuleModeReport, config.OneRuleModeEnforce} {
		t.Run(mode, func(t *testing.T) {
			m := &repoItemDecisionMock{issueLabels: []string{"needs-human"}}
			s := newRepoItemDecisionServer(t, m)
			s.operatorActionStore = newOperatorActionStore(filepath.Join(t.TempDir(), "a.json"))
			s.deps.Config.Decisions.OneRule = &config.OneRuleConfig{Mode: mode}
			build := func() StageTrackerItem {
				now := time.Now()
				items := []StageTrackerItem{{Repo: "testorg/testrepo", Number: 7, Kind: "issue", Labels: []string{"needs-human"}, NeedsHuman: true,
					Stage: trackerNumberIssueDecision, DecisionNeeded: &StageTrackerDecision{Question: "Rotate the deploy token?",
						Options: []StageTrackerDecisionOption{decisionDelegateOption(false, ""), decisionOption(decisionActionApprove, "Approve", true, "")}}}}
				s.applyOperatorActions(items, now)
				resp := StageTrackerResponse{GeneratedAt: now, Items: items}
				s.stageTrackerApplyConsistency(&resp)
				return resp.Items[0]
			}
			if before := build(); !before.Simple.NeedsDecision {
				t.Fatalf("the fixture must ask first: %+v", *before.Simple)
			}
			w := postRepoItemDecision(t, s, 7, "writer", `{"decision":"owner-will-do","type":"issue","chosen":"I will do it"}`)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"recorded"`) {
				t.Fatalf("press: %d %s", w.Code, w.Body.String())
			}
			if len(m.comments) != 1 || !strings.HasPrefix(m.comments[0], "writer will do this step") || len(m.added)+len(m.removed) != 0 {
				t.Fatalf("comments %q added %v removed %v", m.comments, m.added, m.removed)
			}
			row := build().Simple
			if row.NeedsDecision || row.Marker != "" || row.Approve != "" || row.Answer != "" || len(row.Actions) != 0 || !row.NoDelegate {
				t.Fatalf("row still asks: %+v", *row)
			}
			if row.Outcome == nil || row.Outcome.State != "waiting-for-you" || row.Outcome.Line != line {
				t.Fatalf("outcome = %+v, want %q", row.Outcome, line)
			}
		})
	}
}

// Anything newer ends it: another decision, a new head, a new stage.
func TestOwnerWillDoEnds(t *testing.T) {
	at := time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC)
	later := at.Add(time.Hour)
	will := OperatorAction{Action: operatorActionOwnerWillDo, At: at, Outcome: operatorActionOutcomeApplied, HeadSHA: "aaa"}
	issue, pr := StageTrackerItem{Kind: "issue"}, StageTrackerItem{Kind: "pr", Head: "aaa"}
	moved := issue
	moved.StageSince = &later
	pushed := pr
	pushed.Head = "bbb"
	for _, tc := range []struct {
		name    string
		item    StageTrackerItem
		actions []OperatorAction
		want    bool
	}{
		{"just pressed", issue, []OperatorAction{will}, true},
		{"on a pull request", pr, []OperatorAction{will}, true},
		{"watched since", issue, []OperatorAction{will, {Action: operatorActionWatch, At: later, Outcome: operatorActionOutcomeApplied}}, true},
		{"a failed press since", issue, []OperatorAction{will, {Action: operatorActionApprove, At: later, Outcome: operatorActionOutcomeFailed}}, true},
		{"another decision", issue, []OperatorAction{will, {Action: operatorActionApprove, At: later, Outcome: operatorActionOutcomeApplied}}, false},
		{"a new head", pushed, []OperatorAction{will}, false},
		{"a new stage", moved, []OperatorAction{will}, false},
		{"never pressed", issue, nil, false},
	} {
		if got := stageTrackerOwnerWillDo(tc.item, tc.actions); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
