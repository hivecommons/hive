package github

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// runConsolidatedWorkDetailSweep runs the stage sweep for a decomposed root
// the enumeration carried only as a WorkDetailsByRepo row (no actionable
// row, so no body), with both children closed as completed.
func runConsolidatedWorkDetailSweep(t *testing.T, body string) (closed bool, res IssueStageResult) {
	t.Helper()
	resetParentReopenCacheForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	fake.mu.Lock()
	fake.bodies[7] = body
	for _, n := range []int{3, 4} {
		fake.subIssues[7] = append(fake.subIssues[7], subIssueRef{Number: n, State: "closed"})
		fake.closed[n] = IssueStateReasonCompleted
	}
	fake.mu.Unlock()
	root := parentInput(&IssueChildren{Total: 2, Completed: 2}, stagelabels.Actionable.Label())
	root.Title = "Linux widgets: several hives side by side"
	root.Body = body
	result := &ActionableResult{WorkDetailsByRepo: map[string]RepoWorkDetails{
		"acme/widgets": {Issues: []RepoWorkIssue{repoWorkIssueFromIssue(root, "claimed", "work detail only")}},
	}}
	res = syncSeeded(t, fake, c, result, store, stageNow())
	fake.mu.Lock()
	defer fake.mu.Unlock()
	_, closed = fake.closed[7]
	return closed, res
}

// A consolidated root (hive:bundle consolidate) the sweep sees only as a
// work-detail row stays open when every child is closed: its own PR or a
// person closes it. The same row without the marker still closes, so the
// work-detail path does reach the guard (hivecommons/hive#24210).
func TestParentAutoClose_ConsolidatedRootOnWorkDetailRowStaysOpen(t *testing.T) {
	if closed, res := runConsolidatedWorkDetailSweep(t, "Root body\n<!-- hive:bundle consolidate -->"); closed || res.ParentsClosed != 0 {
		t.Fatalf("consolidated root on a work-detail row: closed=%v res=%+v, want it kept open", closed, res)
	}
	if closed, res := runConsolidatedWorkDetailSweep(t, "Root body, no directive"); !closed || res.ParentsClosed != 1 {
		t.Fatalf("ordinary delivered parent on a work-detail row: closed=%v res=%+v, want it closed", closed, res)
	}
}

// The row builders derive the directive from the body.
func TestRepoWorkIssueCarriesBundleDirective(t *testing.T) {
	if got := repoWorkIssueFromIssue(Issue{Number: 7, Body: "<!-- hive:bundle consolidate -->"}, "claimed", "").BundleDirective; got != BundleDirectiveConsolidate {
		t.Errorf("consolidated body: BundleDirective = %q, want %q", got, BundleDirectiveConsolidate)
	}
	if got := repoWorkIssueFromIssue(Issue{Number: 8, Body: "plain body"}, "claimed", "").BundleDirective; got != "" {
		t.Errorf("plain body: BundleDirective = %q, want empty", got)
	}
}
