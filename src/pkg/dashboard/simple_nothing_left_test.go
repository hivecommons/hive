package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// directionStore gives the test its own store of recorded directions.
func directionStore(t *testing.T) *review.HumanChangeRequests {
	t.Helper()
	store, prev := review.NewHumanChangeRequests(""), repoItemDecisionChangeRequests
	repoItemDecisionChangeRequests = func() review.HumanChangeRequestStore { return store }
	t.Cleanup(func() { repoItemDecisionChangeRequests = prev })
	return store
}

// hivecommons/hive#28184 on 2026-12-29: queued for a conflict the head already
// resolved, and the worker's "nothing to change" put needs-human on a clean,
// approved pull request. Only something concrete makes that report a question.
func TestNothingToChangeAsksOnlyWhereSomethingStillBlocks(t *testing.T) {
	direction := func(delegated bool) *review.HumanChangeRequest {
		return &review.HumanChangeRequest{Repo: "myorg/repo1", Number: 7, HeadSHA: parkedHead, Source: review.HumanChangeRequestSourceDecision, SourceID: 1,
			Actor: "maintainer", Body: "make CI green without widening scope", RecordedAt: time.Now().Add(-time.Hour), Delegated: delegated}
	}
	for _, tc := range []struct {
		name      string
		edit      func(*StageTrackerItem, *ghpkg.PullRequest)
		direction *review.HumanChangeRequest
		asks      bool
	}{
		{name: "clean and approved, queued for an older conflict"},
		{name: "clean, the review has not read this head", edit: func(it *StageTrackerItem, _ *ghpkg.PullRequest) { it.ReviewActivity = nil }},
		{name: "clean, its checks still run", edit: func(_ *StageTrackerItem, pr *ghpkg.PullRequest) { pr.CIStatus, pr.CIChecksRunning = "pending", true }},
		{name: "clean, under the hive's own direction", direction: direction(true),
			edit: func(it *StageTrackerItem, _ *ghpkg.PullRequest) {
				it.Reason, it.ReasonHead = stagelabels.LaneReasonHumanChangesRequested, it.Head
			}},
		{name: "a person's direction stands on the head", direction: direction(false), asks: true},
		{name: "it conflicts", edit: func(_ *StageTrackerItem, pr *ghpkg.PullRequest) { pr.MergeableState = "dirty" }, asks: true},
		{name: "a check is red", edit: func(_ *StageTrackerItem, pr *ghpkg.PullRequest) {
			pr.CIStatus, pr.FailingChecks = "failure", []string{"unit"}
		}, asks: true},
		{name: "a recorded red check and no CI result", edit: func(it *StageTrackerItem, pr *ghpkg.PullRequest) {
			it.Reason, pr.CIStatus = "check-failing:unit", ""
		}, asks: true},
		{name: "a recorded red check that is green now", edit: func(it *StageTrackerItem, _ *ghpkg.PullRequest) { it.Reason = "check-failing:unit" }},
		{name: "a maintainer asks for changes", edit: func(_ *StageTrackerItem, pr *ghpkg.PullRequest) {
			pr.Protection = &ghpkg.ProtectionFacts{ChangesRequestedBy: []string{"maintainer"}}
		}, asks: true},
		{name: "the review asks for changes", edit: func(it *StageTrackerItem, _ *ghpkg.PullRequest) {
			it.ReviewActivity.State = reviewStateChangesRequested
		}, asks: true},
		{name: "a change request is recorded and no review answers it", edit: func(it *StageTrackerItem, _ *ghpkg.PullRequest) {
			it.ReviewActivity, it.Reason, it.ReasonHead = nil, stagelabels.LaneReasonChangesRequested, it.Head
		}, asks: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			directions := directionStore(t)
			fake := &stallFallbackGH{}
			s := stallFallbackServer(t, fake)
			simpleMode(s, true)
			s.stageStore = stagelabels.NewStore("", nil)
			it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: parkedHead, BaseRef: "main",
				Stage: stagelabels.ReturnedToContributor.Number(), Reason: stagelabels.LaneReasonConflicting,
				ReviewActivity: &StageTrackerActivity{Head: parkedHead, State: reviewStateApproved}}
			pr := ghpkg.PullRequest{Repo: it.Repo, Number: it.Number, HeadSHA: it.Head, CIStatus: "success", MergeableState: "clean"}
			if tc.edit != nil {
				tc.edit(&it, &pr)
			}
			if tc.direction != nil {
				if err := directions.Record(*tc.direction); err != nil {
					t.Fatal(err)
				}
			}
			s.stageStore.ObserveHead(stagelabels.Key(it.Repo, it.Number), it.Head, stagelabels.ReturnedToContributor, it.Reason)
			setListedPR(s, pr)
			seen := clankerLaneHeadSignalsOf(pr)
			if !s.clankerLaneClaims().recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeNoWorkNeeded, Seen: &seen}) {
				t.Fatal("setup: record refused")
			}
			v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims())
			if v.admitted {
				t.Fatalf("the reported head is on offer again: %+v", v)
			}
			if asks := v.withheldReason == completionVerdictNeedsDecision; asks != tc.asks {
				t.Fatalf("verdict = %+v, want a question = %v", v, tc.asks)
			}
			if tc.asks {
				return
			}
			items := []StageTrackerItem{it}
			s.stageTrackerApplyWorkerFindings(items, time.Now())
			s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, time.Now())
			if got := fake.record(); len(got) != 0 || items[0].DecisionNeeded != nil {
				t.Fatalf("forge writes = %v, decision = %+v; want no label, no comment and no ask", got, items[0].DecisionNeeded)
			}
			// The hive's own direction is done; left standing, the lanes would
			// keep the pull request waiting for a push.
			if _, stands := directions.For(it.Repo, it.Number, it.Head); stands {
				t.Fatal("the hive's own answered direction still stands")
			}
		})
	}
}

