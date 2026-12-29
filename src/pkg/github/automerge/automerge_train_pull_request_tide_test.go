package automerge

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Keeping Prow Tide off a merge train's pull requests, saying why a train
// ended, and finding the pull request that broke one
// (hivecommons/hive#27720).

// trainTideFake adds the label and comment surfaces to the train fake and
// records what the engine wrote.
type trainTideFake struct {
	*trainPRFake
	// labels is the label writes in order, "add:<n>:<label>" or
	// "remove:<n>:<label>".
	labels []string
	// comments holds the comment bodies per pull request.
	comments map[int][]string
	// gate is the write-back gate the engine asks; nil allows everything.
	gate *writeback.Gate
	// commentErr makes every comment fail.
	commentErr error
}

func (f *trainTideFake) WritebackGate() *writeback.Gate { return f.gate }

func (f *trainTideFake) AddLabelsFresh(ctx context.Context, repo string, number int, labels ...string) error {
	f.labels = append(f.labels, fmt.Sprintf("add:%d:%s", number, strings.Join(labels, ",")))
	return nil
}

func (f *trainTideFake) RemoveLabelsFresh(ctx context.Context, repo string, number int, labels ...string) error {
	f.labels = append(f.labels, fmt.Sprintf("remove:%d:%s", number, strings.Join(labels, ",")))
	return nil
}

func (f *trainTideFake) CreateIssueComment(ctx context.Context, repo string, number int, body string) error {
	if f.commentErr != nil {
		return f.commentErr
	}
	f.comments[number] = append(f.comments[number], body)
	return nil
}

// trainTideFixture is trainPRFixture with the label and comment surfaces.
func trainTideFixture(t *testing.T, checks func(sha string) []map[string]any) (*Engine, *trainTideFake) {
	t.Helper()
	c, fake := trainPRFixture(t, checks)
	tide := &trainTideFake{trainPRFake: fake, comments: map[int][]string{}}
	c.transport = tide
	return c, tide
}

// trainTideBuild opens the first train pull request for numbers.
func trainTideBuild(t *testing.T, c *Engine, tide *trainTideFake, numbers ...int) (*mergeTrainPlan, *gh.PullRequest, int) {
	t.Helper()
	plan, front := trainPRPlanFixture(numbers...)
	trainPRSeedMembers(tide.trainPRFake, numbers...)
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, numbers[0]), front); err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(tide.opened) != 1 {
		t.Fatalf("opened = %v, want one train pull request", tide.opened)
	}
	return plan, front, tide.opened[0]
}

// trainTideOnlyComment returns the single comment on number.
func trainTideOnlyComment(t *testing.T, tide *trainTideFake, number int) string {
	t.Helper()
	if len(tide.comments[number]) != 1 {
		t.Fatalf("comments on #%d = %q, want exactly one", number, tide.comments[number])
	}
	return tide.comments[number][0]
}

const (
	trainTideStageReady  = "stage/080-awaiting-merge-admission"
	trainTideStageQueue  = "stage/100-merge-queue"
	trainTideStageReview = "stage/050-review-pending"
)

func trainTidePR(number int, base string, labels ...string) *gh.PullRequest {
	pr := trainPRMemberPR(number, trainPRSHA(number), labels...)
	pr.Base = &gh.PullRequestBranch{Ref: gh.Ptr(base)}
	return pr
}

// A pull request wears the hold label exactly while the hive lands its base
// with trains and it is ready to merge or part of the open train.
func TestTrainHoldWanted(t *testing.T) {
	open := &trainPRSession{Number: 500, Members: []trainPRMemberRef{{PR: 15, Head: trainPRSHA(15)}}}
	draft := trainTidePR(12, "main", trainTideStageQueue)
	draft.Draft = gh.Ptr(true)
	closed := trainTidePR(13, "main", trainTideStageReady)
	closed.State = gh.Ptr("closed")
	tests := []struct {
		name  string
		pr    *gh.PullRequest
		lands bool
		open  *trainPRSession
		want  bool
	}{
		{"ready, base landed by trains", trainTidePR(10, "main", trainTideStageReady), true, nil, true},
		{"in the merge queue", trainTidePR(10, "main", trainTideStageQueue), true, nil, true},
		{"still in review", trainTidePR(11, "main", trainTideStageReview), true, nil, false},
		{"no stage yet", trainTidePR(11, "main"), true, nil, false},
		{"ready but a draft", draft, true, nil, false},
		{"ready but closed", closed, true, nil, false},
		{"ready, base not landed by trains", trainTidePR(10, "main", trainTideStageReady), false, nil, false},
		{"ready, but its merge is a person's", trainTidePR(10, "main", trainTideStageReady, hgithub.HumanMergePathLabel), true, nil, false},
		{"ready, but on hold", trainTidePR(10, "main", trainTideStageReady, "do-not-merge/hold"), true, nil, false},
		{"ready, but needs a person", trainTidePR(10, "main", trainTideStageQueue, "needs-human"), true, nil, false},
		{"member of the open train, whatever its stage", trainTidePR(15, "main", trainTideStageReview), true, open, true},
		{"the open train pull request itself", trainTidePR(500, "main"), true, open, true},
		{"member, but trains are off", trainTidePR(15, "main", trainTideStageReview), false, open, false},
		{"nil", nil, true, open, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := trainHoldWanted(tc.pr, tc.lands, tc.open); got != tc.want {
				t.Fatalf("wanted = %v, want %v", got, tc.want)
			}
		})
	}
}

