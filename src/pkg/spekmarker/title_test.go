package spekmarker

import "testing"

// A Spek-published title leads with the readable [spektacular] tag and never
// carries a task id (hivecommons/hive#23635).
func TestIssueTitle(t *testing.T) {
	cases := []struct {
		name, title string
		taskIDs     []string
		want        string
	}{
		{"plain", "Add group drag", nil, "[spektacular] Add group drag"},
		{"old uuid shape", "[13124450-c0f5-45f3-bfec-7582763f58da] Add group drag and keyboard reordering", nil, "[spektacular] Add group drag and keyboard reordering"},
		{"upper-case uuid", "[13124450-C0F5-45F3-BFEC-7582763F58DA] Add it", nil, "[spektacular] Add it"},
		{"named task id", "[t1] One", []string{"t1"}, "[spektacular] One"},
		{"already tagged", "[spektacular] Add it", nil, "[spektacular] Add it"},
		{"tagged then uuid", "[Spektacular] [13124450-c0f5-45f3-bfec-7582763f58da] Add it", nil, "[spektacular] Add it"},
		{"subject bracket kept", "[v6] Add it", []string{"t1"}, "[spektacular] [v6] Add it"},
		{"rfc", "RFC: sidebar group reorder", nil, "[spektacular] RFC: sidebar group reorder"},
		{"only a task id", "[13124450-c0f5-45f3-bfec-7582763f58da]", nil, "[spektacular]"},
	}
	for _, tc := range cases {
		got := IssueTitle(tc.title, tc.taskIDs...)
		if got != tc.want {
			t.Errorf("%s: IssueTitle(%q) = %q, want %q", tc.name, tc.title, got, tc.want)
		}
		if again := IssueTitle(got, tc.taskIDs...); again != got {
			t.Errorf("%s: IssueTitle is not idempotent: %q -> %q", tc.name, got, again)
		}
	}
}
