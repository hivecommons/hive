package github

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func stalledRerunFixture(t *testing.T, refuse bool) (*Client, PullRequest, CIReportingObservation, *int) {
	t.Helper()
	reruns := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/actions/jobs/33/rerun"):
			reruns++
			if refuse {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
		case strings.HasSuffix(r.URL.Path, "/actions/runs/22"):
			_, _ = w.Write([]byte(`{"id":22,"head_sha":"cafe","status":"completed","conclusion":"success","run_attempt":1}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server, "acme", []string{"widget"})
	pr := PullRequest{Repo: "widget", Number: 7, HeadSHA: "cafe", AppAuthored: true}
	stall := CIReportingObservation{State: "stalled", HeadSHA: "cafe", Check: "tools", CheckStatus: "in_progress",
		JobConclusion: "success", RunID: 22, Attempt: 1, JobID: 33, Recovery: CIReportingRecoveryOwner}
	return client, pr, stall, &reruns
}

func TestRerunStalledCheckAsksOnce(t *testing.T) {
	client, pr, stall, reruns := stalledRerunFixture(t, false)
	for range 3 {
		if got := client.RerunStalledCheck(t.Context(), pr, stall); got != CIReportingRecoveryHiveRerun {
			t.Fatalf("recovery = %q, want the hive's re-run", got)
		}
	}
	if *reruns != 1 {
		t.Fatalf("re-runs = %d, want exactly one", *reruns)
	}
	// The new attempt stalled too: a person's.
	stall.Attempt, stall.JobID = 2, 34
	if got := client.RerunStalledCheck(t.Context(), pr, stall); got != CIReportingRecoveryOwner || *reruns != 1 {
		t.Fatalf("recovery = %q after %d re-runs, want a person and no second one", got, *reruns)
	}
}

func TestRerunStalledCheckRefusedAsksAPerson(t *testing.T) {
	client, pr, stall, reruns := stalledRerunFixture(t, true)
	for range 2 {
		if got := client.RerunStalledCheck(t.Context(), pr, stall); got != CIReportingRecoveryOwner {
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
	client.RerunStalledCheck(t.Context(), pr, stall)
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
	if got := client.RerunStalledCheck(t.Context(), pr, stall); got != CIReportingRecoveryOwner {
		t.Fatalf("recovery = %q, want the recorded owner ask", got)
	}
	if *reruns != 0 {
		t.Fatalf("re-runs = %d, want none", *reruns)
	}
	stall.Attempt = 1
	if got := client.RerunStalledCheck(t.Context(), pr, stall); got != CIReportingRecoveryHiveRerun || *reruns != 1 {
		t.Fatalf("recovery = %q after %d re-runs, want the hive's one re-run", got, *reruns)
	}
}
