package github

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A parent the hive split itself carries the consolidate stamp. It closes when a
// merged pull request closed every child, and otherwise says why it stays open
// (hivecommons/hive#24873).
func TestParentAutoClose_ConsolidatedRootWithMergedChildren(t *testing.T) {
	for name, tc := range map[string]struct {
		closers map[int]int
		policy  string
		closed  bool
		why     string
	}{
		"every child closed by a merged pull request": {closers: map[int]int{3: 30, 4: 40}, policy: config.ParentAutoCloseOn, closed: true},
		"one child folded without a pull request":     {closers: map[int]int{3: 30}, policy: config.ParentAutoCloseOn, why: "not every one was closed by a merged pull request"},
		"auto-close switched off":                     {closers: map[int]int{3: 30, 4: 40}, policy: config.ParentAutoCloseOff, why: "switched off"},
	} {
		t.Run(name, func(t *testing.T) {
			resetParentReopenCacheForTest(t)
			forgetFinishedParent("acme/widgets", 7)
			t.Cleanup(func() { forgetFinishedParent("acme/widgets", 7) })
			fake := newIssueStageServer(t)
			c := NewClientForTest(fake.srv.URL, "acme", []string{"widgets"}, testLogger())
			c.SetIssueStageLabels(func() IssueStagePolicy {
				return IssueStagePolicy{Enabled: true, ParentAutoClose: func(string) string { return tc.policy }}
			})
			store := stagelabels.NewStore("", stageNow)
			store.Observe(stagelabels.Key("acme/widgets", 7), stagelabels.Actionable, "actionable")
			fake.mu.Lock()
			fake.subIssues[7] = []subIssueRef{{Number: 3, State: "closed", StateReason: "completed"}, {Number: 4, State: "closed", StateReason: "completed"}}
			for child, pr := range tc.closers {
				fake.closers[child] = pr
			}
			fake.mu.Unlock()
			root := parentInput(&IssueChildren{Total: 2, Completed: 2}, stagelabels.Actionable.Label())
			root.Body = "Root body\n<!-- hive:bundle consolidate -->"
			result := &ActionableResult{}
			result.Issues = IssueResultFromItems([]Issue{root})
			syncSeeded(t, fake, c, result, store, stageNow())

			fake.mu.Lock()
			_, closed := fake.closed[7]
			comments := strings.Join(fake.commentBodies[7], "\n")
			fake.mu.Unlock()
			why, waits := FinishedParentWaits("Acme/Widgets", 7)
			if closed != tc.closed || waits == tc.closed || !strings.Contains(why, tc.why) {
				t.Fatalf("closed = %v, waits = %v %q; want closed = %v, why %q", closed, waits, why, tc.closed, tc.why)
			}
			if tc.closed && !strings.Contains(comments, "#3 → PR #30, #4 → PR #40") {
				t.Fatalf("close comment does not list the children: %q", comments)
			}
		})
	}
}
