package scheduler

import (
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Active stacking, dependent mode (hivecommons/hive#22846): a blocked issue
// whose single blocker is in an open hive PR is dispatched at once as the
// next layer of that PR's native stack; every guard falls back to the hold.

func newStackingScheduler(mode string, maxLayers int, native bool) *Scheduler {
	off := false
	cfg := &config.Config{
		Project: config.ProjectConfig{Org: "test-org", Repos: []string{"test-org/console"}},
		Ioscan:  config.IoscanConfig{Enabled: &off},
	}
	cfg.Governor.StackedPRs.Mode = mode
	if maxLayers > 0 {
		cfg.Governor.StackedPRs.MaxLayers = &maxLayers
	}
	s := New(cfg, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	s.SetNativeStacksAvailable(func() bool { return native })
	return s
}

func stackPrereqPR() github.PullRequest {
	return github.PullRequest{
		Repo: "test-org/console", Number: 500, State: github.PRStateOpen,
		HeadRef: "hive/fix-41", BaseRef: "main", AppAuthored: true, HiveAttributed: true,
		LinkedIssues: []github.PRLinkedIssue{{Number: 41}},
	}
}

func stackDependentIssues() []github.Issue {
	return []github.Issue{
		{Repo: "test-org/console", Number: 42, Title: "second step", AgeMinutes: 5,
			DependsOn: []github.IssueDependency{{Key: "test-org/console#41"}}},
	}
}

func TestStackDependent_DispatchesOnHivePrereq(t *testing.T) {
	s := newStackingScheduler(config.StackModeDependent, 0, true)
	out, _ := s.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, stackPrereqPR()))
	if strings.Contains(out, "Blocked by open dependencies") || strings.Contains(out, "(none ready)") {
		t.Fatalf("a stackable dependent issue must be offered, not held:\n%s", out)
	}
	for _, want := range []string{"test-org/console#42", "second step", "open PR #500", "base `hive/fix-41`", "layer 2 of #500", "Stacked on #500"} {
		if !strings.Contains(out, want) {
			t.Errorf("kick missing %q:\n%s", want, out)
		}
	}
	refs := s.kickIssueRefs(stackDependentIssues(), []github.PullRequest{stackPrereqPR()})
	if len(refs) != 1 || refs[0].Number != 42 {
		t.Fatalf("kickIssueRefs = %+v, want #42 claimed like ready work", refs)
	}
}

func TestStackDependent_FamilyModeAlsoStacksDependentWork(t *testing.T) {
	s := newStackingScheduler(config.StackModeFamily, 0, true)
	out, _ := s.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, stackPrereqPR()))
	if !strings.Contains(out, "stacked dispatch") {
		t.Fatalf("family mode includes dependent stacking:\n%s", out)
	}
}

func TestStackDependent_ModeOffIsUnchanged(t *testing.T) {
	baseline := newSchedulerWithIoscan(false)
	want, _ := baseline.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, stackPrereqPR()))
	for _, mode := range []string{"", config.StackModeOff} {
		s := newStackingScheduler(mode, 0, true)
		got, _ := s.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, stackPrereqPR()))
		if got != want {
			t.Fatalf("mode %q changed the kick:\ngot:\n%s\nwant:\n%s", mode, got, want)
		}
		if !strings.Contains(got, "console#42 blocked by test-org/console#41") {
			t.Fatalf("mode %q must hold the dependent issue:\n%s", mode, got)
		}
		if refs := s.kickIssueRefs(stackDependentIssues(), []github.PullRequest{stackPrereqPR()}); len(refs) != 0 {
			t.Fatalf("mode %q: kickIssueRefs = %+v, want none", mode, refs)
		}
	}
}

func TestStackDependent_NoNativeStacksHolds(t *testing.T) {
	s := newStackingScheduler(config.StackModeDependent, 0, false)
	out, _ := s.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, stackPrereqPR()))
	if !strings.Contains(out, "console#42 blocked by test-org/console#41") || strings.Contains(out, "stacked dispatch") {
		t.Fatalf("without stackEntry the issue is held as today:\n%s", out)
	}
	// A scheduler with no probe installed is the same as no native stacks.
	s.SetNativeStacksAvailable(nil)
	if refs := s.kickIssueRefs(stackDependentIssues(), []github.PullRequest{stackPrereqPR()}); len(refs) != 0 {
		t.Fatalf("kickIssueRefs = %+v, want none without a probe", refs)
	}
}

