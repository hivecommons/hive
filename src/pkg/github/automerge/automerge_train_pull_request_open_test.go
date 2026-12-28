package automerge

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/effects"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/prgate"
)

// hivecommons/hive#26761: while a train pull request is open the hive must
// not merge or refresh its members itself, must check on the train every
// pass, and must open it with a title the repository's checks accept.

func trainPRHeldPR(number int, head string) *gh.PullRequest {
	pr := trainPRMemberPR(number, head)
	pr.MergeableState = gh.Ptr("behind")
	return pr
}

func TestTrainPRMembersAreParkedNotMergedOrRefreshed(t *testing.T) {
	c, _, plan, _, _ := trainPRReconcileFixture(t, trainPRPending, 10, 11)
	c.requireCurrentBase = func(string) bool { return true }
	const want = "train-pr:open#500:2/2"

	member := trainPRHeldPR(11, trainPRSHA(11))
	if got := c.prefilterSelfAuthoredPRIn("acme", "widget", member); got != want {
		t.Fatalf("lane verdict of a member = %q, want %q", got, want)
	}
	// The member's sibling lost its seat, so the batch bypass no longer
	// covers it: this is how a member was refreshed.
	lone := &mergeTrainPlan{lane: plan.lane, displayRepo: plan.displayRepo, owner: plan.owner, repo: plan.repo}
	_, reason, stop, err := c.currentBaseGate(trainPRContext(lone, 11), "acme/widget", "acme", "widget", 11, "main", trainPRSHA(11), true, "behind", member, stageLaneSelf)
	if err != nil || !stop || reason != want {
		t.Fatalf("current-base gate = %q stop=%v err=%v, want a stop with %q", reason, stop, err, want)
	}
	if _, reason, err := c.updateBranchAndSkip(context.Background(), "acme/widget", "acme", "widget", 11, trainPRSHA(11), trainPRSHA(1), "behind", member); err != nil || reason != want {
		t.Fatalf("update-branch = %q, %v, want %q", reason, err, want)
	}
	if wait := preparationWaitReason(c.executeUpdateBranchEffect(context.Background(), "acme", "widget", 11, trainPRSHA(11), "x")); wait != want {
		t.Fatalf("branch update effect wait = %q, want %q", wait, want)
	}
	merged := false
	_, err = c.executeMergeEffect(context.Background(), effects.Claim{Repo: "acme/widget", Kind: effects.KindPullRequestMerge, Target: "11"}, "acme", "widget", 11, trainPRSHA(11), func(context.Context) (effects.Result, error) {
		merged = true
		return effects.Result{}, nil
	})
	if err == nil || !strings.Contains(err.Error(), want) || merged {
		t.Fatalf("engine merge of a member: err=%v merged=%v, want a refusal", err, merged)
	}

	// Somebody pushed: the new head is evaluated as usual, but the hive
	// still does not move it while the train is open.
	if got := c.trainPRHoldReason("acme", "widget", 11, trainPRSHA(77)); got != "" {
		t.Fatalf("a head the train does not carry is parked: %q", got)
	}
	// A pull request outside the train is not affected.
	if got := c.trainPRHoldReason("acme", "widget", 12, ""); got != "" {
		t.Fatalf("a non-member is held: %q", got)
	}
}

func TestTrainPRHoldIsPublishedAndReleased(t *testing.T) {
	client := github.NewClient("token", "acme", []string{"widget"}, nil, "http://127.0.0.1:0")
	c := New(client, Options{})
	key := trainPRSessionKey("acme", "widget", "main")
	c.trainPRSetSession(key, &trainPRSession{Number: 500, Base: "main", Members: []trainPRMemberRef{{PR: 10, Head: trainPRSHA(10)}}})
	for _, repo := range []string{"acme/widget", "widget"} {
		if train, held := client.TrainHold(repo, 10); !held || train != 500 {
			t.Fatalf("TrainHold(%s, 10) = %d, %v, want 500", repo, train, held)
		}
	}
	c.trainPRClearSession(key)
	if _, held := client.TrainHold("acme/widget", 10); held {
		t.Fatal("the member is held after the train closed")
	}
}