// The pass labels what should be labelled before it unlabels anything, only
// on the bases trains land, and takes every label off again when the setting
// is switched off, so the ordinary path resumes at once.
func TestReconcileTrainHoldLabels(t *testing.T) {
	c, tide := trainTideFixture(t, trainPRAllGreen)
	c.trainPullRequestPolicy = func() TrainPullRequestPolicy {
		return TrainPullRequestPolicy{Enabled: true, Repos: map[string]bool{"acme/widget": true}, Bases: map[string]bool{"acme/widget#main": true}, ProofTTL: time.Hour}
	}
	plan := &mergeTrainPlan{lane: stageLaneSelf, displayRepo: "acme/widget", owner: "acme", repo: "widget"}
	key := trainPRSessionKey("acme", "widget", "main")
	c.trainPRSetSession(key, &trainPRSession{Number: 500, Base: "main", Members: []trainPRMemberRef{{PR: 15, Head: trainPRSHA(15)}}})
	hold := hgithub.TrainTideHoldLabel
	prs := []*gh.PullRequest{
		trainTidePR(14, "dev", trainTideStageReady, hold),   // a base trains do not land: off
		trainTidePR(11, "main", trainTideStageReview, hold), // sent back to review: off
		trainTidePR(500, "main"),                            // the train pull request: on
		trainTidePR(15, "main", trainTideStageReview),       // a member: on
		trainTidePR(10, "main", trainTideStageReady),        // ready: on
		trainTidePR(13, "main", trainTideStageQueue, hold),  // ready and labelled: nothing
		trainTidePR(16, "main", trainTideStageReview),       // in review, unlabelled: nothing
		trainTidePR(17, "dev", trainTideStageReady),         // another base, unlabelled: nothing
	}
	c.reconcileTrainHoldLabels(context.Background(), plan, prs)
	want := []string{"remove:11:" + hold, "remove:14:" + hold, "add:10:" + hold, "add:15:" + hold, "add:500:" + hold}
	if !slices.Equal(tide.labels, want) {
		t.Fatalf("label writes = %v, want %v", tide.labels, want)
	}

	// Switched off: every label comes off, nothing is added.
	tide.labels = nil
	c.trainPRClearSession(key)
	c.trainPullRequestPolicy = nil
	labelled := []*gh.PullRequest{
		trainTidePR(10, "main", trainTideStageReady, hold),
		trainTidePR(13, "main", trainTideStageQueue, hold),
		trainTidePR(18, "main", trainTideStageReady),
	}
	c.reconcileTrainHoldLabels(context.Background(), plan, labelled)
	if want := []string{"remove:10:" + hold, "remove:13:" + hold}; !slices.Equal(tide.labels, want) {
		t.Fatalf("label writes with the setting off = %v, want %v", tide.labels, want)
	}
}

// One pass makes a bounded number of label writes.
func TestReconcileTrainHoldLabelsIsBounded(t *testing.T) {
	c, tide := trainTideFixture(t, trainPRAllGreen)
	plan := &mergeTrainPlan{lane: stageLaneSelf, displayRepo: "acme/widget", owner: "acme", repo: "widget"}
	var prs []*gh.PullRequest
	for n := 100; n < 100+trainHoldLabelAddsPerPass+5; n++ {
		prs = append(prs, trainTidePR(n, "main", trainTideStageReady))
	}
	// Removals have their own bound, so a long line of additions cannot
	// keep a label on a pull request that should lose it.
	for n := 300; n < 300+trainHoldLabelRemovalsPerPass+5; n++ {
		prs = append(prs, trainTidePR(n, "main", trainTideStageReview, hgithub.TrainTideHoldLabel))
	}
	c.reconcileTrainHoldLabels(context.Background(), plan, prs)
	adds, removals := 0, 0
	for _, w := range tide.labels {
		if strings.HasPrefix(w, "add:") {
			adds++
		} else {
			removals++
		}
	}
	if adds != trainHoldLabelAddsPerPass || removals != trainHoldLabelRemovalsPerPass {
		t.Fatalf("adds = %d removals = %d, want the bounds %d and %d", adds, removals, trainHoldLabelAddsPerPass, trainHoldLabelRemovalsPerPass)
	}
}

