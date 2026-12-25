package automerge

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// hivecommons/hive#26719: with the train pull request on, green and approved
// pull requests waiting for a base-refresh slot never got a train seat, so
// none was ever built, and nothing said so.

func trainPRSeatFixture(t *testing.T, served bool) (*Engine, func() string, []*gh.PullRequest) {
	t.Helper()
	t0 := time.Date(2026, 12, 24, 4, 0, 0, 0, time.UTC)
	api := &mergeTrainAPI{
		files: map[int][]string{60: {"a.go"}, 61: {"b.go"}, 62: {"a.go"}},
		state: map[int]string{60: "clean", 61: "clean", 62: "clean"},
	}
	srv := newMergeTrainServer(t, api)
	t.Cleanup(srv.Close)
	c, logs := newMergeTrainEngine(t, srv.URL, DefaultMergeTrainPolicy, nil)
	if served {
		c.trainPullRequestPolicy = func() TrainPullRequestPolicy {
			return TrainPullRequestPolicy{Enabled: true, Repos: map[string]bool{"acme/widget": true}, Bases: map[string]bool{"acme/widget#v5": true}, BatchSize: 2}
		}
	}
	// The planning server serves no pull request list to adopt from.
	c.noteTrainPRAdoptionAsked(trainPRSessionKey("acme", "widget", "v5"))
	return c, logs.String, []*gh.PullRequest{mtPR(60, t0, ""), mtPR(61, t0.Add(time.Minute), ""), mtPR(62, t0.Add(2*time.Minute), "")}
}

func trainPRSeatPlan(c *Engine, prs []*gh.PullRequest) *mergeTrainPlan {
	return c.planMergeTrains(context.Background(), stageLaneTrusted, "acme/widget", "acme", "widget", prs, func(*gh.PullRequest) string { return "" })
}

func TestTrainPRSeatsPullRequestsWaitingForARefreshSlot(t *testing.T) {
	c, logs, prs := trainPRSeatFixture(t, true)
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 60, "sha60", basePreparationSlotsInUse)
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 61, "sha61", basePreparationQueuedPrefix+"60")
	// #62 shares a file with #60 but is still soaking.
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 62, "sha62", prstage.ContributorLaneReasonSoaking)

	plan := trainPRSeatPlan(c, prs)
	g, ok := plan.group(60)
	if !ok || !slices.Equal(g.Order, []int{60, 61}) {
		t.Fatalf("groups = %+v, want one train of the two waiting pull requests, which share no file", plan.groups)
	}
	if !plan.isCandidate(62) {
		t.Fatal("a soaking pull request must not hold a seat on a served base")
	}
	if !c.trainPRBypassCurrentBase(trainPRContext(plan, 60), "acme", "widget", "v5", 60) {
		t.Fatal("the behind front of a batch must skip its refresh")
	}
	c.logTrainPRPass(plan, prs)
	for _, want := range []string{"train pull request: pass", "base=v5", "served=true", "front=60", "ready=\"[60 61]\"", "did not reach the merge point"} {
		if !strings.Contains(logs(), want) {
			t.Fatalf("log misses %q:\n%s", want, logs())
		}
	}
}

func TestTrainPRSeatRuleLeavesOtherBasesAlone(t *testing.T) {
	c, logs, prs := trainPRSeatFixture(t, false)
	for _, pr := range prs {
		c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", pr.GetNumber(), pr.GetHead().GetSHA(), basePreparationSlotsInUse)
	}
	plan := trainPRSeatPlan(c, prs)
	if len(plan.groups) != 0 {
		t.Fatalf("groups = %+v, want none: the setting is off", plan.groups)
	}
	c.logTrainPRPass(plan, prs)
	if strings.Contains(logs(), "train pull request") {
		t.Fatalf("a hive that has not opted in logged about the feature:\n%s", logs())
	}
}

