package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/github"
)

// A check red for the pull request's own state is not counted as a shared
// failure, while another check red on the same rows still is
// (hivecommons/hive#27963).
func TestStageTrackerSharedCIFailuresSkipsAPullRequestsOwnVerdict(t *testing.T) {
	const held = "native-queue-policy: Unhandled error: Error: #7 is held by label needs-human; not eligible for admission (PR state, not a CI failure: re-evaluated on the next synchronize, ready_for_review or hold-label change)"
	row := func(number int, failing ...string) StageTrackerItem {
		pr := github.PullRequest{FailingChecks: failing, CIFailureAnnotations: held + "\ntest: TestBoot failed"}
		return StageTrackerItem{Kind: "pr", Repo: "acme/widget", Number: number,
			CIActivity:          &StageTrackerActivity{ChecksFailing: failing},
			CIFailingSignatures: stageTrackerFailingSignatures(pr)}
	}
	items := []StageTrackerItem{
		row(1, "native-queue-policy", "test"),
		row(2, "native-queue-policy", "test"),
		row(3, "native-queue-policy", "test"),
	}

	shared := stageTrackerSharedCIFailures(items, 3)
	if got := askpolicy.OnlySharedCIFailures(stageTrackerFailingChecks(items[0]), shared); got != "test" {
		t.Fatalf("shared wait = %q (groups %v), want test", got, shared)
	}
	alone := row(4, "native-queue-policy")
	if got := askpolicy.OnlySharedCIFailures(stageTrackerFailingChecks(alone), shared); got != "" {
		t.Fatalf("shared wait = %q for a row red only on its own verdict, want none", got)
	}
}
