package automerge

// Tests for the CI-aware merge gate (auto_merge.ci_awareness,
// automerge_ci_awareness.go): every lane's merge step holds while a workflow
// run on the head is in flight or its latest run failed, a maintainer's hold
// label or title marker holds it, and the contributor lane's soak stretches to
// the repository's typical CI duration. The lane tests reproduce
// tuna-os/escape-hatch#261: required checks green, a workflow_dispatch run of
// windows-e2e-nightly running on the PR head, and the lane must not merge.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

const e2eWorkflow = "windows-e2e-nightly"

func testCIAwarenessPolicy() CIAwarenessPolicy {
	return CIAwarenessPolicy{
		Enabled:           true,
		LookbackRuns:      50,
		Percentile:        90,
		Margin:            10 * time.Minute,
		MaxSoak:           6 * time.Hour,
		MaxAdvisoryHold:   DefaultCIAwarenessMaxAdvisoryHold,
		BlockOnFailedRuns: true,
		HoldLabels:        []string{"needs-e2e"},
		HoldTitleMarkers:  []string{"do not merge", "do-not-merge"},
	}
}

// enableCIAwareness turns the gate on for an engine built by another lane's
// test helper, with a private cache.
func enableCIAwareness(e *Engine, p CIAwarenessPolicy) {
	e.ciAwarenessPolicy = func() CIAwarenessPolicy { return p }
	e.ciAwarenessCache = NewCIAwarenessCache()
}

// ciRun is one GitHub workflow run as the Actions API serves it.
func ciRun(id int64, workflowID int64, name, head, event, status, conclusion string, started time.Time, took time.Duration) map[string]any {
	run := map[string]any{
		"id":             id,
		"name":           name,
		"workflow_id":    workflowID,
		"path":           ".github/workflows/" + name + ".yml",
		"head_sha":       head,
		"head_branch":    "feature",
		"event":          event,
		"status":         status,
		"created_at":     started.Format(time.RFC3339),
		"run_started_at": started.Format(time.RFC3339),
		"updated_at":     started.Add(took).Format(time.RFC3339),
	}
	if conclusion != "" {
		run["conclusion"] = conclusion
	}
	return run
}

// ciRunsFake serves the Actions run listings and the head's check-run
// inventory in front of another lane's fixture and forwards every other
// request to it.
type ciRunsFake struct {
	mu       sync.Mutex
	runs     []map[string]any
	checks   []map[string]any
	doChecks bool
	lists    int
	queries  []string
}

func (f *ciRunsFake) set(runs ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = runs
}

// setChecks serves the head's check-run inventory. Only a fixture that calls
// it intercepts the route: another lane's fixture keeps its own check runs.
func (f *ciRunsFake) setChecks(checks ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks = checks
	f.doChecks = true
}

// servesChecks reports whether the fake owns the check-run route.
func (f *ciRunsFake) servesChecks() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.doChecks
}

// ciCheckRun is one GitHub check run as the Checks API serves it: suite links
// it to the workflow run that produced it.
func ciCheckRun(name string, suite int64) map[string]any {
	return map[string]any{
		"id":          suite*100 + int64(len(name)),
		"name":        name,
		"status":      "completed",
		"conclusion":  "success",
		"check_suite": map[string]any{"id": suite},
	}
}

func (f *ciRunsFake) wrap(t *testing.T, inner *httptest.Server) *httptest.Server {
	t.Helper()
	target, err := url.Parse(inner.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/actions/") && strings.HasSuffix(r.URL.Path, "/runs") {
			f.serve(w, r)
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widget/commits/") && strings.HasSuffix(r.URL.Path, "/check-runs") && f.servesChecks() {
			f.serveChecks(w)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *ciRunsFake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	f.queries = append(f.queries, r.URL.Path+"?"+r.URL.RawQuery)
	q := r.URL.Query()
	var workflowID int64
	if rest, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/widget/actions/workflows/"); ok {
		workflowID, _ = strconv.ParseInt(strings.TrimSuffix(rest, "/runs"), 10, 64)
	}
	out := []map[string]any{}
	for _, run := range f.runs {
		if sha := q.Get("head_sha"); sha != "" && run["head_sha"] != sha {
			continue
		}
		if branch := q.Get("branch"); branch != "" && run["head_branch"] != branch {
			continue
		}
		if status := q.Get("status"); status != "" && run["status"] != status {
			continue
		}
		if workflowID != 0 && run["workflow_id"] != workflowID {
			continue
		}
		out = append(out, run)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(out), "workflow_runs": out})
}

func (f *ciRunsFake) serveChecks(w http.ResponseWriter) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, "/check-runs")
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(f.checks), "check_runs": f.checks})
}