// hivecommons/hive#28171 and #28158 on 2026-12-29: no lane had noted the author
// on the current head, because another merge was in flight each time one
// looked. The board asks the lanes' own rule instead of calling them outsiders.
func TestATrustedAuthorWithNoLaneNoteYetIsNoOutsider(t *testing.T) {
	s := authorOwnedLaneTestServer(t)
	s.deps.MergeLaneTrustsAuthor = func(repo, author string) bool { return repo == "hivecommons/hive" && author == "sam" }
	row := func(number int, author string) StageTrackerItem {
		return realBlockerRow(t, s, ghpkg.PullRequest{Number: number, Author: author, HeadSHA: "aaa", BaseRef: "main", CIStatus: "success", MergeableState: "clean"},
			stagelabels.ReviewPending, "base-refresh:merge-guard")
	}
	if it := row(558, "sam"); !it.laneTakesAuthor {
		t.Fatal("an author the lanes trust reads as an outsider until a lane notes the head")
	}
	if it := row(559, "mallory"); it.laneTakesAuthor {
		t.Fatal("an author no lane trusts must still be asked about")
	}
	s.deps.MergeLaneTrustsAuthor = nil
	if it := row(560, "sam"); it.laneTakesAuthor {
		t.Fatal("with no rule wired only a lane's note on the head counts")
	}
}

// hivecommons/hive#28026 on 2026-12-29: parked for "5 worker turns ended here
// without a new commit" on a head that merged cleanly. The turns were hand-outs
// for a conflict an older head had, dropped again because it was gone.
func TestSpentTurnsAskOnlyWhereSomethingStillBlocks(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pr        ghpkg.PullRequest
		edit      func(*StageTrackerItem)
		workflows bool // the fix changes a workflow file no worker can push
		parks     bool
	}{
		{name: "the conflict is resolved", pr: ghpkg.PullRequest{CIStatus: "success", MergeableState: "clean"}},
		{name: "the conflict is resolved and CI runs", pr: ghpkg.PullRequest{CIStatus: "pending", CIChecksRunning: true, MergeableState: "blocked"}},
		{name: "a workflow change is owed that nobody can push", pr: ghpkg.PullRequest{CIStatus: "success", MergeableState: "clean"}, workflows: true, parks: true},
		{name: "it still conflicts", pr: ghpkg.PullRequest{CIStatus: "success", MergeableState: "dirty"}, parks: true},
		{name: "a check is red", pr: ghpkg.PullRequest{CIStatus: "failure", FailingChecks: []string{"unit"}, MergeableState: "clean"}, parks: true},
		{name: "the review asks for changes", pr: ghpkg.PullRequest{CIStatus: "success", MergeableState: "clean"}, parks: true,
			edit: func(it *StageTrackerItem) {
				it.ReviewActivity = &StageTrackerActivity{Head: it.Head, State: reviewStateChangesRequested}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			directionStore(t)
			fake := &stallFallbackGH{}
			s := stallFallbackServer(t, fake)
			simpleMode(s, true)
			s.stageStore = stagelabels.NewStore("", nil)
			it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: parkedHead, BaseRef: "main",
				Stage: stagelabels.ReturnedToContributor.Number(), Reason: stagelabels.LaneReasonConflicting}
			if tc.edit != nil {
				tc.edit(&it)
			}
			tc.pr.Repo, tc.pr.Number, tc.pr.HeadSHA = it.Repo, it.Number, it.Head
			setListedPR(s, tc.pr)
			key := stagelabels.Key(it.Repo, it.Number)
			s.stageStore.ObserveHead(key, it.Head, stagelabels.ReturnedToContributor, it.Reason)
			s.stageStore.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: it.Head, Count: config.SimpleWorkflowMaxUnmovedTurns, At: time.Now(), PushChecked: true})
			if tc.workflows {
				s.contributeHub.stageStore = s.stageStore
				s.stageStore.SetLentPushWorkflows(key, stagelabels.LentPushWorkflows{Head: it.Head, At: time.Now()})
			}

			if v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()); v.admitted || (v.withheldReason == completionVerdictNeedsDecision) != tc.parks {
				t.Fatalf("verdict = %+v, want a question = %v", v, tc.parks)
			}
			s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, time.Now())
			if got := fake.record(); (len(got) > 0) != tc.parks {
				t.Fatalf("forge writes = %v, want a park = %v", got, tc.parks)
			}
			// A later defect on the same head gets its own turns.
			if rec, _ := s.stageStore.Get(key); !tc.parks && rec.ReworkRequeue.Count != 0 {
				t.Fatalf("spent turns = %d, want them cleared", rec.ReworkRequeue.Count)
			}
		})
	}
}
