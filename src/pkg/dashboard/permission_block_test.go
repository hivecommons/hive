package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

const permTestHead = "ccc3333ccc3333ccc3333ccc3333ccc3333ccc33"

// permTestRow is an approved pull request with one red check.
func permTestRow(edit func(*StageTrackerItem)) StageTrackerItem {
	return rowPR(reviewStateApproved, func(it *StageTrackerItem) {
		it.Repo, it.Number, it.Head = "acme/api", 507, permTestHead
		it.URL = "https://github.com/acme/api/pull/507"
		it.CIActivity = &StageTrackerActivity{Head: permTestHead, State: "failing", ChecksFailing: []string{"unit"}, ChecksFailed: 1, ChecksTotal: 9}
		it.ReviewActivity.Head = permTestHead
		edit(it)
	})
}

// hivecommons/crux#507 read "PR in progress, blocked" and named neither the
// permission, nor the repository, nor a way out.
func TestARowThatNeedsARerunNamesThePermissionAndOffersIt(t *testing.T) {
	for _, tc := range []struct {
		why   ghpkg.CIRerunNoWay
		runID int64
		want  []string
		url   string
	}{
		{ghpkg.CIRerunNoWayNoWorkflow, 42, []string{"the repository has no re-run workflow", "add .github/workflows/ci-rerun-request.yml"}, "https://github.com/acme/api/actions/runs/42"},
		{ghpkg.CIRerunNoWayWorkflowDisabled, 42, []string{"is disabled", "enable its"}, "https://github.com/acme/api/actions/runs/42"},
		{ghpkg.CIRerunNoWayUnanswered, 0, []string{"did not answer"}, "https://github.com/acme/api/pull/507/checks"},
		{"", 0, nil, "https://github.com/acme/api/pull/507/checks"},
	} {
		t.Run(string(tc.why), func(t *testing.T) {
			t.Cleanup(func() { ghpkg.ClearCIRerunRefused("acme/api", 507) })
			ghpkg.NoteCIRerunRefused("acme/api", 507, permTestHead, tc.why, tc.runID)
			it := permTestRow(func(it *StageTrackerItem) { it.rerunRefused = true })
			eachRuleMode(t, "row", it, func(s StageTrackerSimple) string {
				if s.Stage != simpleStageCI || s.Fact != simpleFactNeedsRerun || s.Word != "" || s.Marker != "" || s.NeedsDecision {
					return "want the CI stage and no bare blocked"
				}
				if s.Rerun == nil || s.Rerun.URL != tc.url {
					return "want the button to open " + tc.url
				}
				for _, want := range append([]string{"Blocked: the hive is not allowed to re-run CI on acme/api", "read-only access to Actions", "press Re-run on GitHub", "grant the App Actions write"}, tc.want...) {
					if !strings.Contains(s.Outcome.Line, want) {
						return "the line does not say " + want + ": " + s.Outcome.Line
					}
				}
				return ""
			})
		})
	}
}

// The same rule for a pull request branch the hive may not push to, and for a
// merge it may not make.
func TestOtherPermissionBlocksNameThePermissionToo(t *testing.T) {
	s := &Server{}
	for reason, want := range map[string]string{
		prstage.AutoMergeReasonForkNotEditable: "Blocked: the hive is not allowed to push to this pull request's branch on acme/api (the branch is on a fork that does not allow edits by maintainers). " +
			"To unblock it, ask its author to tick Allow edits by maintainers, or ask its author to push the change.",
		prstage.StageReasonUnauthorizedPrefix + prstage.UnauthorizedStepMergeWorkflowPath: "Blocked: the hive is not allowed to merge a change to workflow files on acme/api (its GitHub App has no Workflows write access there). " +
			"To unblock it, merge it on GitHub, or grant the App Workflows write.",
		prstage.StageReasonUnauthorizedPrefix + prstage.UnauthorizedStepApproveWorkflowRuns: "Blocked: the hive is not allowed to start the CI runs GitHub is holding on acme/api (its GitHub App has read-only access to Actions there). " +
			"To unblock it, press Approve and run on the pull request, or grant the App Actions write.",
	} {
		it := permTestRow(func(it *StageTrackerItem) { it.Reason = reason })
		p := s.stageTrackerPermissionBlock(it)
		if p == nil || p.sentence() != want {
			t.Fatalf("%s: got %+v, want %q", reason, p, want)
		}
		for _, state := range []askpolicy.State{askpolicy.StateAsks, askpolicy.StateOwnerWait, askpolicy.StateStuck} {
			row := StageTrackerSimple{Why: "old", Outcome: &StageTrackerOutcome{State: string(state), Line: "old"}}
			if stageTrackerSayPermission(&row, p); row.Outcome.Line != want {
				t.Errorf("%s in %s: hover = %q, want the whole sentence", reason, state, row.Outcome.Line)
			}
		}
		moving := StageTrackerSimple{Why: "old", Outcome: &StageTrackerOutcome{State: string(askpolicy.StateMoving), Line: "old"}}
		if stageTrackerSayPermission(&moving, p); moving.Outcome.Line != "old" {
			t.Errorf("%s: a row the hive is moving was called blocked", reason)
		}
	}
	if p := s.stageTrackerPermissionBlock(permTestRow(func(it *StageTrackerItem) { it.Reason = "required-check-failing:unit" })); p != nil {
		t.Fatalf("a red check is no missing permission: %+v", p)
	}
}

// A check that failed again after a re-run is a worker's, not a question.
func TestAFailureThatCameBackAsksForNoRerun(t *testing.T) {
	const number = 508
	s := &Server{}
	it := permTestRow(func(it *StageTrackerItem) {
		it.Number, it.Reason = number, prstage.StageReasonUnauthorizedPrefix+prstage.UnauthorizedStepRerunCI
	})
	if !s.rerunRefusedOnHead(it) {
		t.Fatal("setup: want a refused re-run")
	}
	ghpkg.NoteCIFailedAgain("acme/api", number, permTestHead, []string{"unit"})
	if s.rerunRefusedOnHead(it) || s.ciRerunRefused(it, "acme/api") {
		t.Fatal("the same check failed twice, and a person is still asked for a re-run")
	}
	it.Head = strings.Repeat("d", len(permTestHead))
	it.CIActivity.Head, it.ReviewActivity.Head = it.Head, it.Head
	if !s.rerunRefusedOnHead(it) {
		t.Fatal("a new head starts over")
	}
}