// A member that merged by itself voids the train, and the train pull request
// says so in one plain comment before it is closed.
func TestTrainPRClosesWithACommentWhenAMemberMergedElsewhere(t *testing.T) {
	c, tide := trainTideFixture(t, trainPRHeadChecks(trainPRPending))
	plan, front, number := trainTideBuild(t, c, tide, 10, 11)
	tide.prs[11].State = gh.Ptr("closed")
	tide.prs[11].Merged = gh.Ptr(true)

	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !slices.Equal(tide.closed, []int{number}) {
		t.Fatalf("closed = %v, want the train pull request #%d", tide.closed, number)
	}
	body := trainTideOnlyComment(t, tide, number)
	for _, want := range []string{"Closing this merge train without merging it", "#11 was merged by itself, outside this merge train", trainPRCloseMarker} {
		if !strings.Contains(body, want) {
			t.Fatalf("closing comment = %q, want it to contain %q", body, want)
		}
	}
}

// Each way a train ends has its own plain words.
func TestTrainPRCloseReasonsArePlain(t *testing.T) {
	t.Run("the base moved", func(t *testing.T) {
		c, tide := trainTideFixture(t, trainPRHeadChecks(trainPRPending))
		plan, front, number := trainTideBuild(t, c, tide, 10, 11)
		tide.baseTip = trainPRSHA(2)
		if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if body := trainTideOnlyComment(t, tide, number); !strings.Contains(body, "something else was merged into `main`") {
			t.Fatalf("closing comment = %q, want the base move named", body)
		}
	})
	t.Run("a member got a new commit", func(t *testing.T) {
		c, tide := trainTideFixture(t, trainPRHeadChecks(trainPRPending))
		plan, front, number := trainTideBuild(t, c, tide, 10, 11)
		tide.prs[11] = trainPRMemberPR(11, trainPRSHA(811))
		if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if body := trainTideOnlyComment(t, tide, number); !strings.Contains(body, "#11 got a new commit") {
			t.Fatalf("closing comment = %q, want the new commit named", body)
		}
	})
	t.Run("the setting was switched off", func(t *testing.T) {
		c, tide := trainTideFixture(t, trainPRHeadChecks(trainPRPending))
		plan, _, number := trainTideBuild(t, c, tide, 10, 11)
		c.trainPullRequestPolicy = nil
		c.driveTrainPRs(context.Background(), plan, []*gh.PullRequest{tide.prs[10]})
		if !slices.Equal(tide.closed, []int{number}) {
			t.Fatalf("closed = %v, want the open train pull request closed when the setting goes off", tide.closed)
		}
		if body := trainTideOnlyComment(t, tide, number); !strings.Contains(body, "merge trains were switched off for `main`") {
			t.Fatalf("closing comment = %q, want the switch named", body)
		}
		if got := c.trainPRHoldReason("acme", "widget", 10, ""); got != "" {
			t.Fatalf("a member is still held with the setting off: %q", got)
		}
	})
	t.Run("a train somebody closed gets no second word", func(t *testing.T) {
		c, tide := trainTideFixture(t, trainPRHeadChecks(trainPRPending))
		plan, front, number := trainTideBuild(t, c, tide, 10, 11)
		tide.prs[number].State = gh.Ptr("closed")
		if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if len(tide.comments[number]) != 0 {
			t.Fatalf("comments = %q, want none on a pull request a person already closed", tide.comments[number])
		}
	})
}

// A member whose own checks are only running again, on the head the train
// carries, does not end the train: a label written to it re-runs its
// label-triggered checks for about a minute, and a train was closed 56
// seconds after it opened for exactly that. The train waits, merges nothing
// meanwhile, lands once they are green, and gives up only at the proof
// timeout.
func TestTrainPRWaitsWhileAMembersChecksRunAgain(t *testing.T) {
	memberRunning, trainGreen := false, false
	checks := func(sha string) []map[string]any {
		n, _ := strconv.Atoi(strings.TrimLeft(sha, "0"))
		switch {
		case n >= 300 && trainGreen:
			return trainPRGreen()
		case n >= 300:
			return trainPRPending()
		case n == 11 && memberRunning:
			return trainPRPending()
		}
		return trainPRGreen()
	}
	c, tide := trainTideFixture(t, checks)
	plan, front, number := trainTideBuild(t, c, tide, 10, 11)

	memberRunning, trainGreen = true, true
	reason, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(tide.closed) != 0 || len(tide.merged) != 0 || len(tide.comments[number]) != 0 {
		t.Fatalf("closed = %v merged = %v comments = %q, want the train left open and unmerged while a member's checks run", tide.closed, tide.merged, tide.comments[number])
	}
	if !strings.HasPrefix(reason, "train-pr:open#"+strconv.Itoa(number)) {
		t.Fatalf("reason = %q, want the open train's park reason", reason)
	}

	memberRunning = false
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !slices.Equal(tide.merged, []int{number}) {
		t.Fatalf("merged = %v, want the train landed once the member is green again", tide.merged)
	}
}