func TestCIRunsReason(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	decode := func(raw ...map[string]any) []*gh.WorkflowRun {
		var runs []*gh.WorkflowRun
		for _, r := range raw {
			b, _ := json.Marshal(r)
			var run gh.WorkflowRun
			if err := json.Unmarshal(b, &run); err != nil {
				t.Fatal(err)
			}
			runs = append(runs, &run)
		}
		return runs
	}
	policy := testCIAwarenessPolicy()
	for _, tc := range []struct {
		name   string
		runs   []*gh.WorkflowRun
		policy func(p *CIAwarenessPolicy)
		want   string
	}{
		{name: "no runs", want: ""},
		{name: "all green", runs: decode(ciRun(1, 9, "ci", "h", "pull_request", "completed", "success", at, time.Minute)), want: ""},
		{
			name: "workflow_dispatch in flight holds",
			runs: decode(
				ciRun(1, 1, "ci", "h", "pull_request", "completed", "success", at, time.Minute),
				ciRun(2, 9, e2eWorkflow, "h", "workflow_dispatch", "in_progress", "", at, 0),
			),
			want: "ci-in-flight:" + e2eWorkflow,
		},
		{name: "queued schedule run holds", runs: decode(ciRun(2, 9, "nightly", "h", "schedule", "queued", "", at, 0)), want: "ci-in-flight:nightly"},
		{name: "waiting run holds", runs: decode(ciRun(2, 9, "deploy", "h", "push", "waiting", "", at, 0)), want: "ci-in-flight:deploy"},
		{
			name: "in flight outranks a failure and names stay sorted",
			runs: decode(
				ciRun(1, 1, "zeta", "h", "pull_request", "in_progress", "", at, 0),
				ciRun(2, 2, "alpha", "h", "pull_request", "queued", "", at, 0),
				ciRun(3, 3, "fail", "h", "pull_request", "completed", "failure", at, time.Minute),
			),
			want: "ci-in-flight:alpha,zeta",
		},
		{
			name: "more than three names are counted",
			runs: decode(
				ciRun(1, 1, "a", "h", "push", "queued", "", at, 0), ciRun(2, 2, "b", "h", "push", "queued", "", at, 0),
				ciRun(3, 3, "c", "h", "push", "queued", "", at, 0), ciRun(4, 4, "d", "h", "push", "queued", "", at, 0),
			),
			want: "ci-in-flight:a,b,c,+1",
		},
		{
			name: "failed latest run holds",
			runs: decode(ciRun(1, 9, e2eWorkflow, "h", "workflow_dispatch", "completed", "failure", at, time.Hour)),
			want: "ci-failed-run:" + e2eWorkflow + "=failure",
		},
		{name: "cancelled holds", runs: decode(ciRun(1, 9, "e2e", "h", "workflow_dispatch", "completed", "cancelled", at, time.Hour)), want: "ci-failed-run:e2e=cancelled"},
		{name: "timed out holds", runs: decode(ciRun(1, 9, "e2e", "h", "workflow_dispatch", "completed", "timed_out", at, time.Hour)), want: "ci-failed-run:e2e=timed_out"},
		{
			name: "a later green run of the same workflow clears an earlier failure",
			runs: decode(
				ciRun(1, 9, e2eWorkflow, "h", "workflow_dispatch", "completed", "failure", at, time.Hour),
				ciRun(2, 9, e2eWorkflow, "h", "workflow_dispatch", "completed", "success", at.Add(2*time.Hour), time.Hour),
			),
			want: "",
		},
		{
			name: "an earlier green run does not clear a later failure",
			runs: decode(
				ciRun(2, 9, e2eWorkflow, "h", "workflow_dispatch", "completed", "success", at, time.Hour),
				ciRun(1, 9, e2eWorkflow, "h", "workflow_dispatch", "completed", "failure", at.Add(2*time.Hour), time.Hour),
			),
			want: "ci-failed-run:" + e2eWorkflow + "=failure",
		},
		{
			name:   "block_on_failed_runs off lets a failure through",
			runs:   decode(ciRun(1, 9, e2eWorkflow, "h", "workflow_dispatch", "completed", "failure", at, time.Hour)),
			policy: func(p *CIAwarenessPolicy) { p.BlockOnFailedRuns = false },
			want:   "",
		},
		{
			name:   "block_on_failed_runs off still waits for runs in flight",
			runs:   decode(ciRun(1, 9, e2eWorkflow, "h", "workflow_dispatch", "in_progress", "", at, 0)),
			policy: func(p *CIAwarenessPolicy) { p.BlockOnFailedRuns = false },
			want:   "ci-in-flight:" + e2eWorkflow,
		},
		{
			name:   "ignored workflow by name",
			runs:   decode(ciRun(1, 9, "Labeler", "h", "pull_request_target", "in_progress", "", at, 0)),
			policy: func(p *CIAwarenessPolicy) { p.IgnoreWorkflows = []string{"labeler"} },
			want:   "",
		},
		{
			name:   "ignored workflow by file name",
			runs:   decode(ciRun(1, 9, "stale", "h", "schedule", "completed", "failure", at, time.Minute)),
			policy: func(p *CIAwarenessPolicy) { p.IgnoreWorkflows = []string{"stale.yml"} },
			want:   "",
		},
		{
			// GitHub's default pull_request_target block in public repos
			// leaves a startup_failure run: GitHub's refusal, not the head's.
			name: "blocked pull_request_target startup failure does not hold",
			runs: decode(ciRun(1, 9, "triage", "h", "pull_request_target", "completed", "startup_failure", at, 0)),
			want: "",
		},
		{name: "push startup failure holds", runs: decode(ciRun(1, 9, "build", "h", "push", "completed", "startup_failure", at, 0)), want: "ci-failed-run:build=startup_failure"},
		{name: "skipped and neutral do not hold", runs: decode(ciRun(1, 9, "a", "h", "push", "completed", "skipped", at, 0), ciRun(2, 8, "b", "h", "push", "completed", "neutral", at, 0)), want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := policy
			if tc.policy != nil {
				tc.policy(&p)
			}
			got, released := ciRunsReason(tc.runs, ciHeadChecks{}, nil, false, p, at)
			if got != tc.want {
				t.Fatalf("ciRunsReason = %q, want %q", got, tc.want)
			}
			if len(released) != 0 {
				t.Fatalf("ciRunsReason released %v without a check inventory, want none", released)
			}
		})
	}
}

// ciRunWithSuite is ciRun with the check suite its check runs carry, which is
// how the gate matches a run to the checks it produced.
func ciRunWithSuite(id, workflowID int64, name, head, event, status, conclusion string, started time.Time, took time.Duration, suite int64) map[string]any {
	run := ciRun(id, workflowID, name, head, event, status, conclusion, started, took)
	run["check_suite_id"] = suite
	return run
}

func decodeCIRuns(t *testing.T, raw ...map[string]any) []*gh.WorkflowRun {
	t.Helper()
	var runs []*gh.WorkflowRun
	for _, r := range raw {
		b, _ := json.Marshal(r)
		var run gh.WorkflowRun
		if err := json.Unmarshal(b, &run); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, &run)
	}
	return runs
}

func ciCheckInventory(suites map[int64][]string) ciHeadChecks {
	if suites == nil {
		return ciHeadChecks{}
	}
	return ciHeadChecks{known: true, bySuite: suites}
}

