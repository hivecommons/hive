package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/checkdrift"
)

// driftCostServer serves one repo o/r whose protection requires `build` and
// whose one workflow also publishes `build`, so the finding is satisfied with
// or without the workflow evidence. tipChecks is the default-branch tip's
// check-run listing, pulls the pull request listing and prStatus the combined
// status of the pull request head `ccc`. The returned function lists every
// Actions API path the sweep asked for, in order.
func driftCostServer(t *testing.T, tipChecks, pulls, prStatus string) (*Client, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var actions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path
		if strings.Contains(p, "/actions/") {
			mu.Lock()
			actions = append(actions, p)
			mu.Unlock()
		}
		switch p {
		case "/repos/o/r":
			_, _ = w.Write([]byte(`{"default_branch":"main"}`))
		case "/repos/o/r/branches/main/protection/required_status_checks":
			_, _ = w.Write([]byte(`{"contexts":["build"],"checks":[{"context":"build","app_id":-1}]}`))
		case "/repos/o/r/actions/workflows":
			_, _ = w.Write([]byte(`{"total_count":1,"workflows":[{"id":1,"path":".github/workflows/ci.yml","state":"active"}]}`))
		case "/repos/o/r/actions/workflows/1/runs":
			_, _ = w.Write([]byte(`{"workflow_runs":[` + driftRun(5, "push", "o/r") + `]}`))
		case "/repos/o/r/actions/runs/5/jobs":
			_, _ = w.Write([]byte(`{"jobs":[{"name":"build"}]}`))
		case "/repos/o/r/commits/main/check-runs":
			_, _ = w.Write([]byte(tipChecks))
		case "/repos/o/r/commits/main/status":
			_, _ = w.Write([]byte(`{"state":"success","statuses":[]}`))
		case "/repos/o/r/pulls":
			_, _ = w.Write([]byte(pulls))
		case "/repos/o/r/commits/ccc/check-runs":
			_, _ = w.Write([]byte(`{"total_count":0,"check_runs":[]}`))
		case "/repos/o/r/commits/ccc/status":
			_, _ = w.Write([]byte(prStatus))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	api := gh.NewClient(nil)
	api.BaseURL, _ = url.Parse(srv.URL + "/")
	t.Cleanup(func() { checkdrift.Replace(nil) })
	asked := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), actions...)
	}
	return &Client{client: api, org: "o", repos: []string{"r"}}, asked
}

// TestSweepRequiredCheckDriftSkipsWorkflowListingsWhenTipPublishesAll: when
// the default-branch tip's check runs already carry every required context,
// the sweep must not list the workflows, their runs or their jobs. On a hive
// with 13 repositories and 183 workflows those listings were about 990
// requests per pass, three passes an hour (#26454).
func TestSweepRequiredCheckDriftSkipsWorkflowListingsWhenTipPublishesAll(t *testing.T) {
	c, asked := driftCostServer(t,
		`{"total_count":1,"check_runs":[{"name":"build"}]}`,
		`[]`,
		`{"state":"success","statuses":[]}`)
	result, err := c.SweepRequiredCheckDrift(context.Background(), RequiredCheckDriftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if f := result.Findings[0]; f.Unknown || f.HasDrift() {
		t.Fatalf("finding = %+v, want satisfied: the default-branch tip publishes the required context", f)
	}
	if got := asked(); len(got) != 0 {
		t.Fatalf("Actions API requests = %v, want none: the default-branch tip already publishes every required context", got)
	}
}

// TestSweepRequiredCheckDriftSkipsWorkflowListingsWhenPRHeadPublishesAll: the
// same when the required context is only on a recent pull request head.
func TestSweepRequiredCheckDriftSkipsWorkflowListingsWhenPRHeadPublishesAll(t *testing.T) {
	c, asked := driftCostServer(t,
		`{"total_count":0,"check_runs":[]}`,
		`[{"number":3,"head":{"sha":"ccc","repo":{"full_name":"o/r"}}}]`,
		`{"state":"success","statuses":[{"context":"build"}]}`)
	result, err := c.SweepRequiredCheckDrift(context.Background(), RequiredCheckDriftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if f := result.Findings[0]; f.Unknown || f.HasDrift() {
		t.Fatalf("finding = %+v, want satisfied: the pull request head publishes the required context", f)
	}
	if got := asked(); len(got) != 0 {
		t.Fatalf("Actions API requests = %v, want none: a pull request head already publishes every required context", got)
	}
}

// TestSweepRequiredCheckDriftStillListsWorkflowsWhenTipLacksAContext: the
// short cut must not hide evidence. With nothing on the tip or on pull
// request heads, the workflow's job name is still read and still satisfies
// the required context.
func TestSweepRequiredCheckDriftStillListsWorkflowsWhenTipLacksAContext(t *testing.T) {
	c, asked := driftCostServer(t,
		`{"total_count":0,"check_runs":[]}`,
		`[]`,
		`{"state":"success","statuses":[]}`)
	result, err := c.SweepRequiredCheckDrift(context.Background(), RequiredCheckDriftOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if f := result.Findings[0]; f.Unknown || f.HasDrift() {
		t.Fatalf("finding = %+v, want satisfied: the workflow publishes the required context", f)
	}
	want := "/repos/o/r/actions/workflows /repos/o/r/actions/workflows/1/runs /repos/o/r/actions/runs/5/jobs"
	if got := strings.Join(asked(), " "); got != want {
		t.Fatalf("Actions API requests = %q, want %q", got, want)
	}
}
