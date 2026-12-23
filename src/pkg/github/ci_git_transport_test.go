package github

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gh "github.com/google/go-github/v72/github"
)

func TestGitTransportLines(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want bool
	}{
		{"connect failure", []string{"fatal: unable to access 'https://github.com/hivecommons/hive/': Failed to connect to github.com port 443 after 46 ms: Could not connect to server"}, true},
		{"rpc failed", []string{"error: RPC failed; curl 56 GnuTLS recv error (-110): The TLS connection was non-properly terminated."}, true},
		{"early eof", []string{"fatal: early EOF"}, true},
		{"test failure", []string{"--- FAIL: TestX (0.01s)"}, false},
		{"aggregator", []string{"Failing shard(s): test-sliced"}, false},
		{"empty", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines := make([]string, 0, len(tt.in))
			for _, l := range tt.in {
				lines = append(lines, DependencyBotRedNormalizeLine(l))
			}
			if got := gitTransportLines(lines); got != tt.want {
				t.Fatalf("gitTransportLines(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestAPIRateLimitLines(t *testing.T) {
	// The first line is the failed "Replay last verdict" step of run
	// 51076666078 (native-queue-policy, 2026-12-22T14:02:31Z).
	primary := "API rate limit exceeded for installation. If you reach out to GitHub Support for help, please include the request ID 3C6D:109384:BE8BD2:1251723:6B2A82F7 and timestamp 2026-12-22 14:02:31 UTC."
	tests := []struct {
		name string
		in   []string
		want bool
	}{
		{"primary limit", []string{primary}, true},
		{"primary limit from gh", []string{"gh: API rate limit exceeded for installation ID 12345678. (HTTP 403)"}, true},
		{"secondary limit", []string{"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}, true},
		{"policy wait outlasted", []string{"Rate limited: the GitHub API primary rate limit for this workflow's token is spent and returns at 2026-12-22T15:00:05.000Z, after this job's evidence wait ends."}, true},
		{"second line", []string{"--- FAIL: TestX (0.01s)", primary}, true},
		{"user limit is not the installation's", []string{"API rate limit exceeded for user ID 1."}, false},
		{"a test about rate limits", []string{"--- FAIL: TestRateLimitedRetry (0.01s)", "error: expected rate limited: true"}, false},
		{"git transport is not a rate limit", []string{"fatal: early EOF"}, false},
		{"test failure", []string{"--- FAIL: TestX (0.01s)"}, false},
		{"empty", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines := make([]string, 0, len(tt.in))
			for _, l := range tt.in {
				lines = append(lines, DependencyBotRedNormalizeLine(l))
			}
			if got := apiRateLimitLines(lines); got != tt.want {
				t.Fatalf("apiRateLimitLines(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func TestInfraFailureLines(t *testing.T) {
	norm := func(in ...string) []string {
		out := make([]string, 0, len(in))
		for _, l := range in {
			out = append(out, DependencyBotRedNormalizeLine(l))
		}
		return out
	}
	tests := []struct {
		name string
		in   []string
		want bool
	}{
		{"git transport only", norm("fatal: early EOF"), true},
		{"rate limit only", norm("You have exceeded a secondary rate limit."), true},
		{"both", norm("fatal: early EOF", "API rate limit exceeded for installation."), true},
		{"code failure", norm("--- FAIL: TestX (0.01s)", "Failing shard(s): test-sliced"), false},
		{"empty", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := infraFailureLines(tt.in); got != tt.want {
				t.Fatalf("infraFailureLines(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

// A workflow run whose failed job's log ends on GitHub's rate-limit refusal is
// red on the infrastructure, read through the real jobs and log endpoints; a
// run whose failed job failed a test is not, and neither is a run where the
// refusal is in a job that did not fail.
func TestRunRedOnGitTransportReadsAPIRateLimitFromTheJobLog(t *testing.T) {
	const (
		rateLimitedRun = 51
		codeRun        = 52
		passedRun      = 53
		unreadableRun  = 54
		rateLimitedJob = 511
		codeJob        = 521
		passedJob      = 531
		unreadableJob  = 541
		rateLimitedLog = "2026-12-22T14:02:31.1709697Z ##[group]Run actions/github-script@3a2844b7e9c422d3c10d287c895573f7108da1b3\n" +
			"2026-12-22T14:02:31.1715740Z   core.setFailed(error.message);\n" +
			"2026-12-22T14:02:31.1725334Z ##[endgroup]\n" +
			"2026-12-22T14:02:31.2745024Z Label \"lgtm\" is not read by the policy; replaying the last completed verdict instead of waiting for evidence.\n" +
			"2026-12-22T14:02:31.9200961Z ##[error]API rate limit exceeded for installation. If you reach out to GitHub Support for help, please include the request ID 3C6D:109384:BE8BD2:1251723:6B2A82F7 and timestamp 2026-12-22 14:02:31 UTC.\n"
		codeLog = "2026-12-22T14:02:31.0000000Z --- FAIL: TestX (0.01s)\n" +
			"2026-12-22T14:02:32.0000000Z ##[error]Process completed with exit code 1.\n"
	)
	jobs := map[int]string{
		rateLimitedRun: fmt.Sprintf(`{"total_count":1,"jobs":[{"id":%d,"conclusion":"failure"}]}`, rateLimitedJob),
		codeRun:        fmt.Sprintf(`{"total_count":1,"jobs":[{"id":%d,"conclusion":"failure"}]}`, codeJob),
		passedRun:      fmt.Sprintf(`{"total_count":1,"jobs":[{"id":%d,"conclusion":"success"}]}`, passedJob),
		unreadableRun:  fmt.Sprintf(`{"total_count":1,"jobs":[{"id":%d,"conclusion":"failure"}]}`, unreadableJob),
	}
	logs := map[int]string{rateLimitedJob: rateLimitedLog, codeJob: codeLog, passedJob: rateLimitedLog}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var id int
		switch {
		case scan(r.URL.Path, "/repos/acme/widgets/actions/runs/%d/attempts/1/jobs", &id):
			_, _ = io.WriteString(w, jobs[id])
		case scan(r.URL.Path, "/repos/acme/widgets/actions/jobs/%d/logs", &id):
			if _, ok := logs[id]; !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Location", fmt.Sprintf("%s/download/%d", srv.URL, id))
			w.WriteHeader(http.StatusFound)
		case scan(r.URL.Path, "/download/%d", &id):
			_, _ = io.WriteString(w, logs[id])
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widgets"})
	run := func(id int64) *gh.WorkflowRun { return &gh.WorkflowRun{ID: gh.Ptr(id), RunAttempt: gh.Ptr(1)} }
	ctx := context.Background()
	if !c.runRedOnGitTransport(ctx, "acme", "widgets", run(rateLimitedRun)) {
		t.Fatal("a failed job whose log ends on the API rate-limit refusal was not read as infrastructure")
	}
	for name, id := range map[string]int64{"a failed test": codeRun, "a job that did not fail": passedRun, "a job with no log": unreadableRun} {
		if c.runRedOnGitTransport(ctx, "acme", "widgets", run(id)) {
			t.Fatalf("%s was read as infrastructure", name)
		}
	}
	if c.runRedOnGitTransport(ctx, "acme", "widgets", nil) {
		t.Fatal("a nil run was read as infrastructure")
	}
}

// scan reports whether path is exactly format with one integer in it.
func scan(path, format string, id *int) bool {
	if _, err := fmt.Sscanf(path, format, id); err != nil {
		return false
	}
	return path == fmt.Sprintf(format, *id) && !strings.Contains(path, " ")
}

// hivecommons/hive#26444: Danathar/exult#608, run 50933813773 attempt 2
// (2026-12-23 00:58Z). GitHub found no macOS runner for the job, cancelled it
// after 15 minutes and ended the run `failure`. Only that shape reads as
// "never got a runner".
func TestRunNeverGotRunner(t *testing.T) {
	const said = "The job was not acquired by Runner of type hosted even after multiple attempts"
	job := func(id int64, conclusion string, runner int64, steps int) *gh.WorkflowJob {
		j := &gh.WorkflowJob{ID: gh.Ptr(id), Conclusion: gh.Ptr(conclusion), RunnerID: gh.Ptr(runner)}
		for i := 0; i < steps; i++ {
			j.Steps = append(j.Steps, &gh.TaskStep{})
		}
		return j
	}
	notes := func(msgs map[int64]string) func(int64) []string {
		return func(id int64) []string {
			if msg, ok := msgs[id]; ok {
				return []string{"Due to capacity constraints, jobs targeting macOS arm64 runners may experience longer queue times.", msg}
			}
			return nil
		}
	}
	for _, tc := range []struct {
		name       string
		conclusion string
		jobs       []*gh.WorkflowJob
		notes      map[int64]string
		want       bool
	}{
		{"the incident", "failure", []*gh.WorkflowJob{job(1, "cancelled", 0, 0), job(2, "skipped", 0, 0)}, map[int64]string{1: said}, true},
		{"the run itself was cancelled", "cancelled", []*gh.WorkflowJob{job(1, "cancelled", 0, 0)}, map[int64]string{1: said}, false},
		{"GitHub wrote no such annotation", "failure", []*gh.WorkflowJob{job(1, "cancelled", 0, 0)}, nil, false},
		{"the job had a runner", "failure", []*gh.WorkflowJob{job(1, "cancelled", 7, 0)}, map[int64]string{1: said}, false},
		{"the job ran steps", "failure", []*gh.WorkflowJob{job(1, "cancelled", 0, 2)}, map[int64]string{1: said}, false},
		{"a real failure beside it", "failure", []*gh.WorkflowJob{job(1, "cancelled", 0, 0), job(2, "failure", 7, 3)}, map[int64]string{1: said}, false},
		{"only passed and skipped jobs", "failure", []*gh.WorkflowJob{job(1, "success", 7, 3), job(2, "skipped", 0, 0)}, nil, false},
		{"no jobs", "failure", nil, nil, false},
	} {
		if got := runNeverGotRunner(tc.conclusion, tc.jobs, notes(tc.notes)); got != tc.want {
			t.Fatalf("%s: runNeverGotRunner = %v, want %v", tc.name, got, tc.want)
		}
	}
}
