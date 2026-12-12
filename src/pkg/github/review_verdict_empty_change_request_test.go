package github

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/outputschema"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#23392: a perspective handed in changes_requested through
// record_verdict with no findings and no comment. Recorded, it held the PR
// at the fixing stage and sent the fixer six review-fix kicks whose only
// finding was the "did not include structured findings" placeholder. It
// must be no verdict: nothing recorded, and the dispatch row left open so
// the planner asks that perspective again after the pending TTL.
func TestRecordReviewVerdictEmptyChangeRequestIsNoVerdict(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		pendingVerdict("o/r", 9, review.PerspectiveCorrectness, "reviewer"),
	}})

	recorded := c.recordReviewVerdict(context.Background(), ReviewRequest{
		Repo: "o/r", Number: 9, Agent: "reviewer", Event: ReviewEventRecordVerdict,
		Report: verdictWithFindings(t, "changes_requested", []outputschema.Finding{}...),
	}, dir)
	if len(recorded) != 0 {
		t.Fatalf("recorded an empty change request as a verdict: %+v", recorded)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, review.ReviewReportFilePrefix+"*")); len(matches) != 0 {
		t.Fatalf("empty change request was written where the collector reads verdicts: %v", matches)
	}
	state, err := review.LoadDispatchState("")
	if err != nil {
		t.Fatalf("load dispatch state: %v", err)
	}
	if len(state.Pending) != 1 || state.Pending[0].Perspective != review.PerspectiveCorrectness {
		t.Fatalf("the perspective's dispatch row must stay open to be re-asked, got %+v", state.Pending)
	}
}

// A change request that names what to change is still a verdict.
func TestRecordReviewVerdictChangeRequestWithFindingsIsRecorded(t *testing.T) {
	dir := t.TempDir()
	c := &Client{logger: testLogger()}
	withVerdictDispatchState(t, review.DispatchState{Pending: []review.PendingReview{
		pendingVerdict("o/r", 9, review.PerspectiveCorrectness, "reviewer"),
	}})

	recorded := c.recordReviewVerdict(context.Background(), ReviewRequest{
		Repo: "o/r", Number: 9, Agent: "reviewer", Event: ReviewEventRecordVerdict,
		Report: verdictWithFindings(t, "changes_requested",
			outputschema.Finding{Title: "off by one", Severity: outputschema.SeverityHigh, Summary: "loop skips the last item", File: "main.go", Line: 12}),
	}, dir)
	if len(recorded) != 1 || recorded[0].Verdict != review.VerdictChangesRequested {
		t.Fatalf("a change request with findings must be recorded, got %+v", recorded)
	}
}