func TestPlanDependentLayer_Guards(t *testing.T) {
	pol := config.StackedPRsConfig{}.PolicyFor("test-org/console")
	pol.Mode = config.StackModeDependent
	issue := stackDependentIssues()[0]
	pr := stackPrereqPR

	if plan, reason := planDependentLayer(issue, pol, []github.PullRequest{pr()}, true, nil); reason != "" || plan.Prereq != 500 || plan.BaseRef != "hive/fix-41" || plan.Layer != 2 {
		t.Fatalf("plan = %+v, %q; want layer 2 on #500", plan, reason)
	}

	twoBlockers := issue
	twoBlockers.DependsOn = []github.IssueDependency{{Key: "test-org/console#41"}, {Key: "test-org/console#40"}}
	crossRepo := issue
	crossRepo.DependsOn = []github.IssueDependency{{Key: "other-org/lib#41"}}
	offPol := pol
	offPol.Mode = config.StackModeOff
	twoLayerPol := pol
	twoLayerPol.MaxLayers = 2

	fork := pr()
	fork.FromFork = true
	person := pr()
	person.AppAuthored = false
	person.HiveAttributed = false
	// A hive-attributed PR opened on a person's credentials: the relay's
	// person's-PR base gate would refuse the stacked PR, so it is held.
	attributedPerson := pr()
	attributedPerson.AppAuthored = false
	closed := pr()
	closed.State = "closed"
	merged := pr()
	merged.MergedAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	other := pr()
	other.Number = 501
	other.HeadRef = "hive/other"
	notTop := pr()
	notTop.NativeStack = &github.NativeStackEntry{Stack: 3, OpenPosition: 1, OpenSize: 2}
	fullStack := pr()
	fullStack.NativeStack = &github.NativeStackEntry{Stack: 3, OpenPosition: 4, OpenSize: 4}
	twoLayerStack := pr()
	twoLayerStack.NativeStack = &github.NativeStackEntry{Stack: 3, OpenPosition: 2, OpenSize: 2}
	refsOnly := pr()
	refsOnly.LinkedIssues = nil
	refsOnly.ReferencedIssues = []github.PRLinkedIssue{{Number: 41, Via: github.PRLinkViaRefs}}

	cases := []struct {
		name   string
		issue  github.Issue
		pol    config.StackedPRsPolicy
		prs    []github.PullRequest
		native bool
		want   string
	}{
		{"mode off", issue, offPol, []github.PullRequest{pr()}, true, stackHoldModeOff},
		{"no stackEntry", issue, pol, []github.PullRequest{pr()}, false, stackHoldNoNativeStacks},
		{"two open blockers", twoBlockers, pol, []github.PullRequest{pr()}, true, stackHoldBlockers},
		{"cross-repo blocker", crossRepo, pol, []github.PullRequest{pr()}, true, stackHoldCrossRepo},
		{"no prerequisite PR", issue, pol, nil, true, stackHoldNoPrereqPR},
		{"only a soft reference", issue, pol, []github.PullRequest{refsOnly}, true, stackHoldNoPrereqPR},
		{"closed prerequisite", issue, pol, []github.PullRequest{closed}, true, stackHoldNoPrereqPR},
		{"merged prerequisite", issue, pol, []github.PullRequest{merged}, true, stackHoldNoPrereqPR},
		{"two PRs close the blocker", issue, pol, []github.PullRequest{pr(), other}, true, stackHoldAmbiguous},
		{"fork head", issue, pol, []github.PullRequest{fork}, true, stackHoldFork},
		{"a person's PR", issue, pol, []github.PullRequest{person}, true, stackHoldPersonHead},
		{"a hive-attributed PR on a person's credentials", issue, pol, []github.PullRequest{attributedPerson}, true, stackHoldPersonHead},
		{"not the top layer", issue, pol, []github.PullRequest{notTop}, true, stackHoldNotTop},
		{"stack at max_layers", issue, pol, []github.PullRequest{fullStack}, true, stackHoldMaxLayers},
		{"max_layers 2 on a 2-layer stack", issue, twoLayerPol, []github.PullRequest{twoLayerStack}, true, stackHoldMaxLayers},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if plan, reason := planDependentLayer(tc.issue, tc.pol, tc.prs, tc.native, nil); reason != tc.want {
				t.Fatalf("reason = %q (plan %+v), want %q", reason, plan, tc.want)
			}
		})
	}

	// The same PR listed twice (Items and Attributed) is one prerequisite.
	if _, reason := planDependentLayer(issue, pol, []github.PullRequest{pr(), pr()}, true, nil); reason != "" {
		t.Fatalf("a PR listed twice must not read as ambiguous: %q", reason)
	}
	// max_layers 2 still allows the first stack (prerequisite plus one layer).
	if plan, reason := planDependentLayer(issue, twoLayerPol, []github.PullRequest{pr()}, true, nil); reason != "" || plan.Layer != 2 {
		t.Fatalf("max_layers 2 with a standalone prerequisite: plan %+v, %q", plan, reason)
	}
	// The top layer of a 2-layer stack takes layer 3 under the default.
	if plan, reason := planDependentLayer(issue, pol, []github.PullRequest{twoLayerStack}, true, nil); reason != "" || plan.Layer != 3 {
		t.Fatalf("top of a 2-layer stack: plan %+v, %q; want layer 3", plan, reason)
	}
}

// The stacked-dispatch counter (#22849) moves when the kick planner
// promotes a dependent issue to a stacked dispatch for its repository,
// and does not move when the issue stays held (mode off).
func TestStackDependent_DispatchCounterMoves(t *testing.T) {
	dispatches := func() int {
		for _, s := range github.DefaultStackCounters().Snapshot() {
			if s.Repo == "test-org/console" {
				return s.Dispatches
			}
		}
		return 0
	}

	before := dispatches()
	s := newStackingScheduler(config.StackModeDependent, 0, true)
	if out, _ := s.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, stackPrereqPR())); !strings.Contains(out, "stacked dispatch") {
		t.Fatalf("expected a stacked dispatch in the kick:\n%s", out)
	}
	if got := dispatches(); got != before+1 {
		t.Fatalf("stacked dispatches for test-org/console = %d, want %d after one stacked dispatch", got, before+1)
	}

	held := dispatches()
	off := newStackingScheduler(config.StackModeOff, 0, true)
	if out, _ := off.formatIssueListLeased("fixer", stackDependentIssues(), false, leaseAt("fixer", 0, stackPrereqPR())); strings.Contains(out, "stacked dispatch") {
		t.Fatalf("mode off must not dispatch as a stack layer:\n%s", out)
	}
	if got := dispatches(); got != held {
		t.Fatalf("stacked dispatches for test-org/console = %d with mode off, want unchanged %d", got, held)
	}
}