// trainTideRequireCI puts a ruleset on the base that requires the check
// `ci`, in front of the fixture's server.
func trainTideRequireCI(t *testing.T, c *Engine) {
	t.Helper()
	inner := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: c.gh.BaseURL.Scheme, Host: c.gh.BaseURL.Host})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widget/rules/branches/main" {
			inner.ServeHTTP(w, r)
			return
		}
		fmt.Fprint(w, `[{"type":"required_status_checks","ruleset_id":1,"parameters":{"required_status_checks":[{"context":"ci"}],"strict_required_status_checks_policy":false}}]`)
	}))
	t.Cleanup(srv.Close)
	base, err := url.Parse(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	c.gh.BaseURL = base
}

// The same wait when the base's required checks are known: a running required
// check gives a reason of its own, "required-check-pending:<name>".
func TestTrainPRWaitsWhileAMembersRequiredCheckRunsAgain(t *testing.T) {
	memberRunning := false
	checks := func(sha string) []map[string]any {
		if n, _ := strconv.Atoi(strings.TrimLeft(sha, "0")); n == 11 && memberRunning {
			return trainPRPending()
		}
		return trainPRGreen()
	}
	c, tide := trainTideFixture(t, checks)
	trainTideRequireCI(t, c)
	plan, front, number := trainTideBuild(t, c, tide, 10, 11)

	memberRunning = true
	_, reason, err := c.trainPRMemberEligible(context.Background(), plan, trainPRMemberRef{PR: 11, Head: trainPRSHA(11)})
	if err != nil || reason != trainPRMemberChecksRunningPrefix+"required-check-pending:ci" {
		t.Fatalf("reason = %q err = %v, want the required check's own pending reason", reason, err)
	}
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(tide.closed) != 0 || len(tide.merged) != 0 {
		t.Fatalf("closed = %v merged = %v, want the train left open and unmerged while a required check runs again", tide.closed, tide.merged)
	}

	memberRunning = false
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !slices.Equal(tide.merged, []int{number}) {
		t.Fatalf("merged = %v, want the train landed once the required check is green again", tide.merged)
	}
}

// The wait for a member is short: while a train is open every other merge
// on the base waits behind it. Past member_wait the busy member leaves, the
// train is closed with a word why, and the base is not put in a cooldown.
func TestTrainPRMemberStillRunningPastTheMemberWaitLeavesTheTrain(t *testing.T) {
	memberRunning := false
	checks := func(sha string) []map[string]any {
		if n, _ := strconv.Atoi(strings.TrimLeft(sha, "0")); n == 11 && memberRunning {
			return trainPRPending()
		}
		return trainPRGreen()
	}
	c, tide := trainTideFixture(t, checks)
	plan, front, number := trainTideBuild(t, c, tide, 10, 11)
	memberRunning = true
	seen := c.clock()
	c.now = func() time.Time { return seen }
	// First sight starts the wait; nothing is closed yet.
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(tide.closed) != 0 || len(tide.merged) != 0 {
		t.Fatalf("closed = %v merged = %v, want the train waiting", tide.closed, tide.merged)
	}
	// Just inside the wait: still open.
	c.now = func() time.Time { return seen.Add(DefaultTrainPullRequestMemberWait - time.Second) }
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(tide.closed) != 0 {
		t.Fatalf("closed = %v inside the member wait, want the train still open", tide.closed)
	}
	// Past it: the member leaves. This is far below the proof timeout.
	c.now = func() time.Time { return seen.Add(DefaultTrainPullRequestMemberWait + time.Minute) }
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !slices.Equal(tide.closed, []int{number}) || len(tide.merged) != 0 {
		t.Fatalf("closed = %v merged = %v, want the train closed unmerged past the member wait", tide.closed, tide.merged)
	}
	if body := trainTideOnlyComment(t, tide, number); !strings.Contains(body, "the checks of #11 itself were still running after 10m0s") {
		t.Fatalf("closing comment = %q, want the busy member and the wait named", body)
	}
	if !c.trainPRServesBase("acme", "widget", "main") {
		t.Fatal("the base is in a cooldown after one member was slow; want trains to go on")
	}
}

func TestTrainPRMemberWaits(t *testing.T) {
	for reason, want := range map[string]bool{
		trainPRMemberChecksRunningPrefix + "check-pending": true,
		"ci-in-flight:build":         true,
		"checks-check-failing:build": false,
		"head-moved":                 false,
		trainPRMemberMerged:          false,
		"held":                       false,
		"":                           false,
	} {
		if got := trainPRMemberWaits(reason); got != want {
			t.Errorf("trainPRMemberWaits(%q) = %v, want %v", reason, got, want)
		}
	}
}

