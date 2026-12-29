package automerge

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26252: on a base that requires up-to-date branches the
// lane updates the train's front, and the head move its own update caused
// must not cost the front its seat.

// mtRefreshTrain seats three ready PRs sharing a.go (31 fronts) on an engine
// with a controllable clock and a stage store.
func mtRefreshTrain(t *testing.T) (c *Engine, api *mergeTrainAPI, prs []*gh.PullRequest, now *time.Time, logs func() string) {
	t.Helper()
	t0 := time.Date(2026, 12, 22, 18, 24, 0, 0, time.UTC)
	api = &mergeTrainAPI{
		files: map[int][]string{31: {"a.go"}, 32: {"a.go"}, 33: {"a.go"}},
		state: map[int]string{31: "behind", 32: "behind", 33: "behind"},
		heads: map[int]string{},
	}
	srv := newMergeTrainServer(t, api)
	t.Cleanup(srv.Close)
	c, buf := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
	clock := t0
	now = &clock
	c.mergeTrainNow = func() time.Time { return *now }
	c.stageStore = stagelabels.NewStore("", func() time.Time { return *now })
	prs = []*gh.PullRequest{mtPR(31, t0, ""), mtPR(32, t0.Add(time.Minute), ""), mtPR(33, t0.Add(2*time.Minute), "")}
	for _, pr := range prs {
		c.stageStore.Observe(stagelabels.Key("acme/widget", pr.GetNumber()), stagelabels.AwaitingMergeAdmission, "")
	}
	mtReady(c, "self", prs...)
	if plan := plan0(c, prs); !plan.isFront(31) || !plan.isSibling(32) || !plan.isSibling(33) {
		t.Fatalf("initial train: %+v", plan.groups)
	}
	return c, api, prs, now, buf.String
}

// mtMoveHead moves pr's head to sha, as GitHub reports it after an update
// or a push.
func mtMoveHead(api *mergeTrainAPI, pr *gh.PullRequest, sha string) {
	api.mu.Lock()
	api.heads[pr.GetNumber()] = sha
	api.mu.Unlock()
	pr.Head.SHA = gh.Ptr(sha)
}

// mtHiveRefresh is the lane updating pr's branch from its current head, as
// updateBranchAndSkip does for a behind head: the update call, then the
// "check-pending" verdict on the head it was made from, then the new head.
func mtHiveRefresh(t *testing.T, c *Engine, api *mergeTrainAPI, pr *gh.PullRequest, newSHA string) {
	t.Helper()
	from := pr.GetHead().GetSHA()
	if err := c.executeUpdateBranchEffect(context.Background(), "acme", "widget", pr.GetNumber(), from, "behind"); err != nil {
		t.Fatalf("update-branch #%d: %v", pr.GetNumber(), err)
	}
	c.noteMergeTrainOutcome("self", "acme", "widget", pr.GetNumber(), from, "check-pending")
	mtMoveHead(api, pr, newSHA)
}

// TestMergeTrainFrontKeepsSeatAcrossHiveRefresh replays the rotation seen
// on a strict base: the front is behind, the lane updates it, and on the
// next pass it still fronts while CI runs on the refresh. The members
// behind it keep waiting, are not updated in turn, and the refreshed head
// is not held as a candidate behind one of them.
func TestMergeTrainFrontKeepsSeatAcrossHiveRefresh(t *testing.T) {
	c, api, prs, now, logs := mtRefreshTrain(t)
	mtHiveRefresh(t, c, api, prs[0], "sha31b")
	*now = now.Add(14 * time.Minute)

	plan := plan0(c, prs)
	if !plan.isFront(31) || !plan.isSibling(32) || !plan.isSibling(33) {
		t.Fatalf("the refreshed front must keep the front: order=%v candidates=%v", plan.groups[0].Order, plan.groups[0].Candidates)
	}
	if plan.isCandidate(31) || c.mergeTrainCandidateReason(plan, 31) != "" {
		t.Fatal("the refreshed front is evaluated as the front, with no candidate hold at the merge point")
	}
	if strings.Contains(logs(), "member ejected") {
		t.Fatalf("the hive's own base update must not eject the front:\n%s", logs())
	}
	if mt, ok := prstage.ParseMergeTrain(c.mergeTrainSkip(plan, 32)); !ok || mt.Front != 31 || mt.Position != 2 || mt.Size != 3 {
		t.Fatalf("sibling reason = %+v", mt)
	}

	// CI is running on the refresh: the lane says so on the new head and
	// the front still holds.
	c.noteMergeTrainOutcome("self", "acme", "widget", 31, "sha31b", "check-pending")
	*now = now.Add(5 * time.Minute)
	if plan := plan0(c, prs); !plan.isFront(31) || !plan.isSibling(32) {
		t.Fatalf("CI pending on the hive's refresh keeps the front: %+v", plan.groups)
	}
	// Green and approved on the refresh: an ordinary ready front.
	c.noteMergeTrainOutcome("self", "acme", "widget", 31, "sha31b", "")
	*now = now.Add(mergeTrainRefreshSeatWindow)
	if plan := plan0(c, prs); !plan.isFront(31) || !plan.isSibling(32) || !plan.isSibling(33) {
		t.Fatalf("a ready refreshed front fronts past the carry window: %+v", plan.groups)
	}
	api.mu.Lock()
	updates := append([]int(nil), api.updates...)
	api.mu.Unlock()
	if !reflect.DeepEqual(updates, []int{31}) {
		t.Fatalf("update-branch on %v, want only the front [31]", updates)
	}
	if strings.Contains(logs(), "member ejected") {
		t.Fatalf("nobody was ejected:\n%s", logs())
	}
}

