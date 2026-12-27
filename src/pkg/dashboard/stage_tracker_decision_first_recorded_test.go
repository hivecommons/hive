package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
)

// The review artifact stamps RecordedAt again on every collect, so a question
// that has waited for days read as asked a moment ago and sorted last in Your
// turn. The wait starts when the verdict was first recorded.
func TestDecisionForPRSinceIsTheFirstRecordedVerdict(t *testing.T) {
	first := time.Date(2026, 12, 1, 17, 52, 0, 0, time.UTC)
	refreshed := time.Date(2026, 12, 26, 13, 34, 0, 0, time.UTC)
	it := StageTrackerItem{Repo: "acme/widgets", Number: 322, Kind: "pr", Stage: trackerNumberNeedsDecision, Head: "ca223cd5ef93", Reason: stageengine.StageReasonVerdictRequiresHuman}
	for _, tc := range []struct {
		name    string
		verdict review.Aggregate
	}{
		{"question", review.Aggregate{DecisionQuestion: "@maintainer should decide whether the job may skip the fetch"}},
		{"redundant", review.Aggregate{RedundantOf: 321}},
		{"summary", review.Aggregate{HumanSummaries: []string{"a new download host needs a person"}}},
	} {
		v := tc.verdict
		v.FirstRecordedAt, v.RecordedAt = first, refreshed
		d := decisionForPR(it, &v, "", false)
		if d == nil || d.AskedBy != decisionAskedByReviewer || d.Since == nil {
			t.Fatalf("%s: decision = %+v, want a dated reviewer ask", tc.name, d)
		}
		if !d.Since.Equal(first) {
			t.Errorf("%s: since = %s, want %s", tc.name, d.Since.UTC().Format(time.RFC3339), first.Format(time.RFC3339))
		}
	}
}