// A batch of two goes red. The front is tested alone, passes and merges, so
// the tree that failed is the base plus the other one: that pull request is
// the culprit, found without another build. It is told so with the check
// named, no lane seats that commit in a train again, and a new commit puts
// it back in line.
func TestTrainPRRedBatchOfTwoFindsTheCulpritByElimination(t *testing.T) {
	const firstTrainHead = 301 // the fake numbers the two merges 300 and 301
	checks := func(sha string) []map[string]any {
		if n, _ := strconv.Atoi(strings.TrimLeft(sha, "0")); n == firstTrainHead {
			return trainPRRed()
		}
		return trainPRGreen()
	}
	c, tide := trainTideFixture(t, checks)
	plan, front, first := trainTideBuild(t, c, tide, 10, 11)
	key := trainPRSessionKey("acme", "widget", "main")

	// Red: the batch is split, and the train says what it is doing.
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("bisect: %v", err)
	}
	body := trainTideOnlyComment(t, tide, first)
	for _, want := range []string{"check `ci` failed on the combined tree of #10, #11", "tests #10 without #11"} {
		if !strings.Contains(body, want) {
			t.Fatalf("closing comment = %q, want it to contain %q", body, want)
		}
	}
	s := c.trainPRSessionFor(key)
	if s == nil || len(s.Members) != 1 || s.Members[0].PR != 10 || len(s.Rest) != 1 || s.Rest[0].PR != 11 || s.FailedCheck != "ci" {
		t.Fatalf("session = %+v, want #10 alone, remembering #11 and the failed check", s)
	}

	// The half passes and merges: #11 is the culprit.
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("land the half: %v", err)
	}
	if !slices.Equal(tide.merged, []int{s.Number}) {
		t.Fatalf("merged = %v, want the half #%d", tide.merged, s.Number)
	}
	if len(tide.opened) != 2 {
		t.Fatalf("opened = %v, want no third build to find the culprit", tide.opened)
	}
	told := trainTideOnlyComment(t, tide, 11)
	for _, want := range []string{"left the merge train", "check `ci` failed", "#10 passed without it and merged", trainPRSentBackMarker} {
		if !strings.Contains(told, want) {
			t.Fatalf("comment on the culprit = %q, want it to contain %q", told, want)
		}
	}
	if len(tide.comments[10]) != 0 {
		t.Fatalf("comments on #10 = %q, want none: it merged", tide.comments[10])
	}
	if v, ok := c.mergeTrainVerdictFor(stageLaneSelf, "acme", "widget", 11, trainPRSHA(11)); !ok || !v.blocked || v.reason != "required-check-failing:ci" {
		t.Fatalf("culprit verdict = %+v, want required-check-failing:ci and blocked", v)
	}

	// No lane seats that commit again; a new commit is judged afresh.
	other := &mergeTrainPlan{lane: "another-lane", displayRepo: "acme/widget", owner: "acme", repo: "widget"}
	ok, reason, err := c.trainPRMemberEligible(context.Background(), other, trainPRMemberRef{PR: 11, Head: trainPRSHA(11)})
	if err != nil || ok || reason != trainPRMemberEjectedPrefix+"ci" {
		t.Fatalf("the culprit at the same commit: eligible=%v reason=%q err=%v, want it kept out with the check named", ok, reason, err)
	}
	tide.prs[11] = trainPRMemberPR(11, trainPRSHA(811))
	ok, reason, err = c.trainPRMemberEligible(context.Background(), other, trainPRMemberRef{PR: 11, Head: trainPRSHA(811)})
	if err != nil || !ok {
		t.Fatalf("the culprit at a new commit: eligible=%v reason=%q err=%v, want it eligible again", ok, reason, err)
	}
}

// A batch of three goes red and the half under test shrinks while it is
// built: #11 no longer merges onto #10. The train that lands carries #10
// alone, so the fault is in #11 or #12, and neither is named the culprit by
// elimination.
func TestTrainPRShrunkenHalfBlamesNobodyByElimination(t *testing.T) {
	const firstTrainHead = 302 // the fake numbers the three merges 300 to 302
	checks := func(sha string) []map[string]any {
		if n, _ := strconv.Atoi(strings.TrimLeft(sha, "0")); n == firstTrainHead {
			return trainPRRed()
		}
		return trainPRGreen()
	}
	c, tide := trainTideFixture(t, checks)
	plan, front, _ := trainTideBuild(t, c, tide, 10, 11, 12)
	key := trainPRSessionKey("acme", "widget", "main")

	tide.conflictHeads = map[string]bool{trainPRSHA(11): true}
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("bisect: %v", err)
	}
	s := c.trainPRSessionFor(key)
	if s == nil || len(s.Members) != 1 || s.Members[0].PR != 10 {
		t.Fatalf("session = %+v, want #10 alone", s)
	}
	if len(s.Rest) != 2 || s.Rest[0].PR != 11 || s.Rest[1].PR != 12 {
		t.Fatalf("rest = %+v, want #11 and #12: both were in the red batch and neither is in this train", s.Rest)
	}

	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("land the half: %v", err)
	}
	if !slices.Equal(tide.merged, []int{s.Number}) {
		t.Fatalf("merged = %v, want the half #%d", tide.merged, s.Number)
	}
	for _, n := range []int{11, 12} {
		if len(tide.comments[n]) != 0 {
			t.Fatalf("comments on #%d = %q, want none: the culprit is not known", n, tide.comments[n])
		}
		if _, ok := c.trainPREjected("acme", "widget", n); ok {
			t.Fatalf("#%d was sent back, want nobody blamed while two pull requests are suspect", n)
		}
	}
}

