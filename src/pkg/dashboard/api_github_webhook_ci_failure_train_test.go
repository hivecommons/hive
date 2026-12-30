package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// A failed check on a merge train's own pull request kicks nobody: a fix pushed
// to the train closes it (hivecommons/hive#28351).
func TestGitHubWebhookCIFailure_TrainKicksNobody(t *testing.T) {
	t.Setenv(githubWebhookSecretEnvVar, "s3cr3t")
	t.Cleanup(github.ResetCIFailureSignalsForTest(func() time.Time { return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) }))
	t.Cleanup(github.ResetWebhookTrackerForTest())
	s, kicks, nudges := seedCIFailureWebhookServer(t)
	s.deps.GHClient.SetOpenTrain("webhookorg/webhookrepo", "main", 41, map[int]string{42: "c0ffee"})

	got := postCIFailure(t, s, "check_run", checkRunFailureBody("feedface", "coverage"))
	if len(got) != 1 || got[0].Number != 41 || got[0].Outcome != ciFailureTrainOutcome {
		t.Fatalf("reaction = %+v, want the train left to the merge engine", got)
	}
	if len(*kicks) != 0 || len(*nudges) != 0 {
		t.Fatalf("kicks = %v nudges = %v, want none", *kicks, *nudges)
	}
}
