package github

import "testing"

func TestGradeIssueSpecification(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "empty body is bare",
			body: "",
			want: IssueSpecBare,
		},
		{
			name: "one-line request is bare",
			body: "Please fix the dashboard alignment on mobile.",
			want: IssueSpecBare,
		},
		{
			name: "headings and file refs without acceptance criteria is partial",
			body: "## Summary\nThe table in `src/pkg/dashboard/contribute_landing.go` wraps headers.\n- Fix alignment",
			want: IssueSpecPartial,
		},
		{
			name: "acceptance criteria heading is specified",
			body: "## Summary\nFix sorting.\n\n## Acceptance Criteria\n- Rows stay sorted on reload.",
			want: IssueSpecSpecified,
		},
		{
			name: "inline acceptance criteria phrase is specified",
			body: "Acceptance criteria: tests pass for zero-value rows.",
			want: IssueSpecSpecified,
		},
		{
			name: "blob permalink with line anchor is specified",
			body: "See https://github.com/hivecommons/hive/blob/v6/src/pkg/dashboard/contribute_effective_models.go#L42",
			want: IssueSpecSpecified,
		},
		{
			name: "commit-pinned blob permalink is specified",
			body: "Check https://github.com/hivecommons/hive/blob/4c209bc1234567/src/pkg/github/client.go",
			want: IssueSpecSpecified,
		},
		{
			name: "commit permalink is specified",
			body: "Regression introduced in https://github.com/hivecommons/hive/commit/4c209bc.",
			want: IssueSpecSpecified,
		},
	}
	for _, tc := range cases {
		if got := GradeIssueSpecification(tc.body); got != tc.want {
			t.Errorf("%s: GradeIssueSpecification = %q, want %q", tc.name, got, tc.want)
		}
	}
}
