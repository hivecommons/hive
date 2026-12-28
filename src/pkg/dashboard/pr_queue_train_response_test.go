package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// An approval on a base the hive lands with merge trains answers "approved,
// lands with the next merge train", and never reads as handed to another
// merger (hivecommons/hive#27720). Elsewhere the answer is unchanged.
func TestPRQueueResponseSaysLandsWithTheNextMergeTrain(t *testing.T) {
	out := prQueueResponse(github.PRAutoMergeQueueResult{HeadSHA: "abc", ReviewSubmitted: true, LandsWithTrain: true, ReportingError: "prow binding failed"}, "lgtm")
	if out["status"] != repoItemStatusLandsWithTrain || out["lands_with_train"] != true {
		t.Fatalf("response = %v, want the lands-with-merge-train status", out)
	}
	message, _ := out["message"].(string)
	if !strings.HasPrefix(message, "Approved, lands with the next merge train.") || !strings.Contains(message, "in line for a merge train") {
		t.Fatalf("message = %q, want the approval and that it is in line for a merge train", message)
	}
	if _, warned := out["warning"]; warned {
		t.Fatalf("response = %v, want no Prow warning: nothing was handed to Prow", out)
	}
	plain := prQueueResponse(github.PRAutoMergeQueueResult{HeadSHA: "abc"}, "lgtm")
	if plain["status"] != "queued" || plain["lands_with_train"] != nil || plain["message"] != nil {
		t.Fatalf("ordinary response = %v, want it unchanged", plain)
	}
}

// A pull request in line for a merge train is landed by the hive: the row
// does not report Tide's labels as missing from it, since `approved` is
// withheld from it on purpose. Any other pull request is reported as before.
func TestMergeQueueMissingLabelsLeavesATrainPullRequestAlone(t *testing.T) {
	if missing := stageTrackerMergeQueueMissingLabels([]string{"lgtm", github.TrainTideHoldLabel}); len(missing) != 0 {
		t.Fatalf("missing = %v, want none for a pull request in line for a merge train", missing)
	}
	if missing := stageTrackerMergeQueueMissingLabels([]string{"lgtm"}); len(missing) != 1 || missing[0] != stageTrackerProwApprovedLabel {
		t.Fatalf("missing = %v, want approved for an ordinary pull request", missing)
	}
}
