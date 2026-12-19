package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The 085 question for a fork PR the adoption engine declined to re-home
// used to read "The hive took this PR over but could not move it (fork
// rehome refused)" — a person's decision, even when the hive could now move
// the head itself. Where every guard the engine re-reads holds, the row
// says the hive is taking the work over; where a guard the row can see
// holds, it keeps the human route and the exact reason.
func TestForkRehomeRefusedDecisionSaysHiveTakesItOver(t *testing.T) {
	reason := stagelabels.LaneReasonAdoptionStalledPrefix + stagelabels.AdoptBlockedForkRehomeRefused
	base := StageTrackerItem{
		Repo: "acme/widget", Number: 7, Kind: "pr", Stage: stagelabels.NeedsDecision.Number(),
		Reason: reason, FromFork: true, MaintainerCanModify: true,
	}
	for _, tc := range []struct {
		name    string
		mutate  func(*StageTrackerItem)
		hiveCan bool
		keep    string
	}{
		{name: "editable fork, clean diff, no sentinel", hiveCan: true},
		{name: "workflow-path head", hiveCan: false, keep: "edits .github/workflows/", mutate: func(it *StageTrackerItem) { it.WorkflowPath = true }},
		{name: "live sentinel alert", hiveCan: false, mutate: func(it *StageTrackerItem) { it.SentinelAlert = true }},
		{name: "fork without maintainer edits", hiveCan: false, keep: "does not allow maintainer edits", mutate: func(it *StageTrackerItem) { it.MaintainerCanModify = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := base
			if tc.mutate != nil {
				tc.mutate(&it)
			}
			d := decisionForPR(it, nil, "", false)
			if d == nil {
				t.Fatal("no decision")
			}
			supersedes := strings.Contains(d.Question, "taking the work over")
			if supersedes != tc.hiveCan {
				t.Fatalf("question = %q, want hiveCan=%v", d.Question, tc.hiveCan)
			}
			if tc.hiveCan {
				return
			}
			if tc.keep != "" && !strings.Contains(d.Blocker, tc.keep) {
				t.Fatalf("human route lost its reason: question=%q blocker=%q, want %q", d.Question, d.Blocker, tc.keep)
			}
			if d.Question == "" {
				t.Fatal("the human route must still ask a question")
			}
		})
	}
}
