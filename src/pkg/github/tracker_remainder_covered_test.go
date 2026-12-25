package github

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The failing case of hivecommons/hive#22571: a release tracker whose every
// item is delivered by an open or merged PR, left in the actionable set by
// the duplicate-PR guard releasing its merged Refs claim. It must rest at
// stage/040-covered-by-pr - no fall to 010, no "back to the actionable
// lane" comment for a move that no longer happens - and the fact must be
// marked back onto the payload so the good-first-issue sweep cannot
// advertise it. The repo has no parent_autoclose policy: the covered rest
// must not depend on the opt-in close.
func TestSyncIssueStageLabels_TrackerRemainderCoveredRestsAt040(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	body := "Port tracker for Escape Hatch 0.8.0:\n\n- [ ] port the governor (#68)\n- [ ] port the dialogs (#69)\n"
	result := &ActionableResult{}
	result.Issues = IssueResultFromItems([]Issue{{
		Repo: "acme/widgets", Number: 64, Title: "[governor] upstream: Escape Hatch 0.8.0", Body: body,
		// The flap left the tracker wearing 040 from the open-cover phase.
		Labels: []string{stagelabels.CoveredByPR.Label()},
		// The merged Refs PR the guard released: exactly the payload shape
		// that used to derive 010.
		ClaimContext: &IssueClaimContext{PRNumber: 67, PRURL: "https://x/pr/67", Reference: true, MergedPR: true},
	}})
	fake.pullRequests = map[int]string{}
	fake.timelines = map[int][]map[string]any{}
	fake.mu.Lock()
	fake.bodies[64] = body
	// 68 delivered by a merged PR, 69 by an open one, 67 the merged Refs
	// claim PR cross-referenced on the tracker's timeline.
	fake.pullRequests[68] = "2026-12-08T10:00:00Z"
	fake.closed[68] = "completed"
	fake.pullRequests[69] = ""
	fake.pullRequests[67] = "2026-12-08T09:00:00Z"
	fake.closed[67] = "completed"
	fake.timelines[64] = []map[string]any{{
		"event":      "cross-referenced",
		"created_at": "2026-12-01T00:00:00Z",
		"source": map[string]any{"type": "issue", "issue": map[string]any{
			"number": 67, "pull_request": map[string]any{"url": "https://api.example/pulls"},
			"repository": map[string]any{"full_name": "acme/widgets"},
		}},
	}}
	fake.mu.Unlock()

	res := syncSeeded(t, fake, c, result, store, stageNow())
	if res.Comments != 0 {
		t.Fatalf("result = %+v, want no comment: the tracker is not going back to the actionable lane", res)
	}
	fake.mu.Lock()
	added, removed := append([]string(nil), fake.added[64]...), append([]string(nil), fake.removed[64]...)
	fake.mu.Unlock()
	if len(added) != 0 || len(removed) != 0 {
		t.Fatalf("label writes added=%v removed=%v, want none: the stage rests at 040", added, removed)
	}
	if rec, _ := store.Get(stagelabels.Key("acme/widgets", 64)); rec.Stage != stagelabels.CoveredByPR {
		t.Fatalf("store stage = %v, want 040", rec.Stage)
	}
	if !result.Issues.Items[0].RemainderCovered {
		t.Fatal("the covered remainder was not marked onto the payload item the good-first-issue sweep reads")
	}
	for _, body := range fake.commentBodies[64] {
		if strings.Contains(body, "actionable lane") || strings.Contains(body, "PR #67 has merged") {
			t.Fatalf("merged-PR note posted for a covered tracker: %q", body)
		}
	}

	// The next pass, evidence read due again, keeps the rest: no flap.
	res = syncSeeded(t, fake, c, result, store, stageNow().Add(trackerSettleInterval+time.Minute))
	if rec, _ := store.Get(stagelabels.Key("acme/widgets", 64)); rec.Stage != stagelabels.CoveredByPR {
		t.Fatalf("second pass stage = %v, want the 040 rest to hold", rec.Stage)
	}
	if res.Comments != 0 {
		t.Fatalf("second pass = %+v, want no comment", res)
	}
}

// A tracker with an item nobody is delivering stays actionable: the rest is
// for the item's own work, not covered (hivecommons/hive#22571).
func TestSyncIssueStageLabels_TrackerOpenItemStaysActionable(t *testing.T) {
	resetTrackerReadsForTest(t)
	fake := newIssueStageServer(t)
	c := issueStageTestClient(t, fake.srv, true)
	store := stagelabels.NewStore("", stageNow)
	body := "Port tracker for Escape Hatch 0.8.0:\n\n- [ ] port the governor (#68)\n- [ ] port the dialogs (#70)\n"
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
	// 70 is an open issue: work that remains.
	fake.mu.Unlock()

	syncSeeded(t, fake, c, result, store, stageNow())
	if rec, _ := store.Get(stagelabels.Key("acme/widgets", 64)); rec.Stage != stagelabels.Actionable {
		t.Fatalf("store stage = %v, want 010: an open item is a workable remainder", rec.Stage)
	}
	if result.Issues.Items[0].RemainderCovered {
		t.Fatal("an open item must not mark the remainder covered")
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if got := strings.Join(fake.added[64], ","); got != stagelabels.Actionable.Label() {
		t.Fatalf("added = %v, want the actionable label", got)
	}
	if got := strings.Join(fake.removed[64], ","); got != stagelabels.CoveredByPR.Label() {
		t.Fatalf("removed = %v, want the stale 040 off", got)
	}
}

func TestTrackerAllDelivered(t *testing.T) {
	cases := []struct {
		name  string
		items []trackerItem
		want  bool
	}{
		{"empty", nil, false},
		{"merged PR item", []trackerItem{{PR: true, State: "closed", Done: true}}, true},
		{"open PR item", []trackerItem{{PR: true, State: "open"}}, true},
		{"open issue item", []trackerItem{{PR: false, State: "open"}}, false},
		{"unchecked text item", []trackerItem{{Text: "soak", State: "unchecked"}}, false},
		{"ticked text item", []trackerItem{{Text: "soak", State: "checked", Done: true}}, true},
		{"one open issue among delivered", []trackerItem{{PR: true, State: "open"}, {State: "open"}}, false},
		{"mixed delivered", []trackerItem{{PR: true, State: "closed", Done: true}, {PR: true, State: "open"}, {State: "closed", Done: true}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := trackerAllDelivered(tc.items); got != tc.want {
				t.Fatalf("trackerAllDelivered(%v) = %v, want %v", tc.items, got, tc.want)
			}
		})
	}
}

// An ordinary issue with a `roadmap` label is work again once a pull request
// that did part of it merged, although every pull request naming it is merged
// (hivecommons/crux#289); a real tracker keeps its rest.
func TestPartialRemainderIsWork(t *testing.T) {
	partial := []string{"roadmap", PartiallyAddressedLabel}
	list := "- [ ] #1\n- [ ] #2\n- [ ] #3"
	for _, tc := range []struct {
		name, title, body string
		labels            []string
		want              bool
	}{
		{"partly done", "Tracked commitment: first driver", "", partial, true},
		{"nothing merged yet", "Tracked commitment: first driver", "", []string{"roadmap"}, false},
		{"a task list of issues", "Follow-ups", list, partial, false},
		{"a title that names the tracker", "Upstream candidates \u2014 the single tracker", "", partial, false},
	} {
		if got := partialRemainderIsWork(tc.title, tc.labels, tc.body, nil); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
