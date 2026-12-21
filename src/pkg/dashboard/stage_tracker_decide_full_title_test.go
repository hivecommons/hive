package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// The title of the thing being decided is shown in full (operator report:
// the "Let hive decide" dialog header read "hivecommons/pluk#574 ·
// fix(watch): exit capture mode after sustained…"). The pure builders and
// the shipped CSS are exercised by the node suite.
func TestStageTrackerDecideFullTitleJavaScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	if output, err := exec.Command(node, "--test", "stage_tracker_decide_full_title.test.js").CombinedOutput(); err != nil {
		t.Fatalf("decision dialog full title JavaScript: %v\n%s", err, output)
	}
}

// The shipped page carries the fix: the title surfaces wrap instead of
// clipping, the popover scrolls, and no client-side title truncation remains.
func TestStageTrackerDecideFullTitleShipped(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		".ham-decision-head { font-size: var(--fs-xs); color: var(--text-faint); white-space: normal; overflow-wrap: anywhere; }",
		".ham-menu-head { padding: var(--sp-2) var(--sp-3); font-size: var(--fs-xs); color: var(--text-faint); white-space: normal; overflow-wrap: anywhere; }",
		"max-height: calc(100vh - 2 * var(--sp-4)); overflow-y: auto;",
		"return stageTrackerRefOf(items[0]) + (items[0].title ? ' · ' + items[0].title : '');",
		"if (plans[0].title) subject += ' · ' + plans[0].title;",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing %q", want)
		}
	}
	for _, gone := range []string{"STAGE_TRACKER_PLAN_TITLE_MAX", "stageTrackerPlanTruncate"} {
		if strings.Contains(html, gone) {
			t.Errorf("index.html still carries the title truncation %q", gone)
		}
	}
}
