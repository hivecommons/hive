package dashboard

import (
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A forward-merge carries other people's commits, which no fix lane may
// rewrite. When its only red is the sign-off on one of them, no push turns it
// green, so no worker is offered it. Observed 2026-12-29 on
// hivecommons/hive#27877 (hive v6): four fix turns in 13 minutes, one for each
// rebuild of the sync branch.
func TestSimpleWorkflowForwardMergeSignOffIsNotRework(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	sync := func(it *StageTrackerItem, red ...string) {
		it.forwardMerge, it.signOffRed = true, true
		it.CIActivity = &StageTrackerActivity{Head: "aaa", State: "failing", ChecksTotal: 3, ChecksFailed: len(red), ChecksFailing: red}
	}
	policy := ghpkg.NativeQueuePolicyCheck
	for _, tc := range []struct {
		name    string
		edit    func(*StageTrackerItem)
		offered bool
	}{
		{"only the policy check is red beside the sign-off", func(it *StageTrackerItem) { sync(it, policy) }, false},
		{"the sign-off is in the failing list too", func(it *StageTrackerItem) { sync(it, "DCO", policy) }, false},
		{"another check is red too", func(it *StageTrackerItem) { sync(it, policy, "unit") }, true},
		{"it conflicts with its base", func(it *StageTrackerItem) {
			sync(it, policy)
			it.Modifiers = []string{modNeedsRebase}
		}, true},
		{"not a forward-merge", func(it *StageTrackerItem) {
			sync(it, policy)
			it.forwardMerge = false
		}, true},
		{"a forward-merge with a green sign-off", func(it *StageTrackerItem) {
			sync(it, policy)
			it.signOffRed = false
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := s.authorOwnedReworkLaneVerdict(simplePR(tc.edit), "scanner", s.stageTrackerPresence(), s.clankerLaneClaims())
			if v.admitted != tc.offered {
				t.Errorf("offered to a worker = %v, want %v", v.admitted, tc.offered)
			}
		})
	}
}
