package github

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

func TestRunHitTimeLimit(t *testing.T) {
	const said = "The job has exceeded the maximum execution time of 1h0m0s"
	at := func(hour, minute int) *gh.Timestamp {
		return &gh.Timestamp{Time: time.Date(2026, 12, 24, hour, minute, 0, 0, time.UTC)}
	}
	job := func(id int64, name, conclusion string, started, completed *gh.Timestamp) *gh.WorkflowJob {
		return &gh.WorkflowJob{ID: gh.Ptr(id), Name: gh.Ptr(name), Conclusion: gh.Ptr(conclusion), StartedAt: started, CompletedAt: completed}
	}
	notes := func(msgs map[int64]string) func(int64) []string {
		return func(id int64) []string {
			if msg, ok := msgs[id]; ok {
				return []string{"another annotation", msg}
			}
			return nil
		}
	}
	oneHour := func(*gh.WorkflowJob) (time.Duration, bool) { return time.Hour, true }
	unknown := func(*gh.WorkflowJob) (time.Duration, bool) { return 0, false }
	cut := []*gh.WorkflowJob{job(1, "mutation", "cancelled", at(12, 0), at(13, 0))}
	for _, tc := range []struct {
		name        string
		conclusion  string
		jobs        []*gh.WorkflowJob
		annotations func(int64) []string
		timeout     func(*gh.WorkflowJob) (time.Duration, bool)
		want        bool
	}{
		{"cut off", "cancelled", cut, notes(map[int64]string{1: said}), oneHour, true},
		{"passed, skipped and neutral jobs beside it", "cancelled", []*gh.WorkflowJob{job(1, "mutation", "cancelled", at(12, 0), at(13, 0)), job(2, "test", "success", at(12, 0), at(12, 20)), job(3, "badge", "skipped", nil, nil), job(4, "nightly", "neutral", nil, nil)}, notes(map[int64]string{1: said}), oneHour, true},
		{"a forged annotation on a job stopped before its limit", "cancelled", []*gh.WorkflowJob{job(1, "mutation", "cancelled", at(12, 0), at(12, 20))}, notes(map[int64]string{1: said}), oneHour, false},
		{"one cut off, one stopped before its limit", "cancelled", []*gh.WorkflowJob{job(1, "mutation", "cancelled", at(12, 0), at(13, 0)), job(2, "lint", "cancelled", at(12, 0), at(12, 5))}, notes(map[int64]string{1: said, 2: said}), oneHour, false},
		{"the workflow's timeout cannot be read", "cancelled", cut, notes(map[int64]string{1: said}), unknown, false},
		{"no timestamps", "cancelled", []*gh.WorkflowJob{job(1, "mutation", "cancelled", nil, nil)}, notes(map[int64]string{1: said}), oneHour, false},
		{"the run did not end cancelled", "failure", cut, notes(map[int64]string{1: said}), oneHour, false},
		{"no way to read annotations", "cancelled", cut, nil, oneHour, false},
		{"no annotation", "cancelled", cut, notes(nil), oneHour, false},
		{"a failed job beside it", "cancelled", []*gh.WorkflowJob{job(1, "mutation", "cancelled", at(12, 0), at(13, 0)), job(2, "lint", "failure", at(12, 0), at(12, 5))}, notes(map[int64]string{1: said}), oneHour, false},
		{"only neutral jobs", "cancelled", []*gh.WorkflowJob{job(1, "neutral", "neutral", nil, nil)}, notes(nil), oneHour, false},
		{"no jobs", "cancelled", nil, notes(nil), oneHour, false},
	} {
		if got := runHitTimeLimit(tc.conclusion, tc.jobs, tc.annotations, tc.timeout); got != tc.want {
			t.Fatalf("%s: runHitTimeLimit = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The timeout a job ran under is read from the workflow file at the run's head
// commit - from the fork's repository when the head is one - and never from
// anything the job's own code can write: the runner enforces timeout-minutes
// whatever the code prints (the security review of hivecommons/hive#26947).
func TestWorkflowJobTimeouts(t *testing.T) {
	const workflow = `jobs:
  mutation:
    timeout-minutes: 60
  test:
    name: test (${{ matrix.shard }})
    timeout-minutes: 10
  badge:
`
	const expression = `jobs:
  build:
    timeout-minutes: ${{ matrix.timeout_minutes }}
  lint:
    timeout-minutes: 20
`
	mux := http.NewServeMux()
	file := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(body))})
		}
	}
	mux.HandleFunc("/repos/acme/widget/contents/.github/workflows/link-check.yml", func(w http.ResponseWriter, r *http.Request) {
		if ref := r.URL.Query().Get("ref"); ref != "sha" {
			t.Errorf("workflow read at ref %q, want the head sha", ref)
		}
		file(workflow)(w, r)
	})
	mux.HandleFunc("/repos/fork/widget/contents/.github/workflows/link-check.yml", file(workflow))
	mux.HandleFunc("/repos/acme/widget/contents/.github/workflows/expression.yml", file(expression))
	mux.HandleFunc("/repos/acme/widget/contents/.github/workflows/empty.yml", file(""))
	server := httptest.NewServer(mux)
	defer server.Close()
	c := newTestClient(t, server, "acme", []string{"widget"})
	job := func(name string) *gh.WorkflowJob { return &gh.WorkflowJob{Name: gh.Ptr(name)} }

	timeouts := c.workflowJobTimeouts(context.Background(), "acme", "widget",
		&gh.WorkflowRun{Path: gh.Ptr(".github/workflows/link-check.yml"), HeadSHA: gh.Ptr("sha")})
	for name, want := range map[string]time.Duration{
		"mutation":             time.Hour,
		"test (dashboard 1/7)": 10 * time.Minute,
		"badge":                defaultJobTimeout,
	} {
		if limit, ok := timeouts(job(name)); !ok || limit != want {
			t.Errorf("%s: timeout = %v, %v, want %v", name, limit, ok, want)
		}
	}
	if limit, ok := timeouts(job("lint")); ok {
		t.Errorf("a job the workflow does not name: timeout = %v, want none", limit)
	}

	forked := c.workflowJobTimeouts(context.Background(), "acme", "widget",
		&gh.WorkflowRun{Path: gh.Ptr(".github/workflows/link-check.yml"), HeadSHA: gh.Ptr("sha"),
			HeadRepository: &gh.Repository{Owner: &gh.User{Login: gh.Ptr("fork")}, Name: gh.Ptr("widget")}})
	if limit, ok := forked(job("mutation")); !ok || limit != time.Hour {
		t.Errorf("a head on a fork: timeout = %v, %v, want 1h", limit, ok)
	}

	// A job whose timeout-minutes is an expression cannot be read, but it must
	// not take the limits of the jobs beside it with it (the review of
	// hivecommons/hive#26947): only a run of the unreadable job itself stays
	// with a person.
	expressed := c.workflowJobTimeouts(context.Background(), "acme", "widget",
		&gh.WorkflowRun{Path: gh.Ptr(".github/workflows/expression.yml"), HeadSHA: gh.Ptr("sha")})
	if limit, ok := expressed(job("lint")); !ok || limit != 20*time.Minute {
		t.Errorf("a job beside one with an expression timeout: timeout = %v, %v, want 20m", limit, ok)
	}
	if limit, ok := expressed(job("build")); ok {
		t.Errorf("a job with an expression timeout: timeout = %v, want none", limit)
	}

	empty := c.workflowJobTimeouts(context.Background(), "acme", "widget",
		&gh.WorkflowRun{Path: gh.Ptr(".github/workflows/empty.yml"), HeadSHA: gh.Ptr("sha")})
	if limit, ok := empty(job("mutation")); ok {
		t.Errorf("a workflow without jobs: timeout = %v, want none", limit)
	}
}

