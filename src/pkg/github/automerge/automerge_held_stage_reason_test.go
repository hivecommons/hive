package automerge

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// projectbluefin/utah-packages#1444 and projectbluefin/utah#1974, 12-24 and
// 12-25: contributors' held pull requests wore stage/070-fixing, the hive's
// own rework stage, and one of them is a draft. The self-authored sweep
// recorded "held" for every held pull request before it looked at the author.
func TestSelfAuthoredSweepHeldStageFollowsTheAuthor(t *testing.T) {
	const bot = "dependabot[bot]"
	cases := []struct {
		number int
		author string
		draft  bool
		want   string
	}{
		{number: 21, author: "alice", want: "not-app-authored"},
		{number: 22, author: "alice", draft: true, want: "draft"},
		{number: 23, author: testHiveAppBotLogin, want: "held"},
		{number: 24, author: bot, want: "held"},
		{number: 25, author: testHiveAppBotLogin, draft: true, want: "draft"},
	}
	var prs []selfAuthoredPR
	for _, tc := range cases {
		prs = append(prs, selfAuthoredPR{number: tc.number, author: tc.author, draft: tc.draft, extraLabels: []string{"hold", "needs-rebase"}, mergeableState: "dirty"})
	}
	var merged []int
	api := newSelfAuthoredAutoMergeAPI(t, prs, &merged)
	defer api.Close()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 25, 12, 19, 0, 0, time.UTC)}
	c := newAutoMergeSweepClient(api.URL)
	c.trustedBotAuthors = func() map[string]bool { return map[string]bool{bot: true} }
	c.stageLabelPolicy = func() StageLabelPolicy { return StageLabelPolicy{Enabled: true} }
	c.stageTracker = NewStageTracker()
	c.stageStore = stagelabels.NewStore(filepath.Join(t.TempDir(), "stage.json"), clock.now)

	if _, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges: %v", err)
	}
	if len(merged) != 0 {
		t.Fatalf("merged = %v, want no held pull request merged", merged)
	}
	seen := map[int]stageObservation{}
	for _, list := range c.stageTracker.drain() {
		for _, o := range list {
			if o.Lane == stageLaneSelf {
				seen[o.Number] = o
			}
		}
	}
	for _, tc := range cases {
		if got := seen[tc.number].Reason; got != tc.want {
			t.Errorf("PR %d: self-authored lane recorded %q, want %q", tc.number, got, tc.want)
		}
	}

	// The same pass, with what the contributor lane says about PR 21.
	self := seen[21]
	self.AuthorKind = authorkind.Clanker
	contributor := self
	contributor.Lane, contributor.Reason = stageLaneContributor, "label:hold"
	verdict, _, _ := resolveStage([]stageObservation{self, contributor})
	if got := verdict.Stage.Label(); got != "stage/072-returned-to-contributor" {
		t.Errorf("held contributor pull request resolved to %q, want %q", got, "stage/072-returned-to-contributor")
	}
}

// The stage opinion changes; the queue gate does not. A hold on a
// contributor's pull request still takes the hive's own entry out of the
// merge queue.
func TestSelfAuthoredSweepHoldWithdrawsContributorQueueEntry(t *testing.T) {
	var merged []int
	api := newAutoMergeSweepAPI(t, "", []sweepPR{{number: 7, nodeID: "PR_7", author: "alice", mergeableState: "clean", statusState: "success", checkStatus: "completed", checkConclusion: "success", extraLabels: []string{"hold"}}}, &merged)
	defer api.Close()
	c := newAutoMergeSweepClient(api.URL)
	f := &nativeQueueFake{Transport: c.transport, state: hgithub.NativeMergeQueueState{ID: "PR_7", HeadRefOid: "sha7", IsMergeQueueEnabled: true}}
	// Keep the real hold check when substituting the native queue transport.
	c.transport = struct {
		*nativeQueueFake
		levelHoldTransport
	}{nativeQueueFake: f, levelHoldTransport: c.transport.(*hgithub.Client)}
	enableNativeQueue(c)
	f.state.IsInMergeQueue = true
	f.state.MergeQueueEntry = queueEntry(testHiveAppBotLogin)
	if _, err := c.SweepSelfAuthoredAutoMerges(context.Background(), AutoMergeSweepOptions{}); err != nil {
		t.Fatalf("SweepSelfAuthoredAutoMerges: %v", err)
	}
	if f.dequeues != 1 || f.enqueues != 0 || len(merged) != 0 {
		t.Fatalf("dequeues=%d enqueues=%d merged=%v, want 1, 0 and none", f.dequeues, f.enqueues, merged)
	}
}