// TestCIRunsReasonAdvisoryBound: a run whose workflow produced no check in the
// repository's required set holds at most max_advisory_hold_minutes, a
// required run holds without bound, a run that produced no check on the head
// holds nothing, and ignore_workflows still short-circuits. The reported case
// is hivecommons/pluk#584: a green, approved head held by an advisory
// "Mutation" run.
func TestCIRunsReasonAdvisoryBound(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	now := at.Add(12 * time.Minute)
	required := map[string]bool{"build": true}
	suites := map[int64][]string{
		11: {"build"},
		12: {"mutation"},
		14: {"build", "mutation"},
	}
	for _, tc := range []struct {
		name          string
		runs          []map[string]any
		checks        ciHeadChecks
		required      map[string]bool
		requiredKnown bool
		policy        func(p *CIAwarenessPolicy)
		want          string
		wantReleased  int
	}{
		{
			name:          "required run holds past the bound",
			runs:          []map[string]any{ciRunWithSuite(1, 9, "build", "h", "pull_request", "in_progress", "", at.Add(-2*time.Hour), 0, 11)},
			checks:        ciCheckInventory(suites),
			required:      required,
			requiredKnown: true,
			want:          "ci-in-flight:build",
		},
		{
			name:          "advisory run holds under the bound",
			runs:          []map[string]any{ciRunWithSuite(2, 9, "mutation", "h", "pull_request", "in_progress", "", now.Add(-12*time.Minute), 0, 12)},
			checks:        ciCheckInventory(suites),
			required:      required,
			requiredKnown: true,
			want:          "ci-in-flight:mutation (advisory, held 12m/30m)",
		},
		{
			name:          "advisory run releases after the bound",
			runs:          []map[string]any{ciRunWithSuite(2, 9, "mutation", "h", "pull_request", "in_progress", "", now.Add(-50*time.Minute), 0, 12)},
			checks:        ciCheckInventory(suites),
			required:      required,
			requiredKnown: true,
			want:          "",
			wantReleased:  1,
		},
		{
			name: "a required run still holds when an advisory run is released",
			runs: []map[string]any{
				ciRunWithSuite(1, 9, "build", "h", "pull_request", "in_progress", "", at.Add(-2*time.Hour), 0, 11),
				ciRunWithSuite(2, 9, "mutation", "h", "pull_request", "in_progress", "", now.Add(-50*time.Minute), 0, 12),
			},
			checks:        ciCheckInventory(suites),
			required:      required,
			requiredKnown: true,
			want:          "ci-in-flight:build",
			wantReleased:  1,
		},
		{
			name:          "a run that produced no check on the head holds nothing",
			runs:          []map[string]any{ciRunWithSuite(2, 9, "deploy", "h", "workflow_dispatch", "in_progress", "", now, 0, 99)},
			checks:        ciCheckInventory(suites),
			required:      required,
			requiredKnown: true,
			want:          "",
		},
		{
			name: "required and advisory in flight name both, required first",
			runs: []map[string]any{
				ciRunWithSuite(1, 9, "build", "h", "pull_request", "in_progress", "", at.Add(-2*time.Hour), 0, 11),
				ciRunWithSuite(2, 9, "mutation", "h", "pull_request", "in_progress", "", now.Add(-5*time.Minute), 0, 12),
			},
			checks:        ciCheckInventory(suites),
			required:      required,
			requiredKnown: true,
			want:          "ci-in-flight:build,mutation (advisory, held 5m/30m)",
		},
		{
			name:          "an unknown required set keeps the unbounded hold",
			runs:          []map[string]any{ciRunWithSuite(2, 9, "mutation", "h", "workflow_dispatch", "in_progress", "", at.Add(-2*time.Hour), 0, 12)},
			checks:        ciCheckInventory(suites),
			required:      nil,
			requiredKnown: false,
			want:          "ci-in-flight:mutation",
		},
		{
			name:          "an unreadable inventory keeps the unbounded hold",
			runs:          []map[string]any{ciRunWithSuite(2, 9, "mutation", "h", "workflow_dispatch", "in_progress", "", at.Add(-2*time.Hour), 0, 12)},
			checks:        ciHeadChecks{},
			required:      required,
			requiredKnown: true,
			want:          "ci-in-flight:mutation",
		},
		{
			name:          "ignore_workflows still short-circuits",
			runs:          []map[string]any{ciRunWithSuite(2, 9, "mutation", "h", "pull_request", "in_progress", "", now.Add(-5*time.Minute), 0, 12)},
			checks:        ciCheckInventory(suites),
			required:      required,
			requiredKnown: true,
			policy:        func(p *CIAwarenessPolicy) { p.IgnoreWorkflows = []string{"mutation"} },
			want:          "",
		},
		{
			name:          "a failed advisory run still blocks via block_on_failed_runs",
			runs:          []map[string]any{ciRunWithSuite(2, 9, "mutation", "h", "pull_request", "completed", "failure", now.Add(-2*time.Hour), time.Hour, 12)},
			checks:        ciCheckInventory(suites),
			required:      required,
			requiredKnown: true,
			want:          "ci-failed-run:mutation=failure",
		},
		{
			name:          "the configured bound is the one named",
			runs:          []map[string]any{ciRunWithSuite(2, 9, "mutation", "h", "pull_request", "in_progress", "", now.Add(-12*time.Minute), 0, 12)},
			checks:        ciCheckInventory(suites),
			required:      required,
			requiredKnown: true,
			policy:        func(p *CIAwarenessPolicy) { p.MaxAdvisoryHold = 90 * time.Minute },
			want:          "ci-in-flight:mutation (advisory, held 12m/90m)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testCIAwarenessPolicy()
			if tc.policy != nil {
				tc.policy(&p)
			}
			got, released := ciRunsReason(decodeCIRuns(t, tc.runs...), tc.checks, tc.required, tc.requiredKnown, p, now)
			if got != tc.want {
				t.Fatalf("ciRunsReason = %q, want %q", got, tc.want)
			}
			if len(released) != tc.wantReleased {
				t.Fatalf("released %v, want %d", released, tc.wantReleased)
			}
			if tc.wantReleased > 0 && released[0].Bound != p.MaxAdvisoryHold {
				t.Fatalf("released bound = %v, want %v", released[0].Bound, p.MaxAdvisoryHold)
			}
		})
	}
}

// TestCIAwarenessGateAdvisoryBound reads the head's check-run inventory: a run
// whose workflow produced no required check is released at the bound with the
// release logged once, while a required run is not.
func TestCIAwarenessGateAdvisoryBound(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	fake := &ciRunsFake{}
	inner := httptest.NewServer(http.NotFoundHandler())
	defer inner.Close()
	api := fake.wrap(t, inner)
	now := at.Add(12 * time.Minute)
	e := New(hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL), Options{Now: func() time.Time { return now }})
	enableCIAwareness(e, testCIAwarenessPolicy())
	e.SetRequiredChecks(map[string]bool{"build": true})
	fake.set(
		ciRunWithSuite(1, 9, "build", "sha7", "pull_request", "in_progress", "", at, 0, 11),
		ciRunWithSuite(2, 9, "Mutation", "sha7", "pull_request", "in_progress", "", at, 0, 12),
	)
	fake.setChecks(ciCheckRun("build", 11), ciCheckRun("mutation", 12))

	reason, err := e.ciAwarenessMergeGate(context.Background(), "acme", "widget", nil, "sha7")
	if err != nil {
		t.Fatal(err)
	}
	if want := "ci-in-flight:build,Mutation (advisory, held 12m/30m)"; reason != want {
		t.Fatalf("reason = %q, want %q", reason, want)
	}
	if detail := ciAwarenessRefusalDetail(reason); !strings.Contains(detail, "max_advisory_hold_minutes") {
		t.Fatalf("relay detail = %q, want the advisory bound named", detail)
	}

	// Past the bound the advisory run is released and the merge proceeds on
	// the required checks; the release is recorded once for the log.
	now = at.Add(45 * time.Minute)
	fake.set(ciRunWithSuite(2, 9, "Mutation", "sha7", "pull_request", "in_progress", "", at, 0, 12))
	reason, err = e.ciAwarenessMergeGate(context.Background(), "acme", "widget", nil, "sha7")
	if err != nil || reason != "" {
		t.Fatalf("reason=%q err=%v, want the required checks to carry the merge", reason, err)
	}
	reason, _ = e.ciAwarenessMergeGate(context.Background(), "acme", "widget", nil, "sha7")
	if reason != "" {
		t.Fatalf("second pass reason = %q, want the advisory hold still released", reason)
	}
	e.ciAwarenessCache.mu.Lock()
	releases := len(e.ciAwarenessCache.released)
	e.ciAwarenessCache.mu.Unlock()
	if releases != 1 {
		t.Fatalf("logged releases = %d, want the advisory release logged once", releases)
	}
}