// A run is handed to the re-run only when GitHub's time-limit annotation was
// actually read for it. It may sit on a later page, and a job list or an
// annotation page that cannot be read in full leaves the run with a person.
func TestSplitTimeLimitRuns(t *testing.T) {
	const said = "The job has exceeded the maximum execution time of 1h0m0s"
	const (
		onPageTwo      = 1
		pageTwoFails   = 2
		jobsFail       = 3
		jobsOverOne    = 4
		pastTheLastOne = 5
	)
	nextPage := func(w http.ResponseWriter, r *http.Request, page int) {
		w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?page=%d>; rel="next"`, r.Host, r.URL.Path, page))
	}
	lastRunPages := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget/actions/runs/{run}/attempts/1/jobs", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(r.PathValue("run"))
		if id == jobsFail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if id == jobsOverOne {
			nextPage(w, r, 2)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []map[string]any{{
			"id": id, "name": "mutation", "conclusion": "cancelled",
			"started_at": "2026-12-24T12:00:00Z", "completed_at": "2026-12-24T13:00:00Z",
		}}})
	})
	mux.HandleFunc("/repos/acme/widget/check-runs/{job}/annotations", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(r.PathValue("job"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		page = max(page, 1)
		message := "another annotation"
		switch id {
		case onPageTwo:
			if page == 1 {
				nextPage(w, r, 2)
			} else {
				message = said
			}
		case pageTwoFails:
			if page > 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			nextPage(w, r, 2)
			message = said
		case jobsFail, jobsOverOne:
			message = said
		case pastTheLastOne:
			lastRunPages++
			if page > timeLimitAnnotationPages {
				message = said
			}
			nextPage(w, r, page+1)
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"message": message}})
	})
	mux.HandleFunc("/repos/acme/widget/contents/.github/workflows/mutation.yml", func(w http.ResponseWriter, _ *http.Request) {
		const workflow = "jobs:\n  mutation:\n    timeout-minutes: 60\n"
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(workflow))})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	c := newTestClient(t, server, "acme", []string{"widget"})

	var cancelled []*gh.WorkflowRun
	for _, id := range []int64{onPageTwo, pageTwoFails, jobsFail, jobsOverOne, pastTheLastOne} {
		cancelled = append(cancelled, &gh.WorkflowRun{
			ID: gh.Ptr(id), RunAttempt: gh.Ptr(1), Conclusion: gh.Ptr("cancelled"),
			Path: gh.Ptr(".github/workflows/mutation.yml"), HeadSHA: gh.Ptr("sha"),
		})
	}
	timedOut, rest := c.splitTimeLimitRuns(context.Background(), "acme", "widget", cancelled)

	ids := func(runs []*gh.WorkflowRun) (out []int64) {
		for _, run := range runs {
			out = append(out, run.GetID())
		}
		return out
	}
	if got, want := ids(timedOut), []int64{onPageTwo}; !slices.Equal(got, want) {
		t.Errorf("timed out runs = %v, want %v", got, want)
	}
	if got, want := ids(rest), []int64{pageTwoFails, jobsFail, jobsOverOne, pastTheLastOne}; !slices.Equal(got, want) {
		t.Errorf("runs left with a person = %v, want %v", got, want)
	}
	if lastRunPages != timeLimitAnnotationPages {
		t.Errorf("annotation pages read for one job = %d, want %d", lastRunPages, timeLimitAnnotationPages)
	}
}
