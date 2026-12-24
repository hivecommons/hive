package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// projectbluefin/server#762: Prow's commit-bound lgtm leaves a pending
// `prow/lgtm` status on the head until a person comments /lgtm. The status
// was not a required check, every check run had finished, and the digest
// still counted one check as running, so the PR sat at 060.
func TestSummarizeCommitChecksRequiredIgnoresPendingProwLgtm(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/o/r/commits/lgtm/status":
			_, _ = w.Write([]byte(`{"state":"pending","statuses":[{"context":"prow/lgtm","state":"pending","description":"lgtm removed: not bound to abc"}]}`))
		case "/repos/o/r/commits/other/status":
			_, _ = w.Write([]byte(`{"state":"pending","statuses":[{"context":"ci/external","state":"pending"}]}`))
		case "/repos/o/r/commits/lgtm/check-runs", "/repos/o/r/commits/other/check-runs":
			_, _ = w.Write([]byte(`{"total_count":1,"check_runs":[{"name":"build","status":"completed","conclusion":"success","app":{"id":15368}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := gh.NewClient(nil)
	base, _ := url.Parse(srv.URL + "/")
	client.BaseURL = base

	for _, tc := range []struct {
		name, sha   string
		required    map[string]bool
		wantPending int
		wantTotal   int
	}{
		{"prow/lgtm is not required", "lgtm", map[string]bool{"build": true}, 0, 1},
		{"prow/lgtm is required", "lgtm", map[string]bool{"build": true, "prow/lgtm": true}, 1, 2},
		{"required set unknown", "lgtm", nil, 1, 2},
		{"another optional status still counts", "other", map[string]bool{"build": true}, 1, 2},
	} {
		got, err := SummarizeCommitChecksRequired(context.Background(), client, "o", "r", tc.sha, tc.required)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Pending != tc.wantPending || got.Total != tc.wantTotal || got.Green != 1 || len(got.Red) != 0 || len(got.MissingRequired) != 0 {
			t.Errorf("%s: pending=%d total=%d green=%d, want pending=%d total=%d green=1", tc.name, got.Pending, got.Total, got.Green, tc.wantPending, tc.wantTotal)
		}
	}
}