func TestMergeHoldMarkerReason(t *testing.T) {
	policy := testCIAwarenessPolicy()
	pr := func(title string, labels ...string) *gh.PullRequest {
		p := &gh.PullRequest{Title: gh.Ptr(title)}
		for _, l := range labels {
			p.Labels = append(p.Labels, &gh.Label{Name: gh.Ptr(l)})
		}
		return p
	}
	for _, tc := range []struct {
		name string
		pr   *gh.PullRequest
		want string
	}{
		{name: "plain", pr: pr("fix: thing", "bug"), want: ""},
		{name: "needs-e2e label", pr: pr("fix: thing", "Needs-E2E"), want: "merge-hold:label:needs-e2e"},
		{name: "DO NOT MERGE title", pr: pr("feat: installer [DO NOT MERGE]"), want: "merge-hold:title:do not merge"},
		{name: "do-not-merge title", pr: pr("do-not-merge: wip"), want: "merge-hold:title:do-not-merge"},
		{name: "substring that is not the marker", pr: pr("docs: how to merge"), want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mergeHoldMarkerReason(tc.pr, policy); got != tc.want {
				t.Fatalf("mergeHoldMarkerReason = %q, want %q", got, tc.want)
			}
		})
	}
	empty := policy
	empty.HoldLabels, empty.HoldTitleMarkers = nil, nil
	if got := mergeHoldMarkerReason(pr("DO NOT MERGE", "needs-e2e"), empty); got != "" {
		t.Fatalf("explicit empty hold sets still held: %q", got)
	}
}

func TestCIAwarenessReasonsClassifyForTheStagePass(t *testing.T) {
	if !prstage.CIAwarenessReasonPending("ci-in-flight:" + e2eWorkflow) {
		t.Fatal("ci-in-flight must read as a pending CI wait")
	}
	if !prstage.CIAwarenessReasonPending(prstage.CIAwarenessReasonDeferred) {
		t.Fatal("ci-awareness-deferred must read as a pending CI wait")
	}
	if prstage.CIAwarenessReasonPending("ci-failed-run:e2e=failure") {
		t.Fatal("a failed run is not a wait that clears by itself")
	}
}

func TestCIBranchRunCounts(t *testing.T) {
	pushed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	run := func(head, repo string, created time.Time) *gh.WorkflowRun {
		return &gh.WorkflowRun{HeadSHA: gh.Ptr(head), CreatedAt: &gh.Timestamp{Time: created}, HeadRepository: &gh.Repository{FullName: gh.Ptr(repo)}}
	}
	if !ciBranchRunCounts(run("h", "someone/else", pushed.Add(-time.Hour)), "h", "acme/widget", pushed) {
		t.Fatal("a run on the head SHA counts")
	}
	if !ciBranchRunCounts(run("other", "Acme/Widget", pushed.Add(time.Minute)), "h", "acme/widget", pushed) {
		t.Fatal("a run on the PR's head repository after the push counts")
	}
	if ciBranchRunCounts(run("other", "fork/widget", pushed.Add(time.Minute)), "h", "acme/widget", pushed) {
		t.Fatal("a same-named branch in another fork is not this PR's")
	}
	if ciBranchRunCounts(run("other", "acme/widget", pushed.Add(-time.Minute)), "h", "acme/widget", pushed) {
		t.Fatal("a run on an earlier head does not count")
	}
}

func TestCIStatsAndAdaptiveSoakNote(t *testing.T) {
	if got := percentileDuration([]time.Duration{5, 1, 3, 2, 4}, 90); got != 5 {
		t.Fatalf("p90 of 1..5 = %v, want 5", got)
	}
	if got := percentileDuration([]time.Duration{5, 1, 3, 2, 4}, 50); got != 3 {
		t.Fatalf("p50 of 1..5 = %v, want 3", got)
	}
	if got := percentileDuration(nil, 90); got != 0 {
		t.Fatalf("p90 of nothing = %v", got)
	}
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var runs []*gh.WorkflowRun
	for i, raw := range []map[string]any{
		ciRun(1, 9, e2eWorkflow, "a", "workflow_dispatch", "completed", "success", at, 80*time.Minute),
		ciRun(2, 9, e2eWorkflow, "b", "workflow_dispatch", "completed", "failure", at, 94*time.Minute),
		ciRun(3, 9, e2eWorkflow, "c", "workflow_dispatch", "completed", "cancelled", at, 300*time.Minute), // cut short: not a sample
		ciRun(4, 1, "ci", "d", "pull_request", "completed", "success", at, 7*time.Minute),
	} {
		b, _ := json.Marshal(raw)
		var r gh.WorkflowRun
		if err := json.Unmarshal(b, &r); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		runs = append(runs, &r)
	}
	stats := ciStatsFromRuns(runs, 90)
	if st := stats[9]; st.Typical != 94*time.Minute || st.Samples != 2 || st.PR || st.Name != e2eWorkflow {
		t.Fatalf("e2e stats = %+v, want p90 94m of 2 samples, not a PR workflow", st)
	}
	if st := stats[1]; st.Typical != 7*time.Minute || !st.PR {
		t.Fatalf("ci stats = %+v, want 7m PR workflow", st)
	}
	note := ciAdaptiveSoak{Soak: 104 * time.Minute, Workflow: e2eWorkflow, Typical: 94 * time.Minute, Samples: 12, Percentile: 90, Margin: 10 * time.Minute}.Note()
	if want := "windows-e2e-nightly typically takes 94m (p90 of 12 runs) + 10m margin"; note != want {
		t.Fatalf("note = %q, want %q", note, want)
	}
	capped := ciAdaptiveSoak{Soak: 6 * time.Hour, Workflow: "soak", Typical: 7 * time.Hour, Samples: 3, Percentile: 90, Capped: true}.Note()
	if want := "soak typically takes 7h (p90 of 3 runs), capped at 6h"; capped != want {
		t.Fatalf("capped note = %q, want %q", capped, want)
	}
	if soak, why := effectiveContributorSoak(30*time.Minute, ciAdaptiveSoak{Soak: 104 * time.Minute, Workflow: "x", Typical: time.Hour, Samples: 1, Percentile: 90}); soak != 104*time.Minute || why == "" {
		t.Fatalf("effective soak = %v %q, want the adaptive 104m with a reason", soak, why)
	}
	if soak, why := effectiveContributorSoak(2*time.Hour, ciAdaptiveSoak{Soak: 20 * time.Minute, Workflow: "x"}); soak != 2*time.Hour || why != "" {
		t.Fatalf("effective soak = %v %q, want the configured 2h: the adaptive soak never shortens it", soak, why)
	}
}

