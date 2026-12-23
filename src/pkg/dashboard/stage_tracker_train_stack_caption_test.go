package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestMergeTrainStackCaption(t *testing.T) {
	for reason, want := range map[string]string{
		"base-refresh:stack:testing:3/3:101+102:":     "merge train · position 3 of 3 · tested on top of #101, #102 · required checks running",
		"base-refresh:stack:testing:1/3::":            "merge train · position 1 of 3 · tested on the current base · required checks running",
		"base-refresh:stack:proven:2/3:101:":          "merge train · position 2 of 3 · tested on top of #101 · required checks passed, merges when the ones ahead have merged",
		"base-refresh:stack:no-proof:1/1::build":      "merge train · position 1 of 1 · tested on the current base · no proof yet: required check build has not reported on its merge result",
		"base-refresh:stack:waiting:0/3::":            "merge train · ready, waiting for a place among the ones being tested",
		"base-refresh:stack:refused:0/0::base-moved":  "merge train · tested again before it merges: base moved",
		"base-refresh:stack:conflict:0/1:101:unclean": "merge train · tested on top of #101 · conflicts there; tried again when the base moves",
	} {
		got := humanizeStageReason(reason)
		if got != want {
			t.Errorf("%s\n got %q\nwant %q", reason, got, want)
		}
		if strings.Contains(got, "preparation") {
			t.Errorf("retired word in %q", got)
		}
	}
	it := &StageTrackerItem{Kind: "pr", Stage: stagelabels.ReviewPending.Number(), Head: "abc", Reason: "base-refresh:stack:testing:1/1::",
		ReviewActivity: &StageTrackerActivity{State: "approved", Head: "abc", PerspectivesDone: 5, PerspectivesTotal: 5}}
	stageTrackerApplyTrainQueuedCaption(it)
	if it.Caption != "Approved 5/5 · merge train · position 1 of 1 · tested on the current base · required checks running" {
		t.Errorf("approved row reads %q", it.Caption)
	}
}
