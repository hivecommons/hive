package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// The push relay's older tests use fakes that serve neither the PR listing
// nor check runs, so the package's tests run with a park lookup that sees no
// PR; the tests below replace it.
func init() {
	// Pacing is off for the older tests, which push the same branch repeatedly.
	os.Setenv(pushBranchMinIntervalEnv, "0")
	pushBranchRunCheck = func(*Client, context.Context, string, string, string) (pushBranchRunState, error) {
		return pushBranchRunState{}, nil
	}
}

// withPushRunCheck installs a park lookup that answers from states in turn
// (the last one repeats) and counts its calls.
func withPushRunCheck(t *testing.T, err error, states ...pushBranchRunState) *int {
	t.Helper()
	calls := 0
	prev := pushBranchRunCheck
	pushBranchRunCheck = func(_ *Client, _ context.Context, owner, repo, branch string) (pushBranchRunState, error) {
		calls++
		if owner != "o" || repo != "r" {
			t.Errorf("lookup for %s/%s, want o/r", owner, repo)
		}
		if err != nil {
			return pushBranchRunState{}, err
		}
		i := calls - 1
		if i >= len(states) {
			i = len(states) - 1
		}
		return states[i], nil
	}
	t.Cleanup(func() { pushBranchRunCheck = prev })
	return &calls
}

func pushedCount(calls *[]pushExecCall) int {
	n := 0
	for _, c := range *calls {
		if len(c.args) > 1 && c.args[0] == "git" && c.args[1] == "push" {
			n++
		}
	}
	return n
}

var inFlightState = pushBranchRunState{PR: 7, HeadSHA: "abcdef0123456789", InFlight: []string{"ci"}}

// A push to a PR whose required run is queued or running is parked: no git
// push, the request stays queued, and its result says it is parked without
// spending an attempt. Inside the recheck window the watcher does not even
// look again; once the run completes the push is released and performed.
func TestPushBranchPark_ParksThenReleasesWhenRunCompletes(t *testing.T) {
	c := pushTestClient(t, "http://127.0.0.1:1")
	calls := withPushExec(t, "cafe1234", nil, "")
	lookups := withPushRunCheck(t, nil, inFlightState, pushBranchRunState{PR: 7, HeadSHA: "abcdef0123456789"})
	dir := withPushDir(t)

	reqPath, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/fix-7", Dir: t.TempDir(), Agent: "scanner"})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	now := t0
	nowFn := func() time.Time { return now }

	c.processPushBranchRequests(context.Background(), nowFn)
	if n := pushedCount(calls); n != 0 {
		t.Fatalf("%d pushes while the required run is in flight, want 0", n)
	}
	if _, err := os.Stat(reqPath); err != nil {
		t.Fatalf("parked request must stay queued: %v", err)
	}
	resp := readPushBranchResult(t, reqPath)
	if !resp.Parked || resp.OK || resp.Attempts != 0 || !strings.Contains(resp.Error, "PR #7") || resp.ParkedSince != t0.Format(time.RFC3339) {
		t.Fatalf("result = %+v, want parked on PR #7 since %s with no attempt spent", resp, t0.Format(time.RFC3339))
	}

	now = t0.Add(10 * time.Second)
	c.processPushBranchRequests(context.Background(), nowFn)
	if *lookups != 1 || pushedCount(calls) != 0 {
		t.Fatalf("inside the recheck window: lookups=%d pushes=%d, want 1 and 0", *lookups, pushedCount(calls))
	}

	now = t0.Add(2 * time.Minute)
	c.processPushBranchRequests(context.Background(), nowFn)
	if *lookups != 2 {
		t.Fatalf("lookups = %d after the recheck window, want 2", *lookups)
	}
	if n := pushedCount(calls); n != 1 {
		t.Fatalf("%d pushes after the run completed, want 1", n)
	}
	if _, err := os.Stat(reqPath); !os.IsNotExist(err) {
		t.Errorf("released request should be consumed, stat err = %v", err)
	}
	if resp := readPushBranchResult(t, reqPath); !resp.OK || resp.Parked || resp.Attempts != 1 {
		t.Errorf("result = %+v, want a successful first-attempt push", resp)
	}
}

