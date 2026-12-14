package scheduler

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Family mode on a red main (hivecommons/hive#22889, #22848): the family's
// bottom layer opens on the open fix-main PR instead of the red default
// branch, the family stays the plan of record, and the upper layers stack
// on the family as before.

func familyRedMainLease(at time.Duration, facts map[string]*github.RedMainFact, prs ...github.PullRequest) *bundleLease {
	l := leaseAt("fixer", at, prs...)
	l.redMain = facts
	return l
}

func TestStackFamily_BottomStacksOnFixMainWhileRed(t *testing.T) {
	s := newStackingScheduler(config.StackModeFamily, 0, true)
	fix := redMainFixPR()

	out, _ := s.formatIssueListLeased("fixer", familySiblings(t, 101, 102, 103), false, familyRedMainLease(0, redMainConsoleFacts(600), fix))
	assertKick(t, out,
		[]string{"family stack: sibling of #100; it opens the bottom layer of the family's stack. Main is red and open PR #600 fixes it",
			"base `hive/fix-main-unit`", "layer 2 of #600", "Part of #100", "Stacked on #600",
			"test-org/console#102 waits for the PR of test-org/console#101"},
		[]string{"Branch off the default branch as usual"})

	refs, _ := s.formatIssueListLeased("fixer", familySiblings(t, 101, 102, 103), true, familyRedMainLease(time.Minute, redMainConsoleFacts(600), fix))
	assertKick(t, refs, []string{"test-org/console#101 (stack on #600, base hive/fix-main-unit)"}, []string{"family stack bottom"})

	// #101's PR is open on the fix's head: #102 stacks on the family's
	// layer (layer 3, counting the fix below it), not on the fix.
	pr500 := familyLayerPR(500, 101, "hive/fix-101", "hive/fix-main-unit")
	out, _ = s.formatIssueListLeased("fixer", familySiblings(t, 102, 103), false, familyRedMainLease(10*time.Minute, redMainConsoleFacts(600), fix, pr500))
	assertKick(t, out,
		[]string{"top open layer is PR #500", "base `hive/fix-101`", "layer 3 of #500", "Stacked on #500",
			"test-org/console#103 waits for the PR of test-org/console#102"},
		[]string{"Main is red and open PR #600 fixes it, so the family"})
}

func TestStackFamily_BottomOnDefaultBranchWithoutStackableFix(t *testing.T) {
	person := redMainFixPR()
	person.AppAuthored = false
	cases := []struct {
		name  string
		lease *bundleLease
	}{
		{"main green", familyRedMainLease(0, nil, redMainFixPR())},
		{"no fix PR", familyRedMainLease(0, redMainConsoleFacts(0), redMainFixPR())},
		{"fix PR is a person's", familyRedMainLease(0, redMainConsoleFacts(600), person)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newStackingScheduler(config.StackModeFamily, 0, true)
			out, _ := s.formatIssueListLeased("fixer", familySiblings(t, 101, 102), false, tc.lease)
			assertKick(t, out,
				[]string{"family stack: sibling of #100; it opens the bottom layer", "Branch off the default branch as usual",
					"test-org/console#102 waits for the PR of test-org/console#101"},
				[]string{"so the family's stack starts on that fix"})
		})
	}
}
