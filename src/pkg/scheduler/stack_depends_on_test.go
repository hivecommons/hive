package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Active stacking, dependent mode (hivecommons/hive#22846): a `Depends-on: #N`
// line in an issue body is a prerequisite signal too. When N is (or is closed
// by) an open hive PR, the issue is dispatched on that PR's head as the next
// native-stack layer; every guard leaves it dispatched as today.

func stackDependsOnIssues(body string) []github.Issue {
	return []github.Issue{{Repo: "test-org/console", Number: 42, Title: "second step", AgeMinutes: 5, Body: body}}
}

func TestStackDependsOn_IssuePrereqStacks(t *testing.T) {
	s := newStackingScheduler(config.StackModeDependent, 0, true)
	out, _ := s.formatIssueListLeased("fixer", stackDependsOnIssues("Depends-on: #41"), false, leaseAt("fixer", 0, stackPrereqPR()))
	for _, want := range []string{"test-org/console#42", "its blocker test-org/console#41 is in open PR #500", "base `hive/fix-41`", "layer 2 of #500", "Stacked on #500"} {
		if !strings.Contains(out, want) {
			t.Errorf("kick missing %q:\n%s", want, out)
		}
	}
	refsOut, _ := s.formatIssueListLeased("fixer", stackDependsOnIssues("Depends-on: #41"), true, leaseAt("fixer", 0, stackPrereqPR()))
	if !strings.Contains(refsOut, "console#42 (stack on #500, base hive/fix-41)") {
		t.Fatalf("refs-only kick must name the stacked base:\n%s", refsOut)
	}
}

func TestStackDependsOn_PRPrereqStacks(t *testing.T) {
	s := newStackingScheduler(config.StackModeFamily, 0, true)
	out, _ := s.formatIssueListLeased("fixer", stackDependsOnIssues("Some text.\n\n- Depends on: #500\n"), false, leaseAt("fixer", 0, stackPrereqPR()))
	for _, want := range []string{"it depends on open PR #500", "base `hive/fix-41`", "layer 2 of #500"} {
		if !strings.Contains(out, want) {
			t.Errorf("kick missing %q:\n%s", want, out)
		}
	}
}

func TestStackDependsOn_ModeOffIsUnchanged(t *testing.T) {
	issues := stackDependsOnIssues("Depends-on: #41")
	baseline := newSchedulerWithIoscan(false)
	want, _ := baseline.formatIssueListLeased("fixer", issues, false, leaseAt("fixer", 0, stackPrereqPR()))
	for _, mode := range []string{"", config.StackModeOff} {
		s := newStackingScheduler(mode, 0, true)
		got, _ := s.formatIssueListLeased("fixer", issues, false, leaseAt("fixer", 0, stackPrereqPR()))
		if got != want {
			t.Fatalf("mode %q changed the kick:\ngot:\n%s\nwant:\n%s", mode, got, want)
		}
		if strings.Contains(got, "stacked dispatch") || !strings.Contains(got, "console#42") {
			t.Fatalf("mode %q must offer the issue as plain ready work:\n%s", mode, got)
		}
	}
}

func TestStackDependsOn_GuardFallsBackToPlainDispatch(t *testing.T) {
	fork := stackPrereqPR()
	fork.FromFork = true
	s := newStackingScheduler(config.StackModeDependent, 0, true)
	out, _ := s.formatIssueListLeased("fixer", stackDependsOnIssues("Depends-on: #41"), false, leaseAt("fixer", 0, fork))
	if strings.Contains(out, "stacked dispatch") || !strings.Contains(out, "console#42") || strings.Contains(out, "(none ready)") {
		t.Fatalf("a failed guard must leave the issue dispatched as today:\n%s", out)
	}
}

func TestStackDependsOn_NoNativeStacksFallsBackToPlainDispatch(t *testing.T) {
	issues := stackDependsOnIssues("Depends-on: #41")
	baseline := newSchedulerWithIoscan(false)
	want, _ := baseline.formatIssueListLeased("fixer", issues, false, leaseAt("fixer", 0, stackPrereqPR()))
	s := newStackingScheduler(config.StackModeDependent, 0, false)
	got, _ := s.formatIssueListLeased("fixer", issues, false, leaseAt("fixer", 0, stackPrereqPR()))
	if got != want {
		t.Fatalf("without stackEntry the kick must match mode off:\ngot:\n%s\nwant:\n%s", got, want)
	}
	// A scheduler with no probe installed is the same as no native stacks.
	s.SetNativeStacksAvailable(nil)
	if got, _ := s.formatIssueListLeased("fixer", issues, false, leaseAt("fixer", 0, stackPrereqPR())); got != want {
		t.Fatalf("without a probe the kick must match mode off:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestPlanDependsOnLayer_Guards(t *testing.T) {
	pol := config.StackedPRsConfig{}.PolicyFor("test-org/console")
	pol.Mode = config.StackModeDependent
	issue := stackDependsOnIssues("Depends-on: #41")[0]
	pr := stackPrereqPR

	if plan, reason := planDependsOnLayer(issue, pol, []github.PullRequest{pr()}, true, nil); reason != "" || plan.Prereq != 500 || plan.BaseRef != "hive/fix-41" || plan.Layer != 2 || plan.Blocker != "test-org/console#41" {
		t.Fatalf("plan = %+v, %q; want layer 2 on #500 for blocker #41", plan, reason)
	}
	onPR := issue
	onPR.Body = "Depends-on: #500"
	if plan, reason := planDependsOnLayer(onPR, pol, []github.PullRequest{pr()}, true, nil); reason != "" || plan.Prereq != 500 || plan.BaseRef != "hive/fix-41" || plan.Blocker != "" {
		t.Fatalf("plan = %+v, %q; want a layer directly on PR #500", plan, reason)
	}

	offPol := pol
	offPol.Mode = config.StackModeOff
	unsetPol := pol
	unsetPol.Mode = ""
	unknownPol := pol
	unknownPol.Mode = "stacked"
	twoLayerPol := pol
	twoLayerPol.MaxLayers = 2
	noLine := issue
	noLine.Body = "no prerequisite here"
	twoRefs := issue
	twoRefs.Body = "Depends-on: #41, #40"
	crossRepo := issue
	crossRepo.Body = "Depends-on: other-org/lib#41"
	crossRepoPR := issue
	crossRepoPR.Body = "Depends-on: https://github.com/other-org/lib/pull/500"
	fork := pr()
	fork.FromFork = true
	person := pr()
	person.AppAuthored = false
	person.HiveAttributed = false
	merged := pr()
	merged.State = "merged"
	twoLayerStack := pr()
	twoLayerStack.NativeStack = &github.NativeStackEntry{Stack: 3, OpenPosition: 2, OpenSize: 2}
	notTop := pr()
	notTop.NativeStack = &github.NativeStackEntry{Stack: 3, OpenPosition: 1, OpenSize: 2}

	cases := []struct {
		name   string
		issue  github.Issue
		pol    config.StackedPRsPolicy
		prs    []github.PullRequest
		native bool
		want   string
	}{
		{"mode off", issue, offPol, []github.PullRequest{pr()}, true, stackHoldModeOff},
		{"mode unset", issue, unsetPol, []github.PullRequest{pr()}, true, stackHoldModeOff},
		{"unknown mode", issue, unknownPol, []github.PullRequest{pr()}, true, stackHoldModeOff},
		{"no stackEntry", issue, pol, []github.PullRequest{pr()}, false, stackHoldNoNativeStacks},
		{"no stackEntry, PR named directly", onPR, pol, []github.PullRequest{pr()}, false, stackHoldNoNativeStacks},
		{"no Depends-on line", noLine, pol, []github.PullRequest{pr()}, true, stackSkipDependsOn},
		{"two prerequisites", twoRefs, pol, []github.PullRequest{pr()}, true, stackSkipDependsOn},
		{"cross-repo prerequisite", crossRepo, pol, []github.PullRequest{pr()}, true, stackHoldCrossRepo},
		{"no prerequisite PR", issue, pol, nil, true, stackHoldNoPrereqPR},
		{"fork head", issue, pol, []github.PullRequest{fork}, true, stackHoldFork},
		{"fork head named directly", onPR, pol, []github.PullRequest{fork}, true, stackHoldFork},
		{"a person's PR", issue, pol, []github.PullRequest{person}, true, stackHoldPersonHead},
		{"a person's PR named directly", onPR, pol, []github.PullRequest{person}, true, stackHoldPersonHead},
		{"merged PR named directly", onPR, pol, []github.PullRequest{merged}, true, stackHoldNoPrereqPR},
		{"not the top layer", issue, pol, []github.PullRequest{notTop}, true, stackHoldNotTop},
		{"max_layers 2 on a 2-layer stack", issue, twoLayerPol, []github.PullRequest{twoLayerStack}, true, stackHoldMaxLayers},
		{"max_layers 2 on a 2-layer stack named directly", onPR, twoLayerPol, []github.PullRequest{twoLayerStack}, true, stackHoldMaxLayers},
		{"cross-repo PR named directly", crossRepoPR, pol, []github.PullRequest{pr()}, true, stackHoldCrossRepo},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if plan, reason := planDependsOnLayer(tc.issue, tc.pol, tc.prs, tc.native, nil); reason != tc.want {
				t.Fatalf("reason = %q (plan %+v), want %q", reason, plan, tc.want)
			}
		})
	}
}
