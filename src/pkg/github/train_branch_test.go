package github

import (
	"log/slog"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

func TestIsTrainBranchPRNeedsTheHiveOwnTrainBranch(t *testing.T) {
	for _, tc := range []struct {
		pr           PullRequest
		hiveAuthored bool
		want         bool
	}{
		{PullRequest{HeadRef: TrainPRBranchName("release/1", 10)}, true, true},
		{PullRequest{HeadRef: TrainPRBranchName("v6", 10), FromFork: true}, true, false},
		{PullRequest{HeadRef: "fix/hive-train-pr/10"}, true, false},
		{PullRequest{}, true, false},
		// The authorship test the webhook's Train flag also makes: a
		// person's pull request on a borrowed train branch name of the
		// repository itself is an ordinary one (hivecommons/hive#28351).
		{PullRequest{HeadRef: TrainPRBranchName("v6", 10)}, false, false},
	} {
		if got := tc.pr.IsTrainBranchPR(tc.hiveAuthored); got != tc.want {
			t.Errorf("IsTrainBranchPR(%q fork=%v, hiveAuthored=%v) = %v, want %v", tc.pr.HeadRef, tc.pr.FromFork, tc.hiveAuthored, got, tc.want)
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

// A fork that borrows the train name is not a train, whatever login opened
// it: the branch test asks for a head branch of the repository itself, the
// same way IsTrainBranchPR does (hivecommons/hive#28351).
func TestWebhookCIFailureIgnoresAForkThatBorrowsTheTrainName(t *testing.T) {
	t.Cleanup(resetPRDetailCacheForTest(nil, 0))
	t.Cleanup(ResetWebhookTrackerForTest())
	c := NewClientForTest("http://127.0.0.1:1", "acme", []string{"widgets"}, slog.New(slog.DiscardHandler))
	c.SetAppBotLogin("hive-bot[bot]")
	sharedPRDetailCache.put("acme/widgets", 44, &gh.PullRequest{
		Number: gh.Ptr(44), State: gh.Ptr("open"), User: &gh.User{Login: gh.Ptr("hive-bot[bot]")},
		Head: &gh.PullRequestBranch{SHA: gh.Ptr("deadbee"), Ref: gh.Ptr(TrainPRBranchName("main", 10)),
			Repo: &gh.Repository{FullName: gh.Ptr("hive-bot/widgets")}},
		Base: &gh.PullRequestBranch{Ref: gh.Ptr("main"), Repo: &gh.Repository{FullName: gh.Ptr("acme/widgets")}},
	})
	res, err := c.HandleWebhookEvent("status", []byte(`{"sha":"deadbee","state":"failure","context":"ci/test","repository":{"full_name":"acme/widgets"}}`))
	if err != nil || res.CIFailure == nil || len(res.CIFailure.PRs) != 1 {
		t.Fatalf("result = %+v err = %v, want one pull request", res.CIFailure, err)
	}
	if got := res.CIFailure.PRs[0].Train; got {
		t.Errorf("train = %v, want false: a fork that borrows the train name is an ordinary pull request", got)
	}
}

// The engine's record of trains is seeded from pull request bodies too, so a
// person's pull request whose body copied the train marker lands in it. That
// record alone must not quiet the failure kicks of a pull request the hive
// did not author (hivecommons/hive#28351).
func TestWebhookCIFailureRecordedTrainStillNeedsHiveAuthorship(t *testing.T) {
	t.Cleanup(resetPRDetailCacheForTest(nil, 0))
	t.Cleanup(ResetWebhookTrackerForTest())
	c := NewClientForTest("http://127.0.0.1:1", "acme", []string{"widgets"}, slog.New(slog.DiscardHandler))
	c.SetAppBotLogin("hive-bot[bot]")
	// A person's pull request, on an ordinary branch, whose body carried the
	// train marker into the engine's record.
	sharedPRDetailCache.put("acme/widgets", 43, &gh.PullRequest{
		Number: gh.Ptr(43), State: gh.Ptr("open"), User: &gh.User{Login: gh.Ptr("octocat")},
		Head: &gh.PullRequestBranch{SHA: gh.Ptr("badcafe"), Ref: gh.Ptr("octocat/fix")}, Base: &gh.PullRequestBranch{Ref: gh.Ptr("main")},
	})
	if !c.noteTrainPullRequest("acme/widgets", 43, "octocat/fix", "text\n"+trainPRBodyMark+`"v":1} -->`, false, false) {
		t.Fatal("the record was not seeded for the test")
	}
	res, err := c.HandleWebhookEvent("status", []byte(`{"sha":"badcafe","state":"failure","context":"ci/test","repository":{"full_name":"acme/widgets"}}`))
	if err != nil || res.CIFailure == nil || len(res.CIFailure.PRs) != 1 {
		t.Fatalf("result = %+v err = %v, want one pull request", res.CIFailure, err)
	}
	if got := res.CIFailure.PRs[0].Train; got {
		t.Errorf("train = %v, want false: a pull request the hive did not author is not a train", got)
	}
}

// The record is seeded from pull request bodies, and a lane's pull request is
// hive-authored: the marker pasted into a lane's own body must not quiet its
// CI-failure kick either — only a record the engine itself wrote, or a head
// branch in the reserved namespace, counts (hivecommons/hive#28351).
func TestWebhookCIFailureRecordedTrainNeedsTheEngineOwnRecord(t *testing.T) {
	t.Cleanup(resetPRDetailCacheForTest(nil, 0))
	t.Cleanup(ResetWebhookTrackerForTest())
	c := NewClientForTest("http://127.0.0.1:1", "acme", []string{"widgets"}, slog.New(slog.DiscardHandler))
	c.SetAppBotLogin("hive-bot[bot]")
	// The hive's own pull request, on an ordinary branch, whose body carried
	// the train marker into the engine's broad record.
	sharedPRDetailCache.put("acme/widgets", 46, &gh.PullRequest{
		Number: gh.Ptr(46), State: gh.Ptr("open"), User: &gh.User{Login: gh.Ptr("hive-bot[bot]")},
		Head: &gh.PullRequestBranch{SHA: gh.Ptr("f00dbadc"), Ref: gh.Ptr("hive-bot/fix")}, Base: &gh.PullRequestBranch{Ref: gh.Ptr("main")},
	})
	if !c.noteTrainPullRequest("acme/widgets", 46, "hive-bot/fix", "text\n"+trainPRBodyMark+`"v":1} -->`, true, false) {
		t.Fatal("the record was not seeded for the test")
	}
	if c.IsEngineTrainPullRequest("acme/widgets", 46) {
		t.Fatal("a body marker alone seeded the engine's own record")
	}
	res, err := c.HandleWebhookEvent("status", []byte(`{"sha":"f00dbadc","state":"failure","context":"ci/test","repository":{"full_name":"acme/widgets"}}`))
	if err != nil || res.CIFailure == nil || len(res.CIFailure.PRs) != 1 {
		t.Fatalf("result = %+v err = %v, want one pull request", res.CIFailure, err)
	}
	if got := res.CIFailure.PRs[0].Train; got {
		t.Errorf("train = %v, want false: a body marker the lane itself wrote buys no train", got)
	}
	// The engine's own record still names the train, and so does a head
	// branch in the reserved namespace.
	c.SetOpenTrain("acme/widgets", "main", 46, nil)
	if !c.IsEngineTrainPullRequest("acme/widgets", 46) {
		t.Fatal("SetOpenTrain did not seed the engine's own record")
	}
	res, err = c.HandleWebhookEvent("status", []byte(`{"sha":"f00dbadc","state":"failure","context":"ci/test","repository":{"full_name":"acme/widgets"}}`))
	if err != nil || res.CIFailure == nil || len(res.CIFailure.PRs) != 1 {
		t.Fatalf("result = %+v err = %v, want one pull request", res.CIFailure, err)
	}
	if got := res.CIFailure.PRs[0].Train; !got {
		t.Errorf("train = %v, want true: the engine's own record still names the train", got)
	}
}

// The engine-vouched record is seeded from the head branch the webhook
// refresh reads on every pull request, so the reserved namespace alone must
// not be enough: only the hive's own same-repository pull request seeds it.
// A person's pull request on a borrowed name of the repository itself, and a
// fork's, stay ordinary ones whose CI-failure kick still fires
// (hivecommons/hive#28351).
func TestEngineTrainRecordNeedsTheHiveOwnPullRequest(t *testing.T) {
	c := NewClientForTest("http://127.0.0.1:1", "acme", []string{"widgets"}, slog.New(slog.DiscardHandler))
	c.SetAppBotLogin("hive-bot[bot]")
	// A person's pull request on a borrowed train branch name of the
	// repository itself: the broad record yes, the engine's own no.
	if !c.noteTrainPullRequest("acme/widgets", 47, TrainPRBranchName("main", 10), "", false, false) {
		t.Fatal("the broad record was not seeded for the test")
	}
	if c.IsEngineTrainPullRequest("acme/widgets", 47) {
		t.Error("a person's pull request on a borrowed name seeded the engine's own record")
	}
	// A fork's pull request whose fork branch borrows the name, whatever
	// login opened it: same answer.
	if !c.noteTrainPullRequest("acme/widgets", 48, TrainPRBranchName("main", 10), "", true, true) {
		t.Fatal("the broad record was not seeded for the test")
	}
	if c.IsEngineTrainPullRequest("acme/widgets", 48) {
		t.Error("a fork's pull request on a borrowed name seeded the engine's own record")
	}
	// The hive's own pull request in the repository still seeds it, and so
	// does the engine's own SetOpenTrain record.
	if !c.noteTrainPullRequest("acme/widgets", 49, TrainPRBranchName("main", 10), "", true, false) {
		t.Fatal("the broad record was not seeded for the test")
	}
	if !c.IsEngineTrainPullRequest("acme/widgets", 49) {
		t.Error("the hive's own pull request on a train branch did not seed the engine's own record")
	}
}

// The person's and the fork's borrowed name above must not quiet the webhook's
// CI-failure reaction either: the kick on their failed checks still fires
// (hivecommons/hive#28351).
func TestWebhookCIFailureKicksABorrowedTrainName(t *testing.T) {
	t.Cleanup(resetPRDetailCacheForTest(nil, 0))
	t.Cleanup(ResetWebhookTrackerForTest())
	c := NewClientForTest("http://127.0.0.1:1", "acme", []string{"widgets"}, slog.New(slog.DiscardHandler))
	c.SetAppBotLogin("hive-bot[bot]")
	// A person's pull request on a branch that borrows the reserved name, as
	// the webhook item refresh would see it.
	sharedPRDetailCache.put("acme/widgets", 50, &gh.PullRequest{
		Number: gh.Ptr(50), State: gh.Ptr("open"), User: &gh.User{Login: gh.Ptr("octocat")},
		Head: &gh.PullRequestBranch{SHA: gh.Ptr("50badcafe"), Ref: gh.Ptr(TrainPRBranchName("main", 10))},
		Base: &gh.PullRequestBranch{Ref: gh.Ptr("main")},
	})
	c.noteTrainPullRequest("acme/widgets", 50, TrainPRBranchName("main", 10), "", false, false)
	res, err := c.HandleWebhookEvent("status", []byte(`{"sha":"50badcafe","state":"failure","context":"ci/test","repository":{"full_name":"acme/widgets"}}`))
	if err != nil || res.CIFailure == nil || len(res.CIFailure.PRs) != 1 {
		t.Fatalf("result = %+v err = %v, want one pull request", res.CIFailure, err)
	}
	if got := res.CIFailure.PRs[0].Train; got {
		t.Errorf("train = %v, want false: a person's pull request on a borrowed name is an ordinary one", got)
	}
}

// The train refusal texts and the branch prefix are pinned exactly because
// crux/proxy repeats them (trainBranchRefusalText and trainPRBranchPrefix in
// push_person_pr.go) and cannot import this package: each side's test holds
// its copy still, so a change on one side shows as a diff against the
// other's pin (hivecommons/hive#28351).
func TestTrainBranchRefusalTextAndPrefixArePinned(t *testing.T) {
	if TrainPRBranchPrefix != "hive-train-pr/" {
		t.Errorf("TrainPRBranchPrefix = %q, want the crux/proxy copy's hive-train-pr/", TrainPRBranchPrefix)
	}
	if got, want := TrainPRBranchPushRefusal(TrainPRBranchName("v6", 10)),
		`branch "hive-train-pr/v6/10" is a merge train's own branch and only the merge engine writes it: a push there closes the train. Push the fix to the branch of the pull request that causes the failure`; got != want {
		t.Errorf("push refusal = %q, want %q", got, want)
	}
	if got, want := TrainBranchMergeRefusal(300, TrainPRBranchName("v6", 10)),
		`#300 is based on hive-train-pr/v6/10, a merge train's own branch and only the merge engine writes it: a merge there closes the train. The fix belongs on the branch of the pull request that causes the failure`; got != want {
		t.Errorf("merge refusal = %q, want %q", got, want)
	}
}
