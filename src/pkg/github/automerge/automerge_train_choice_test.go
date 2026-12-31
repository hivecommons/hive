package automerge

import (
	"fmt"
	"strings"
	"testing"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// Both sides of the threshold (hivecommons/hive#28920).
func TestTrainForecastChoosesTheFasterWay(t *testing.T) {
	base := trainForecast{Ready: 8, Chain: 8, Batch: 8, Samples: 10, LabelMerger: true, SingleMerge: time.Minute, MinSaving: 2 * time.Minute}
	for name, tc := range map[string]struct {
		edit  func(*trainForecast)
		train bool
		says  string
	}{
		"that evening: 22 minute checks beside a label merger": {func(f *trainForecast) { f.Checks = 22 * time.Minute }, false, "Merging one at a time: checks take about 22 minutes, so a train would be slower (measured on the last 10 green pull requests)."},
		"exactly the saving that is asked":                     {func(f *trainForecast) { f.Checks = 6 * time.Minute }, true, "Merging in trains: 8 pull requests are ready and checks take about 6 minutes, so a train is faster (measured on the last 10 green pull requests)."},
		"a second short of it":                                 {func(f *trainForecast) { f.Checks = 6*time.Minute + time.Second }, false, "a train would be slower"},
		"a longer queue does not beat a label merger":          {func(f *trainForecast) { f.Checks, f.Ready = 22*time.Minute, 80 }, false, "a train would be slower"},
		"no label merger, shared files are tested again":       {func(f *trainForecast) { f.Checks, f.Ready, f.Chain, f.LabelMerger = 22*time.Minute, 3, 3, false }, true, "a train is faster"},
		"no label merger, nothing shared":                      {func(f *trainForecast) { f.Checks, f.Ready, f.Chain, f.LabelMerger = 22*time.Minute, 3, 0, false }, false, "no two ready pull requests share files"},
		"a long queue of strangers is not a train":             {func(f *trainForecast) { f.Checks, f.Ready, f.Chain = 6*time.Minute, 80, 1 }, false, "no two ready pull requests share files"},
		"one ready":    {func(f *trainForecast) { f.Checks, f.Ready = time.Minute, 1 }, false, "fewer than two"},
		"not measured": {func(f *trainForecast) { f.Checks, f.Samples = time.Minute, trainChoiceMinSamples-1 }, false, "has not measured yet"},
	} {
		t.Run(name, func(t *testing.T) {
			f := base
			tc.edit(&f)
			train, sentence := f.choose()
			if train != tc.train || !strings.Contains(sentence, tc.says) {
				t.Fatalf("train = %v %q, want %v %q", train, sentence, tc.train, tc.says)
			}
		})
	}
}

// The engine serves the base only while a train is faster, and does not drop a
// train that is open.
func TestTrainsServeTheBaseOnlyWhileTheyAreFaster(t *testing.T) {
	c, _ := trainPRFixture(t, trainPRAllGreen)
	policy := c.trainPullRequestPolicy()
	policy.OnlyWhenFaster, policy.SingleMergeTime, policy.MinSaving, policy.BatchSize = true, time.Minute, 2*time.Minute, 8
	c.trainPullRequestPolicy = func() TrainPullRequestPolicy { return policy }
	measure := func(took time.Duration, from int) {
		for i := range trainChoiceSamples {
			c.noteCIWallTime("acme", "widget", "main", fmt.Sprintf("h%d", from+i), hgithub.CommitCIState{Green: true, WallTime: took, Observed: map[string]bool{"tide": true}})
		}
	}
	var members []mergeTrainMember
	for n := 10; n < 18; n++ {
		c.noteMergeTrainOutcome(stageLaneSelf, "acme", "widget", n, trainPRSHA(n), "")
		members = append(members, mergeTrainMember{Number: n, Base: "main", Head: "b", HeadSHA: trainPRSHA(n), Files: []string{"pkg/widget.go", fmt.Sprint(n)}, Readiness: mergeTrainReadinessReady, MergeableState: "clean"})
	}
	c.trainPRSeatMembers(stageLaneSelf, "acme", "widget", members)

	measure(22*time.Minute, 0)
	if why := c.trainPRNotServedWhy("acme", "widget", "main"); !strings.HasPrefix(why, "Merging one at a time: checks take about 22 minutes") {
		t.Fatalf("not served why = %q, want the slow checks named", why)
	}
	if c.trainPRLandsBase("acme", "widget", "main") {
		t.Fatal("a slower train still holds ready pull requests off the single-merge path")
	}
	key := trainPRSessionKey("acme", "widget", "main")
	c.trainPRSetSession(key, &trainPRSession{Number: 300, Base: "main"})
	if !c.trainPRServesBase("acme", "widget", "main") {
		t.Fatal("an open train was dropped because a new one would be slower")
	}
	c.trainPRClearSession(key)

	measure(4*time.Minute, 100)
	if !c.trainPRServesBase("acme", "widget", "main") {
		t.Fatalf("not served with 4 minute checks: %q", c.trainPRNotServedWhy("acme", "widget", "main"))
	}
}

// With a slower train the labelling pass hands a ready pull request over as
// with trains off.
func TestLabellingPassLabelsWhileATrainWouldBeSlower(t *testing.T) {
	engine, tr, pass := trainLinePass(t, true, readySpec())
	policy := engine.trainPullRequestPolicy()
	policy.OnlyWhenFaster, policy.SingleMergeTime = true, time.Minute
	engine.trainPullRequestPolicy = func() TrainPullRequestPolicy { return policy }
	pass(0)
	if len(tr.calls) != 1 || len(tr.holds) != 0 {
		t.Fatalf("labels = %v holds = %v, want the single-merge path", tr.calls, tr.holds)
	}
}