// TestMergeTrainRefreshedSeatEndsOnPushRedReviewOrTimeout: the carry is
// only for the hive's refresh and only while its CI runs. A later push, a
// red check, a review owed on the new head, or CI that outlasts the window
// each eject the member, and the next ready one fronts.
func TestMergeTrainRefreshedSeatEndsOnPushRedReviewOrTimeout(t *testing.T) {
	cases := []struct {
		name string
		then func(c *Engine, api *mergeTrainAPI, prs []*gh.PullRequest, now *time.Time)
		why  string
	}{
		{"push after the refresh", func(c *Engine, api *mergeTrainAPI, prs []*gh.PullRequest, now *time.Time) {
			plan0(c, prs) // the seat follows the refresh to sha31b
			mtMoveHead(api, prs[0], "sha31c")
		}, mergeTrainEjectHeadMoved},
		{"red check on the refresh", func(c *Engine, _ *mergeTrainAPI, _ []*gh.PullRequest, _ *time.Time) {
			c.noteMergeTrainOutcome("self", "acme", "widget", 31, "sha31b", "required-check-failing:test")
		}, mergeTrainEjectCIRed},
		{"review owed on the refresh", func(c *Engine, _ *mergeTrainAPI, _ []*gh.PullRequest, _ *time.Time) {
			c.noteMergeTrainOutcome("self", "acme", "widget", 31, "sha31b", prstage.ContributorLaneReasonNoVerdict)
		}, mergeTrainEjectVerdictOwed},
		{"swarm verdict missing on the refresh", func(c *Engine, _ *mergeTrainAPI, _ []*gh.PullRequest, _ *time.Time) {
			c.noteMergeTrainOutcome("self", "acme", "widget", 31, "sha31b", autoMergeReasonReviewGatePrefix+ReviewGateOutcomeNoBundle)
		}, mergeTrainEjectVerdictOwed},
		{"swarm verdict incomplete on the refresh", func(c *Engine, _ *mergeTrainAPI, _ []*gh.PullRequest, _ *time.Time) {
			c.noteMergeTrainOutcome("self", "acme", "widget", 31, "sha31b", autoMergeReasonReviewGatePrefix+ReviewGateOutcomeAwaiting)
		}, mergeTrainEjectVerdictOwed},
		{"the reviewer asks a person on the refresh", func(c *Engine, _ *mergeTrainAPI, _ []*gh.PullRequest, _ *time.Time) {
			c.noteMergeTrainOutcome("self", "acme", "widget", 31, "sha31b", autoMergeReasonReviewGatePrefix+ReviewGateOutcomeRequiresHuman)
		}, mergeTrainEjectHumanMerge},
		{"CI outlasts the window", func(c *Engine, _ *mergeTrainAPI, _ []*gh.PullRequest, now *time.Time) {
			c.noteMergeTrainOutcome("self", "acme", "widget", 31, "sha31b", "check-pending")
			*now = now.Add(mergeTrainRefreshSeatWindow)
		}, mergeTrainEjectCIPending},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, api, prs, now, logs := mtRefreshTrain(t)
			mtHiveRefresh(t, c, api, prs[0], "sha31b")
			tc.then(c, api, prs, now)
			plan := plan0(c, prs)
			if plan.isFront(31) || plan.isSibling(31) || !plan.isFront(32) || !plan.isSibling(33) {
				t.Fatalf("#31 must leave and #32 front: %+v", plan.groups)
			}
			want := "pr=31 why=" + tc.why + " "
			if n := strings.Count(logs(), "member ejected"); n != 1 || !strings.Contains(logs(), want) {
				t.Fatalf("ejections = %d, want one with %q:\n%s", n, want, logs())
			}
		})
	}
}