// TestCIStatsLeavePostMergeRunsOut: on hivecommons/hive the static security
// workflow took 2 minutes on a pull request and 35 minutes on a push to v6,
// where it also runs CodeQL. The pushes set the typical time, so every pull
// request soaked for 45 minutes.
func TestCIStatsLeavePostMergeRunsOut(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	var raw []map[string]any
	for i := int64(0); i < 35; i++ {
		raw = append(raw, ciRun(100+i, 4, "static-security", "pr", "pull_request", "completed", "success", at, 2*time.Minute))
	}
	for i := int64(0); i < 14; i++ {
		raw = append(raw, ciRun(200+i, 4, "static-security", "merged", "push", "completed", "success", at, 35*time.Minute))
	}
	raw = append(raw,
		// Someone can dispatch a suite on a pull request's branch: it counts.
		ciRun(300, 5, "e2e", "pr", "pull_request_target", "completed", "success", at, 5*time.Minute),
		ciRun(301, 5, "e2e", "pr", "workflow_dispatch", "completed", "success", at, 90*time.Minute),
		ciRun(302, 5, "e2e", "nightly", "schedule", "completed", "success", at, 200*time.Minute),
		// No pull request run was measured: the push is the only figure.
		ciRun(400, 6, "docs", "pr", "pull_request", "completed", "cancelled", at, time.Minute),
		ciRun(401, 6, "docs", "merged", "push", "completed", "success", at, 20*time.Minute),
	)
	stats := ciStatsFromRuns(decodeCIRuns(t, raw...), 90)
	if st := stats[4]; st.Typical != 2*time.Minute || st.Samples != 35 || !st.PR {
		t.Fatalf("static-security typically takes %v (%d runs), want 2m0s (35 runs): pushes to the base branch are not pull request runs", st.Typical, st.Samples)
	}
	if st := stats[5]; st.Typical != 90*time.Minute || st.Samples != 2 || !st.PR {
		t.Fatalf("e2e typically takes %v (%d runs), want 1h30m0s (2 runs): a dispatched run counts, a scheduled one does not", st.Typical, st.Samples)
	}
	if st := stats[6]; st.Typical != 20*time.Minute || st.Samples != 1 || !st.PR {
		t.Fatalf("docs typically takes %v (%d runs), want 20m0s (1 runs): with no measured pull request run every run counts", st.Typical, st.Samples)
	}
}

// TestCIAdaptiveSoakReadsPullRequestRunsNotPushes: the repository's recent runs
// hold only a push run of a workflow that ran on the pull request's head. That
// push does not set the soak; the workflow's own pull request runs do.
func TestCIAdaptiveSoakReadsPullRequestRunsNotPushes(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	fake := &ciRunsFake{}
	inner := httptest.NewServer(http.NotFoundHandler())
	defer inner.Close()
	api := fake.wrap(t, inner)
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	e := New(client, Options{Now: func() time.Time { return at.Add(10 * time.Hour) }})
	enableCIAwareness(e, testCIAwarenessPolicy())
	fake.set(
		ciRun(1, 4, "static-security", "sha7", "pull_request", "completed", "success", at, 2*time.Minute),
		ciRun(2, 4, "static-security", "merged", "push", "completed", "success", at, 35*time.Minute),
	)
	e.ciAwarenessCache.mu.Lock()
	e.ciAwarenessCache.stats = map[string]ciStatsEntry{
		"repo:acme/widget|50|90": {stats: map[int64]ciWorkflowStat{4: {ID: 4, Name: "static-security", Typical: 35 * time.Minute, Samples: 1}}, at: at.Add(10 * time.Hour)},
	}
	e.ciAwarenessCache.mu.Unlock()
	soak := e.ciAdaptiveSoakFor(context.Background(), "acme", "widget", nil, "sha7")
	if soak.Workflow != "static-security" || soak.Typical != 2*time.Minute || soak.Soak != 12*time.Minute {
		t.Fatalf("adaptive soak = %v (%s typically takes %v), want 12m0s (static-security typically takes 2m0s)", soak.Soak, soak.Workflow, soak.Typical)
	}
}

// TestCIAdaptiveSoakReadsWorkflowOutsideTheRepoWindow: a nightly workflow
// dispatched on the PR head that is not among the repository's recent runs
// is read by workflow ID, once, then served from the cache.
func TestCIAdaptiveSoakReadsWorkflowOutsideTheRepoWindow(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	fake := &ciRunsFake{}
	inner := httptest.NewServer(http.NotFoundHandler())
	defer inner.Close()
	api := fake.wrap(t, inner)
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL)
	e := New(client, Options{Now: func() time.Time { return at.Add(10 * time.Hour) }})
	p := testCIAwarenessPolicy()
	p.LookbackRuns = 2
	enableCIAwareness(e, p)
	// The head ran windows-e2e-nightly (workflow 9). The repository-wide
	// window, pre-seeded in the cache, holds only the PR workflow, so
	// workflow 9's history is read on its own route.
	fake.set(
		ciRun(1, 1, "ci", "x", "pull_request", "completed", "success", at, 8*time.Minute),
		ciRun(5, 9, e2eWorkflow, "sha7", "workflow_dispatch", "completed", "success", at, 90*time.Minute),
		ciRun(6, 9, e2eWorkflow, "old", "schedule", "completed", "success", at.Add(-24*time.Hour), 100*time.Minute),
	)
	e.ciAwarenessCache.mu.Lock()
	e.ciAwarenessCache.stats = map[string]ciStatsEntry{
		"repo:acme/widget|2|90": {stats: map[int64]ciWorkflowStat{1: {ID: 1, Name: "ci", Typical: 8 * time.Minute, Samples: 1, PR: true}}, at: at.Add(10 * time.Hour)},
	}
	e.ciAwarenessCache.mu.Unlock()
	soak := e.ciAdaptiveSoakFor(context.Background(), "acme", "widget", nil, "sha7")
	if soak.Workflow != e2eWorkflow || soak.Typical != 100*time.Minute || soak.Soak != 110*time.Minute {
		t.Fatalf("adaptive soak = %+v, want %s 100m + 10m", soak, e2eWorkflow)
	}
	var sawWorkflowRoute bool
	for _, q := range fake.queries {
		if strings.HasPrefix(q, "/repos/acme/widget/actions/workflows/9/runs?") && strings.Contains(q, "status=completed") {
			sawWorkflowRoute = true
		}
	}
	if !sawWorkflowRoute {
		t.Fatalf("queries = %v, want workflow 9's completed runs read by ID", fake.queries)
	}
	lists := fake.lists
	if again := e.ciAdaptiveSoakFor(context.Background(), "acme", "widget", nil, "sha7"); again != soak || fake.lists != lists {
		t.Fatalf("second read = %+v after %d more listings, want the cached answer", again, fake.lists-lists)
	}
}

// TestCIAwarenessGateFailsClosedAndDefersUnderCaution: a listing GitHub
// refuses holds the merge with the error; under rate-limit caution a cold
// read is not attempted and the merge is deferred.
func TestCIAwarenessGateFailsClosedAndDefersUnderCaution(t *testing.T) {
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
	}))
	defer refusing.Close()
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, refusing.URL)
	e := New(client, Options{RateLimitCautious: func() bool { return false }})
	enableCIAwareness(e, testCIAwarenessPolicy())
	reason, err := e.ciAwarenessMergeGate(context.Background(), "acme", "widget", &gh.PullRequest{Number: gh.Ptr(7)}, "sha7")
	if reason != prstage.CIAwarenessReasonUnreadable || err == nil {
		t.Fatalf("reason=%q err=%v, want %s with the error", reason, err, prstage.CIAwarenessReasonUnreadable)
	}

	calls := 0
	counting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer counting.Close()
	cautious := New(hgithub.NewClient("token", "acme", []string{"widget"}, nil, counting.URL), Options{RateLimitCautious: func() bool { return true }})
	enableCIAwareness(cautious, testCIAwarenessPolicy())
	reason, err = cautious.ciAwarenessMergeGate(context.Background(), "acme", "widget", nil, "sha7")
	if reason != prstage.CIAwarenessReasonDeferred || err != nil || calls != 0 {
		t.Fatalf("reason=%q err=%v calls=%d, want deferred without a read", reason, err, calls)
	}

	off := New(hgithub.NewClient("token", "acme", []string{"widget"}, nil, counting.URL), Options{})
	if reason, err := off.ciAwarenessMergeGate(context.Background(), "acme", "widget", nil, "sha7"); reason != "" || err != nil || calls != 0 {
		t.Fatalf("an engine without the policy must not gate or read: reason=%q err=%v calls=%d", reason, err, calls)
	}
}

