package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/checkdrift"
)

// TestSweepRequiredCheckDriftPlukShape exercises the fetch path on the
// incident shape: protection requires `test (22)`, the workflow publishes
// `test (ubuntu-latest, 22)`.
func TestSweepRequiredCheckDriftPlukShape(t *testing.T) {
	created := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/hivecommons/pluk":
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
		case "/repos/hivecommons/pluk/branches/main/protection/required_status_checks":
			_, _ = w.Write([]byte(`{"contexts":["test (22)"],"checks":[{"context":"test (22)","app_id":-1}]}`))
		case "/repos/hivecommons/pluk/actions/runs":
			_, _ = w.Write([]byte(`{"workflow_runs":[{"id":7,"path":".github/workflows/ci.yml","event":"push","created_at":"` + created + `"}]}`))
		case "/repos/hivecommons/pluk/actions/runs/7/jobs":
			_, _ = w.Write([]byte(`{"jobs":[{"name":"test (ubuntu-latest, 22)"}]}`))
		case "/repos/hivecommons/pluk/commits/main/check-runs":
			_, _ = w.Write([]byte(`{"total_count":0,"check_runs":[]}`))
		case "/repos/hivecommons/pluk/commits/main/status":
			_, _ = w.Write([]byte(`{"state":"success","statuses":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	api := gh.NewClient(nil)
	base, _ := url.Parse(srv.URL + "/")
	api.BaseURL = base
	c := &Client{client: api, org: "hivecommons", repos: []string{"pluk"}}
	t.Cleanup(func() { checkdrift.Replace(nil) })

	result, err := c.SweepRequiredCheckDrift(context.Background(), RequiredCheckDriftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Findings) != 1 {
		t.Fatalf("findings = %+v, want one repo", result.Findings)
	}
	f := result.Findings[0]
	if f.Unknown || len(f.Mismatches) != 1 {
		t.Fatalf("finding = %+v, want one matrix-detail mismatch", f)
	}
	m := f.Mismatches[0]
	if m.Required != "test (22)" || m.ClosestPublished != "test (ubuntu-latest, 22)" || m.Kind != checkdrift.KindMatrixDetail {
		t.Fatalf("mismatch = %+v, want the pluk pair", m)
	}
	if !checkdrift.Unsatisfiable("hivecommons/pluk", "test (22)") {
		t.Fatal("sweep did not record the unsatisfiable context for the reason rewrite")
	}
}

// TestSweepRequiredCheckDriftUnreadableProtection: a repo the App cannot read
// is unknown, and records no unsatisfiable context.
func TestSweepRequiredCheckDriftUnreadableProtection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/o/r":
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
		default:
			// Every protection/rules/branch read fails.
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
		}
	}))
	defer srv.Close()

	api := gh.NewClient(nil)
	base, _ := url.Parse(srv.URL + "/")
	api.BaseURL = base
	c := &Client{client: api, org: "o", repos: []string{"r"}}
	t.Cleanup(func() { checkdrift.Replace(nil) })

	result, err := c.SweepRequiredCheckDrift(context.Background(), RequiredCheckDriftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f := result.Findings[0]
	if !f.Unknown || f.HasDrift() {
		t.Fatalf("finding = %+v, want unknown with no drift", f)
	}
	if checkdrift.Unsatisfiable("o/r", "test (22)") {
		t.Fatal("unreadable protection must not record an unsatisfiable context")
	}
}

// TestEvaluateCommitCIUnpublishedReason: when the drift guard has recorded
// the missing context, the commit-CI reason stops implying CI is still
// running.
func TestEvaluateCommitCIUnpublishedReason(t *testing.T) {
	t.Cleanup(func() { checkdrift.Replace(nil) })
	checkdrift.Replace([]checkdrift.Finding{{
		Repo:       "o/r",
		Mismatches: []checkdrift.Mismatch{{Required: "test (22)", Kind: checkdrift.KindMatrixDetail}},
	}})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/o/r/commits/abc/status":
			_, _ = w.Write([]byte(`{"state":"success","statuses":[]}`))
		case "/repos/o/r/commits/abc/check-runs":
			_, _ = w.Write([]byte(`{"total_count":0,"check_runs":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	api := gh.NewClient(nil)
	base, _ := url.Parse(srv.URL + "/")
	api.BaseURL = base

	st, err := EvaluateCommitCI(context.Background(), api, "o", "r", "abc", CommitCIOptions{
		Required:      map[string]bool{"test (22)": true},
		RequiredKnown: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	const want = "required-check-missing-unpublished:test (22)"
	if st.Reason != want {
		t.Fatalf("reason = %q, want %q", st.Reason, want)
	}
	if !strings.HasPrefix(st.Reason, "required-check-missing-unpublished:") {
		t.Fatalf("reason lost its prefix: %q", st.Reason)
	}
}
