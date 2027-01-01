package review

import "testing"

// One unnamed outside review must not hide the model of a named one, in
// either order, and "unknown" must survive reports that say nothing: an empty
// aggregate model is later credited to the hive's own reviewer
// (hivecommons/hive#29378).
func TestAggregateReviewModelPrefersANamedModel(t *testing.T) {
	for _, tc := range []struct{ first, second, want string }{
		{"unknown", "gpt-6-astra", "gpt-6-astra"},
		{"gpt-6-astra", "unknown", "gpt-6-astra"},
		{"unknown", "", "unknown"},
		{"", "unknown", "unknown"},
		{"gpt-6-astra", "glm-5.3", "gpt-6-astra"},
	} {
		agg := AggregateReports([]PerspectiveReport{
			{Repo: "o/r", Number: 1, HeadSHA: "abc", Perspective: PerspectiveCorrectness, Verdict: VerdictApprove, ReviewModel: tc.first},
			{Repo: "o/r", Number: 1, HeadSHA: "abc", Perspective: PerspectiveSecurity, Verdict: VerdictApprove, ReviewModel: tc.second},
		}, AggregateOptions{})
		if agg.ReviewModel != tc.want {
			t.Errorf("models %q then %q: aggregate = %q, want %q", tc.first, tc.second, agg.ReviewModel, tc.want)
		}
	}
}