// TestCIAwarenessHeadRunsCachedPerSweep: the gate evaluated twice for one
// head within ciHeadRunsTTL lists the runs once; a head branch is listed as
// well, and a run on it from before the push does not count.
func TestCIAwarenessHeadRunsCachedPerSweep(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	fake := &ciRunsFake{}
	inner := httptest.NewServer(http.NotFoundHandler())
	defer inner.Close()
	api := fake.wrap(t, inner)
	now := at
	e := New(hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL), Options{Now: func() time.Time { return now }, HeadFirstSeen: NewHeadFirstSeenTracker()})
	enableCIAwareness(e, testCIAwarenessPolicy())
	stale := ciRun(1, 9, e2eWorkflow, "older", "workflow_dispatch", "in_progress", "", at.Add(-2*time.Hour), 0)
	fake.set(stale)
	pr := &gh.PullRequest{
		Number:    gh.Ptr(7),
		UpdatedAt: &gh.Timestamp{Time: at.Add(-time.Hour)},
		Head:      &gh.PullRequestBranch{SHA: gh.Ptr("sha7"), Ref: gh.Ptr("feature"), Repo: &gh.Repository{FullName: gh.Ptr("acme/widget")}},
	}
	if reason, err := e.ciAwarenessMergeGate(context.Background(), "acme", "widget", pr, "sha7"); reason != "" || err != nil {
		t.Fatalf("a run on an earlier head held the merge: reason=%q err=%v", reason, err)
	}
	if fake.lists != 2 {
		t.Fatalf("listings = %d (%v), want head_sha and branch", fake.lists, fake.queries)
	}
	fake.set(stale, ciRun(2, 9, e2eWorkflow, "sha7", "workflow_dispatch", "in_progress", "", at, 0))
	if reason, _ := e.ciAwarenessMergeGate(context.Background(), "acme", "widget", pr, "sha7"); reason != "" || fake.lists != 2 {
		t.Fatalf("second gate in the same sweep re-listed (lists=%d) or changed answer (%q)", fake.lists, reason)
	}
	now = now.Add(2 * ciHeadRunsTTL)
	if reason, _ := e.ciAwarenessMergeGate(context.Background(), "acme", "widget", pr, "sha7"); reason != "ci-in-flight:"+e2eWorkflow {
		t.Fatalf("after the TTL reason = %q, want the new in-flight run", reason)
	}
}

// laneCase drives one automerge lane to its merge step for the head under
// test and reports how many merges its fixture saw.
type laneCase struct {
	name string
	head string
	// build returns the lane's fixture server and a sweep over it.
	build func(t *testing.T) (srv *httptest.Server, attach func(apiURL string) *Engine, sweep func(e *Engine) (string, error), merges func() int)
}

func ciAwarenessLaneCases() []laneCase {
	return []laneCase{
		{
			name: "contributor lane", head: "sha7",
			build: func(t *testing.T) (*httptest.Server, func(string) *Engine, func(*Engine) (string, error), func() int) {
				fx := validContributorFixture()
				api := newContributorLaneAPI(t, &fx)
				policy := defaultContributorLanePolicy()
				clock := &contributorLaneClock{at: time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC)}
				attach := func(url string) *Engine {
					return newContributorLaneEngine(url, policy, clock, Options{ContributorSoak: soakedTracker(clock)})
				}
				sweep := func(e *Engine) (string, error) {
					_, reason, err := e.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy)
					return reason, err
				}
				return api, attach, sweep, func() int { return fx.merges }
			},
		},
		{
			name: "self-authored lane", head: "sha11",
			build: func(t *testing.T) (*httptest.Server, func(string) *Engine, func(*Engine) (string, error), func() int) {
				var merged []int
				api := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
					number: 11, author: testHiveAppBotLogin, mergeableState: "clean",
					statusState: "success", checkStatus: "completed", checkConclusion: "success",
				}}, &merged)
				sweep := func(e *Engine) (string, error) {
					_, reason, err := e.trySweepSelfAuthoredPR(context.Background(), "widget", "acme", "widget", 11, true)
					return reason, err
				}
				return api, newAutoMergeSweepClient, sweep, func() int { return len(merged) }
			},
		},
		{
			name: "queued lane", head: "sha7",
			build: func(t *testing.T) (*httptest.Server, func(string) *Engine, func(*Engine) (string, error), func() int) {
				var merged []int
				api := newAutoMergeSweepAPI(t, hgithub.AutoMergeQueuedLabel, []sweepPR{{
					number: 7, author: "alice", queuedBy: "bob", label: true, mergeableState: "clean",
					statusState: "success", checkStatus: "completed", checkConclusion: "success",
				}}, &merged)
				sweep := func(e *Engine) (string, error) {
					_, reason, err := e.trySweepQueuedPR(context.Background(), "widget", "acme", "widget", 7, hgithub.AutoMergeQueuedLabel)
					return reason, err
				}
				return api, newAutoMergeSweepClient, sweep, func() int { return len(merged) }
			},
		},
		{
			name: "trusted-author lane", head: "sha7",
			build: func(t *testing.T) (*httptest.Server, func(string) *Engine, func(*Engine) (string, error), func() int) {
				fx := &trustedSweepFixture{}
				api := newTrustedSweepAPI(t, fx)
				policy := TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"}
				attach := func(url string) *Engine { return newTrustedSweepEngine(url, policy, Options{}) }
				sweep := func(e *Engine) (string, error) {
					_, reason, err := e.trySweepTrustedAuthorPR(context.Background(), "widget", "acme", "widget", 7, policy)
					return reason, err
				}
				return api, attach, sweep, func() int { return fx.merges }
			},
		},
	}
}

