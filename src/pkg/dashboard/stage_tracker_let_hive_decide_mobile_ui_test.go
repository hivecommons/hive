package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// "Let hive decide" on the phone layout: the preview shows its spinner at
// once and then the recommendation (or an error with Retry, never a blank
// panel), on a phone as the full-screen sheet; a tap on the Needs human
// trigger keeps its popover open; closing the popover does not reopen it
// behind the preview. Desktop runs the same cases.
func TestStageTrackerLetHiveDecideMobileJavaScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	if output, err := exec.Command(node, "--test", "stage_tracker_let_hive_decide_mobile.test.js").CombinedOutput(); err != nil {
		t.Fatalf("Let hive decide mobile JavaScript: %v\n%s", err, output)
	}
}

// The shipped page carries the phone sheet wiring and its CSS.
func TestStageTrackerLetHiveDecideMobileShipped(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		"const sheet = typeof stageTrackerIsPhoneSheet === 'function' && stageTrackerIsPhoneSheet();",
		"stageTrackerDelegatePlanSkeletonHtml(opts.subject || '', sentinel, opts.caption, sheet, opts.copy)",
		"const result = stageTrackerDelegatePlanResult(opts.subject || '', sentinel, plans, opts.copy);",
		"if (typeof hiveModalSheetDecorate === 'function') hiveModalSheetDecorate(overlay, () => close(cancelValue));",
		".ham-plan-dialog.modal-sheet .ham-plan-content > .hive-dialog-title {",
		"if (!b || b._hamDecisionRefocus) return;",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html missing %q", want)
		}
	}
}
