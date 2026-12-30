package github

import (
	"log/slog"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

func TestIsTrainPullRequestNeedsTheRepositorysOwnTrainBranch(t *testing.T) {
	for _, tc := range []struct {
		pr   PullRequest
		want bool
	}{
		{PullRequest{HeadRef: TrainPRBranchName("release/1", 10)}, true},
		{PullRequest{HeadRef: TrainPRBranchName("v6", 10), FromFork: true}, false},
		{PullRequest{HeadRef: "fix/hive-train-pr/10"}, false},
		{PullRequest{}, false},
	} {
		if got := tc.pr.IsTrainPullRequest(); got != tc.want {
			t.Errorf("IsTrainPullRequest(%q fork=%v) = %v, want %v", tc.pr.HeadRef, tc.pr.FromFork, got, tc.want)
		}
	}
}

// After a restart the engine has no record of the open train yet; the webhook
// still tells one by its branch (hivecommons/hive#28351).
func TestWebhookCIFailureNamesATrainByItsBranch(t *testing.T) {
	t.Cleanup(resetPRDetailCacheForTest(nil, 0))
	t.Cleanup(ResetWebhookTrackerForTest())
	c := NewClientForTest("http://127.0.0.1:1", "acme", []string{"widgets"}, slog.New(slog.DiscardHandler))
	c.SetAppBotLogin("hive-bot[bot]")
	for number, head := range map[int][2]string{41: {"feedface", TrainPRBranchName("main", 10)}, 42: {"c0ffee", "hive/fix"}} {
		sharedPRDetailCache.put("acme/widgets", number, &gh.PullRequest{
			Number: gh.Ptr(number), State: gh.Ptr("open"), User: &gh.User{Login: gh.Ptr("hive-bot[bot]")},
			Head: &gh.PullRequestBranch{SHA: gh.Ptr(head[0]), Ref: gh.Ptr(head[1])}, Base: &gh.PullRequestBranch{Ref: gh.Ptr("main")},
		})
	}
	for sha, want := range map[string]bool{"feedface": true, "c0ffee": false} {
		res, err := c.HandleWebhookEvent("status", []byte(`{"sha":"`+sha+`","state":"failure","context":"ci/test","repository":{"full_name":"acme/widgets"}}`))
		if err != nil || res.CIFailure == nil || len(res.CIFailure.PRs) != 1 {
			t.Fatalf("head %s: result = %+v err = %v, want one pull request", sha, res.CIFailure, err)
		}
		if got := res.CIFailure.PRs[0].Train; got != want {
			t.Errorf("head %s: train = %v, want %v", sha, got, want)
		}
	}
}