func TestTrainPRPassLogNamesWhyTheBaseIsNotServed(t *testing.T) {
	c, logs, prs := trainPRSeatFixture(t, true)
	c.trainPRSetCooldown(trainPRSessionKey("acme", "widget", "v5"), c.clock().Add(time.Hour))
	c.logTrainPRPass(trainPRSeatPlan(c, prs), prs)
	if !strings.Contains(logs(), "served=false") || !strings.Contains(logs(), "cooling down until") {
		t.Fatalf("log does not say why the base is not served:\n%s", logs())
	}
}

// A behind head skipped its refresh for a train pull request; the batch then
// shrank to one. It must not be merged untested on the tip, and the member
// that left must lose its seat so the next pass does not repeat the build.
func TestTrainPRBypassedHeadIsNotMergedWhenNoneIsBuilt(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	plan, front := trainPRPlanFixture(10, 11)
	trainPRSeedMembers(fake, 10, 11)
	fake.conflictHeads[trainPRSHA(11)] = true
	ctx := trainPRContext(plan, 10)
	if !c.trainPRBypassCurrentBase(ctx, "acme", "widget", "main", 10) {
		t.Fatal("the front of a batch of two must skip its refresh")
	}
	reason, err := c.tryTrainPullRequest(ctx, front)
	if err != nil || reason != trainPRNotBuiltReason {
		t.Fatalf("reason/err = %q/%v, want %q", reason, err, trainPRNotBuiltReason)
	}
	if len(fake.opened) != 0 {
		t.Fatalf("opened = %v, want none", fake.opened)
	}
	if v, ok := c.mergeTrainVerdictFor(plan.lane, "acme", "widget", 11, trainPRSHA(11)); !ok || v.landable || v.readiness != mergeTrainReadinessUnready {
		t.Fatalf("verdict of the member that left = %+v (%v), want unready", v, ok)
	}
}

// The one-shot sweeps build an engine per pass over one client.
func TestTrainPRStateIsSharedAcrossEngines(t *testing.T) {
	client := github.NewClient("token", "acme", []string{"widget"}, nil, "http://127.0.0.1:0")
	first, second := New(client, Options{}), New(client, Options{})
	key := trainPRSessionKey("acme", "widget", "main")
	until := time.Now().Add(time.Hour)
	first.trainPRSetCooldown(key, until)
	first.trainPRSetSession(key, &trainPRSession{Number: 7})
	if got := second.trainPRCooldownUntil(key); !got.Equal(until) {
		t.Fatalf("cooldown on the next engine = %v, want %v", got, until)
	}
	if s := second.trainPRSessionFor(key); s == nil || s.Number != 7 {
		t.Fatalf("session on the next engine = %+v, want #7", s)
	}
}

// The base-refresh wait kept for the train pull request reads as no verdict
// everywhere else, as it did when it was forgotten.
func TestTrainPRKeptWaitDoesNotEndACarriedSeat(t *testing.T) {
	c, _, _ := trainPRSeatFixture(t, false)
	c.noteMergeTrainOutcome(stageLaneTrusted, "acme", "widget", 60, "sha60", basePreparationSlotsInUse)
	if !c.mergeTrainRefreshPending(stageLaneTrusted, "acme", "widget", 60, "sha60") {
		t.Fatal("a refreshed member waiting for a slot lost its carried seat")
	}
}

type trainPRSerializedFake struct{ *trainPRFake }

func (trainPRSerializedFake) SerializedLane() (func(repo string) string, github.SerializedLaneGate) {
	return func(string) string { return config.MergeStrategyHiveSerialized }, nil
}

// The serialized lane merges before the train pull request's routing, so a
// behind head must keep its current-base gate there.
func TestTrainPRDoesNotServeASerializedRepository(t *testing.T) {
	c, fake := trainPRFixture(t, trainPRAllGreen)
	c.transport = trainPRSerializedFake{fake}
	plan, _ := trainPRPlanFixture(10, 11)
	if c.trainPRServesBase("acme", "widget", "main") {
		t.Fatal("a serialized repository is served")
	}
	if c.trainPRBypassCurrentBase(trainPRContext(plan, 10), "acme", "widget", "main", 10) {
		t.Fatal("a behind head skipped its refresh on a serialized repository")
	}
}
