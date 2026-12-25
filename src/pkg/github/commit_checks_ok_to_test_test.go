package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

// projectbluefin/utah-packages#1633: Pipelines as Code leaves a pending
// status on a pull request from someone it does not know, until a maintainer
// comments /ok-to-test. The status was not a required check, every check run
// had finished, and the digest still counted one check as running, so the PR
// sat at 060.
func TestSummarizeCommitChecksRequiredIgnoresPendingOkToTest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/o/r/commits/waiting/status":
			_, _ = w.Write([]byte(`{"state":"pending","statuses":[{"context":"Pipelines as Code CI","state":"pending","description":"Pending approval, waiting for an /ok-to-test"}]}`))
		case "/repos/o/r/commits/running/status":
			_, _ = w.Write([]byte(`{"state":"pending","statuses":[{"context":"Pipelines as Code CI","state":"pending","description":"CI has started"}]}`))
		case "/repos/o/r/commits/failed/status":
			_, _ = w.Write([]byte(`{"state":"failure","statuses":[{"context":"Pipelines as Code CI","state":"failure","description":"failed after /ok-to-test"}]}`))
		case "/repos/o/r/commits/waiting/check-runs", "/repos/o/r/commits/running/check-runs", "/repos/o/r/commits/failed/check-runs":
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
		wantRed     int
	}{
		{"waits for /ok-to-test and is not required", "waiting", map[string]bool{"build": true}, 0, 1, 0},
		{"waits for /ok-to-test and is required", "waiting", map[string]bool{"build": true, "Pipelines as Code CI": true}, 1, 2, 0},
		{"required set unknown", "waiting", nil, 1, 2, 0},
		{"the same status once it runs", "running", map[string]bool{"build": true}, 1, 2, 0},
		{"a failed status that mentions the command", "failed", map[string]bool{"build": true}, 0, 2, 1},
	} {
		got, err := SummarizeCommitChecksRequired(context.Background(), client, "o", "r", tc.sha, tc.required)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got.Pending != tc.wantPending || got.Total != tc.wantTotal || got.Green != 1 || len(got.Red) != tc.wantRed {
			t.Errorf("%s: pending=%d total=%d green=%d red=%d, want pending=%d total=%d green=1 red=%d", tc.name, got.Pending, got.Total, got.Green, len(got.Red), tc.wantPending, tc.wantTotal, tc.wantRed)
		}
	}
}