// trainServingFixture is an engine on a real client that serves acme/widget
// main, after one pass that listed a pull request there.
func trainServingFixture(t *testing.T) (*Engine, *github.Client, *mergeTrainPlan) {
	t.Helper()
	client := github.NewClient("token", "acme", []string{"widget"}, nil, "http://127.0.0.1:0")
	c := New(client, Options{})
	c.trainPullRequestPolicy = func() TrainPullRequestPolicy {
		return TrainPullRequestPolicy{Enabled: true, Bases: map[string]bool{"acme/widget#main": true}}
	}
	// No server answers the list to adopt from.
	c.noteTrainPRAdoptionAsked(trainPRSessionKey("acme", "widget", "main"))
	plan := &mergeTrainPlan{lane: stageLaneTrusted, displayRepo: "acme/widget", owner: "acme", repo: "widget"}
	c.driveTrainPRs(context.Background(), plan, []*gh.PullRequest{trainPRMemberPR(10, trainPRSHA(10))})
	if live := client.TrainLive("acme/widget", "main"); !live.Reported || !live.Served {
		t.Fatalf("live after a pass over the base = %+v, want served", live)
	}
	return c, client, plan
}

// hivecommons/hive#27656: a base whose last pull request closed kept its
// last report, so Settings named it as served after the setting left it.
func TestTrainServingReportIsRefreshedOnAQuietBase(t *testing.T) {
	const notListed = "not in auto_merge.train_pull_request"
	for _, tc := range []struct {
		name   string
		policy TrainPullRequestPolicy
		why    string
	}{
		{"still covered", TrainPullRequestPolicy{Enabled: true}, ""},
		{"setting turned off", TrainPullRequestPolicy{}, notListed},
		{"base taken off the list", TrainPullRequestPolicy{Enabled: true, Bases: map[string]bool{"acme/widget#dev": true}}, notListed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, client, plan := trainServingFixture(t)
			key := trainPRSessionKey("acme", "widget", "main")
			c.trainPRSetSession(key, &trainPRSession{Number: 500, Base: "main", LastRead: c.clock(), Members: []trainPRMemberRef{{PR: 10, Head: trainPRSHA(10)}}})
			c.trainPullRequestPolicy = func() TrainPullRequestPolicy { return tc.policy }
			c.driveTrainPRs(context.Background(), plan, nil)
			live := client.TrainLive("acme/widget", "main")
			if live.Served != (tc.why == "") || live.NotServedWhy != tc.why {
				t.Fatalf("live with no open pull request on the base = %+v, want the reason %q", live, tc.why)
			}
			if held := live.Train == 500; held != (tc.why == "") {
				t.Fatalf("open train = #%d with the reason %q, want it named only while the base is covered", live.Train, tc.why)
			}
		})
	}
}

// With merge trains off no train pull request is built, so the base must not
// be reported as served; one already open is still driven.
func TestTrainServingReportSaysMergeTrainsAreOff(t *testing.T) {
	c, client, plan := trainServingFixture(t)
	c.mergeTrainPolicy = func() MergeTrainPolicy { return MergeTrainPolicy{} }
	c.driveTrainPRs(context.Background(), plan, []*gh.PullRequest{trainPRMemberPR(10, trainPRSHA(10))})
	if live := client.TrainLive("acme/widget", "main"); live.Served || live.NotServedWhy != "auto_merge.merge_train is off" {
		t.Fatalf("live with merge trains off = %+v, want not served, with that reason", live)
	}
	if !c.trainPRServesBase("acme", "widget", "main") {
		t.Fatal("merge trains off must not stop the drive of an open train pull request")
	}
}

// The members never reach the merge point while they are parked, so the pass
// itself checks on the train.
func TestTrainPRPassLandsAGreenTrain(t *testing.T) {
	c, fake, plan, _, number := trainPRReconcileFixture(t, trainPRGreen, 10, 11)
	prs := []*gh.PullRequest{fake.prs[10], fake.prs[11]}
	c.driveTrainPRs(context.Background(), plan, prs)
	if len(fake.merged) != 0 {
		t.Fatal("the train was read again before check_every passed")
	}
	base := c.clock()
	c.now = func() time.Time { return base.Add(2 * DefaultTrainPullRequestCheckEvery) }
	c.driveTrainPRs(context.Background(), plan, prs)
	if !slices.Equal(fake.merged, []int{number}) {
		t.Fatalf("merged = %v, want the train pull request #%d", fake.merged, number)
	}
}

