package scheduler

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/redmain"
)

// Active stacking on the fix-main PR (hivecommons/hive#22889): while main is
// red, new hive work in that repository is dispatched as the next native
// stack layer on the open hive fix-main PR; every guard leaves the kick as
// it was.

func redMainFixPR() github.PullRequest {
	return github.PullRequest{
		Repo: "test-org/console", Number: 600, State: github.PRStateOpen,
		HeadRef: "hive/fix-main-unit", BaseRef: "main", AppAuthored: true, HiveAttributed: true,
		Labels: []string{redmain.FixesMainLabel},
	}
}

func redMainConsoleFacts(fix int) map[string]*github.RedMainFact {
	fact := &redmain.Fact{Repo: "test-org/console", Branch: "main", Check: "unit", TrackingIssue: 77}
	if fix > 0 {
		fact.FixPRs = []redmain.FixPR{{Number: fix, Via: redmain.ViaLabel}}
	}
	return map[string]*github.RedMainFact{"test-org/console": fact}
}

func redMainReadyIssues() []github.Issue {
	return []github.Issue{{Repo: "test-org/console", Number: 42, Title: "new feature", AgeMinutes: 5}}
}

func redMainLease(facts map[string]*github.RedMainFact, prs ...github.PullRequest) *bundleLease {
	l := leaseAt("fixer", 0, prs...)
	l.redMain = facts
	return l
}

func TestStackRedMain_NewWorkStacksOnHiveFix(t *testing.T) {
	dispatchesBefore := stackDispatchCount("test-org/console")
	for _, mode := range []string{config.StackModeDependent, config.StackModeFamily} {
		s := newStackingScheduler(mode, 0, true)
		out, _ := s.formatIssueListLeased("fixer", redMainReadyIssues(), false, redMainLease(redMainConsoleFacts(600), redMainFixPR()))
		for _, want := range []string{"test-org/console#42", "new feature", "stacked dispatch: main is red and open PR #600 fixes it", "base `hive/fix-main-unit`", "layer 2 of #600", "Stacked on #600"} {
			if !strings.Contains(out, want) {
				t.Errorf("mode %s: kick missing %q:\n%s", mode, want, out)
			}
		}
		refs, _ := s.formatIssueListLeased("fixer", redMainReadyIssues(), true, redMainLease(redMainConsoleFacts(600), redMainFixPR()))
		if !strings.Contains(refs, "test-org/console#42 (stack on #600, base hive/fix-main-unit)") {
			t.Errorf("mode %s: refs-only kick missing the stack base:\n%s", mode, refs)
		}
	}
	if after := stackDispatchCount("test-org/console"); after <= dispatchesBefore {
		t.Errorf("red-main stacked dispatches not counted: dispatches %d -> %d", dispatchesBefore, after)
	}
}

func TestStackRedMain_UnchangedWithoutStackableFix(t *testing.T) {
	s := newStackingScheduler(config.StackModeDependent, 0, true)
	want, _ := s.formatIssueListLeased("fixer", redMainReadyIssues(), false, leaseAt("fixer", 0, redMainFixPR()))
	if strings.Contains(want, "stacked dispatch") {
		t.Fatalf("green main must not stack:\n%s", want)
	}
	person := redMainFixPR()
	person.AppAuthored = false
	fork := redMainFixPR()
	fork.FromFork = true
	closed := redMainFixPR()
	closed.State = "closed"
	carried := redMainConsoleFacts(600)
	carried["test-org/console"].FixPRs[0].CarriedBy = 610
	tracking := redMainReadyIssues()
	tracking[0].Number = 77

	cases := []struct {
		name   string
		issues []github.Issue
		lease  *bundleLease
	}{
		{"no fix-main PR", redMainReadyIssues(), redMainLease(redMainConsoleFacts(0), redMainFixPR())},
		{"fix-main PR not in view", redMainReadyIssues(), redMainLease(redMainConsoleFacts(600))},
		{"a person's fix-main PR", redMainReadyIssues(), redMainLease(redMainConsoleFacts(600), person)},
		{"fix-main PR from a fork", redMainReadyIssues(), redMainLease(redMainConsoleFacts(600), fork)},
		{"closed fix-main PR", redMainReadyIssues(), redMainLease(redMainConsoleFacts(600), closed)},
		{"fix carried by a stack PR", redMainReadyIssues(), redMainLease(carried, redMainFixPR())},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := s.formatIssueListLeased("fixer", tc.issues, false, tc.lease)
			if got != want {
				t.Fatalf("kick changed:\ngot:\n%s\nwant:\n%s", got, want)
			}
		})
	}
	// The tracking issue is the fix itself, never a layer on it.
	if out, _ := s.formatIssueListLeased("fixer", tracking, false, redMainLease(redMainConsoleFacts(600), redMainFixPR())); strings.Contains(out, "stacked dispatch") {
		t.Fatalf("the red-main tracking issue must not stack on its own fix:\n%s", out)
	}
	// No native stacks: offered as before.
	noNative := newStackingScheduler(config.StackModeDependent, 0, false)
	if out, _ := noNative.formatIssueListLeased("fixer", redMainReadyIssues(), false, redMainLease(redMainConsoleFacts(600), redMainFixPR())); out != want {
		t.Fatalf("without stackEntry the kick must be unchanged:\n%s", out)
	}
	// A fix-main stack already at max_layers takes no new layer.
	full := redMainFixPR()
	full.NativeStack = &github.NativeStackEntry{Stack: 9, OpenPosition: 4, OpenSize: 4}
	if out, _ := s.formatIssueListLeased("fixer", redMainReadyIssues(), false, redMainLease(redMainConsoleFacts(600), full)); out != want {
		t.Fatalf("a full fix-main stack must not grow:\n%s", out)
	}
}

func TestStackRedMain_ModeOffIsByteIdentical(t *testing.T) {
	baseline := newSchedulerWithIoscan(false)
	want, _ := baseline.formatIssueListLeased("fixer", redMainReadyIssues(), false, leaseAt("fixer", 0, redMainFixPR()))
	for _, mode := range []string{"", config.StackModeOff} {
		s := newStackingScheduler(mode, 0, true)
		got, _ := s.formatIssueListLeased("fixer", redMainReadyIssues(), false, redMainLease(redMainConsoleFacts(600), redMainFixPR()))
		if got != want {
			t.Fatalf("mode %q changed the kick:\ngot:\n%s\nwant:\n%s", mode, got, want)
		}
		a := &github.ActionableResult{RedMain: redMainConsoleFacts(600), PRs: github.PRResult{Items: []github.PullRequest{redMainFixPR()}}}
		if line := s.redMainStackException(a.RedMain["test-org/console"], a); line != "" {
			t.Fatalf("mode %q added a red-main notice line: %q", mode, line)
		}
	}
}

func TestStackRedMain_NoticeNamesTheStackException(t *testing.T) {
	s := newStackingScheduler(config.StackModeDependent, 0, true)
	a := &github.ActionableResult{RedMain: redMainConsoleFacts(600), PRs: github.PRResult{Items: []github.PullRequest{redMainFixPR()}}}
	line := s.redMainStackException(a.RedMain["test-org/console"], a)
	for _, want := range []string{"fix #600", "base `hive/fix-main-unit`", "stacked dispatch"} {
		if !strings.Contains(line, want) {
			t.Errorf("notice line missing %q: %q", want, line)
		}
	}
}
