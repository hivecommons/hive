package dashboard

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#22916: a required check whose workflow ended
// startup_failure on the head never reports. The CI track must read failing
// (not "hasn't reported yet"), name the workflow and link its run, and must
// not hold the PR's decision behind "CI running".
func startupFailurePR(now time.Time, statusesKnown bool, startup []github.PRWorkflowStartupFailure) github.PullRequest {
	pr, _, _ := trackerActivityFixture(now)
	done := func(name string) github.PRActivityCheck {
		return github.PRActivityCheck{Name: name, State: "completed", Conclusion: "success"}
	}
	pr.CIActivity = &github.PRCIActivity{Head: pr.HeadSHA, Source: "github-check-runs", ObservedAt: &now, StatusesKnown: statusesKnown,
		RequiredSource: "protection", RequiredKnown: true, Required: []string{"Canary", "Unit tests", "Runtime contract"},
		RequiredChecks: []github.PRRequiredCheck{{Name: "Canary", AppKnown: true}, {Name: "Unit tests", AppKnown: true}, {Name: "Runtime contract", AppKnown: true}},
		Checks:         []github.PRActivityCheck{done("Unit tests"), done("Runtime contract")}, WorkflowStartupFailures: startup}
	return pr
}

func TestStageTrackerCIStartupFailureReadsFailing(t *testing.T) {
	now := time.Date(2026, 12, 11, 1, 19, 0, 0, time.UTC)
	at := now.Add(-7 * 24 * time.Hour)
	startup := []github.PRWorkflowStartupFailure{{RunID: 47254278080, Name: "Canary", Path: ".github/workflows/canary.yml", Event: "pull_request",
		URL: "https://github.com/o/r/actions/runs/47254278080", At: &at}}
	for _, statusesKnown := range []bool{true, false} {
		got := stageTrackerCIActivity(startupFailurePR(now, statusesKnown, startup), now)
		if got.State != "failing" {
			t.Fatalf("statuses_known=%v: state = %q (%s), want failing", statusesKnown, got.State, got.Caption)
		}
		if !strings.Contains(got.Caption, "failed to start") || strings.Contains(got.Caption, "hasn't reported") {
			t.Fatalf("caption = %q", got.Caption)
		}
		if !strings.Contains(got.Detail, "Canary (.github/workflows/canary.yml)") || !strings.Contains(got.Detail, "startup_failure") || !strings.Contains(got.Detail, "check Canary will never report") {
			t.Fatalf("detail = %q", got.Detail)
		}
		if got.URL != startup[0].URL || got.Since == nil || !got.Since.Equal(at) {
			t.Fatalf("url/since = %q/%v", got.URL, got.Since)
		}
		if got.ChecksFailed != 1 || !slices.Equal(got.ChecksFailing, []string{"Canary"}) || len(got.ChecksPending) != 0 || got.ChecksPassed != 2 || got.ChecksTotal != 3 {
			t.Fatalf("tally = %+v", got)
		}
		if got.Active {
			t.Fatal("a failing track is not active")
		}

		it := StageTrackerItem{Repo: "o/r", Number: 1271, Kind: "pr", Stage: 85, Head: "head", Modifiers: []string{modNeedsDecision}, CIActivity: got,
			DecisionNeeded: &StageTrackerDecision{Options: []StageTrackerDecisionOption{
				{Action: decisionActionApprove, Enabled: true}, {Action: decisionActionDelegate, Enabled: true}, {Action: decisionActionDirection, Enabled: true},
			}}}
		items := []StageTrackerItem{it}
		stageTrackerResolveMidFlight(items)
		if items[0].MidFlight != nil {
			t.Fatalf("a head whose required workflow failed to start is not mid-flight: %+v", items[0].MidFlight)
		}
		for _, o := range items[0].DecisionNeeded.Options {
			if !o.Enabled {
				t.Fatalf("option %s disabled: %s", o.Action, o.ReasonIfDisabled)
			}
		}
	}
}

func TestStageTrackerCIStartupFailureLeavesOtherStatesAlone(t *testing.T) {
	now := time.Date(2026, 12, 11, 1, 19, 0, 0, time.UTC)
	startup := []github.PRWorkflowStartupFailure{{RunID: 1, Name: "Canary"}}

	// Without startup-failure evidence the unreported check keeps waiting.
	if got := stageTrackerCIActivity(startupFailurePR(now, true, nil), now); got.State != "missing" || !strings.Contains(got.Caption, "hasn't reported") {
		t.Fatalf("no evidence: %q %q", got.State, got.Caption)
	}
	// Runs held behind the approve-workflows gate keep the waiting state.
	held := startupFailurePR(now, true, startup)
	held.CIActivity.WorkflowApproval = &github.PRWorkflowApproval{Pending: 1, RunIDs: []int64{2}}
	if got := stageTrackerCIActivity(held, now); got.State != "missing" {
		t.Fatalf("approval-held: %q %q", got.State, got.Caption)
	}
	// Every required check reported green: a startup failure elsewhere does
	// not turn a green head red.
	green := startupFailurePR(now, true, startup)
	green.CIActivity.Checks = append(green.CIActivity.Checks, github.PRActivityCheck{Name: "Canary", State: "completed", Conclusion: "success"})
	if got := stageTrackerCIActivity(green, now); got.State != "passing" {
		t.Fatalf("green: %q %q", got.State, got.Caption)
	}
	// Checks still running on the head: motion leads.
	running := startupFailurePR(now, true, startup)
	running.CIActivity.Checks[0] = github.PRActivityCheck{Name: "Unit tests", State: "in_progress"}
	if got := stageTrackerCIActivity(running, now); got.State != "running" {
		t.Fatalf("running: %q %q", got.State, got.Caption)
	}
}