// The exemptions and the fail-open paths all push straight away.
func TestPushBranchPark_ExemptionsPushImmediately(t *testing.T) {
	failedToo := inFlightState
	failedToo.Failed = []string{"lint"}
	cases := []struct {
		name        string
		answers     string
		state       pushBranchRunState
		err         error
		wantLookups int
	}{
		{name: "answers a failure on the run", state: failedToo, wantLookups: 1},
		{name: "answers a review ask", answers: "review", state: inFlightState, wantLookups: 0},
		{name: "lookup failed", err: errors.New("boom"), wantLookups: 1},
		{name: "branch heads no PR", state: pushBranchRunState{}, wantLookups: 1},
		{name: "required run finished", state: pushBranchRunState{PR: 7, HeadSHA: "abc"}, wantLookups: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := pushTestClient(t, "http://127.0.0.1:1")
			calls := withPushExec(t, "cafe1234", nil, "")
			lookups := withPushRunCheck(t, tc.err, tc.state)
			dir := withPushDir(t)
			reqPath, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/fix-7", Dir: t.TempDir(), Agent: "scanner", Answers: tc.answers})
			if err != nil {
				t.Fatal(err)
			}
			c.ProcessPushBranchRequestsOnce(context.Background())
			if n := pushedCount(calls); n != 1 {
				t.Fatalf("%d pushes, want 1", n)
			}
			if *lookups != tc.wantLookups {
				t.Errorf("lookups = %d, want %d", *lookups, tc.wantLookups)
			}
			if resp := readPushBranchResult(t, reqPath); !resp.OK || resp.Parked {
				t.Errorf("result = %+v, want a push", resp)
			}
		})
	}
}

// A park never outlives pushBranchParkMax: a run stuck in the queue releases
// the push anyway.
func TestPushBranchPark_ExpiresAfterMax(t *testing.T) {
	c := pushTestClient(t, "http://127.0.0.1:1")
	calls := withPushExec(t, "cafe1234", nil, "")
	withPushRunCheck(t, nil, inFlightState)
	dir := withPushDir(t)
	reqPath, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/fix-7", Dir: t.TempDir(), Agent: "scanner"})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	now := t0
	nowFn := func() time.Time { return now }
	c.processPushBranchRequests(context.Background(), nowFn)
	if pushedCount(calls) != 0 {
		t.Fatal("first pass should park")
	}
	now = t0.Add(pushBranchParkMax - time.Minute)
	c.processPushBranchRequests(context.Background(), nowFn)
	if pushedCount(calls) != 0 {
		t.Fatal("still inside the park bound: should stay parked")
	}
	if resp := readPushBranchResult(t, reqPath); resp.ParkedSince != t0.Format(time.RFC3339) {
		t.Fatalf("ParkedSince = %q, want the first park time kept", resp.ParkedSince)
	}
	now = t0.Add(pushBranchParkMax + time.Minute)
	c.processPushBranchRequests(context.Background(), nowFn)
	if pushedCount(calls) != 1 {
		t.Fatal("park past its bound should be released")
	}
}

func TestClassifyPushBranchRuns(t *testing.T) {
	run := func(name, status, conclusion string) *gh.CheckRun {
		return &gh.CheckRun{Name: gh.Ptr(name), Status: gh.Ptr(status), Conclusion: gh.Ptr(conclusion)}
	}
	runs := []*gh.CheckRun{
		run("ci", "in_progress", ""),
		run("ci", "queued", ""),
		run("lint", "completed", "failure"),
		run("docs", "queued", ""),
		run("build", "completed", "success"),
		nil,
	}
	in, failed := classifyPushBranchRuns(runs, map[string]bool{"ci": true, "lint": true, "build": true})
	if strings.Join(in, ",") != "ci" || strings.Join(failed, ",") != "lint" {
		t.Errorf("required: in=%v failed=%v, want [ci] [lint]", in, failed)
	}
	in, failed = classifyPushBranchRuns(runs, nil)
	if len(in) != 0 || len(failed) != 0 {
		t.Errorf("empty required set: in=%v failed=%v, want none", in, failed)
	}
}

