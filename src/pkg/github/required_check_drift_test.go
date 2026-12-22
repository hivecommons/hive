package github

import (
	"context"
	"fmt"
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
		case "/repos/hivecommons/pluk/actions/workflows":
			_, _ = w.Write([]byte(`{"total_count":1,"workflows":[{"id":1,"path":".github/workflows/ci.yml","state":"active"}]}`))
		case "/repos/hivecommons/pluk/actions/workflows/1/runs":
			_, _ = w.Write([]byte(`{"workflow_runs":[{"id":7,"path":".github/workflows/ci.yml","event":"push","created_at":"` + created + `"}]}`))
		case "/repos/hivecommons/pluk/actions/runs/7/jobs":
			_, _ = w.Write([]byte(`{"jobs":[{"name":"test (ubuntu-latest, 22)"}]}`))
		case "/repos/hivecommons/pluk/commits/main/check-runs":
			_, _ = w.Write([]byte(`{"total_count":0,"check_runs":[]}`))
		case "/repos/hivecommons/pluk/commits/main/status":
			_, _ = w.Write([]byte(`{"state":"success","statuses":[]}`))
		case "/repos/hivecommons/pluk/pulls":
			_, _ = w.Write([]byte(`[]`))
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

// driftEvidenceServer serves one repo o/r whose protection requires the given
// contexts, with the given workflow listing, per-workflow runs and per-run
// jobs. A jobs body of "" answers 500.
func driftEvidenceServer(t *testing.T, required string, workflows string, runs map[string]string, jobs map[string]string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		switch {
		case p == "/repos/o/r":
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
		case p == "/repos/o/r/branches/main/protection/required_status_checks":
			_, _ = w.Write([]byte(required))
		case p == "/repos/o/r/actions/workflows":
			_, _ = w.Write([]byte(workflows))
		case strings.HasPrefix(p, "/repos/o/r/actions/workflows/") && strings.HasSuffix(p, "/runs"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/repos/o/r/actions/workflows/"), "/runs")
			_, _ = w.Write([]byte(runs[id]))
		case strings.HasPrefix(p, "/repos/o/r/actions/runs/") && strings.HasSuffix(p, "/jobs"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/repos/o/r/actions/runs/"), "/jobs")
			body, ok := jobs[id]
			if !ok || body == "" {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"boom"}`))
				return
			}
			_, _ = w.Write([]byte(body))
		case p == "/repos/o/r/commits/main/check-runs":
			_, _ = w.Write([]byte(`{"total_count":0,"check_runs":[]}`))
		case p == "/repos/o/r/commits/main/status":
			_, _ = w.Write([]byte(`{"state":"success","statuses":[]}`))
		case p == "/repos/o/r/pulls":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	api := gh.NewClient(nil)
	api.BaseURL, _ = url.Parse(srv.URL + "/")
	t.Cleanup(func() { checkdrift.Replace(nil) })
	return &Client{client: api, org: "o", repos: []string{"r"}}
}

func driftRun(id int, event, head string) string {
	created := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	return fmt.Sprintf(`{"id":%d,"event":%q,"created_at":%q,"head_repository":{"full_name":%q}}`, id, event, created, head)
}

// TestSweepRequiredCheckDriftBusyWorkflowDoesNotCrowdOut: a workflow with
// many recent runs must not push a rarely triggered workflow's job out of
// the evidence; runs are listed per workflow.
func TestSweepRequiredCheckDriftBusyWorkflowDoesNotCrowdOut(t *testing.T) {
	busy := make([]string, 0, 30)
	jobs := map[string]string{"900": `{"jobs":[{"name":"weekly-e2e"}]}`}
	for i := 1; i <= 30; i++ {
		busy = append(busy, driftRun(i, "pull_request", "o/r"))
		jobs[fmt.Sprint(i)] = `{"jobs":[{"name":"label"}]}`
	}
	c := driftEvidenceServer(t,
		`{"contexts":["weekly-e2e"],"checks":[{"context":"weekly-e2e","app_id":-1}]}`,
		`{"total_count":2,"workflows":[{"id":1,"path":".github/workflows/labeler.yml","state":"active"},{"id":2,"path":".github/workflows/e2e.yml","state":"active"}]}`,
		map[string]string{
			"1": `{"workflow_runs":[` + strings.Join(busy, ",") + `]}`,
			"2": `{"workflow_runs":[` + driftRun(900, "schedule", "o/r") + `]}`,
		},
		jobs)
	result, err := c.SweepRequiredCheckDrift(context.Background(), RequiredCheckDriftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if f := result.Findings[0]; f.Unknown || f.HasDrift() {
		t.Fatalf("finding = %+v, want satisfied: the weekly workflow published the context", f)
	}
}

// TestSweepRequiredCheckDriftJobsErrorIsUnknown: a jobs listing that fails
// leaves the evidence incomplete, so the repo is unknown, never drift.
func TestSweepRequiredCheckDriftJobsErrorIsUnknown(t *testing.T) {
	c := driftEvidenceServer(t,
		`{"contexts":["build"],"checks":[{"context":"build","app_id":-1}]}`,
		`{"total_count":1,"workflows":[{"id":1,"path":".github/workflows/ci.yml","state":"active"}]}`,
		map[string]string{"1": `{"workflow_runs":[` + driftRun(5, "push", "o/r") + `]}`},
		map[string]string{"5": ""})
	result, err := c.SweepRequiredCheckDrift(context.Background(), RequiredCheckDriftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if f := result.Findings[0]; !f.Unknown || f.HasDrift() {
		t.Fatalf("finding = %+v, want unknown with no drift", f)
	}
	if checkdrift.Unsatisfiable("o/r", "build") {
		t.Fatal("incomplete evidence must not record an unsatisfiable context")
	}
}

// TestSweepRequiredCheckDriftIgnoresForkRuns: a fork PR's run controls its
// own job names, so it must not count as the repository publishing a
// required context.
func TestSweepRequiredCheckDriftIgnoresForkRuns(t *testing.T) {
	c := driftEvidenceServer(t,
		`{"contexts":["test (22)"],"checks":[{"context":"test (22)","app_id":-1}]}`,
		`{"total_count":1,"workflows":[{"id":1,"path":".github/workflows/ci.yml","state":"active"}]}`,
		map[string]string{"1": `{"workflow_runs":[` + driftRun(8, "pull_request", "mallory/r") + `,` + driftRun(7, "push", "o/r") + `]}`},
		map[string]string{
			"8": `{"jobs":[{"name":"test (22)"}]}`,
			"7": `{"jobs":[{"name":"test (ubuntu-latest, 22)"}]}`,
		})
	result, err := c.SweepRequiredCheckDrift(context.Background(), RequiredCheckDriftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f := result.Findings[0]
	if f.Unknown || len(f.Mismatches) != 1 || f.Mismatches[0].ClosestPublished != "test (ubuntu-latest, 22)" {
		t.Fatalf("finding = %+v, want drift against the same-repo matrix name only", f)
	}
}

// prHeadServer serves one repo o/r whose protection requires `ctx`, whose
// one workflow publishes only `build` and whose default-branch tip carries
// no evidence, plus the given pull request listing. Per-head check runs and
// statuses are served from the headPRs map keyed by head SHA; a body of ""
// for either answers 500, so a test can prove the sweep never asks for it.
func prHeadServer(t *testing.T, ctx, pulls string, headPRs map[string]string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		switch {
		case p == "/repos/o/r":
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
		case p == "/repos/o/r/branches/main/protection/required_status_checks":
			_, _ = w.Write([]byte(`{"contexts":["` + ctx + `"],"checks":[{"context":"` + ctx + `","app_id":-1}]}`))
		case p == "/repos/o/r/actions/workflows":
			_, _ = w.Write([]byte(`{"total_count":1,"workflows":[{"id":1,"path":".github/workflows/ci.yml","state":"active"}]}`))
		case p == "/repos/o/r/actions/workflows/1/runs":
			_, _ = w.Write([]byte(`{"workflow_runs":[` + driftRun(5, "push", "o/r") + `]}`))
		case strings.HasPrefix(p, "/repos/o/r/actions/runs/") && strings.HasSuffix(p, "/jobs"):
			_, _ = w.Write([]byte(`{"jobs":[{"name":"build"}]}`))
		case p == "/repos/o/r/commits/main/check-runs":
			_, _ = w.Write([]byte(`{"total_count":0,"check_runs":[]}`))
		case p == "/repos/o/r/commits/main/status":
			_, _ = w.Write([]byte(`{"state":"success","statuses":[]}`))
		case p == "/repos/o/r/pulls":
			_, _ = w.Write([]byte(pulls))
		case strings.HasPrefix(p, "/repos/o/r/commits/") && strings.HasSuffix(p, "/check-runs"):
			sha := strings.TrimSuffix(strings.TrimPrefix(p, "/repos/o/r/commits/"), "/check-runs")
			body, ok := headPRs[sha+":checks"]
			if !ok || body == "" {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"boom"}`))
				return
			}
			_, _ = w.Write([]byte(body))
		case strings.HasPrefix(p, "/repos/o/r/commits/") && strings.HasSuffix(p, "/status"):
			sha := strings.TrimSuffix(strings.TrimPrefix(p, "/repos/o/r/commits/"), "/status")
			body, ok := headPRs[sha+":status"]
			if !ok || body == "" {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"boom"}`))
				return
			}
			_, _ = w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	api := gh.NewClient(nil)
	api.BaseURL, _ = url.Parse(srv.URL + "/")
	t.Cleanup(func() { checkdrift.Replace(nil) })
	return &Client{client: api, org: "o", repos: []string{"r"}}
}

// TestSweepRequiredCheckDriftPRHeadStatusPublishesContext: a context an App
// posts only on pull request heads (the pr-gate's `verify PR contents`,
// third-party PR gates) never reaches the default-branch tip, so the PR head
// is the only place it is observable. Reading it must turn what looked like
// drift into a satisfied configuration.
func TestSweepRequiredCheckDriftPRHeadStatusPublishesContext(t *testing.T) {
	c := prHeadServer(t,
		"verify PR contents",
		`[{"number":3,"head":{"sha":"ccc","repo":{"full_name":"o/r"}}}]`,
		map[string]string{
			"ccc:checks": `{"total_count":0,"check_runs":[]}`,
			"ccc:status": `{"state":"success","statuses":[{"context":"verify PR contents"}]}`,
		})
	result, err := c.SweepRequiredCheckDrift(context.Background(), RequiredCheckDriftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if f := result.Findings[0]; f.Unknown || f.HasDrift() {
		t.Fatalf("finding = %+v, want satisfied: the PR head publishes the required context", f)
	}
	if checkdrift.Unsatisfiable("o/r", "verify PR contents") {
		t.Fatal("a PR-head-published context must not be recorded as unsatisfiable")
	}
}

// TestSweepRequiredCheckDriftForkPRHeadCheckRunsIgnored: a fork PR's head
// check runs come from the fork's own workflow file, so they must not count
// as evidence — and the sweep must not even list them (the check-runs
// endpoint answers 500; asking for it would turn the repo unknown).
func TestSweepRequiredCheckDriftForkPRHeadCheckRunsIgnored(t *testing.T) {
	c := prHeadServer(t,
		"gate",
		`[{"number":4,"head":{"sha":"ddd","repo":{"full_name":"mallory/r"}}}]`,
		map[string]string{
			"ddd:status": `{"state":"success","statuses":[]}`,
		})
	result, err := c.SweepRequiredCheckDrift(context.Background(), RequiredCheckDriftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f := result.Findings[0]
	if f.Unknown || !f.HasDrift() {
		t.Fatalf("finding = %+v, want drift: a fork PR head's check runs are not evidence", f)
	}
}

// TestSweepRequiredCheckDriftEventFilteredJob: a job that runs only on
// pushes to the default branch is invisible while the workflow's most
// recent runs are pull_request runs that skip it, so the inspection must
// keep going past the run cap until the listing's events are covered.
func TestSweepRequiredCheckDriftEventFilteredJob(t *testing.T) {
	created := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	run := func(id int, event string) string {
		return fmt.Sprintf(`{"id":%d,"event":%q,"created_at":%q,"head_repository":{"full_name":"o/r"}}`, id, event, created)
	}
	// Newest first: three pull_request runs publishing only `label`, then
	// the push run publishing the required matrix job.
	runs := `{"workflow_runs":[` + run(1, "pull_request") + `,` + run(2, "pull_request") + `,` + run(3, "pull_request") + `,` + run(4, "push") + `]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		switch {
		case p == "/repos/o/r":
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
		case p == "/repos/o/r/branches/main/protection/required_status_checks":
			_, _ = w.Write([]byte(`{"contexts":["test (22)"],"checks":[{"context":"test (22)","app_id":-1}]}`))
		case p == "/repos/o/r/actions/workflows":
			_, _ = w.Write([]byte(`{"total_count":1,"workflows":[{"id":1,"path":".github/workflows/ci.yml","state":"active"}]}`))
		case p == "/repos/o/r/actions/workflows/1/runs":
			_, _ = w.Write([]byte(runs))
		case p == "/repos/o/r/actions/runs/1/jobs", p == "/repos/o/r/actions/runs/2/jobs", p == "/repos/o/r/actions/runs/3/jobs":
			_, _ = w.Write([]byte(`{"jobs":[{"name":"label"}]}`))
		case p == "/repos/o/r/actions/runs/4/jobs":
			_, _ = w.Write([]byte(`{"jobs":[{"name":"test (ubuntu-latest, 22)"}]}`))
		case p == "/repos/o/r/commits/main/check-runs":
			_, _ = w.Write([]byte(`{"total_count":0,"check_runs":[]}`))
		case p == "/repos/o/r/commits/main/status":
			_, _ = w.Write([]byte(`{"state":"success","statuses":[]}`))
		case p == "/repos/o/r/pulls":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	api := gh.NewClient(nil)
	api.BaseURL, _ = url.Parse(srv.URL + "/")
	c := &Client{client: api, org: "o", repos: []string{"r"}}
	t.Cleanup(func() { checkdrift.Replace(nil) })

	result, err := c.SweepRequiredCheckDrift(context.Background(), RequiredCheckDriftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	f := result.Findings[0]
	if f.Unknown || len(f.Mismatches) != 1 || f.Mismatches[0].ClosestPublished != "test (ubuntu-latest, 22)" {
		t.Fatalf("finding = %+v, want the push-run matrix name as the closest published context", f)
	}
}