// TestCIAwarenessHoldsEveryLane is tuna-os/escape-hatch#261 on each lane:
// required checks green, and the lane must not merge while a
// workflow_dispatch run of the e2e suite is in flight on the head, nor once
// it failed; a green re-run releases the merge. With the gate off the same
// in-flight run does not stop the lane (the pre-fix behaviour).
func TestCIAwarenessHoldsEveryLane(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, lc := range ciAwarenessLaneCases() {
		t.Run(lc.name, func(t *testing.T) {
			inner, attach, sweep, merges := lc.build(t)
			defer inner.Close()
			fake := &ciRunsFake{}
			api := fake.wrap(t, inner)
			e := attach(api.URL)
			enableCIAwareness(e, testCIAwarenessPolicy())

			pr := ciRun(1, 1, "ci", lc.head, "pull_request", "completed", "success", at, 5*time.Minute)
			fake.set(pr, ciRun(2, 9, e2eWorkflow, lc.head, "workflow_dispatch", "in_progress", "", at, 0))
			if reason, err := sweep(e); reason != "ci-in-flight:"+e2eWorkflow || err != nil {
				t.Fatalf("in flight: reason=%q err=%v, want ci-in-flight:%s", reason, err, e2eWorkflow)
			}
			if merges() != 0 {
				t.Fatalf("merged while %s was in flight", e2eWorkflow)
			}

			e.ciAwarenessCache = NewCIAwarenessCache()
			fake.set(pr, ciRun(2, 9, e2eWorkflow, lc.head, "workflow_dispatch", "completed", "failure", at, 5*time.Minute))
			if reason, err := sweep(e); reason != "ci-failed-run:"+e2eWorkflow+"=failure" || err != nil {
				t.Fatalf("failed: reason=%q err=%v", reason, err)
			}
			if merges() != 0 {
				t.Fatalf("merged over a failed %s run", e2eWorkflow)
			}

			e.ciAwarenessCache = NewCIAwarenessCache()
			fake.set(pr,
				ciRun(2, 9, e2eWorkflow, lc.head, "workflow_dispatch", "completed", "failure", at, 5*time.Minute),
				ciRun(3, 9, e2eWorkflow, lc.head, "workflow_dispatch", "completed", "success", at.Add(10*time.Minute), 5*time.Minute),
			)
			if reason, err := sweep(e); reason != "" || err != nil {
				t.Fatalf("green re-run: reason=%q err=%v, want a merge", reason, err)
			}
			if merges() != 1 {
				t.Fatalf("merges = %d after a green re-run, want 1", merges())
			}
		})
	}
}

// TestCIAwarenessOffKeepsTodaysBehaviour: the pre-fix behaviour, kept when an
// operator sets auto_merge.ci_awareness.enabled: false — the lane merges on
// green required checks while the e2e run is still in flight.
func TestCIAwarenessOffKeepsTodaysBehaviour(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, lc := range ciAwarenessLaneCases() {
		t.Run(lc.name, func(t *testing.T) {
			inner, attach, sweep, merges := lc.build(t)
			defer inner.Close()
			fake := &ciRunsFake{}
			api := fake.wrap(t, inner)
			e := attach(api.URL)
			p := testCIAwarenessPolicy()
			p.Enabled = false
			enableCIAwareness(e, p)
			fake.set(ciRun(2, 9, e2eWorkflow, lc.head, "workflow_dispatch", "in_progress", "", at, 0))
			if reason, err := sweep(e); reason != "" || err != nil || merges() != 1 {
				t.Fatalf("gate off: reason=%q err=%v merges=%d, want today's merge", reason, err, merges())
			}
		})
	}
}

// TestCIAwarenessHoldMarkersAtTheMergeStep: a maintainer's hold on the PR
// itself stops a lane at its merge step with every run green — a needs-e2e
// label on an App PR the self-authored lane would merge, and a DO NOT MERGE
// title on a trusted author's PR.
func TestCIAwarenessHoldMarkersAtTheMergeStep(t *testing.T) {
	t.Run("needs-e2e label on the self-authored lane", func(t *testing.T) {
		var merged []int
		inner := newSelfAuthoredAutoMergeAPI(t, []selfAuthoredPR{{
			number: 11, author: testHiveAppBotLogin, mergeableState: "clean", extraLabels: []string{"needs-e2e"},
			statusState: "success", checkStatus: "completed", checkConclusion: "success",
		}}, &merged)
		defer inner.Close()
		api := (&ciRunsFake{}).wrap(t, inner)
		e := newAutoMergeSweepClient(api.URL)
		enableCIAwareness(e, testCIAwarenessPolicy())
		_, reason, err := e.trySweepSelfAuthoredPR(context.Background(), "widget", "acme", "widget", 11, true)
		if reason != "merge-hold:label:needs-e2e" || err != nil || len(merged) != 0 {
			t.Fatalf("reason=%q err=%v merged=%v, want merge-hold:label:needs-e2e and no merge", reason, err, merged)
		}
	})
	t.Run("DO NOT MERGE title on the trusted-author lane", func(t *testing.T) {
		fx := &trustedSweepFixture{title: "feat: new installer [DO NOT MERGE]"}
		inner := newTrustedSweepAPI(t, fx)
		defer inner.Close()
		api := (&ciRunsFake{}).wrap(t, inner)
		policy := TrustedAuthorPolicy{Enabled: true, RequireRole: "merger"}
		e := newTrustedSweepEngine(api.URL, policy, Options{})
		enableCIAwareness(e, testCIAwarenessPolicy())
		_, reason, err := e.trySweepTrustedAuthorPR(context.Background(), "widget", "acme", "widget", 7, policy)
		if reason != "merge-hold:title:do not merge" || err != nil || fx.merges != 0 {
			t.Fatalf("reason=%q err=%v merges=%d, want merge-hold:title:do not merge and no merge", reason, err, fx.merges)
		}
	})
}

// TestCIAwarenessSerializedLaneAuthorize: the serialized lane's final
// authorize re-reads the head's runs for the exact head, after the path's own
// authorization.
func TestCIAwarenessSerializedLaneAuthorize(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	fake := &ciRunsFake{}
	inner := httptest.NewServer(http.NotFoundHandler())
	defer inner.Close()
	api := fake.wrap(t, inner)
	e := New(hgithub.NewClient("token", "acme", []string{"widget"}, nil, api.URL), Options{})
	enableCIAwareness(e, testCIAwarenessPolicy())
	pathCalls := 0
	authorize := e.ciAwarenessAuthorize("acme", "widget", func(_ context.Context, head string) error {
		pathCalls++
		if head != "sha7" {
			return errHeadMoved
		}
		return nil
	})
	if err := authorize(context.Background(), "sha8"); err != errHeadMoved {
		t.Fatalf("the path's own refusal must win: %v", err)
	}
	fake.set(ciRun(2, 9, e2eWorkflow, "sha7", "workflow_dispatch", "in_progress", "", at, 0))
	err := authorize(context.Background(), "sha7")
	if err == nil || !strings.Contains(err.Error(), "ci-in-flight:"+e2eWorkflow) {
		t.Fatalf("authorize with a run in flight = %v, want a ci-in-flight refusal", err)
	}
	e.ciAwarenessCache = NewCIAwarenessCache()
	fake.set(ciRun(2, 9, e2eWorkflow, "sha7", "workflow_dispatch", "completed", "success", at, time.Hour))
	if err := authorize(context.Background(), "sha7"); err != nil || pathCalls != 3 {
		t.Fatalf("authorize green = %v after %d path calls, want nil after 3", err, pathCalls)
	}
}

var errHeadMoved = &headMovedError{}

type headMovedError struct{}

func (*headMovedError) Error() string { return "head moved" }