// The real lookup finds the open PR headed by the branch and reads its head's
// check runs; a branch with no open PR is never parked.
func TestPushBranchRunLookup(t *testing.T) {
	prs := `[]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/repos/o/r/pulls":
			if got := r.URL.Query().Get("head"); got != "o:scanner/fix-7" {
				t.Errorf("head filter = %q", got)
			}
			_, _ = w.Write([]byte(prs))
		case r.URL.Path == "/repos/o/r/commits/abc123/check-runs":
			_, _ = w.Write([]byte(`{"total_count":2,"check_runs":[` +
				`{"name":"ci","status":"in_progress","head_sha":"abc123"},` +
				`{"name":"build","status":"completed","conclusion":"success","head_sha":"abc123"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := pushTestClient(t, srv.URL)
	c.SetRequiredChecks(map[string]bool{"ci": true, "build": true})

	st, err := c.pushBranchRunLookup(context.Background(), "o", "r", "scanner/fix-7")
	if err != nil || st.PR != 0 || len(st.InFlight) != 0 {
		t.Fatalf("no PR: st=%+v err=%v, want empty", st, err)
	}

	prs = `[{"number":7,"head":{"ref":"scanner/fix-7","sha":"abc123"},"base":{"ref":"main"}}]`
	st, err = c.pushBranchRunLookup(context.Background(), "o", "r", "scanner/fix-7")
	if err != nil {
		t.Fatal(err)
	}
	if st.PR != 7 || st.HeadSHA != "abc123" || strings.Join(st.InFlight, ",") != "ci" || len(st.Failed) != 0 {
		t.Errorf("st = %+v, want PR 7 with ci in flight", st)
	}

	// With no known required set the gate cannot tell the required run from
	// advisory jobs, so nothing is in flight and the push is not parked.
	c.SetRequiredChecks(nil)
	st, err = c.pushBranchRunLookup(context.Background(), "o", "r", "scanner/fix-7")
	if err != nil {
		t.Fatal(err)
	}
	if st.PR != 7 || len(st.InFlight) != 0 || len(st.Failed) != 0 {
		t.Errorf("unknown required set: st = %+v, want PR 7 with nothing in flight", st)
	}
}

// A second push to a PR branch inside the pacing window is parked, not
// performed, and goes out once the window has passed (one head per window).
func TestPushBranchPace_ParksSecondPushInsideWindow(t *testing.T) {
	t.Setenv(pushBranchMinIntervalEnv, "10m")
	pushBranchLastPush = sync.Map{}
	c := pushTestClient(t, "http://127.0.0.1:1")
	calls := withPushExec(t, "cafe1234", nil, "")
	withPushRunCheck(t, nil, pushBranchRunState{PR: 7, HeadSHA: "abcdef0123456789"})
	dir := withPushDir(t)
	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	now := t0
	nowFn := func() time.Time { return now }
	write := func() string {
		p, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/fix-7", Dir: t.TempDir(), Agent: "scanner"})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	write()
	c.processPushBranchRequests(context.Background(), nowFn)
	if n := pushedCount(calls); n != 1 {
		t.Fatalf("first push: %d pushes, want 1", n)
	}

	now = t0.Add(3 * time.Minute)
	second := write()
	c.processPushBranchRequests(context.Background(), nowFn)
	if n := pushedCount(calls); n != 1 {
		t.Fatalf("second push inside the window was performed (%d pushes)", n)
	}
	if resp := readPushBranchResult(t, second); !resp.Parked || resp.OK || resp.Attempts != 0 {
		t.Fatalf("result = %+v, want parked with no attempt spent", resp)
	}

	now = t0.Add(11 * time.Minute)
	c.processPushBranchRequests(context.Background(), nowFn)
	if n := pushedCount(calls); n != 2 {
		t.Fatalf("after the window: %d pushes, want 2", n)
	}
}

// A push that answers a failed required check is never paced.
func TestPushBranchPace_FailedRequiredCheckIsNotPaced(t *testing.T) {
	t.Setenv(pushBranchMinIntervalEnv, "10m")
	pushBranchLastPush = sync.Map{}
	recordPushBranchPushed("o/r", "scanner/fix-7", time.Now())
	c := pushTestClient(t, "http://127.0.0.1:1")
	calls := withPushExec(t, "cafe1234", nil, "")
	withPushRunCheck(t, nil, pushBranchRunState{PR: 7, HeadSHA: "abcdef0123456789", Failed: []string{"lint"}})
	dir := withPushDir(t)
	if _, err := WritePushBranchRequest(dir, PushBranchRequest{Repo: "o/r", Branch: "scanner/fix-7", Dir: t.TempDir(), Agent: "scanner"}); err != nil {
		t.Fatal(err)
	}
	c.ProcessPushBranchRequestsOnce(context.Background())
	if n := pushedCount(calls); n != 1 {
		t.Fatalf("%d pushes, want 1 (answers a failed check)", n)
	}
}
