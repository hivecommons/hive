package automerge

import (
	"context"
	"slices"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// projectbluefin/server#796: a fork pull request parked at 085 because GitHub
// holds its workflow runs. After a hive restart the CI index had no answer
// yet, and the contributor lane stopped at `no-claim`, which is not a
// CI-pending reason. The park was dropped to 060 until the index was
// published again, on the same head.
func TestApplyStageLabelsKeepsHeldWorkflowParkWhenTheLaneReasonIsNotCI(t *testing.T) {
	const (
		number = 796
		head   = "fork-head"
		reason = "workflow-approval-required:held-runs:42"
	)
	api, closeAPI := seededStageAPI(t)
	defer closeAPI()
	clock := &contributorLaneClock{at: time.Date(2026, 12, 24, 19, 45, 0, 0, time.UTC)}
	runs := []int64{42}
	e := newNudgeEngine(t, apiURLOf(t, api), clock, nil, StageLabelPolicy{
		Enabled:          true,
		HeldWorkflowRuns: func(string, int, string) []int64 { return runs },
	})
	approved := ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}
	e.contributorLaneVerdict = func(string, int, string) ContributorLaneVerdict { return approved }
	e.checkSummary = func(context.Context, string, string, string) (hgithub.CommitChecksSummary, error) {
		return hgithub.CommitChecksSummary{MissingRequired: []string{"unit"}}, nil
	}
	key := stageKey("acme", "widget", number)
	observe := func(labels []string) {
		t.Helper()
		pr := nudgePR(number, head, labels...)
		pr.Head.Repo = &gh.Repository{FullName: gh.Ptr("mallory/widget")}
		e.recordStage(stageLaneContributor, "acme/widget", "acme", "widget", pr, contributorLaneReasonNoClaim, false, nil)
		e.noteStageRole("acme", "widget", number, stagelabels.RoleContributor)
		e.noteStageVerdict("acme", "widget", number, approved)
		if _, err := e.ApplyStageLabels(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	observe(nil)
	var labels []string
	for _, batch := range api.added {
		labels = append(labels, batch...)
	}
	if rec, _ := e.stageStoreOrShared().Get(key); rec.Reason != reason || !slices.Contains(labels, stagelabels.NeedsDecision.Label()) {
		t.Fatalf("setup: stage = %v (%s), labels = %v; want 085 (%s)", rec.Stage, rec.Reason, labels, reason)
	}

	// Restart: the stage record and the GitHub labels survive. The tracker is
	// new, and the CI index has no answer for this head (nil).
	e.stageTracker = NewStageTracker()
	runs = nil
	api.reset()
	observe(labels)
	if rec, _ := e.stageStoreOrShared().Get(key); rec.Stage != stagelabels.NeedsDecision || rec.Reason != reason || len(api.added)+len(api.removed) != 0 {
		t.Fatal("the held-runs park was dropped while the CI index had no answer for the head")
	}

	// A published answer that names no held run releases the park.
	runs = []int64{}
	api.reset()
	observe(labels)
	if !hasAdded(api, stagelabels.Reviewed.Label()) {
		t.Fatalf("after the held runs clear: labels added=%v removed=%v; want 060", api.added, api.removed)
	}
}