// TestCIAwarenessRelayRefusesEveryAuthor: the merge-request relay used to
// pass the hive's own PRs straight through; with a run in flight on the head
// it refuses with a reason the merge classifier can parse.
func TestCIAwarenessRelayRefusesEveryAuthor(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	fx := validContributorFixture()
	fx.author = testHiveAppBotLogin
	inner := newContributorLaneAPI(t, &fx)
	defer inner.Close()
	fake := &ciRunsFake{}
	api := fake.wrap(t, inner)
	policy := defaultContributorLanePolicy()
	e := newContributorLaneEngine(api.URL, policy, clock0(), Options{})
	enableCIAwareness(e, testCIAwarenessPolicy())
	fake.set(ciRun(2, 9, e2eWorkflow, "sha7", "workflow_dispatch", "in_progress", "", at, 0))
	refusal, err := e.RelayMergeRefusal(context.Background(), "widget", 7, "sha7")
	if err != nil || !strings.HasPrefix(refusal, RelayMergeRefusalPrefix) || !strings.Contains(refusal, ": ci-in-flight:"+e2eWorkflow+" (auto_merge.ci_awareness") {
		t.Fatalf("refusal=%q err=%v, want a ci-in-flight relay refusal", refusal, err)
	}
	e.ciAwarenessCache = NewCIAwarenessCache()
	fake.set(ciRun(2, 9, e2eWorkflow, "sha7", "workflow_dispatch", "completed", "success", at, time.Hour))
	if refusal, err := e.RelayMergeRefusal(context.Background(), "widget", 7, "sha7"); refusal != "" || err != nil {
		t.Fatalf("green head: refusal=%q err=%v, want pass-through", refusal, err)
	}
}

// TestCIAwarenessContributorAdaptiveSoak is the soak half of
// escape-hatch#261: the repository's e2e workflow typically takes three
// hours, so a contributor head is not merged when the configured two-hour
// soak ends, and the merge comment says why it waited.
func TestCIAwarenessContributorAdaptiveSoak(t *testing.T) {
	fx := validContributorFixture()
	inner := newContributorLaneAPI(t, &fx)
	defer inner.Close()
	fake := &ciRunsFake{}
	api := fake.wrap(t, inner)
	policy := defaultContributorLanePolicy() // soak 2h
	clock := &contributorLaneClock{at: time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC)}
	e := newContributorLaneEngine(api.URL, policy, clock, Options{ContributorSoak: soakedTracker(clock)})
	enableCIAwareness(e, testCIAwarenessPolicy())
	var runs []map[string]any
	for i := 0; i < 5; i++ {
		started := clock.at.Add(-time.Duration(48+i*24) * time.Hour)
		runs = append(runs, ciRun(int64(10+i), 9, e2eWorkflow, "old"+strconv.Itoa(i), "workflow_dispatch", "completed", "success", started, time.Duration(170+i*2)*time.Minute))
	}
	runs = append(runs,
		ciRun(20, 9, e2eWorkflow, "sha7", "workflow_dispatch", "completed", "success", clock.at.Add(-4*time.Hour), 180*time.Minute),
		ciRun(21, 1, "ci", "sha7", "pull_request", "completed", "success", clock.at.Add(-4*time.Hour), 6*time.Minute),
	)
	fake.set(runs...)

	eval, reason, err := e.evaluateContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy, false)
	if err != nil || reason != contributorLaneReasonSoaking {
		t.Fatalf("reason=%q err=%v, want soaking past the configured 2h", reason, err)
	}
	if eval.soak != 190*time.Minute || eval.soakRemaining != 70*time.Minute {
		t.Fatalf("soak=%v remaining=%v, want 190m (3h p90 + 10m) with 70m left", eval.soak, eval.soakRemaining)
	}
	if got := e.contributorSoakWindow("acme", "widget", 7, "sha7"); got != 190*time.Minute {
		t.Fatalf("stage soak window = %v, want the adaptive 190m", got)
	}
	refusal, err := e.RelayMergeRefusal(context.Background(), "widget", 7, "sha7")
	if err != nil || !strings.Contains(refusal, "soak is 3h10m0s, waiting: windows-e2e-nightly typically takes 3h (p90 of 6 runs) + 10m margin") {
		t.Fatalf("relay refusal = %q err=%v, want the adaptive soak named", refusal, err)
	}

	clock.advance(70 * time.Minute)
	if _, reason, err := e.trySweepContributorLanePR(context.Background(), "widget", "acme", "widget", 7, policy); reason != "" || err != nil || fx.merges != 1 {
		t.Fatalf("after the adaptive soak: reason=%q err=%v merges=%d", reason, err, fx.merges)
	}
	want := "CI green for ≥190m (adaptive soak: windows-e2e-nightly typically takes 3h (p90 of 6 runs) + 10m margin; no workflow run on the head in flight or failed)"
	if !strings.Contains(fx.lastComment, want) {
		t.Fatalf("merge comment = %q, want it to contain %q", fx.lastComment, want)
	}
}

// TestCIAwarenessSelfSatisfyPass: lgtm + approved hands the merge to Tide,
// so the Prow self-satisfy pass applies the same gate before labelling.
func TestCIAwarenessSelfSatisfyPass(t *testing.T) {
	hgithub.ResetREST404NegativeCacheForTest()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	api := &selfSatisfyAPI{specs: map[int]selfSatisfyPRSpec{}, heads: map[int]string{}}
	api.specs[7] = selfSatisfyPRSpec{
		Number: 7, Labels: []string{"author/hive", selfSatisfyTestStage}, Mergeable: "clean",
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour), Author: "hive[bot]",
	}
	inner := api.server(t)
	defer inner.Close()
	fake := &ciRunsFake{}
	srv := fake.wrap(t, inner)
	client := hgithub.NewClient("token", "acme", []string{"widget"}, nil, srv.URL)
	client.SetAppBotLogin(testHiveAppBotLogin)
	transport := &selfSatisfyTransport{client: client, repos: []string{"acme/widget"}}
	engine := New(transport, Options{
		Now: func() time.Time { return now },
		SelfSatisfyPolicy: func() SelfSatisfyPolicy {
			return SelfSatisfyPolicy{Enabled: true, Soak: 15 * time.Minute, MaxPerPass: 3}
		},
	})
	enableCIAwareness(engine, testCIAwarenessPolicy())
	fake.set(ciRun(2, 9, e2eWorkflow, "head7", "workflow_dispatch", "in_progress", "", now, 0))
	result, err := engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil || result.Applied != 0 {
		t.Fatalf("in flight: applied=%d err=%v, want no labels", result.Applied, err)
	}
	engine.ciAwarenessCache = NewCIAwarenessCache()
	fake.set(ciRun(2, 9, e2eWorkflow, "head7", "workflow_dispatch", "completed", "success", now.Add(-time.Hour), 30*time.Minute))
	result, err = engine.SweepSelfSatisfyMergeGate(context.Background(), AutoMergeSweepOptions{})
	if err != nil || result.Applied != 1 {
		t.Fatalf("green: applied=%d err=%v, want the labels", result.Applied, err)
	}
}