// TestMergeTrainPushOnSeatedHeadStillEjects: a head move the hive did not
// make is a push, whatever the hive did to other PRs (hivecommons/hive#15825
// stands).
func TestMergeTrainPushOnSeatedHeadStillEjects(t *testing.T) {
	c, api, prs, _, logs := mtRefreshTrain(t)
	mtHiveRefresh(t, c, api, prs[1], "sha32b") // another member is refreshed
	mtMoveHead(api, prs[0], "sha31b")          // the front is pushed to
	plan := plan0(c, prs)
	if plan.isFront(31) || plan.isSibling(31) || !plan.isCandidate(31) {
		t.Fatalf("a pushed front holds no seat: %+v", plan.groups)
	}
	if !plan.isFront(32) || !plan.isSibling(33) {
		t.Fatalf("the refreshed #32 keeps its place and now fronts: %+v", plan.groups)
	}
	if !strings.Contains(logs(), "pr=31 why=head-moved ") || strings.Count(logs(), "member ejected") != 1 {
		t.Fatalf("only the pushed front is ejected:\n%s", logs())
	}
}

// TestMergeTrainSiblingsKeepOrderAfterFrontMerge: the front merges and the
// train updates the incoming front only; the members keep their seats in
// order rather than being ejected for the update.
func TestMergeTrainSiblingsKeepOrderAfterFrontMerge(t *testing.T) {
	c, api, prs, now, logs := mtRefreshTrain(t)
	plan := plan0(c, prs)
	c.mergeTrainAfterFrontMerge(context.Background(), plan, 31)
	api.mu.Lock()
	updates := append([]int(nil), api.updates...)
	api.closed = map[int]bool{31: true}
	api.mu.Unlock()
	// Only the incoming front gets a new head (hivecommons/hive#26258):
	// #33 is updated when it fronts, not once per merge ahead of it.
	if !reflect.DeepEqual(updates, []int{32}) {
		t.Fatalf("update-branch on %v, want [32]", updates)
	}
	mtMoveHead(api, prs[1], "sha32b")
	*now = now.Add(10 * time.Minute)
	plan = plan0(c, prs[1:])
	if !plan.isFront(32) || !plan.isSibling(33) {
		t.Fatalf("the updated members keep their order: %+v", plan.groups)
	}
	if strings.Contains(logs(), "member ejected") {
		t.Fatalf("the train's own update must not eject its members:\n%s", logs())
	}
}

func TestMergeTrainSeatCarried(t *testing.T) {
	at := time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC)
	within, past := at.Add(mergeTrainRefreshSeatWindow-time.Second), at.Add(mergeTrainRefreshSeatWindow)
	cases := []struct {
		name string
		seat mergeTrainSeat
		head string
		now  time.Time
		want bool
	}{
		{"never refreshed", mergeTrainSeat{sha: "a"}, "b", within, false},
		{"refresh accepted, head not moved yet", mergeTrainSeat{sha: "a", refreshedFrom: "a", refreshedAt: at}, "a", within, true},
		{"head moved by the refresh", mergeTrainSeat{sha: "a", refreshedFrom: "a", refreshedAt: at}, "b", within, true},
		{"seat already follows the refreshed head", mergeTrainSeat{sha: "b", refreshedFrom: "a", refreshedAt: at}, "b", within, true},
		{"moved again without a hive update", mergeTrainSeat{sha: "b", refreshedFrom: "a", refreshedAt: at}, "c", within, false},
		{"window over", mergeTrainSeat{sha: "a", refreshedFrom: "a", refreshedAt: at}, "b", past, false},
		{"no head", mergeTrainSeat{sha: "a", refreshedFrom: "a", refreshedAt: at}, "", within, false},
	}
	for _, tc := range cases {
		if got := mergeTrainSeatCarried(tc.seat, tc.head, tc.now); got != tc.want {
			t.Errorf("%s: carried = %v, want %v", tc.name, got, tc.want)
		}
	}
}
