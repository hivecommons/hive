package github

import (
	"context"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// checklistParentBody is a parent listing three children as a task list,
// plus boxes the tick must never touch: a non-child reference, a spec
// requirement and a fenced example.
const checklistParentBody = "## Children\n\n" +
	"- [ ] #3 first slice\n" +
	"- [ ] #4 second slice\n" +
	"- [ ] acme/widgets#5 third slice\n" +
	"- [ ] #9 not a child\n\n" +
	"## Acceptance Criteria\n\n" +
	"- [ ] the RFC lists every child\n\n" +
	"```\n- [ ] #3 example\n```\n"

// hivecommons/hive#23562: a parent with three `- [ ] #N` children, two closed
// as completed, ends up with exactly those two lines ticked and the rest of
// the body unchanged.
func TestTickCompletedChildLines(t *testing.T) {
	completed := map[ChildRef]bool{{Number: 3}: true, {Number: 5}: true}
	got, ticked := tickCompletedChildLines(checklistParentBody, "acme/widgets", completed)
	if len(ticked) != 2 || ticked[0] != (ChildRef{Number: 3}) || ticked[1] != (ChildRef{Number: 5}) {
		t.Fatalf("ticked = %+v, want #3 and #5", ticked)
	}
	want := strings.Replace(checklistParentBody, "- [ ] #3 first", "- [x] #3 first", 1)
	want = strings.Replace(want, "- [ ] acme/widgets#5", "- [x] acme/widgets#5", 1)
	want = strings.TrimRight(want, "\n") + "\n\n" + checklistTickedPrefix + " #3 #5 -->"
	if got != want {
		t.Fatalf("body =\n%s\nwant\n%s", got, want)
	}
	// Idempotent: a second pass ticks nothing and leaves the body as is.
	again, ticked := tickCompletedChildLines(got, "acme/widgets", completed)
	if again != got || len(ticked) != 0 {
		t.Fatalf("second pass changed the body (ticked %+v):\n%s", ticked, again)
	}
}

// A child the hive already ticked and a person unticked stays unticked; the
// marker keeps every child it ever recorded.
func TestTickCompletedChildLines_KeepsManualUntick(t *testing.T) {
	body := "- [ ] #3 first\n- [ ] #4 second\n\n" + checklistTickedPrefix + " #3 -->"
	got, ticked := tickCompletedChildLines(body, "acme/widgets", map[ChildRef]bool{{Number: 3}: true, {Number: 4}: true})
	if len(ticked) != 1 || ticked[0] != (ChildRef{Number: 4}) {
		t.Fatalf("ticked = %+v, want only #4", ticked)
	}
	want := "- [ ] #3 first\n- [x] #4 second\n\n" + checklistTickedPrefix + " #3 #4 -->"
	if got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}
}

// runChecklistSweep sweeps parent #7 whose native sub-issues are #3
// (completed), #4 (not planned) and #5 (open).
func runChecklistSweep(t *testing.T, fake *issueStageServer, body string) IssueStageResult {
	t.Helper()
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	parent := parentInput(&IssueChildren{Total: 3, Completed: 2}, stagelabels.Actionable.Label())
	parent.Body = body
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{parent})
	return syncSeeded(t, fake, c, result, store, stageNow())
}

func newChecklistParentServer(t *testing.T, body string) *issueStageServer {
	t.Helper()
	fake := newIssueStageServer(t)
	fake.mu.Lock()
	fake.bodies[7] = body
	fake.subIssues[7] = []subIssueRef{
		{Number: 3, State: "closed", StateReason: IssueStateReasonCompleted},
		{Number: 4, State: "closed", StateReason: "not_planned"},
		{Number: 5, State: "open"},
	}
	fake.mu.Unlock()
	return fake
}

// The stage sweep ticks the completed child's box only: the not-planned and
// open children stay unticked, the parent stays open, and a later sweep
// edits nothing.
func TestSyncIssueStageLabels_TicksCompletedChildBoxes(t *testing.T) {
	resetParentReopenCacheForTest(t)
	body := "- [ ] #3 first\n- [ ] #4 second\n- [ ] #5 third\n- [ ] #9 other"
	fake := newChecklistParentServer(t, body)
	res := runChecklistSweep(t, fake, body)
	fake.mu.Lock()
	got, edits, closed := fake.bodies[7], fake.bodyEdits, fake.closed[7]
	fake.mu.Unlock()
	want := "- [x] #3 first\n- [ ] #4 second\n- [ ] #5 third\n- [ ] #9 other\n\n" + checklistTickedPrefix + " #3 -->"
	if got != want || edits != 1 {
		t.Fatalf("body edits = %d, body = %q, want one edit to %q", edits, got, want)
	}
	if closed != "" || res.ParentsClosed != 0 || res.ParentsAwaitingChildren != 1 {
		t.Fatalf("parent with an open child must stay open: closed=%q res=%+v", closed, res)
	}

	runChecklistSweep(t, fake, got)
	fake.mu.Lock()
	edits = fake.bodyEdits
	fake.mu.Unlock()
	if edits != 1 {
		t.Fatalf("a second sweep edited the body again (edits=%d)", edits)
	}
}

// A box a person unticked after the hive ticked it is not ticked again.
func TestSyncIssueStageLabels_ChecklistKeepsManualUntick(t *testing.T) {
	resetParentReopenCacheForTest(t)
	body := "- [ ] #3 first\n- [ ] #5 third\n\n" + checklistTickedPrefix + " #3 -->"
	fake := newChecklistParentServer(t, body)
	runChecklistSweep(t, fake, body)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.bodyEdits != 0 || fake.bodies[7] != body {
		t.Fatalf("manually unticked box was re-ticked: edits=%d body=%q", fake.bodyEdits, fake.bodies[7])
	}
}

// The task-list sweep must not close a fully ticked parent that still has an
// open sub-issue; with every sub-issue closed it closes as before.
func TestSweepTaskListIssue_OpenSubIssuesDoNotClose(t *testing.T) {
	org, repo := "hivecommons", "hive"
	fixtures := []taskListSweepFixture{
		{Number: 801, Body: "- [x] #3\n- [x] #4\n" + hiveTrailer, AuthorLogin: "hive-app[bot]", SubIssues: &IssueChildren{Total: 3, Completed: 2}},
		{Number: 802, Body: "- [x] #5\n- [x] #6\n" + hiveTrailer, AuthorLogin: "hive-app[bot]", SubIssues: &IssueChildren{Total: 2, Completed: 2}},
	}
	merged := []taskListMergedPR{
		{Number: 901, Title: "landed", Body: "Refs #801"},
		{Number: 902, Title: "landed", Body: "Refs #802"},
	}
	server, obs := taskListSweepServer(t, org, repo, fixtures, merged)
	defer server.Close()
	c := newTestClient(t, server, org, []string{repo})
	c.SetAppBotLogin("hive-app[bot]")
	if _, err := c.SweepCompletedTaskListIssues(context.Background(), TaskListSweepOptions{}); err != nil {
		t.Fatalf("SweepCompletedTaskListIssues: %v", err)
	}
	obs.mu.Lock()
	defer obs.mu.Unlock()
	if len(obs.closed) != 1 || obs.closed[0] != 802 {
		t.Fatalf("closed = %v, want only #802", obs.closed)
	}
}
