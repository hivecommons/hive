package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The reported row (hivecommons/hive#27225): the caption said the pull
// request "covers this issue" and "addresses part of it" in one sentence.
func TestStageTrackerCaption_PartialCoverWithPRNumber(t *testing.T) {
	reason := "open PR #317 addresses part of it (references it without a closing keyword; PR at 050-review-pending); waiting on 1 open child issue(s)"
	got, _ := stageTrackerCaption(stagelabels.CoveredByPR, reason, "", "issue", false, stagelabels.Record{}, false, 317, "")
	want := "An open PR #317 addresses part of this issue — it references it without a closing keyword, so the remainder stays open when it merges"
	if got != want {
		t.Fatalf("caption = %q, want %q", got, want)
	}
}
