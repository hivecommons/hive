package automerge

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26258: merge trains must drain — the front yields, only
// the front gets a new head, and a stuck front never holds a ready member
// behind it.

// TestMergeTrainStuckFrontYieldsAndReadyMemberMerges is the drain-guarantee
// acceptance test: a train whose front is not green on its current head
// within auto_merge.merge_train.front_green_within yields the lead in the
// same evaluation, the next ready member fronts and merges, and the yielded
// member keeps its seat — its place in the order — and returns to the front
// once its head is green again.
func TestMergeTrainStuckFrontYieldsAndReadyMemberMerges(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC)
	api, srv := newPreparationAPI(t)
	c := preparationEngine(srv.URL, NewBasePreparationStore(""))
	var logs bytes.Buffer
	c.logger = slog.New(slog.NewTextHandler(&logs, nil))
	now := t0
	c.mergeTrainNow = func() time.Time { return now }
	c.stageStore = stagelabels.NewStore("", func() time.Time { return now })
	c.mergeTrainPolicy = func() MergeTrainPolicy {
		return MergeTrainPolicy{Enabled: true, MaxRebaseAttempts: 2, FrontGreenWithin: time.Minute, SiblingRefresh: MergeTrainSiblingRefreshFrontOnly}
	}
	c.reviewGate = &ReviewGate{
		RequireApproval: func() bool { return true },
		Verdict: func(_ string, _ int, _ string) ReviewGateVerdict {
			return ReviewGateVerdict{Loaded: true, Found: true, Approved: true}
		},
	}
	// One train: #1 and #2 share a file. #2 is current, green and reviewed;
	// nothing but the front holds it.
	api.files[1] = []*gh.CommitFile{{Filename: gh.Ptr("same.go")}}
	api.files[2] = []*gh.CommitFile{{Filename: gh.Ptr("same.go")}}
	api.behind["head2"] = 0
	prs := []*gh.PullRequest{api.prs[1], api.prs[2]}
	mtReady(c, "self", prs...)
	plan := plan0(c, prs)
	if !plan.isFront(1) || !plan.isSibling(2) {
		t.Fatalf("initial train: front1=%v sibling2=%v", plan.isFront(1), plan.isSibling(2))
	}
	// The front's checks went pending again on the same head (a re-run), and
	// its seat has outlived the bound: a ready verdict remembered for the
	// head is exactly how a stuck front kept fronting.
	api.pending["head1"] = true
	now = now.Add(2 * time.Minute)
	plan = plan0(c, prs)
	if !plan.isFront(2) || !plan.isCandidate(1) || plan.isSibling(1) {
		t.Fatalf("the stuck front must yield and the ready member front: front2=%v candidate1=%v sibling1=%v",
			plan.isFront(2), plan.isCandidate(1), plan.isSibling(1))
	}
	if !strings.Contains(logs.String(), "msg=\"merge train: front yielded\"") || !strings.Contains(logs.String(), "pr=1") {
		t.Fatalf("yield not logged:\n%s", logs.String())
	}
	// A yield is not an ejection: the seat is kept so the member keeps its
	// place in the order while it re-qualifies.
	seat, ok := c.mergeTrainSeatFor("self", "acme", "widget", 1)
	if !ok || !seat.yielded || seat.sha != "head1" {
		t.Fatalf("yielded front lost its seat: %+v ok=%v", seat, ok)
	}
	// The ready member behind the stuck front merges on the next evaluation.
	ev, reason, err := c.trySweepSelfAuthoredPR(context.Background(), "acme/widget", "acme", "widget", 2, true)
	if err != nil || reason != "" || ev.MergeSHA == "" || api.merges[2] != 1 {
		t.Fatalf("ready member behind a stuck front did not merge: %+v %q %v", ev, reason, err)
	}
	// The yielded front returns to the front when its head is green again —
	// at its original place, not at the back.
	api.pending["head1"] = false
	c.noteMergeTrainOutcome("self", "acme", "widget", 1, "head1", "")
	plan = plan0(c, prs)
	if !plan.isFront(1) || !plan.isSibling(2) {
		t.Fatalf("the yielded front must return to the front when green: front1=%v sibling2=%v", plan.isFront(1), plan.isSibling(2))
	}
	seat, ok = c.mergeTrainSeatFor("self", "acme", "widget", 1)
	if !ok || seat.yielded || !seat.since.Equal(t0) {
		t.Fatalf("re-seated front lost its place: %+v ok=%v", seat, ok)
	}
}

