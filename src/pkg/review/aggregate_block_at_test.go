package review

import "testing"

func TestAggregateRecordsTheBlockingLine(t *testing.T) {
	reports := withApprovingSiblings(baseReport(PerspectiveDocsCurrency, VerdictApprove))
	if got := AggregateReports(reports, AggregateOptions{BlockAt: "P3"}); got.BlockAt != "P3" {
		t.Fatalf("aggregate BlockAt = %q, want P3", got.BlockAt)
	}
}
