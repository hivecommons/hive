package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#25802: a stage 090 PR whose current head the hive's
// review returned for changes landed in No rule matched
// (unexplained:stage_090_not_your_turn). It belongs in Review.
func TestDecidePRCard090HiveChangesRequestedIsReview(t *testing.T) {
	pr := cardPR(1, "alice", "stage/090-ready-for-human-merge")
	pr.Mergeable = github.MergeableYes
	verdict := &github.MergeVerdict{
		State:                  github.MergeVerdictOutstanding,
		Reason:                 "the hive's review did not approve this head (changes requested)",
		ReviewChangesRequested: true,
	}
	got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, verdict: verdict}, cardTestInputs(nil))
	if got.Key != cardBandReview || got.ReasonCode != "stage:090:review_changes_requested" {
		t.Fatalf("band %q code %q, want %q %q (reason %q)", got.Key, got.ReasonCode, cardBandReview, "stage:090:review_changes_requested", got.Reason)
	}
}
