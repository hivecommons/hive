package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/cistatus"
	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#27601: Danathar/exult#625 (2026-12-26). The stall
// fallback added needs-human for `required-check-pending:E2E (tools)` at
// 20:52:03Z while two required checks waited for a runner. Both had passed by
// 20:55:31Z.
func stallFallbackRequiredCheckItem(state string) (StageTrackerItem, time.Time) {
	now := time.Date(2026, 12, 26, 20, 52, 3, 0, time.UTC)
	newest := time.Date(2026, 12, 26, 20, 50, 21, 0, time.UTC)
	head := "5edc89ed4c5383ad9b3d7b995f4c1dccc8433aec"
	return StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 625, Head: head,
		CIActivity: &StageTrackerActivity{Head: head, State: state, Active: true, Since: &newest,
			ChecksTotal: 7, ChecksPassed: 5, ChecksPending: []string{"Unit tests (gcc)", "E2E (tools)"}}}, now
}

const stallFallbackRequiredCheckReason = humanNeedReasonCheckPendingPrefix + "E2E (tools)"

func TestStallFallbackWaitsOnANamedRequiredCheck(t *testing.T) {
	for _, state := range []string{"running", "queued"} {
		it, now := stallFallbackRequiredCheckItem(state)
		if !stallFallbackWaitsOnActiveCI(it, stallFallbackRequiredCheckReason, now) {
			t.Errorf("required check %s: stallFallbackWaitsOnActiveCI = false, want true", state)
		}
	}
}

// A named required check that is red, stuck, too old or on another head still
// reaches a person.
func TestStallFallbackStillEscalatesAStuckRequiredCheck(t *testing.T) {
	_, now := stallFallbackRequiredCheckItem("queued")
	old := now.Add(-trackerCheckStuckAfter() - time.Minute)
	cases := []struct {
		name string
		edit func(*StageTrackerItem)
	}{
		{"no CI activity", func(it *StageTrackerItem) { it.CIActivity = nil }},
		{"no head on the row", func(it *StageTrackerItem) { it.Head = "" }},
		{"activity for an older head", func(it *StageTrackerItem) { it.CIActivity.Head = "bd5994cc8b46ce4067990debd6f920bef1e27635" }},
		{"the check never reported", func(it *StageTrackerItem) { it.CIActivity.State, it.CIActivity.Active = "missing", false }},
		{"not active", func(it *StageTrackerItem) { it.CIActivity.Active = false }},
		{"a required check already red", func(it *StageTrackerItem) { it.CIActivity.ChecksFailed = 1 }},
		{"a check stuck", func(it *StageTrackerItem) { it.CIActivity.ChecksStuck = []string{"E2E (tools)"} }},
		{"no start time", func(it *StageTrackerItem) { it.CIActivity.Since = nil }},
		{"nothing moved for the stuck window", func(it *StageTrackerItem) { it.CIActivity.Since = &old }},
	}
	for _, c := range cases {
		it, _ := stallFallbackRequiredCheckItem("queued")
		c.edit(&it)
		if stallFallbackWaitsOnActiveCI(it, stallFallbackRequiredCheckReason, now) {
			t.Errorf("%s: stallFallbackWaitsOnActiveCI = true, want false", c.name)
		}
	}
}

// hivecommons/hive#29146: Danathar/dakota-kde#55 (2026-12-31). The required
// check is the last job of its workflow, so it does not exist while the build
// jobs before it run. The fallback asked a person at 06:08:17Z; build_core had
// been running since 03:34:08Z and passed at 08:23:08Z.
func TestStallFallbackWaitsForTheJobsBeforeARequiredCheck(t *testing.T) {
	now := time.Date(2026, 12, 31, 6, 8, 17, 0, time.UTC)
	started := time.Date(2026, 12, 31, 3, 34, 8, 0, time.UTC)
	const head = "f7af15e"
	const reason = cistatus.RequiredCheckMissingPrefix + "Image gate"
	cases := []struct {
		name   string
		reason string
		edit   func(*github.PullRequest)
		want   bool
	}{
		{"a build job is running", reason, func(*github.PullRequest) {}, true},
		{"a build job is queued", reason, func(pr *github.PullRequest) { pr.CIActivity.Checks[1].State = "queued" }, true},
		{"every run has finished and the check never came", reason, func(pr *github.PullRequest) {
			pr.CIActivity.Checks[1].State, pr.CIActivity.Checks[1].Conclusion = "completed", "success"
		}, false},
		{"a check on the head is red", reason, func(pr *github.PullRequest) { pr.CIStatus, pr.FailingChecks = "failure", []string{"lint"} }, false},
		{"the job is past GitHub's time limit", reason, func(pr *github.PullRequest) {
			old := now.Add(-stallFallbackJobLimit - time.Minute)
			pr.CIActivity.Checks[1].Since = &old
		}, false},
		{"only a commit status is pending", reason, func(pr *github.PullRequest) { pr.CIActivity.Checks[1].Kind = "commit_status" }, false},
		{"GitHub holds the runs for approval", reason, func(pr *github.PullRequest) {
			pr.CIActivity.WorkflowApproval = &github.PRWorkflowApproval{Pending: 1}
		}, false},
		{"the checks are another head's", reason, func(pr *github.PullRequest) { pr.CIActivity.Head = "0000000" }, false},
		{"no workflow publishes the check", cistatus.RequiredCheckMissingUnpublishedPrefix + "Image gate", func(*github.PullRequest) {}, false},
	}
	for _, c := range cases {
		pr := github.PullRequest{Repo: "o/r", Number: 55, HeadSHA: head, CIStatus: "pending", CIActivity: &github.PRCIActivity{Head: head, Checks: []github.PRActivityCheck{
			{Name: "lint", State: "completed", Conclusion: "success", Since: &now},
			{Name: "build_core", State: "in_progress", Since: &started},
		}}}
		c.edit(&pr)
		it := StageTrackerItem{Kind: "pr", Repo: pr.Repo, Number: pr.Number, Head: head, ciRed: len(pr.FailingChecks) > 0, ciJobSince: stageTrackerJobSince(pr)}
		if got := stallFallbackWaitsOnActiveCI(it, c.reason, now); got != c.want {
			t.Errorf("%s: stallFallbackWaitsOnActiveCI = %v, want %v", c.name, got, c.want)
		}
	}
}
