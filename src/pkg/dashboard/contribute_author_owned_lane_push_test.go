package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26558: a hive-authored row at 070 keeps push.state "pushed"
// until its head changes, and the shared lane read that as "CI is still
// running" however long ago the run had finished. The CI reading here comes
// from the raw checks, so Prow's permanently pending tide status is covered on
// the way.
func TestHiveAuthoredReworkLanePushedHeadFollowsItsCI(t *testing.T) {
	const head, olderHead = "abc", "old"
	s, _ := hiveReworkTestServer(t, nil)
	now := time.Now()
	pushedAt := now.Add(-10 * time.Hour)
	beforePush, afterPush := pushedAt.Add(-time.Hour), pushedAt.Add(time.Hour)

	done := func(name, conclusion string) github.PRActivityCheck {
		return github.PRActivityCheck{Name: name, State: "completed", Conclusion: conclusion, Head: head}
	}
	running := github.PRActivityCheck{Name: "test", State: "in_progress", Head: head}
	tide := github.PRActivityCheck{Name: "tide", State: "pending", Kind: "commit_status", Head: head}
	green, red, skipped := done("build", "success"), done("lint", "failure"), done("docs", "skipped")

	changesOn := func(h string) *StageTrackerActivity {
		return &StageTrackerActivity{Head: h, State: "changes_requested"}
	}
	const admitted = ""
	for _, tc := range []struct {
		name       string
		checks     []github.PRActivityCheck
		review     *StageTrackerActivity
		reason     string
		stageSince time.Time
		want       string
	}{
		{name: "tide pending, green, changes requested on the head", checks: []github.PRActivityCheck{green, skipped, tide}, review: changesOn(head), want: admitted},
		{name: "tide pending, green, no answer yet", checks: []github.PRActivityCheck{green, skipped, tide}, want: stageTrackerLaneHeldPushReview},
		{name: "tide pending, one red", checks: []github.PRActivityCheck{green, red, tide}, want: admitted},
		{name: "all complete, red", checks: []github.PRActivityCheck{green, red}, want: admitted},
		{name: "genuinely running", checks: []github.PRActivityCheck{green, running, tide}, want: stageTrackerAdoptHeldCI},
		{name: "running with one already red", checks: []github.PRActivityCheck{red, running}, want: stageTrackerAdoptHeldCI},
		{name: "running, changes requested on the head", checks: []github.PRActivityCheck{green, running}, review: changesOn(head), want: stageTrackerAdoptHeldCI},
		{name: "only tide has reported", checks: []github.PRActivityCheck{tide}, want: stageTrackerAdoptHeldCI},
		{name: "changes requested on an older head", checks: []github.PRActivityCheck{green}, review: changesOn(olderHead), want: stageTrackerLaneHeldPushReview},
		{name: "returned for changes after the push", checks: []github.PRActivityCheck{green}, reason: stagelabels.LaneReasonHumanChangesRequested, stageSince: afterPush, want: admitted},
		{name: "changes asked for before the push", checks: []github.PRActivityCheck{green}, reason: stagelabels.LaneReasonHumanChangesRequested, stageSince: beforePush, want: stageTrackerLaneHeldPushReview},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ci := stageTrackerCIActivity(github.PullRequest{HeadSHA: head, CIActivity: &github.PRCIActivity{
				Head: head, Source: "github-check-runs", ObservedAt: &now, Checks: tc.checks}}, now)
			since := tc.stageSince
			if since.IsZero() {
				since = beforePush
			}
			it := StageTrackerItem{Kind: "pr", Repo: oneFixerRepo, Number: 27000, Author: hiveReworkBot, AuthorKind: authorKindHive,
				Head: head, Stage: stagelabels.Fixing.Number(), StageSince: &since, Reason: tc.reason,
				CIActivity: ci, ReviewActivity: tc.review,
				Push: &StageTrackerPush{State: pushStatePushed, Login: hiveReworkBot, Sha: head, Since: &pushedAt}}
			v := s.authorOwnedReworkLaneVerdict(it, "scanner", s.stageTrackerPresence(), s.clankerLaneClaims())
			if tc.want == admitted {
				if !v.admitted {
					t.Fatalf("verdict %+v, want admitted (ci %+v)", v, ci)
				}
				return
			}
			if v.admitted || v.withheldReason != withheldReasonInFlight || v.detail != tc.want {
				t.Fatalf("verdict %+v, want withheld in_flight with %q (ci %+v)", v, tc.want, ci)
			}
		})
	}
}

// No CI reading for the pushed head is no evidence that its run finished, and
// same-head checks running again (push state "checking") are in CI by
// definition.
func TestLanePushHoldWithoutAReadingOfTheHead(t *testing.T) {
	red := func(head string) *StageTrackerActivity {
		return &StageTrackerActivity{Head: head, State: "unknown", ChecksTotal: 1, ChecksFailed: 1}
	}
	for name, it := range map[string]StageTrackerItem{
		"no reading":            {Head: "abc", Push: &StageTrackerPush{State: pushStatePushed}},
		"reading of older head": {Head: "abc", Push: &StageTrackerPush{State: pushStatePushed}, CIActivity: red("old")},
		"reading with no head":  {Head: "abc", Push: &StageTrackerPush{State: pushStatePushed}, CIActivity: red("")},
		"checking again":        {Head: "abc", Push: &StageTrackerPush{State: pushStateChecking}, CIActivity: red("abc")},
	} {
		if got := stageTrackerAuthorOwnedLaneHold(it); got != stageTrackerAdoptHeldCI {
			t.Errorf("%s: hold = %q, want %q", name, got, stageTrackerAdoptHeldCI)
		}
	}
}
