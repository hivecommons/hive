package github

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// unmergedPRCrossRef is the timeline event of pull request pr referencing a
// tracker in acme/widgets.
func unmergedPRCrossRef(pr int) map[string]any {
	return map[string]any{
		"event":      "cross-referenced",
		"created_at": "2026-12-22T16:52:41Z",
		"source": map[string]any{"type": "issue", "issue": map[string]any{
			"number": pr, "pull_request": map[string]any{"url": "https://api.example/pulls"},
			"repository": map[string]any{"full_name": "acme/widgets"},
		}},
	}
}

// The incident of hivecommons/hive#26430: a roadmap issue with no task
// list whose only references are two pull requests that were closed without
// merging. Nothing delivers it, so it must not rest at 040 "every listed
// item is covered by an open or merged PR".
func TestSyncIssueStageLabels_TrackerWithOnlyUnmergedClosedPRsStaysActionable(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	body := "Decide the self-host story for the speech services."
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{{
		Repo: "acme/widgets", Number: 64, Title: "[governor] upstream: Escape Hatch 0.8.0", Body: body,
		Labels: []string{"roadmap", stagelabels.CoveredByPR.Label()},
	}})
	fake.pullRequests = map[int]string{}
	fake.timelines = map[int][]map[string]any{}
	fake.mu.Lock()
	fake.bodies[64] = body
	// 71 and 72 are pull requests, closed, never merged.
	fake.pullRequests[71] = ""
	fake.closed[71] = "completed"
	fake.bodies[71] = "Fixes #64"
	fake.pullRequests[72] = ""
	fake.closed[72] = "completed"
	fake.bodies[72] = "Fixes #64"
	fake.timelines[64] = []map[string]any{unmergedPRCrossRef(71), unmergedPRCrossRef(72)}
	fake.mu.Unlock()

	syncSeeded(t, fake, c, result, store, stageNow())
	if rec, _ := store.Get(stagelabels.Key("acme/widgets", 64)); rec.Stage != stagelabels.Actionable {
		t.Fatalf("store stage = %v, want 010-actionable: a pull request closed without merging delivers nothing", rec.Stage)
	}
	if result.Issues.Items[0].RemainderCovered {
		t.Fatal("pull requests closed without merging must not mark the remainder covered")
	}
}

// A tracker that lists a pull request in its own task list: when that pull
// request was closed without merging, the item is not delivered
// (hivecommons/hive#26430). 68 is merged, 69 is closed without merging.
func TestSyncIssueStageLabels_TrackerItemClosedUnmergedPRStaysActionable(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	body := "Port tracker for Escape Hatch 0.8.0:\n\n- [ ] port the governor (#68)\n- [ ] port the dialogs (#69)\n"
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{{
		Repo: "acme/widgets", Number: 64, Title: "[governor] upstream: Escape Hatch 0.8.0", Body: body,
		Labels:       []string{stagelabels.CoveredByPR.Label()},
		ClaimContext: &IssueClaimContext{PRNumber: 67, PRURL: "https://x/pr/67", Reference: true, MergedPR: true},
	}})
	fake.pullRequests = map[int]string{}
	fake.mu.Lock()
	fake.bodies[64] = body
	fake.pullRequests[68] = "2026-12-08T10:00:00Z"
	fake.closed[68] = "completed"
	fake.pullRequests[69] = ""
	fake.closed[69] = "completed"
	fake.mu.Unlock()

	syncSeeded(t, fake, c, result, store, stageNow())
	if rec, _ := store.Get(stagelabels.Key("acme/widgets", 64)); rec.Stage != stagelabels.Actionable {
		t.Fatalf("store stage = %v, want 010-actionable: a task-list item that is a pull request closed without merging is not delivered", rec.Stage)
	}
	if result.Issues.Items[0].RemainderCovered {
		t.Fatal("a task-list pull request closed without merging must not mark the remainder covered")
	}
}

// Under parent_autoclose: trackers_too, a tracker whose only referencing
// pull request was closed without merging must never be closed as
// completed (hivecommons/hive#26430).
func TestTrackerAutoClose_UnmergedClosedPRNeverClosesTheTracker(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := NewClientForTest(fake.srv.URL, "acme", []string{"widgets"}, testLogger())
	c.SetIssueStageLabels(func() IssueStagePolicy {
		return IssueStagePolicy{Enabled: true, ParentAutoClose: func(string) string { return "trackers_too" }}
	})
	store := stagelabels.NewStore("", stageNow)
	store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
	fake.pullRequests = map[int]string{}
	fake.mu.Lock()
	fake.bodies[7] = "free text"
	fake.pullRequests[21] = ""
	fake.closed[21] = "completed"
	fake.bodies[21] = "Refs #7"
	fake.timelines = map[int][]map[string]any{7: {unmergedPRCrossRef(21)}}
	fake.mu.Unlock()

	build := func() *ActionableResult {
		result := &ActionableResult{}
		result.Issues = IssueResultFromItems([]Issue{{Repo: "acme/widgets", Number: 7, Title: "x", Body: "free text",
			Labels: []string{stagelabels.Actionable.Label(), "tracker"}}})
		return result
	}
	syncSeeded(t, fake, c, build(), store, stageNow())
	syncSeeded(t, fake, c, build(), store, stageNow().Add(trackerSettleInterval+time.Minute))
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if _, closed := fake.closed[7]; closed || len(fake.commentBodies[7]) != 0 {
		t.Fatalf("a pull request closed without merging must not close the tracker: closed=%v comments=%d", closed, len(fake.commentBodies[7]))
	}
}