// A red batch is bisected from the session's own members.
func TestTrainPRPassBisectsARedTrain(t *testing.T) {
	c, fake, plan, _, number := trainPRReconcileFixture(t, trainPRRed, 10, 11, 12, 13)
	base := c.clock()
	c.now = func() time.Time { return base.Add(2 * DefaultTrainPullRequestCheckEvery) }
	c.driveTrainPRs(context.Background(), plan, []*gh.PullRequest{fake.prs[10]})
	s := c.trainPRSessionFor(trainPRSessionKey("acme", "widget", "main"))
	if !slices.Equal(fake.closed, []int{number}) || s == nil || len(s.Members) != 2 {
		t.Fatalf("closed = %v session = %+v, want the front half rebuilt", fake.closed, s)
	}
}

func TestTrainPRSettingOffReleasesTheMembers(t *testing.T) {
	c, fake, plan, _, _ := trainPRReconcileFixture(t, trainPRPending, 10, 11)
	c.trainPullRequestPolicy = nil
	c.driveTrainPRs(context.Background(), plan, []*gh.PullRequest{fake.prs[10]})
	if got := c.trainPRHoldReason("acme", "widget", 10, ""); got != "" {
		t.Fatalf("a member is still held with the setting off: %q", got)
	}
	if len(fake.closed) != 0 {
		t.Fatal("the open train pull request is a person's to close once the setting is off")
	}
}

func TestTrainPRTitleAndBodyPassThePullRequestChecks(t *testing.T) {
	member := func(n int, title, body string) *gh.PullRequest {
		return &gh.PullRequest{Number: gh.Ptr(n), Title: gh.Ptr(title), Body: gh.Ptr(body)}
	}
	for _, tc := range []struct {
		name    string
		members []*gh.PullRequest
		want    string
	}{
		{"feature leads fix", []*gh.PullRequest{member(10, "🐛 a", ""), member(11, "✨ b", "")}, "✨ hive train onto v6: 2 pull requests"},
		{"breaking leads all", []*gh.PullRequest{member(10, "✨ a", ""), member(11, "⚠️ b", "")}, "⚠️ hive train onto v6: 2 pull requests"},
		{"no readable type", []*gh.PullRequest{member(10, "a", ""), nil}, "🌱 hive train onto v6: 2 pull requests"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			title := trainPRTitle("v6", tc.members)
			if title != tc.want {
				t.Fatalf("title = %q, want %q", title, tc.want)
			}
			if v := prgate.PRTypeVerdict(title); v.Conclusion != prgate.ConclusionSuccess {
				t.Fatalf("PR Type refuses %q: %s", title, v.Summary)
			}
			if v := prgate.PRIssueVerdict(title); v.Conclusion != prgate.ConclusionSuccess {
				t.Fatalf("PR Issue refuses %q: %s", title, v.Summary)
			}
		})
	}
	s := &trainPRSession{Base: "v6", BaseSHA: trainPRSHA(1), HeadSHA: trainPRSHA(2), Members: []trainPRMemberRef{{PR: 10, Head: trainPRSHA(10)}, {PR: 11, Head: trainPRSHA(11)}}}
	body := trainPRBody("acme/widget", s, []*gh.PullRequest{member(10, "🐛 a", "Fixes #7"), member(11, "✨ b", "")})
	if !strings.Contains(body, "## #10") || !strings.Contains(body, "## #11") || !strings.Contains(body, "#7") {
		t.Fatalf("body does not name the members and their issues:\n%s", body)
	}
	if got := github.ParseClaimedIssues(body, "acme/widget"); len(got) != 0 {
		t.Fatalf("the body claims %+v: only the members close their issues", got)
	}
}
