package github

import (
	"testing"

	"github.com/hivecommons/hive/pkg/spekmarker"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func spekPlannedRFCBody(t *testing.T) string {
	t.Helper()
	block, err := spekmarker.FormatPlan([]spekmarker.PlanTask{
		{ID: "a", Title: "Task A", Body: "Build A."},
		{ID: "b", Title: "Task B", Body: "Build B."},
	})
	if err != nil {
		t.Fatal(err)
	}
	return spekRFCBody + "\n\n" + block
}

func spekPlanChild(n int, state, task string) subIssueRef {
	body := "unrelated work"
	if task != "" {
		body = "Build.\n\n<!-- spek:publish name=n artifact_id=a target=github task=" + task + " -->"
	}
	return subIssueRef{Number: n, State: state, Body: body}
}

// runSpekPlanSweep runs one stage sweep over Spek RFC #7, whose plan has
// tasks a and b, with the given sub-issues.
func runSpekPlanSweep(t *testing.T, subs []subIssueRef, children IssueChildren) (closed bool, res IssueStageResult) {
	t.Helper()
	resetParentReopenCacheForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	body := spekPlannedRFCBody(t)
	fake.mu.Lock()
	fake.bodies[7] = body
	fake.subIssues[7] = subs
	for _, s := range subs {
		if s.State == "closed" {
			fake.closed[s.Number] = IssueStateReasonCompleted
		}
	}
	fake.mu.Unlock()
	rfc := parentInput(&children, stagelabels.Actionable.Label())
	rfc.Title = "RFC: plan"
	rfc.Body = body
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{rfc})
	res = syncSeeded(t, fake, c, result, store, stageNow())
	fake.mu.Lock()
	defer fake.mu.Unlock()
	_, closed = fake.closed[7]
	return closed, res
}

// A Spek RFC closes only once every planned task has a filed child and every
// child is closed: a closed child for task a alone, or with an unrelated
// closed sub-issue in b's slot, does not close it (hivecommons/hive#23693).
func TestParentAutoClose_SpekRFCWaitsForEveryPlannedTask(t *testing.T) {
	a := spekPlanChild(3, "closed", "a")
	unrelated := spekPlanChild(5, "closed", "")
	if closed, res := runSpekPlanSweep(t, []subIssueRef{a}, IssueChildren{Total: 1, Completed: 1}); closed || res.ParentsClosed != 0 {
		t.Fatalf("only task a filed and closed: closed=%v res=%+v, want the RFC kept open", closed, res)
	}
	if closed, res := runSpekPlanSweep(t, []subIssueRef{a, unrelated}, IssueChildren{Total: 2, Completed: 2}); closed || res.ParentsClosed != 0 {
		t.Fatalf("task a plus an unrelated closed child: closed=%v res=%+v, want the RFC kept open", closed, res)
	}
	if closed, _ := runSpekPlanSweep(t, []subIssueRef{a, unrelated, spekPlanChild(4, "open", "b")}, IssueChildren{Total: 3, Completed: 2}); closed {
		t.Fatal("task b filed but open: the RFC must stay open")
	}
	closed, res := runSpekPlanSweep(t, []subIssueRef{a, unrelated, spekPlanChild(4, "closed", "b")}, IssueChildren{Total: 3, Completed: 3})
	if !closed || res.ParentsClosed != 1 {
		t.Fatalf("every planned task filed and closed: closed=%v res=%+v, want the RFC closed once", closed, res)
	}
}
