package github

import (
	"slices"
	"testing"
)

// RelatedIssueNumbers reads the same-repo issues a PR body works on, closing
// or not (hivecommons/hive#23793).
func TestRelatedIssueNumbers(t *testing.T) {
	for _, tc := range []struct {
		body string
		want []int
	}{
		{body: "Implements the ChairLift side of #605", want: []int{605}},
		{body: "Refs #12, #9. See #40 for context.", want: []int{9, 12}},
		{body: "Part of acme/widget#7\nFixes #3", want: []int{3, 7}},
		{body: "Implements acme/other#5", want: nil},
		{body: "See #40 for context.", want: nil},
	} {
		if got := RelatedIssueNumbers(tc.body, "acme/widget"); !slices.Equal(got, tc.want) {
			t.Errorf("RelatedIssueNumbers(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}
