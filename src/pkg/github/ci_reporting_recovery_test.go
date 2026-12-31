package github

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// The shared re-run memo outlives each fixture. Give each check a distinct
// name so a recycled client address cannot match an earlier fixture's entry.
var stalledRerunFixtureID atomic.Uint64

// stalledRerunFixtureOpts overrides the fixture's default run and job. The
// zero value serves the stalled job 33 of a finished, green pull_request run
// 22 at attempt 1.
type stalledRerunFixtureOpts struct {
	refuse bool
	// runJSON and jobJSON replace the run 22 and job 33 responses.
	runJSON, jobJSON string
}

func stalledRerunFixture(t *testing.T, refuse bool) (*Client, PullRequest, CIReportingObservation, *int) {
	t.Helper()
	return stalledRerunFixtureOpts{refuse: refuse}.start(t)
}

func (o stalledRerunFixtureOpts) start(t *testing.T) (*Client, PullRequest, CIReportingObservation, *int) {
	t.Helper()
	runJSON := o.runJSON
	if runJSON == "" {
		runJSON = `{"id":22,"head_sha":"cafe","status":"completed","conclusion":"success","event":"pull_request","run_attempt":1}`
	}
	jobJSON := o.jobJSON
	if jobJSON == "" {
		jobJSON = `{"id":33,"run_id":22,"run_attempt":1,"status":"in_progress","conclusion":"success","head_sha":"cafe"}`
	}
	reruns := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/actions/jobs/33/rerun"):
			reruns++
			if o.refuse {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/actions/jobs/33"):
			_, _ = w.Write([]byte(jobJSON))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/actions/runs"):
			_, _ = w.Write([]byte(`{"total_count":5}`))
		case strings.HasSuffix(r.URL.Path, "/actions/runs/22"):
			_, _ = w.Write([]byte(runJSON))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server, "acme", []string{"widget"})
	// The recovery memo is package state keyed by the client's address, and
	// every fixture test uses the same repo, pull request, head and check, so
	// a client allocated where a finished test's client sat inherits that
	// test's memo — a remembered "given" or "sent" re-run — and never asks
	// for its own. Start every fixture test from an empty memo.
	stalledRerunMu.Lock()
	stalledReruns = map[string]stalledRerun{}
	stalledRerunMu.Unlock()
	pr := PullRequest{Repo: "widget", Number: 7, HeadSHA: "cafe", AppAuthored: true}
	check := fmt.Sprintf("tools-%d", stalledRerunFixtureID.Add(1))
	stall := CIReportingObservation{State: "stalled", HeadSHA: "cafe", Check: check, CheckStatus: "in_progress",
		JobConclusion: "success", RunID: 22, Attempt: 1, JobID: 33, Recovery: CIReportingRecoveryOwner}
	return client, pr, stall, &reruns
}

func TestRerunStalledCheckAsksOnce(t *testing.T) {
	client, pr, stall, reruns := stalledRerunFixture(t, false)
	for range 3 {
		if got := client.RerunStalledCheck(t.Context(), pr, stall, ciRerunRequestMaxPerRun); got != CIReportingRecoveryHiveRerun {
			t.Fatalf("recovery = %q, want the hive's re-run", got)
		}
	}
	if *reruns != 1 {
		t.Fatalf("re-runs = %d, want exactly one", *reruns)
	}
	// The new attempt stalled too: a person's.
	stall.Attempt, stall.JobID = 2, 34
	if got := client.RerunStalledCheck(t.Context(), pr, stall, ciRerunRequestMaxPerRun); got != CIReportingRecoveryOwner || *reruns != 1 {
		t.Fatalf("recovery = %q after %d re-runs, want a person and no second one", got, *reruns)
	}
}

func TestRerunStalledCheckRefusedAsksAPerson(t *testing.T) {
	client, pr, stall, reruns := stalledRerunFixture(t, true)
	for range 2 {
		if got := client.RerunStalledCheck(t.Context(), pr, stall, ciRerunRequestMaxPerRun); got != CIReportingRecoveryOwner {
			t.Fatalf("recovery = %q, want a person", got)
		}
	}
	if *reruns != 1 {
		t.Fatalf("re-run calls = %d, want one", *reruns)
	}
}

// A job really running is never "stalled", so nothing is re-run.
func TestRerunStalledCheckIgnoresARunningJob(t *testing.T) {
	client, pr, stall, reruns := stalledRerunFixture(t, false)
	stall.State = "active"
	client.RerunStalledCheck(t.Context(), pr, stall, ciRerunRequestMaxPerRun)
	if *reruns != 0 {
		t.Fatalf("re-runs = %d, want none", *reruns)
	}
}

// The run moved under the recorded observation (somebody re-ran it): nothing
// is asked and nothing is remembered, so the recorded owner ask stands — the
// row must not claim a re-run the hive did not make — and an observation that
// catches up is still served its one re-run.
func TestRerunStalledCheckRunMovedClaimsNothing(t *testing.T) {
	client, pr, stall, reruns := stalledRerunFixture(t, false)
	stall.Attempt = 2 // the run serves attempt 1
	if got := client.RerunStalledCheck(t.Context(), pr, stall, ciRerunRequestMaxPerRun); got != CIReportingRecoveryOwner {
		t.Fatalf("recovery = %q, want the recorded owner ask", got)
	}
	if *reruns != 0 {
		t.Fatalf("re-runs = %d, want none", *reruns)
	}
	stall.Attempt = 1
	if got := client.RerunStalledCheck(t.Context(), pr, stall, ciRerunRequestMaxPerRun); got != CIReportingRecoveryHiveRerun || *reruns != 1 {
		t.Fatalf("recovery = %q after %d re-runs, want the hive's one re-run", got, *reruns)
	}
}