// The half under test is merged by a person before the hive saw it green.
// That proves nothing about the other half, so nobody is blamed.
func TestTrainPRHalfMergedByAPersonBlamesNobody(t *testing.T) {
	const firstTrainHead = 301 // the fake numbers the two merges 300 and 301
	checks := func(sha string) []map[string]any {
		n, _ := strconv.Atoi(strings.TrimLeft(sha, "0"))
		switch {
		case n == firstTrainHead:
			return trainPRRed()
		case n > firstTrainHead:
			return trainPRPending()
		}
		return trainPRGreen()
	}
	c, tide := trainTideFixture(t, checks)
	plan, front, _ := trainTideBuild(t, c, tide, 10, 11)
	key := trainPRSessionKey("acme", "widget", "main")
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("bisect: %v", err)
	}
	s := c.trainPRSessionFor(key)
	if s == nil || len(s.Rest) != 1 || s.Rest[0].PR != 11 {
		t.Fatalf("session = %+v, want the half remembering #11", s)
	}

	tide.prs[s.Number].Merged = gh.Ptr(true)
	tide.prs[s.Number].State = gh.Ptr("closed")
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if c.trainPRSessionFor(key) != nil {
		t.Fatal("the merged train's session is still open")
	}
	if _, ok := c.trainPREjected("acme", "widget", 11); ok || len(tide.comments[11]) != 0 {
		t.Fatalf("#11 sent back = %v, comments = %q, want neither: the half was never proven green", ok, tide.comments[11])
	}
}

