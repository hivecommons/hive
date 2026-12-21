package github

import (
	"context"
	"net/http"
	"testing"
)

// hivecommons/hive#25717: VerifyReportedPR says when only the author
// check failed, so the hub can tell a relay's App-token PR (right repo, the
// App bot as author) from a PR in the wrong repo or one it could not read.
func TestVerifyReportedPR_AuthorMismatchMarksOnlyTheAuthorCheck(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name, body, url string
		status          int
		want            bool
	}{
		{"wrong author", prJSON("hivecommons/hive", "hivecommons-hive[bot]", 2565), "https://github.com/hivecommons/hive/pull/2565", http.StatusOK, true},
		{"right author", prJSON("hivecommons/hive", "alice", 2565), "https://github.com/hivecommons/hive/pull/2565", http.StatusOK, false},
		{"wrong repo", prJSON("kubestellar/other", "hivecommons-hive[bot]", 99), "https://github.com/kubestellar/other/pull/99", http.StatusOK, false},
		{"lookup failed", "", "https://github.com/hivecommons/hive/pull/404", http.StatusNotFound, false},
	}
	for _, tc := range cases {
		ts := verifyMux(t, tc.status, tc.body)
		c := NewClientForTest(ts.URL, "hivecommons", []string{"hive"}, verifyTestLogger())
		res := c.VerifyReportedPR(ctx, "hive", tc.url, "alice")
		if res.AuthorMismatch != tc.want {
			t.Errorf("%s: AuthorMismatch = %v, want %v (Verified=%v Reason=%q)", tc.name, res.AuthorMismatch, tc.want, res.Verified, res.Reason)
		}
	}
}
