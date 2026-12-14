package github

import "testing"

// hivecommons/hive#22898: a reusable workflow's caller job that is skipped
// reports one check run under its own name; the inner required context
// "<job> / <inner job>" never appears. SkippedProducer finds that job.
func TestCommitCIStateSkippedProducer(t *testing.T) {
	st := CommitCIState{SkippedCheckRuns: map[string]bool{
		"build_main":       true,
		"build_main / lts": true,
		"docs":             true,
	}}
	for _, tc := range []struct {
		missing, want string
	}{
		{"build_main / Check all testing builds successful", "build_main"},
		{"build_main / lts / inner", "build_main / lts"},
		{"docs", "docs"},
		{"build_mainline / x", ""},
		{"contract", ""},
		{"", ""},
	} {
		if got := st.SkippedProducer(tc.missing); got != tc.want {
			t.Errorf("SkippedProducer(%q) = %q, want %q", tc.missing, got, tc.want)
		}
	}
	if got := (CommitCIState{}).SkippedProducer("build_main / x"); got != "" {
		t.Errorf("SkippedProducer with no skipped runs = %q, want empty", got)
	}
}