// A pull request that fails alone on the base is told so the same way.
func TestTrainPRSingletonCulpritIsToldWithTheCheckNamed(t *testing.T) {
	c, tide := trainTideFixture(t, trainPRHeadChecks(trainPRRed))
	plan, front, _ := trainTideBuild(t, c, tide, 10, 11)
	// Red twice: [10, 11] splits to [10], which fails alone.
	for i := 0; i < 2; i++ {
		if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	told := trainTideOnlyComment(t, tide, 10)
	for _, want := range []string{"left the merge train", "check `ci` failed", "tested alone on top of the base"} {
		if !strings.Contains(told, want) {
			t.Fatalf("comment on the culprit = %q, want it to contain %q", told, want)
		}
	}
	if ej, ok := c.trainPREjected("acme", "widget", 10); !ok || ej.Head != trainPRSHA(10) || ej.Check != "ci" {
		t.Fatalf("ejection = %+v ok=%v, want #10 kept out at its commit for check ci", ej, ok)
	}
	half := tide.opened[1]
	if closing := trainTideOnlyComment(t, tide, half); !strings.Contains(closing, "check `ci` failed with #10 alone") {
		t.Fatalf("closing comment of the single-member train = %q, want the culprit named", closing)
	}
}

func TestTrainPRMemberLeftWords(t *testing.T) {
	for reason, want := range map[string]string{
		trainPRMemberMerged:                     "#7 was merged by itself",
		"closed":                                "#7 was closed",
		"draft":                                 "#7 was turned back into a draft",
		"held":                                  "#7 was put on hold",
		"head-moved":                            "#7 got a new commit",
		"conflicting":                           "#7 no longer merges cleanly",
		"changes-requested":                     "asked for changes on #7",
		"checks-check-failing:build":            "a required check of #7 is no longer green (check-failing:build)",
		trainPRMemberEjectedPrefix + "build":    "#7 already failed check `build`",
		"contributor-lane:something-unforeseen": "#7 can no longer be merged by the hive (contributor-lane:something-unforeseen)",
	} {
		if got := trainPRMemberLeftWords(7, reason); !strings.Contains(got, want) {
			t.Errorf("words for %q = %q, want them to contain %q", reason, got, want)
		}
	}
}

// ---- with a write-back gate ----
//
// The tests above run with no gate, which allows every write. On a real
// hive the gate decides, and on a repository like the hive's own it refuses
// a stage label on a pull request the hive did not author unless that pull
// request carries the opt-in label. These tests install a gate with the
// default policies.

const (
	trainTideAuthorHive = "author/hive"
	trainTideOptIn      = writeback.DefaultOptInLabel
	trainTideLevel      = 6
)

func trainTideGate() *writeback.Gate {
	return writeback.New(writeback.Config{}, writeback.Deps{LevelFor: func(string) int { return trainTideLevel }}, "")
}

// The hive labels only pull requests it may label: its own and the ones
// that opted in. A pull request it may not label gets no label, and a label
// that is on one all the same comes off without asking the gate, because a
// mark the hive made must always be the hive's to remove.
func TestReconcileTrainHoldLabelsWithAGate(t *testing.T) {
	c, tide := trainTideFixture(t, trainPRAllGreen)
	tide.gate = trainTideGate()
	plan := &mergeTrainPlan{lane: stageLaneSelf, displayRepo: "acme/widget", owner: "acme", repo: "widget"}
	hold := hgithub.TrainTideHoldLabel
	prs := []*gh.PullRequest{
		trainTidePR(10, "main", trainTideStageReady, trainTideAuthorHive),       // the hive's own: labelled
		trainTidePR(11, "main", trainTideStageReady),                            // not the hive's to label: left alone
		trainTidePR(12, "main", trainTideStageReady, hold),                      // labelled before the policy changed: comes off
		trainTidePR(13, "main", trainTideStageReady, trainTideOptIn),            // opted in: labelled
		trainTidePR(14, "main", trainTideStageReview, hold),                     // left the merge stages, not the hive's: still comes off
		trainTidePR(15, "main", trainTideStageReady, trainTideAuthorHive, hold), // labelled and wanted: nothing
	}
	c.reconcileTrainHoldLabels(context.Background(), plan, prs)
	want := []string{"remove:12:" + hold, "remove:14:" + hold, "add:10:" + hold, "add:13:" + hold}
	if !slices.Equal(tide.labels, want) {
		t.Fatalf("label writes = %v, want %v", tide.labels, want)
	}
}

// A pull request the hive may not label is not seated in a train: nothing
// could keep another merger off it while the train tests it.
func TestTrainPRDoesNotSeatAPullRequestTheHiveMayNotLabel(t *testing.T) {
	c, tide := trainTideFixture(t, trainPRAllGreen)
	tide.gate = trainTideGate()
	plan, front := trainPRPlanFixture(10, 11)
	tide.prs[10] = trainPRMemberPR(10, trainPRSHA(10), trainTideAuthorHive)
	tide.prs[11] = trainPRMemberPR(11, trainPRSHA(11)) // somebody else's, not opted in
	ok, reason, err := c.trainPRMemberEligible(context.Background(), plan, trainPRMemberRef{PR: 11, Head: trainPRSHA(11)})
	if err != nil || ok || reason != trainPRMemberNotLabelable {
		t.Fatalf("eligible=%v reason=%q err=%v, want the pull request kept out of trains for the label", ok, reason, err)
	}
	if ok, reason, err := c.trainPRMemberEligible(context.Background(), plan, trainPRMemberRef{PR: 10, Head: trainPRSHA(10)}); err != nil || !ok {
		t.Fatalf("the hive's own pull request: eligible=%v reason=%q err=%v, want it eligible", ok, reason, err)
	}
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(tide.opened) != 0 {
		t.Fatalf("opened = %v, want no train of one hive pull request and one the hive may not label", tide.opened)
	}
	// Opted in, it rides.
	tide.prs[11] = trainPRMemberPR(11, trainPRSHA(11), trainTideOptIn)
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(tide.opened) != 1 {
		t.Fatalf("opened = %v, want a train once both may be labelled", tide.opened)
	}
}

// trainTideCulprit runs a batch of two to the point where #11 is found by
// elimination, with member pull requests carrying the given labels.
func trainTideCulprit(t *testing.T, gate *writeback.Gate, commentErr error, labels11 ...string) (*Engine, *trainTideFake, int) {
	t.Helper()
	const firstTrainHead = 301
	checks := func(sha string) []map[string]any {
		if n, _ := strconv.Atoi(strings.TrimLeft(sha, "0")); n == firstTrainHead {
			return trainPRRed()
		}
		return trainPRGreen()
	}
	c, tide := trainTideFixture(t, checks)
	tide.gate = gate
	plan, front := trainPRPlanFixture(10, 11)
	tide.prs[10] = trainPRMemberPR(10, trainPRSHA(10), trainTideAuthorHive)
	tide.prs[11] = trainPRMemberPR(11, trainPRSHA(11), labels11...)
	for i := 0; i < 2; i++ {
		if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
	}
	if len(tide.opened) != 2 {
		t.Fatalf("opened = %v, want the batch and its front half", tide.opened)
	}
	tide.commentErr = commentErr
	if _, err := c.tryTrainPullRequest(trainPRContext(plan, 10), front); err != nil {
		t.Fatalf("land the half: %v", err)
	}
	if !slices.Equal(tide.merged, []int{tide.opened[1]}) {
		t.Fatalf("merged = %v, want the half #%d", tide.merged, tide.opened[1])
	}
	return c, tide, tide.opened[1]
}

// The culprit is told on its own pull request when the gate allows the hive
// there: its own pull request, read fresh because a culprit found by
// elimination was never read by that pass.
func TestTrainPRCulpritIsToldThroughTheGateOnTheHivesOwnPullRequest(t *testing.T) {
	c, tide, half := trainTideCulprit(t, trainTideGate(), nil, trainTideAuthorHive)
	if told := trainTideOnlyComment(t, tide, 11); !strings.Contains(told, "check `ci` failed") {
		t.Fatalf("comment on the culprit = %q, want the check named", told)
	}
	if len(tide.comments[half]) != 0 {
		t.Fatalf("comments on the merged train = %q, want none: the culprit was told itself", tide.comments[half])
	}
	if _, ok := c.trainPREjected("acme", "widget", 11); !ok {
		t.Fatal("the culprit is not kept out of trains")
	}
}

// Where the gate keeps the hive off the culprit's pull request (the notice
// kind is for the hive's own items), the train pull request carries the
// word and names the culprit, so nothing is kept out silently.
func TestTrainPRCulpritIsNamedOnTheTrainWhenTheGateKeepsTheHiveOffIt(t *testing.T) {
	c, tide, half := trainTideCulprit(t, trainTideGate(), nil, trainTideOptIn)
	if len(tide.comments[11]) != 0 {
		t.Fatalf("comments on the culprit = %q, want none: the gate refuses the hive there", tide.comments[11])
	}
	note := trainTideOnlyComment(t, tide, half)
	for _, want := range []string{"#11 left the merge train", "check `ci` failed", trainPRSentBackMarker} {
		if !strings.Contains(note, want) {
			t.Fatalf("note on the train = %q, want it to contain %q", note, want)
		}
	}
	if _, ok := c.trainPREjected("acme", "widget", 11); !ok {
		t.Fatal("the culprit is not kept out of trains although the train names it")
	}
}

// When nobody can be told, the commit is not kept out: the next train finds
// it again rather than a pull request vanishing from trains without a word.
func TestTrainPRCulpritIsNotKeptOutSilently(t *testing.T) {
	c, tide, _ := trainTideCulprit(t, trainTideGate(), fmt.Errorf("comments are failing"), trainTideAuthorHive)
	if len(tide.comments[11]) != 0 {
		t.Fatalf("comments = %q, want none delivered", tide.comments[11])
	}
	if ej, ok := c.trainPREjected("acme", "widget", 11); ok {
		t.Fatalf("ejection = %+v, want none: nobody was told", ej)
	}
	if _, ok := c.mergeTrainVerdictFor(stageLaneSelf, "acme", "widget", 11, trainPRSHA(11)); ok {
		t.Fatal("the culprit carries a failing verdict nobody was told about")
	}
}

// trainTideLabelled is what the fixture's server lists as the open pull
// requests wearing the hold label.
var trainTideLabelled = []map[string]any{}

// When a repository's lanes stop (its auto-merge is off) no train will land
// anything there, so the hold labels this process put on come off. A
// repository the process never labelled costs no call: a disabled
// repository is skipped before any API request.
func TestReleaseTrainHoldLabelsWhenTheLanesStop(t *testing.T) {
	t.Cleanup(func() { trainTideLabelled = []map[string]any{} })
	trainTideLabelled = []map[string]any{{"number": 7, "pull_request": map[string]any{}}, {"number": 9, "pull_request": map[string]any{}}}
	c, tide := trainTideFixture(t, trainPRAllGreen)
	hold := hgithub.TrainTideHoldLabel

	c.releaseTrainHoldLabels(context.Background(), "acme/widget", "acme", "widget")
	if len(tide.labels) != 0 {
		t.Fatalf("label writes = %v, want none in a repository this process never labelled", tide.labels)
	}
	c.noteTrainHoldLabelled("acme", "widget", true)
	c.releaseTrainHoldLabels(context.Background(), "acme/widget", "acme", "widget")
	if want := []string{"remove:7:" + hold, "remove:9:" + hold}; !slices.Equal(tide.labels, want) {
		t.Fatalf("label writes = %v, want %v", tide.labels, want)
	}
	tide.labels = nil
	c.releaseTrainHoldLabels(context.Background(), "acme/widget", "acme", "widget")
	if len(tide.labels) != 0 {
		t.Fatalf("label writes on the next pass = %v, want none: the labels are gone", tide.labels)
	}
}
