package github

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// syncTrackerWithMergedRefsPR runs one stage pass over an open roadmap issue
// that wears stage/040-covered-by-pr, has the given body, and is referenced by
// one merged pull request (71, "Refs #64"). Pull request 68 is merged too, for
// a body that lists it. It returns the recorded stage and whether the payload
// item was marked covered.
func syncTrackerWithMergedRefsPR(t *testing.T, body string) (stagelabels.Stage, bool) {
	t.Helper()
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{{
		Repo: "acme/widgets", Number: 64, Title: "Credential custody: convert the remaining logins", Body: body,
		Labels: []string{"roadmap", stagelabels.CoveredByPR.Label()},
	}})
	fake.pullRequests = map[int]string{}
	fake.timelines = map[int][]map[string]any{}
	fake.mu.Lock()
	fake.bodies[64] = body
	fake.pullRequests[68] = "2026-12-08T10:00:00Z"
	fake.closed[68] = "completed"
	fake.pullRequests[71] = "2026-12-08T09:00:00Z"
	fake.closed[71] = "completed"
	fake.bodies[71] = "Refs #64"
	fake.timelines[64] = []map[string]any{unmergedPRCrossRef(71)}
	fake.mu.Unlock()

	syncSeeded(t, fake, c, result, store, stageNow())
	rec, _ := store.Get(stagelabels.Key("acme/widgets", 64))
	return rec.Stage, result.Issues.Items[0].RemainderCovered
}

// The incident of hivecommons/hive#26682: a roadmap issue lists its work as
// boxes that name no issue or pull request, none is ticked, and one
// "Refs"-only pull request merged. The boxes are work that remains.
func TestSyncIssueStageLabels_TrackerUntickedTextBoxesStaysActionable(t *testing.T) {
	stage, covered := syncTrackerWithMergedRefsPR(t, "Remaining paths:\n\n- [ ] convert the token store\n- [ ] convert the credential store\n")
	if stage != stagelabels.Actionable {
		t.Fatalf("store stage = %v, want 010-actionable: unticked boxes are work that remains", stage)
	}
	if covered {
		t.Fatal("unticked boxes must not mark the remainder covered")
	}
}

// With every box ticked nothing remains, so the tracker keeps the 040 rest of
// hivecommons/hive#22571.
func TestSyncIssueStageLabels_TrackerTickedTextBoxesRestsAt040(t *testing.T) {
	stage, covered := syncTrackerWithMergedRefsPR(t, "Remaining paths:\n\n- [x] convert the token store\n- [x] convert the credential store\n")
	if stage != stagelabels.CoveredByPR || !covered {
		t.Fatalf("store stage = %v covered = %v, want the 040 rest", stage, covered)
	}
}

// A close_when list is the author's exact list, so a box outside it does not
// keep the tracker actionable.
func TestSyncIssueStageLabels_CloseWhenIgnoresBoxesOutsideTheList(t *testing.T) {
	stage, covered := syncTrackerWithMergedRefsPR(t, "- [ ] a later idea\n\n## close_when\n\n- [x] docs shipped\n- [ ] #68\n")
	if stage != stagelabels.CoveredByPR || !covered {
		t.Fatalf("store stage = %v covered = %v, want the 040 rest", stage, covered)
	}
}