// TestMergeTrainFrontYieldRequiresBoundAndNotGreen pins the yield's guards:
// a green front never yields however old its seat, and a not-green front
// inside the bound is still given its CI time.
func TestMergeTrainFrontYieldRequiresBoundAndNotGreen(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		ciPending bool
		advance   time.Duration
		wantYield bool
	}{
		{name: "green front keeps the lead past the bound", advance: 2 * time.Minute},
		{name: "pending front inside the bound is given its CI time", ciPending: true, advance: 30 * time.Second},
		{name: "pending front past the bound yields", ciPending: true, advance: 2 * time.Minute, wantYield: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, srv := newPreparationAPI(t)
			c := preparationEngine(srv.URL, NewBasePreparationStore(""))
			now := t0
			c.mergeTrainNow = func() time.Time { return now }
			c.stageStore = stagelabels.NewStore("", func() time.Time { return now })
			c.mergeTrainPolicy = func() MergeTrainPolicy {
				return MergeTrainPolicy{Enabled: true, MaxRebaseAttempts: 2, FrontGreenWithin: time.Minute, SiblingRefresh: MergeTrainSiblingRefreshFrontOnly}
			}
			api.files[1] = []*gh.CommitFile{{Filename: gh.Ptr("same.go")}}
			api.files[2] = []*gh.CommitFile{{Filename: gh.Ptr("same.go")}}
			prs := []*gh.PullRequest{api.prs[1], api.prs[2]}
			mtReady(c, "self", prs...)
			if plan := plan0(c, prs); !plan.isFront(1) {
				t.Fatalf("initial train: %+v", plan.groups)
			}
			if tc.ciPending {
				api.pending["head1"] = true
			}
			now = now.Add(tc.advance)
			plan := plan0(c, prs)
			if got := plan.isCandidate(1); got != tc.wantYield {
				t.Fatalf("front yielded = %v, want %v (plan %+v)", got, tc.wantYield, plan.groups)
			}
			if tc.wantYield && !plan.isFront(2) {
				t.Fatalf("the ready member must front: %+v", plan.groups)
			}
		})
	}
}

// TestMergeTrainFrontGreenWithinDefaultIsMeasuredCI pins the default bound:
// one full CI run, the same standing estimate the refresh coalescing uses.
func TestMergeTrainFrontGreenWithinDefaultIsMeasuredCI(t *testing.T) {
	if got := DefaultMergeTrainPolicy.FrontGreenWithin; got != preparationRefreshCoalesceMaxWait {
		t.Fatalf("default front_green_within = %v, want the measured CI bound %v", got, preparationRefreshCoalesceMaxWait)
	}
	var c *Engine
	if p := c.mergeTrainPolicyNow(); p.FrontGreenWithin != DefaultMergeTrainPolicy.FrontGreenWithin || p.SiblingRefresh != MergeTrainSiblingRefreshFrontOnly {
		t.Fatalf("policy defaults = %+v", p)
	}
	c = &Engine{mergeTrainPolicy: func() MergeTrainPolicy { return MergeTrainPolicy{Enabled: true} }}
	if p := c.mergeTrainPolicyNow(); p.FrontGreenWithin != DefaultMergeTrainPolicy.FrontGreenWithin || p.SiblingRefresh != MergeTrainSiblingRefreshFrontOnly {
		t.Fatalf("partial policy must normalize to the defaults: %+v", p)
	}
}
