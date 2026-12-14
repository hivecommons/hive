package automerge

import (
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// setMergeable makes GET pulls/n report mergeable (nil: unknown) and
// mergeable_state on top of what allowMaintainerEdits serves.
func (a *adoptAPI) setMergeable(n int, mergeable *bool, state string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	payload := a.superseders[n]
	if payload == nil {
		payload = map[string]any{"number": n, "state": "open"}
	}
	if mergeable != nil {
		payload["mergeable"] = *mergeable
	}
	if state != "" {
		payload["mergeable_state"] = state
	}
	a.superseders[n] = payload
}

// hivecommons/hive#22751 (projectbluefin/media-writer#83): a mergeable fork
// PR with maintainer edits, whose base changed a workflow file since its
// merge-base, in a repository that does not require a current base, and
// whose own diff leaves .github/workflows/ alone, is adopted in place: the
// fix goes on top of the existing head and the base is not synced, so no
// workflow change reaches the fork. Every case that does need a base sync,
// or whose fix would touch workflows, still stays with its author
// (fork-rehome-refused), and fork code is never copied into the base
// repository.
func TestForkAdoptedInPlaceWithoutBaseSync(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name          string
		reason        string
		mergeable     *bool
		state         string
		requireBase   bool
		prFiles       []map[string]any
		maintainerOff bool
		wantInPlace   bool
		// headGreenApproved stands up the same green-checks, approved-verdict
		// head SplitByAuthorKind needs to park a fork-workflow-update head
		// at 072 instead of 085, so this table can drive the adopt decision
		// through h.observe like every other case.
		headGreenApproved bool
	}{
		{name: "review fix on a mergeable fork, no current base required", reason: contributorLaneReasonChangesRequested, mergeable: &yes, state: "clean", wantInPlace: true},
		{name: "repository requires a current base", reason: contributorLaneReasonChangesRequested, mergeable: &yes, state: "clean", requireBase: true},
		{name: "fork conflicts with the base", reason: contributorLaneReasonChangesRequested, mergeable: &no, state: "dirty"},
		{name: "mergeability not computed yet", reason: contributorLaneReasonChangesRequested},
		{name: "red check may need the base", reason: "check-failing:unit", mergeable: &yes, state: "unstable"},
		{name: "PR's own diff edits workflows", reason: contributorLaneReasonChangesRequested, mergeable: &yes, state: "clean", prFiles: []map[string]any{{"filename": ".github/workflows/ci.yml", "status": "modified", "additions": 1, "deletions": 1}}},
		{name: "fork allows no maintainer edits", reason: contributorLaneReasonChangesRequested, mergeable: &yes, state: "clean", maintainerOff: true},
		// hivecommons/hive#22988: a merge-queue base never reports
		// mergeable_state "behind" (it does not require a current base), so
		// GitHub reads this fork PR as mergeable and clean even though the
		// base sync the App cannot push is the only outstanding work. The
		// lane reason naming that refusal must still keep it with its
		// author.
		{name: "lane reason is the fork workflow refusal GitHub gave the lane", reason: autoMergeReasonForkWorkflowUpdate, mergeable: &yes, state: "clean", headGreenApproved: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := adoptPolicy()
			p.AdoptInPlace = true
			h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
			defer done()
			h.e.requireCurrentBase = func(string) bool { return tc.requireBase }
			if tc.headGreenApproved {
				// Both reasons park at 085 by default; only a green,
				// approved head earns the clanker exception back to 072
				// (SplitByAuthorKind/forkWorkflowUpdateToAuthor), which is
				// where this test's adopt decision lives.
				h.e.checkSummary = greenChecks
				h.e.noteStageVerdict("acme", "widget", 7, fwuApprove)
			}
			h.adopt.allowMaintainerEdits(7, !tc.maintainerOff)
			h.adopt.setMergeable(7, tc.mergeable, tc.state)
			h.adopt.compareFiles = []string{"docs/quality.md", ".github/workflows/actions-security.yml"}
			h.adopt.prFiles = tc.prFiles
			h.observe(forkPR(7, "aaa"), tc.reason)
			labels := []string{"stage/072-returned-to-contributor", "role/contributor", "author/clanker"}
			h.clock.advance(30 * time.Minute)
			h.observe(forkPR(7, "aaa", labels...), tc.reason)

			rec, _ := h.e.stageStoreOrShared().Get(stageKey("acme", "widget", 7))
			comments := adoptionComments(h.api)
			if tc.wantInPlace {
				if len(comments) != 1 || !strings.Contains(comments[0], "mode=in-place") {
					t.Fatalf("fork PR not adopted in place: %v", h.api.comments)
				}
				if rec.ForkRehomeRefused("aaa") || !rec.AdoptedInPlace() {
					t.Fatalf("record %+v, want an in-place adoption", rec)
				}
			} else {
				if len(comments) != 0 {
					t.Fatalf("fork PR adopted although it needs a base sync or a workflow push: %v", comments)
				}
				if !rec.ForkRehomeRefused("aaa") {
					t.Fatalf("fork head not recorded as staying with its author: %+v", rec)
				}
			}
			if len(h.adopt.branchUpdates) != 0 {
				t.Fatalf("base synced into the fork: %v", h.adopt.branchUpdates)
			}
			if len(h.adopt.pulls) != 0 || len(h.adopt.refs) != 0 {
				t.Fatalf("fork code copied into the base repository: pulls=%v refs=%v", h.adopt.pulls, h.adopt.refs)
			}
		})
	}
}

// TestForkBaseSyncNeededLaneReason is forkBaseSyncNeeded's lane-reason gate
// (hivecommons/hive#22988) directly: a merge-queue base never reports
// mergeable_state "behind" (requireCurrentBaseFor is false, so GitHub's own
// mergeable/mergeable_state already read clean), so the lane reason is the
// only signal left that the fix a fork PR needs *is* the base sync the App
// cannot push to it — whichever of Reason or LaneReason carries it, GitHub's
// own refusal (fork-workflow-update) or the contributor lane's own
// queue-aware check reading the head as behind.
func TestForkBaseSyncNeededLaneReason(t *testing.T) {
	p := adoptPolicy()
	h, done := newAdoptHarness(t, ContributorNudgeOutcome{Mode: "comment"}, p)
	defer done()
	pr := &gh.PullRequest{Mergeable: gh.Ptr(true), MergeableState: gh.Ptr("clean")}
	cases := []struct {
		name string
		obs  stageObservation
		want string
	}{
		{"reason names the fork workflow refusal", stageObservation{Owner: "acme", Repo: "widget", Reason: autoMergeReasonForkWorkflowUpdate}, "lane-needs-base-sync"},
		{"lane reason names the fork workflow refusal", stageObservation{Owner: "acme", Repo: "widget", LaneReason: autoMergeReasonForkWorkflowUpdate}, "lane-needs-base-sync"},
		{"reason reads behind", stageObservation{Owner: "acme", Repo: "widget", Reason: "behind"}, "lane-needs-base-sync"},
		{"lane reason reads behind", stageObservation{Owner: "acme", Repo: "widget", LaneReason: "behind"}, "lane-needs-base-sync"},
		{"neither reason set", stageObservation{Owner: "acme", Repo: "widget", Reason: contributorLaneReasonChangesRequested}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := h.e.forkBaseSyncNeeded(tc.obs, pr); got != tc.want {
				t.Fatalf("forkBaseSyncNeeded = %q, want %q", got, tc.want)
			}
		})
	}
}
