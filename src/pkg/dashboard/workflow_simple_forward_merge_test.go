package dashboard

import (
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A forward-merge carries other people's commits, which no fix lane may
// rewrite. While the sign-off on one of them is red no worker's push can make it
// mergeable, whatever else is red, so no worker is offered it. Observed
// 2026-12-29 on hivecommons/hive#27877 (hive v6): a fix turn after each rebuild
// of the sync branch, also once a test was red beside the sign-off.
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
		{"another check is red too", func(it *StageTrackerItem) { sync(it, policy, "unit") }, false},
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
		{"a forward-merge with a green sign-off and a red test", func(it *StageTrackerItem) {
			sync(it, "unit")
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