// The bound the hive side enforces is auto_merge.ci_rerun.max_per_head: a run
// past it is a person's however it stalled, and one under it is re-run.
func TestRerunStalledCheckHonorsMaxPerHead(t *testing.T) {
	run := `{"id":22,"head_sha":"cafe","status":"completed","conclusion":"success","event":"pull_request","run_attempt":3}`
	job := `{"id":33,"run_id":22,"run_attempt":3,"status":"in_progress","conclusion":"success","head_sha":"cafe"}`
	opts := stalledRerunFixtureOpts{runJSON: run, jobJSON: job}

	client, pr, stall, reruns := opts.start(t)
	stall.Attempt = 3
	if got := client.RerunStalledCheck(t.Context(), pr, stall, 2); got != CIReportingRecoveryOwner || *reruns != 0 {
		t.Fatalf("recovery = %q after %d re-runs, want a person and none re-run at the configured bound", got, *reruns)
	}

	client, pr, stall, reruns = opts.start(t)
	stall.Attempt = 3
	if got := client.RerunStalledCheck(t.Context(), pr, stall, 5); got != CIReportingRecoveryHiveRerun || *reruns != 1 {
		t.Fatalf("recovery = %q after %d re-runs, want the hive's one re-run under the configured bound", got, *reruns)
	}
}

// The direct re-run is no looser than ci-rerun-request.yml: a run a person
// cancelled (or that ended without a verdict) and a push run are never re-run.
func TestRerunStalledCheckRefusesCancelledAndPushRuns(t *testing.T) {
	for _, tc := range []struct {
		name    string
		runJSON string
	}{
		{
			name:    "a run a person cancelled",
			runJSON: `{"id":22,"head_sha":"cafe","status":"completed","conclusion":"cancelled","event":"pull_request","run_attempt":1}`,
		},
		{
			name:    "a run that timed out",
			runJSON: `{"id":22,"head_sha":"cafe","status":"completed","conclusion":"timed_out","event":"pull_request","run_attempt":1}`,
		},
		{
			name:    "a push run",
			runJSON: `{"id":22,"head_sha":"cafe","status":"completed","conclusion":"success","event":"push","run_attempt":1}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, pr, stall, reruns := stalledRerunFixtureOpts{runJSON: tc.runJSON}.start(t)
			if got := client.RerunStalledCheck(t.Context(), pr, stall, ciRerunRequestMaxPerRun); got != CIReportingRecoveryOwner {
				t.Fatalf("recovery = %q, want the recorded owner ask", got)
			}
			if *reruns != 0 {
				t.Fatalf("re-runs = %d, want none", *reruns)
			}
		})
	}
}

// Only the job the workflow itself would re-run is re-run: one of this run and
// attempt that GitHub still shows unfinished with a conclusion. A job that
// finished, has no conclusion yet, or belongs to another run is left to a
// person, and nothing is claimed.
func TestRerunStalledCheckRequiresAStalledJob(t *testing.T) {
	for _, tc := range []struct {
		name    string
		jobJSON string
	}{
		{
			name:    "a job that finished",
			jobJSON: `{"id":33,"run_id":22,"run_attempt":1,"status":"completed","conclusion":"success","head_sha":"cafe"}`,
		},
		{
			name:    "a job with no conclusion yet",
			jobJSON: `{"id":33,"run_id":22,"run_attempt":1,"status":"in_progress","conclusion":null,"head_sha":"cafe"}`,
		},
		{
			name:    "a job of another run",
			jobJSON: `{"id":33,"run_id":99,"run_attempt":1,"status":"in_progress","conclusion":"success","head_sha":"cafe"}`,
		},
		{
			name:    "a job of another attempt",
			jobJSON: `{"id":33,"run_id":22,"run_attempt":2,"status":"in_progress","conclusion":"success","head_sha":"cafe"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, pr, stall, reruns := stalledRerunFixtureOpts{jobJSON: tc.jobJSON}.start(t)
			if got := client.RerunStalledCheck(t.Context(), pr, stall, ciRerunRequestMaxPerRun); got != CIReportingRecoveryOwner {
				t.Fatalf("recovery = %q, want the recorded owner ask", got)
			}
			if *reruns != 0 {
				t.Fatalf("re-runs = %d, want none", *reruns)
			}
		})
	}
}

// A saturated runner queue asks nothing and remembers nothing, so the recorded
// owner ask stands (never claiming a re-run the hive did not make), and a
// later pass still makes the one re-run once the queue drains.
func TestRerunStalledCheckSaturatedQueueKeepsAsking(t *testing.T) {
	client, pr, stall, reruns := stalledRerunFixture(t, false)
	client.SetRerunQueueLimit(func() int { return 5 })
	if got := client.RerunStalledCheck(t.Context(), pr, stall, ciRerunRequestMaxPerRun); got != CIReportingRecoveryOwner {
		t.Fatalf("recovery = %q, want the recorded owner ask while the queue is saturated", got)
	}
	if *reruns != 0 {
		t.Fatalf("re-runs = %d, want none while the queue is saturated", *reruns)
	}
	client.SetRerunQueueLimit(func() int { return 0 })
	if got := client.RerunStalledCheck(t.Context(), pr, stall, ciRerunRequestMaxPerRun); got != CIReportingRecoveryHiveRerun || *reruns != 1 {
		t.Fatalf("recovery = %q after %d re-runs, want the hive's one re-run once the queue drains", got, *reruns)
	}
}
