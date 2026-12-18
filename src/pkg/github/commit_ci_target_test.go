package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

const (
	targetTestRefSHA        = "refsha"
	targetTestWorkflowID    = 77
	targetTestOtherWorkflow = 1
	targetTestOtherSuite    = 501
	targetTestTargetSuite   = 502
)

// targetRefHandler serves the reference commit's workflow runs and check runs:
// "verify" from a pull_request run (suite 501), "label" only from a
// pull_request_target run of workflow 77 (suite 502), "both" from both, and
// "external" from no workflow run at all.
func targetRefHandler(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	t.Helper()
	enc := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
	pr := []map[string]any{{"number": 7}}
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/actions/runs") && r.URL.Query().Get("head_sha") == targetTestRefSHA:
		enc(map[string]any{"total_count": 2, "workflow_runs": []map[string]any{
			{"id": 301, "workflow_id": targetTestOtherWorkflow, "check_suite_id": targetTestOtherSuite, "event": "pull_request", "status": "completed", "conclusion": "success"},
			{"id": 302, "workflow_id": targetTestWorkflowID, "check_suite_id": targetTestTargetSuite, "event": "pull_request_target", "status": "completed", "conclusion": "success"},
		}})
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/commits/"+targetTestRefSHA+"/check-runs"):
		enc(map[string]any{"total_count": 5, "check_runs": []map[string]any{
			{"id": 1, "name": "build", "status": "completed", "conclusion": "success", "pull_requests": pr, "check_suite": map[string]any{"id": targetTestOtherSuite}},
			{"id": 2, "name": "label", "status": "completed", "conclusion": "success", "pull_requests": pr, "check_suite": map[string]any{"id": targetTestTargetSuite}},
			{"id": 3, "name": "both", "status": "completed", "conclusion": "success", "pull_requests": pr, "check_suite": map[string]any{"id": targetTestTargetSuite}},
			{"id": 4, "name": "both", "status": "completed", "conclusion": "success", "pull_requests": pr, "check_suite": map[string]any{"id": targetTestOtherSuite}},
			{"id": 5, "name": "external", "status": "completed", "conclusion": "success", "pull_requests": pr},
		}})
	default:
		return false
	}
	return true
}

func targetTestClient(t *testing.T, h http.HandlerFunc) (*gh.Client, func()) {
	t.Helper()
	srv := httptest.NewServer(h)
	client := gh.NewClient(nil)
	base, err := url.Parse(srv.URL + "/")
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	client.BaseURL = base
	return client, srv.Close
}

func TestDropBlockedPullRequestTargetChecks(t *testing.T) {
	expected := map[string]bool{"build": true, "label": true, "both": true, "external": true}
	tests := []struct {
		name    string
		blocked map[int64]bool
		want    []string
	}{
		{name: "workflow blocked on the head: its pull_request_target-only check is dropped", blocked: map[int64]bool{targetTestWorkflowID: true}, want: []string{"build", "both", "external"}},
		{name: "no workflow blocked on the head: nothing dropped", blocked: nil, want: []string{"build", "label", "both", "external"}},
		{name: "another workflow blocked: nothing dropped", blocked: map[int64]bool{99: true}, want: []string{"build", "label", "both", "external"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client, done := targetTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if !targetRefHandler(t, w, r) {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
				}
			})
			defer done()
			got := dropBlockedPullRequestTargetChecks(context.Background(), client, "acme", "widget", targetTestRefSHA, expected, tc.blocked)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for _, name := range tc.want {
				if !got[name] {
					t.Fatalf("got %v, missing %q", got, name)
				}
			}
		})
	}
}

// A listing error, a nil client or an empty ref leaves the inferred set
// unchanged: keep waiting, never stop waiting.
func TestDropBlockedPullRequestTargetChecksFailsSafe(t *testing.T) {
	in := map[string]bool{"label": true}
	blocked := map[int64]bool{targetTestWorkflowID: true}
	failing, done := targetTestClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	defer done()
	if got := dropBlockedPullRequestTargetChecks(context.Background(), failing, "acme", "widget", targetTestRefSHA, in, blocked); !got["label"] {
		t.Fatalf("runs listing error must leave the set unchanged, got %v", got)
	}
	checksFail, done2 := targetTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if !targetRefHandler(t, w, r) {
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
		}
	})
	defer done2()
	if got := dropBlockedPullRequestTargetChecks(context.Background(), checksFail, "acme", "widget", targetTestRefSHA, in, blocked); !got["label"] {
		t.Fatalf("check-runs listing error must leave the set unchanged, got %v", got)
	}
	if got := dropBlockedPullRequestTargetChecks(context.Background(), nil, "acme", "widget", targetTestRefSHA, in, blocked); !got["label"] {
		t.Fatalf("nil client must leave the set unchanged, got %v", got)
	}
	if got := dropBlockedPullRequestTargetChecks(context.Background(), failing, "acme", "widget", " ", in, blocked); !got["label"] {
		t.Fatalf("empty ref must leave the set unchanged, got %v", got)
	}
}

// End to end through the merge-request watcher on a base without required
// checks: the latest merged PR had a "label" check from a pull_request_target
// workflow. When that workflow's run on the candidate head is blocked, the
// gate stops waiting for "label" and merges; when the workflow is not blocked
// on the head (the repository still runs the event), the gate keeps waiting.
func TestMergeCIGate_InferredChecksSkipBlockedPullRequestTarget(t *testing.T) {
	blockedRun := ciRun{id: 21, workflowID: targetTestWorkflowID, name: "Labeler", status: "completed", conc: "startup_failure", event: "pull_request_target", jobs: 0}
	tests := []struct {
		name      string
		runs      []ciRun
		wantMerge bool
		wantErr   string
	}{
		{name: "blocked on the head: merges", runs: []ciRun{{id: 1, name: "CI", status: "completed", conc: "success", jobs: 1}, blockedRun}, wantMerge: true},
		{name: "not blocked on the head: keeps waiting for label", runs: []ciRun{{id: 1, name: "CI", status: "completed", conc: "success", jobs: 1}}, wantErr: "label"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &ciFixture{
				defaultHead:     "abc",
				baseUnprotected: true,
				checks:          []ciCheck{{name: "build", status: "completed", conclusion: "success"}, {name: "both", status: "completed", conclusion: "success"}, {name: "external", status: "completed", conclusion: "success"}},
				runs:            tc.runs,
			}
			var merges atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repos/o/r/pulls") {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode([]map[string]any{{"number": 7, "merged_at": "2026-11-30T00:00:00Z", "head": map[string]any{"sha": targetTestRefSHA}}})
					return
				}
				if targetRefHandler(t, w, r) {
					return
				}
				if f.serveCI(w, r) {
					return
				}
				if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/merge") {
					merges.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"sha":"deadbeef","merged":true,"message":"Pull Request successfully merged"}`))
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer srv.Close()
			c := testMergeClient(t, srv.URL)

			reqPath, _ := WriteMergeRequest(t.TempDir(), MergeRequest{Repo: "o/r", Number: 42, ExpectSHA: "abc", Agent: "scanner"})
			c.handleOneMergeRequest(context.Background(), reqPath, fixedNow)

			if got := merges.Load() == 1; got != tc.wantMerge {
				t.Fatalf("merged = %t, want %t (result %+v)", got, tc.wantMerge, readMergeResult(t, reqPath))
			}
			if !tc.wantMerge {
				if resp := readMergeResult(t, reqPath); resp.OK || !strings.Contains(resp.Error, tc.wantErr) {
					t.Fatalf("result %+v, want a wait naming %q", resp, tc.wantErr)
				}
			}
		})
	}
}
