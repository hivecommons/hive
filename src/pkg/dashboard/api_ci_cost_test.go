package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// #22642: head-kind classification of a workflow run.
func TestClassifyCIHeadKind(t *testing.T) {
	tests := []struct {
		name string
		run  ciCostRun
		want string
	}{
		{"plain change", ciCostRun{Event: "pull_request", Base: "main", Message: "fix: thing", Attempt: 1}, ciHeadKindChange},
		{"update branch merge of base", ciCostRun{Event: "pull_request", Base: "main", Message: "Merge branch 'main' into feat", Attempt: 1}, ciHeadKindBaseSync},
		{"remote-tracking merge of base", ciCostRun{Event: "push", Base: "v6", Message: "Merge remote-tracking branch 'origin/v6' into x\n\nbody", Attempt: 1}, ciHeadKindBaseSync},
		{"hive merge-forward", ciCostRun{Event: "pull_request", Base: "main", Message: "Merge main into scanner/fix-1", Attempt: 1}, ciHeadKindBaseSync},
		{"merge of another branch is a change", ciCostRun{Event: "pull_request", Base: "main", Message: "Merge branch 'feature-b' into feat", Attempt: 1}, ciHeadKindChange},
		{"empty tree change", ciCostRun{Event: "pull_request", Base: "main", Message: "retrigger CI", TreeID: "t1", ParentTreeID: "t1", Attempt: 1}, ciHeadKindRetrigger},
		{"tree changed", ciCostRun{Event: "pull_request", Base: "main", Message: "x", TreeID: "t2", ParentTreeID: "t1", Attempt: 1}, ciHeadKindChange},
		{"rerun attempt", ciCostRun{Event: "pull_request", Base: "main", Message: "Merge branch 'main' into feat", Attempt: 2}, ciHeadKindRerun},
		{"merge group", ciCostRun{Event: "merge_group", Attempt: 3}, ciHeadKindMergeGroup},
		{"schedule", ciCostRun{Event: "schedule", Attempt: 1}, ciHeadKindSchedule},
		{"dispatch", ciCostRun{Event: "workflow_dispatch", Attempt: 1}, ciHeadKindOther},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyCIHeadKind(tc.run); got != tc.want {
				t.Fatalf("classifyCIHeadKind(%+v) = %q, want %q", tc.run, got, tc.want)
			}
		})
	}
}

func TestCICostRunFromGitHubBase(t *testing.T) {
	withPR := ciCostRunFromGitHub(&gh.WorkflowRun{
		Event:        gh.Ptr("pull_request"),
		RunAttempt:   gh.Ptr(1),
		HeadCommit:   &gh.HeadCommit{Message: gh.Ptr("Merge branch 'v6' into x"), TreeID: gh.Ptr("t")},
		PullRequests: []*gh.PullRequest{{Number: gh.Ptr(42), Base: &gh.PullRequestBranch{Ref: gh.Ptr("v6")}}},
		Repository:   &gh.Repository{DefaultBranch: gh.Ptr("main")},
	})
	if withPR.Base != "v6" || classifyCIHeadKind(withPR) != ciHeadKindBaseSync {
		t.Fatalf("PR run = %+v, want base v6 classified base_sync", withPR)
	}
	if len(withPR.PullRequestNumbers) != 1 || withPR.PullRequestNumbers[0] != 42 {
		t.Fatalf("PR run numbers = %v, want [42]", withPR.PullRequestNumbers)
	}
	noPR := ciCostRunFromGitHub(&gh.WorkflowRun{Repository: &gh.Repository{DefaultBranch: gh.Ptr("main")}})
	if noPR.Base != "main" || noPR.DefaultBranch != "main" {
		t.Fatalf("base without PR = %q, want default branch main", noPR.Base)
	}
	if len(noPR.PullRequestNumbers) != 0 {
		t.Fatalf("run without PRs carries numbers %v, want none", noPR.PullRequestNumbers)
	}
}

func TestBuildCICost(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return since.Add(time.Duration(m) * time.Minute) }
	runs := []ciCostRun{
		// Before the window: ignored.
		{WorkflowID: 1, Event: "pull_request", HeadBranch: "a", HeadSHA: "old", Base: "main", Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: since.Add(-time.Hour), StartedAt: since.Add(-time.Hour), UpdatedAt: since},
		// Cancelled by a newer push on the same branch.
		{WorkflowID: 1, Event: "pull_request", HeadBranch: "a", HeadSHA: "s1", Base: "main", Message: "x", Attempt: 1, Status: "completed", Conclusion: "cancelled", CreatedAt: at(0), StartedAt: at(0), UpdatedAt: at(4)},
		{WorkflowID: 1, Event: "pull_request", HeadBranch: "a", HeadSHA: "s2", Base: "main", Message: "Merge branch 'main' into a", Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: at(5), StartedAt: at(5), UpdatedAt: at(25)},
		// Cancelled by hand: no newer head.
		{WorkflowID: 1, Event: "pull_request", HeadBranch: "b", HeadSHA: "s3", Base: "main", Message: "y", Attempt: 1, Status: "completed", Conclusion: "cancelled", CreatedAt: at(10), StartedAt: at(10), UpdatedAt: at(16)},
		// Still running: counted, no minutes.
		{WorkflowID: 2, Event: "merge_group", HeadBranch: "gh-readonly-queue/main/pr-1", HeadSHA: "s4", Attempt: 1, Status: "in_progress", CreatedAt: at(30), StartedAt: at(30)},
	}
	got := buildCICost(runs, 2, "o/r", 24, since, ciCostOrigins{})
	if got.Runs != 4 || got.CompletedRuns != 3 {
		t.Fatalf("runs = %d completed = %d, want 4 and 3", got.Runs, got.CompletedRuns)
	}
	if got.WallMinutes != 30 {
		t.Fatalf("wall minutes = %v, want 30", got.WallMinutes)
	}
	if got.WallMinutesPerMergedPR == nil || *got.WallMinutesPerMergedPR != 15 {
		t.Fatalf("wall minutes per merged PR = %v, want 15", got.WallMinutesPerMergedPR)
	}
	if got.Cancelled != 2 || got.Superseded != 1 {
		t.Fatalf("cancelled = %d superseded = %d, want 2 and 1", got.Cancelled, got.Superseded)
	}
	if got.SupersededShare == nil || *got.SupersededShare != 1.0/3 {
		t.Fatalf("superseded share = %v, want 1/3", got.SupersededShare)
	}
	if k := got.ByHeadKind[ciHeadKindBaseSync]; k.Runs != 1 || k.WallMinutes != 20 {
		t.Fatalf("base_sync = %+v, want 1 run, 20 min", k)
	}
	if k := got.ByHeadKind[ciHeadKindChange]; k.Runs != 2 || k.WallMinutes != 10 {
		t.Fatalf("change = %+v, want 2 runs, 10 min", k)
	}
	if k := got.ByHeadKind[ciHeadKindMergeGroup]; k.Runs != 1 || k.WallMinutes != 0 {
		t.Fatalf("merge_group = %+v, want 1 run, 0 min", k)
	}
	if none := buildCICost(nil, 0, "o/r", 24, since, ciCostOrigins{}); none.WallMinutesPerMergedPR != nil || none.CancelledShare != nil {
		t.Fatalf("empty window = %+v, want no ratios", none)
	}
}

func TestHandleCICost(t *testing.T) {
	prevList := ciCostListRuns
	t.Cleanup(func() {
		ciCostListRuns = prevList
		ciCostCacheMu.Lock()
		ciCostCache = map[string]ciCostCacheEntry{}
		ciCostCacheMu.Unlock()
	})
	ciCostCacheMu.Lock()
	ciCostCache = map[string]ciCostCacheEntry{}
	ciCostCacheMu.Unlock()
	calls := 0
	ciCostListRuns = func(_ context.Context, _ *Server, owner, repo string, since time.Time) ([]ciCostRun, bool, error) {
		calls++
		if owner != "o" || repo != "r" {
			t.Fatalf("listed %s/%s, want o/r", owner, repo)
		}
		start := since.Add(time.Minute)
		return []ciCostRun{{WorkflowID: 1, Event: "pull_request", HeadBranch: "a", HeadSHA: "s", Base: "main", Attempt: 1,
			Status: "completed", Conclusion: "success", CreatedAt: start, StartedAt: start, UpdatedAt: start.Add(12 * time.Minute)}}, true, nil
	}
	prevAudit := prThroughputAuditPath
	prThroughputAuditPath = filepath.Join(t.TempDir(), "missing-audit.jsonl")
	t.Cleanup(func() { prThroughputAuditPath = prevAudit })
	audit := &AuditLog{}
	now := time.Now().UTC()
	audit.LogRecordAt(now.Add(-time.Hour).Format(time.RFC3339), "system", ghpkg.AuditActionPRMerged, "repo=o/r, number=7, path=sweep", "governor", "o/r", 7)
	audit.LogRecordAt(now.Add(-time.Hour).Format(time.RFC3339), "system", ghpkg.AuditActionPRMerged, "repo=o/other, number=8, path=sweep", "governor", "o/other", 8)
	s := &Server{audit: audit, deps: &Dependencies{Config: &config.Config{Project: config.ProjectConfig{Repos: []string{"o/r"}}}}}

	get := func(query string) (int, CICost) {
		req := httptest.NewRequest(http.MethodGet, "/api/ci-cost"+query, nil)
		rec := httptest.NewRecorder()
		s.handleCICost(rec, req)
		var body CICost
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("response is not JSON: %v; body=%q", err, rec.Body.String())
			}
		}
		return rec.Code, body
	}
	for _, q := range []string{"", "?repo=bare", "?repo=o/r&hours=0", "?repo=o/r&hours=x"} {
		if code, _ := get(q); code != http.StatusBadRequest {
			t.Fatalf("GET /api/ci-cost%s = %d, want 400", q, code)
		}
	}
	if code, _ := get("?repo=x/unmanaged"); code != http.StatusForbidden {
		t.Fatalf("unmanaged repo = %d, want 403", code)
	}
	code, body := get("?repo=o/r&hours=9999")
	if code != http.StatusOK {
		t.Fatalf("GET = %d, want 200", code)
	}
	if body.Hours != ciCostMaxHours || body.MergedPRs != 1 || body.Runs != 1 || !body.Truncated {
		t.Fatalf("body = %+v, want clamped hours, 1 merged PR, 1 run, truncated", body)
	}
	if body.WallMinutesPerMergedPR == nil || *body.WallMinutesPerMergedPR != 12 {
		t.Fatalf("wall minutes per merged PR = %v, want 12", body.WallMinutesPerMergedPR)
	}
	if _, again := get("?repo=o/r&hours=168"); again.Runs != 1 || calls != 1 {
		t.Fatalf("second read made %d listing calls, want 1 (cached)", calls)
	}
}

// #22642: the job sample is capped and spread evenly over the window.
func TestCICostJobSampleRunIDs(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var runs []ciCostRun
	// Listed newest first, as GitHub does.
	for i := 9; i >= 0; i-- {
		runs = append(runs, ciCostRun{RunID: int64(100 + i), Status: "completed", CreatedAt: since.Add(time.Duration(i) * time.Minute)})
	}
	runs = append(runs,
		ciCostRun{RunID: 1, Status: "completed", CreatedAt: since.Add(-time.Minute)}, // before the window
		ciCostRun{RunID: 2, Status: "in_progress", CreatedAt: since.Add(time.Hour)},  // not finished
		ciCostRun{RunID: 0, Status: "completed", CreatedAt: since.Add(time.Hour)},    // no id
	)
	got := ciCostJobSampleRunIDs(runs, since, 4)
	want := []int64{100, 102, 105, 107}
	if len(got) != len(want) {
		t.Fatalf("sample = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sample = %v, want %v", got, want)
		}
	}
	if all := ciCostJobSampleRunIDs(runs, since, 50); len(all) != 10 || all[0] != 100 || all[9] != 109 {
		t.Fatalf("uncapped sample = %v, want the 10 completed in-window runs oldest first", all)
	}
	if none := ciCostJobSampleRunIDs(runs, since, 0); none != nil {
		t.Fatalf("zero limit = %v, want nil", none)
	}
}

func TestBuildCICostJobSample(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	sample := map[int64][]ciCostJob{
		1: {
			{Status: "completed", Conclusion: "success", CreatedAt: at(0), StartedAt: at(10), CompletedAt: at(610)},
			{Status: "completed", Conclusion: "skipped", CreatedAt: at(0), StartedAt: at(0), CompletedAt: at(0)},
		},
		2: {
			{Status: "completed", Conclusion: "failure", CreatedAt: at(0), StartedAt: at(30), CompletedAt: at(330)},
			{Status: "completed", Conclusion: "success", CreatedAt: at(0), StartedAt: at(50), CompletedAt: at(350)},
			// Queued when read: no runner time, no wait.
			{Status: "queued", CreatedAt: at(0)},
		},
	}
	got := buildCICostJobSample(sample, 10, 4)
	if got == nil || got.SampledRuns != 2 || got.Jobs != 3 {
		t.Fatalf("sample = %+v, want 2 runs and 3 jobs", got)
	}
	if got.RunnerMinutes != 20 || got.RunnerMinutesPerRun == nil || *got.RunnerMinutesPerRun != 10 {
		t.Fatalf("runner minutes = %v per run = %v, want 20 and 10", got.RunnerMinutes, got.RunnerMinutesPerRun)
	}
	if got.EstimatedRunnerMinutes == nil || *got.EstimatedRunnerMinutes != 100 {
		t.Fatalf("estimated runner minutes = %v, want 100", got.EstimatedRunnerMinutes)
	}
	if got.EstimatedRunnerMinutesPerMergedPR == nil || *got.EstimatedRunnerMinutesPerMergedPR != 25 {
		t.Fatalf("estimated per merged PR = %v, want 25", got.EstimatedRunnerMinutesPerMergedPR)
	}
	if got.QueueWaitP50Seconds == nil || *got.QueueWaitP50Seconds != 30 {
		t.Fatalf("queue wait p50 = %v, want 30", got.QueueWaitP50Seconds)
	}
	if got.QueueWaitP90Seconds == nil || *got.QueueWaitP90Seconds != 46 {
		t.Fatalf("queue wait p90 = %v, want 46", got.QueueWaitP90Seconds)
	}
	if noMerge := buildCICostJobSample(sample, 10, 0); noMerge.EstimatedRunnerMinutesPerMergedPR != nil {
		t.Fatalf("no merges = %+v, want no per-merged-PR estimate", noMerge)
	}
	if empty := buildCICostJobSample(nil, 10, 4); empty != nil {
		t.Fatalf("empty sample = %+v, want nil", empty)
	}
}

func TestHandleCICostJobSample(t *testing.T) {
	prevRuns, prevJobs := ciCostListRuns, ciCostListJobs
	resetCache := func() {
		ciCostCacheMu.Lock()
		ciCostCache = map[string]ciCostCacheEntry{}
		ciCostCacheMu.Unlock()
	}
	t.Cleanup(func() {
		ciCostListRuns, ciCostListJobs = prevRuns, prevJobs
		resetCache()
	})
	resetCache()
	ciCostListRuns = func(_ context.Context, _ *Server, _, _ string, since time.Time) ([]ciCostRun, bool, error) {
		start := since.Add(time.Minute)
		var runs []ciCostRun
		for i := 0; i < ciCostJobSampleRuns+5; i++ {
			runs = append(runs, ciCostRun{RunID: int64(i + 1), WorkflowID: 1, Event: "pull_request", HeadBranch: "a", HeadSHA: "s", Base: "main", Attempt: 1,
				Status: "completed", Conclusion: "success", CreatedAt: start, StartedAt: start, UpdatedAt: start.Add(5 * time.Minute)})
		}
		return runs, false, nil
	}
	jobCalls := 0
	ciCostListJobs = func(_ context.Context, _ *Server, owner, repo string, runID int64) ([]ciCostJob, error) {
		jobCalls++
		if owner != "o" || repo != "r" {
			t.Fatalf("jobs listed for %s/%s, want o/r", owner, repo)
		}
		if runID == 1 {
			return nil, context.DeadlineExceeded
		}
		t0 := time.Now()
		return []ciCostJob{{Status: "completed", Conclusion: "success", CreatedAt: t0, StartedAt: t0.Add(20 * time.Second), CompletedAt: t0.Add(20*time.Second + 4*time.Minute)}}, nil
	}
	prevAudit := prThroughputAuditPath
	prThroughputAuditPath = filepath.Join(t.TempDir(), "missing-audit.jsonl")
	t.Cleanup(func() { prThroughputAuditPath = prevAudit })
	s := &Server{audit: &AuditLog{}, deps: &Dependencies{Config: &config.Config{Project: config.ProjectConfig{Repos: []string{"o/r"}}}}}

	get := func() CICost {
		req := httptest.NewRequest(http.MethodGet, "/api/ci-cost?repo=o/r", nil)
		rec := httptest.NewRecorder()
		s.handleCICost(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET = %d, want 200; body=%q", rec.Code, rec.Body.String())
		}
		var body CICost
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("response is not JSON: %v", err)
		}
		return body
	}
	body := get()
	if jobCalls != ciCostJobSampleRuns {
		t.Fatalf("job listings = %d, want the cap %d", jobCalls, ciCostJobSampleRuns)
	}
	js := body.JobSample
	// One sampled run's jobs could not be read: it is left out.
	if js == nil || js.SampledRuns != ciCostJobSampleRuns-1 || js.Jobs != ciCostJobSampleRuns-1 {
		t.Fatalf("job sample = %+v, want %d runs and jobs", js, ciCostJobSampleRuns-1)
	}
	if js.RunnerMinutesPerRun == nil || *js.RunnerMinutesPerRun != 4 {
		t.Fatalf("runner minutes per run = %v, want 4", js.RunnerMinutesPerRun)
	}
	if js.EstimatedRunnerMinutes == nil || *js.EstimatedRunnerMinutes != float64(4*body.CompletedRuns) {
		t.Fatalf("estimated runner minutes = %v, want %d", js.EstimatedRunnerMinutes, 4*body.CompletedRuns)
	}
	if js.EstimatedRunnerMinutesPerMergedPR != nil {
		t.Fatalf("no merges observed, want no per-merged-PR estimate, got %v", *js.EstimatedRunnerMinutesPerMergedPR)
	}
	if js.QueueWaitP50Seconds == nil || *js.QueueWaitP50Seconds != 20 {
		t.Fatalf("queue wait p50 = %v, want 20", js.QueueWaitP50Seconds)
	}
	if again := get(); again.JobSample == nil || jobCalls != ciCostJobSampleRuns {
		t.Fatalf("second read made %d job listings, want %d (cached)", jobCalls, ciCostJobSampleRuns)
	}
}

// TestCICostRunsPartialSampleNotCached: a job sample cut short by a
// cancelled request is not cached for the TTL; the next read refills it from
// the cached runs, and a complete refill is then cached.
func TestCICostRunsPartialSampleNotCached(t *testing.T) {
	prevRuns, prevJobs := ciCostListRuns, ciCostListJobs
	resetCache := func() {
		ciCostCacheMu.Lock()
		ciCostCache = map[string]ciCostCacheEntry{}
		ciCostCacheMu.Unlock()
	}
	t.Cleanup(func() {
		ciCostListRuns, ciCostListJobs = prevRuns, prevJobs
		resetCache()
	})
	resetCache()
	runCalls := 0
	ciCostListRuns = func(_ context.Context, _ *Server, _, _ string, since time.Time) ([]ciCostRun, bool, error) {
		runCalls++
		start := since.Add(time.Minute)
		var runs []ciCostRun
		for i := 0; i < 3; i++ {
			runs = append(runs, ciCostRun{RunID: int64(i + 1), Status: "completed", CreatedAt: start, StartedAt: start, UpdatedAt: start})
		}
		return runs, false, nil
	}
	jobCalls := 0
	ciCostListJobs = func(ctx context.Context, _ *Server, _, _ string, _ int64) ([]ciCostJob, error) {
		jobCalls++
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return []ciCostJob{{Status: "completed"}}, nil
	}
	s := &Server{}
	now := time.Now()

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	first, err := s.ciCostRuns(cancelled, "o/r", 24, now)
	if err != nil {
		t.Fatal(err)
	}
	if !first.jobsIncomplete || len(first.jobs) != 0 || jobCalls != 0 {
		t.Fatalf("cancelled read: incomplete=%v jobs=%d calls=%d, want true/0/0", first.jobsIncomplete, len(first.jobs), jobCalls)
	}
	ciCostCacheMu.Lock()
	stored := ciCostCache["o/r|24"]
	ciCostCacheMu.Unlock()
	if !stored.jobsIncomplete || stored.jobs != nil || len(stored.runs) != 3 {
		t.Fatalf("cached entry = %+v, want runs kept and jobs nil+incomplete", stored)
	}

	second, err := s.ciCostRuns(context.Background(), "o/r", 24, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if second.jobsIncomplete || len(second.jobs) != 3 || jobCalls != 3 || runCalls != 1 {
		t.Fatalf("refill: incomplete=%v jobs=%d jobCalls=%d runCalls=%d, want false/3/3/1", second.jobsIncomplete, len(second.jobs), jobCalls, runCalls)
	}
	if !second.fetchedAt.Equal(now) {
		t.Fatalf("refill moved fetchedAt to %v, want the original %v", second.fetchedAt, now)
	}

	third, err := s.ciCostRuns(context.Background(), "o/r", 24, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(third.jobs) != 3 || jobCalls != 3 || runCalls != 1 {
		t.Fatalf("cached read made jobCalls=%d runCalls=%d, want 3/1", jobCalls, runCalls)
	}
}

// #22735: open→merge and last-green→merge percentiles over the PRs merged
// in the window; last green is the latest finish of the newest run of each
// workflow on the final head before the merge, all of them passing.
func TestBuildCICostLatency(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := since.Add(24 * time.Hour)
	at := func(m int) time.Time { return since.Add(time.Duration(m) * time.Minute) }
	run := func(wf int64, head, conclusion string, created, updated int) ciCostRun {
		return ciCostRun{WorkflowID: wf, Event: "pull_request", HeadSHA: head, Status: "completed", Conclusion: conclusion, CreatedAt: at(created), UpdatedAt: at(updated)}
	}
	runs := []ciCostRun{
		// h1: wf1 failed, then a newer run passed; wf2 passed; wf3 skipped
		// last. A wf1 failure after the merge is ignored. Last green: m40.
		run(1, "h1", "failure", 0, 10),
		run(1, "h1", "success", 20, 30),
		run(2, "h1", "success", 0, 25),
		run(3, "h1", "skipped", 39, 40),
		run(1, "h1", "failure", 100, 200),
		// h2: its only run failed: no green.
		run(1, "h2", "failure", 70, 80),
		// h6: green at m300.
		run(1, "h6", "success", 260, 300),
		// Still running on h6: not a finish.
		{WorkflowID: 2, Event: "pull_request", HeadSHA: "h6", Status: "in_progress", CreatedAt: at(290)},
	}
	prs := []ciCostPR{
		{Number: 1, HeadSHA: "h1", CreatedAt: at(-120), MergedAt: at(60)},
		{Number: 2, HeadSHA: "h2", CreatedAt: at(60), MergedAt: at(120)},
		{Number: 3, HeadSHA: "h3", CreatedAt: at(-120), MergedAt: at(180)},
		{Number: 4, HeadSHA: "h4", CreatedAt: at(-300), MergedAt: at(-1)},
		{Number: 5, HeadSHA: "h5", CreatedAt: at(0), MergedAt: end},
		{Number: 6, HeadSHA: "h6", CreatedAt: at(250), MergedAt: at(310)},
	}
	got := buildCICostLatency(prs, runs, since, end)
	if got.MergedPRs != 4 || got.LastGreenPRs != 2 {
		t.Fatalf("merged = %d last green = %d, want 4 and 2", got.MergedPRs, got.LastGreenPRs)
	}
	near := func(name string, v *float64, want float64) {
		t.Helper()
		if v == nil || math.Abs(*v-want) > 1e-9 {
			t.Fatalf("%s = %v, want %v", name, v, want)
		}
	}
	// Open→merge hours: 3, 1, 5, 1.
	near("open→merge p50", got.OpenToMergeP50Hours, 2)
	near("open→merge p90", got.OpenToMergeP90Hours, 4.4)
	// Last green→merge minutes: 20 (h1), 10 (h6).
	near("last green→merge p50", got.LastGreenToMergeP50Minutes, 15)
	near("last green→merge p90", got.LastGreenToMergeP90Minutes, 19)

	none := buildCICostLatency(nil, runs, since, end)
	if none.MergedPRs != 0 || none.OpenToMergeP50Hours != nil || none.LastGreenToMergeP50Minutes != nil {
		t.Fatalf("no merges = %+v, want zero counts and no percentiles", none)
	}
	if none.ByStackedCohort != nil {
		t.Fatalf("no merges = cohort %+v, want no split", none.ByStackedCohort)
	}
}

// #22849: the latency report splits open-to-merge percentiles and CI
// runs per merged PR by stacked cohort. Cohort comes from the PR body
// marker; runs join by their associated PR numbers, once per cohort
// per run. Runs naming no merged-in-window PR count toward neither.
func TestBuildCICostLatencyStackedCohort(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := since.Add(24 * time.Hour)
	at := func(m int) time.Time { return since.Add(time.Duration(m) * time.Minute) }
	prs := []ciCostPR{
		{Number: 1, Body: "Stacked on #99", CreatedAt: at(-120), MergedAt: at(60)},  // 3h, stacked
		{Number: 2, Body: "Based on #98", CreatedAt: at(0), MergedAt: at(120)},      // 2h, stacked
		{Number: 3, CreatedAt: at(-300), MergedAt: at(60)},                          // 6h, other
		{Number: 4, Body: "Stacked on #99", CreatedAt: at(-120), MergedAt: at(-60)}, // before window
	}
	runs := []ciCostRun{
		{PullRequestNumbers: []int{1, 1}}, // stacked, counted once
		{PullRequestNumbers: []int{2}},    // stacked
		{PullRequestNumbers: []int{3, 1}}, // both cohorts
		{},                                // no PR: neither
		{PullRequestNumbers: []int{77}},   // not merged in window: neither
		{PullRequestNumbers: []int{4}},    // merged before window: neither
	}
	got := buildCICostLatency(prs, runs, since, end)
	if got.ByStackedCohort == nil {
		t.Fatal("merged PRs carry no stacked-cohort split")
	}
	near := func(name string, v *float64, want float64) {
		t.Helper()
		if v == nil || math.Abs(*v-want) > 1e-9 {
			t.Fatalf("%s = %v, want %v", name, v, want)
		}
	}
	stacked := got.ByStackedCohort[ciCohortStacked]
	if stacked.MergedPRs != 2 || stacked.Runs != 3 {
		t.Fatalf("stacked = %+v, want 2 merged and 3 runs", stacked)
	}
	near("stacked open-to-merge p50", stacked.OpenToMergeP50Hours, 2.5)
	near("stacked open-to-merge p90", stacked.OpenToMergeP90Hours, 2.9)
	near("stacked runs per merged PR", stacked.RunsPerMergedPR, 1.5)
	other := got.ByStackedCohort[ciCohortOther]
	if other.MergedPRs != 1 || other.Runs != 1 {
		t.Fatalf("other = %+v, want 1 merged and 1 run", other)
	}
	near("other open-to-merge p50", other.OpenToMergeP50Hours, 6)
	near("other runs per merged PR", other.RunsPerMergedPR, 1)

	onlyOther := buildCICostLatency(prs[2:3], runs, since, end)
	empty := onlyOther.ByStackedCohort[ciCohortStacked]
	if empty.MergedPRs != 0 || empty.OpenToMergeP50Hours != nil || empty.RunsPerMergedPR != nil {
		t.Fatalf("empty stacked cohort = %+v, want zero counts and no ratios", empty)
	}
}

// #22735: the default branch is red while any workflow's newest finished
// push run failed; a stale run finishing late does not flip it.
func TestBuildCICostMainHealth(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := since.Add(10 * time.Hour)
	at := func(m int) time.Time { return since.Add(time.Duration(m) * time.Minute) }
	push := func(wf int64, branch, conclusion string, created, updated int) ciCostRun {
		return ciCostRun{WorkflowID: wf, Event: "push", HeadBranch: branch, DefaultBranch: "main", Status: "completed", Conclusion: conclusion, CreatedAt: at(created), UpdatedAt: at(updated)}
	}
	prRun := func(created int) ciCostRun {
		return ciCostRun{WorkflowID: 1, Event: "pull_request", HeadBranch: "x", DefaultBranch: "main", Status: "completed", Conclusion: "success", CreatedAt: at(created), UpdatedAt: at(created + 5)}
	}
	runs := []ciCostRun{
		push(1, "main", "success", 0, 10),
		push(1, "main", "failure", 50, 60),     // red from m60
		push(2, "main", "failure", 70, 80),     // two workflows red
		push(1, "main", "success", 90, 100),    // wf1 green, wf2 still red
		push(1, "main", "failure", 40, 110),    // stale: older than the m90 run
		push(2, "main", "cancelled", 110, 115), // inconclusive: no change
		push(2, "main", "success", 120, 130),   // green at m130: 70 red minutes
		push(2, "main", "failure", 500, 560),   // red to the window end: 40 minutes
		push(1, "x", "failure", 290, 300),      // not the default branch
		prRun(20), prRun(65), prRun(130), prRun(570),
		{WorkflowID: 1, Event: "push", HeadBranch: "x", DefaultBranch: "main", Status: "completed", Conclusion: "success", CreatedAt: at(70), UpdatedAt: at(75)},
	}
	got := buildCICostMainHealth(runs, since, end)
	if got == nil || got.Branch != "main" || got.Runs != 8 {
		t.Fatalf("main health = %+v, want branch main with 8 runs", got)
	}
	if math.Abs(got.RedMinutes-110) > 1e-9 || math.Abs(got.RedShare-110.0/600) > 1e-9 {
		t.Fatalf("red = %v min share %v, want 110 min share 110/600", got.RedMinutes, got.RedShare)
	}
	// m65 and m570 fall in red; m130 is the instant main went green.
	if got.PRRunsDuringRed != 2 {
		t.Fatalf("PR runs during red = %d, want 2", got.PRRunsDuringRed)
	}
	if h := buildCICostMainHealth([]ciCostRun{prRun(65)}, since, end); h != nil {
		t.Fatalf("no push run on the default branch = %+v, want nil", h)
	}
}

// #22735: the merged-PR listing is cached with the runs; a failed listing
// omits latency and is retried on a later read, once ciCostPRRetryBackoff
// has passed since the last attempt: a per-read retry warned per dashboard
// poll and tripped unclassified_error_repeated (hivecommons/hive#27103).
func TestHandleCICostLatency(t *testing.T) {
	prevRuns, prevJobs, prevPRs, prevTree := ciCostListRuns, ciCostListJobs, ciCostListMergedPRs, ciCostParentTree
	resetCache := func() {
		ciCostCacheMu.Lock()
		ciCostCache = map[string]ciCostCacheEntry{}
		ciCostCacheMu.Unlock()
	}
	t.Cleanup(func() {
		ciCostListRuns, ciCostListJobs, ciCostListMergedPRs, ciCostParentTree = prevRuns, prevJobs, prevPRs, prevTree
		resetCache()
	})
	resetCache()
	var since time.Time
	runCalls := 0
	ciCostListRuns = func(_ context.Context, _ *Server, _, _ string, s time.Time) ([]ciCostRun, bool, error) {
		runCalls++
		since = s
		start := s.Add(time.Minute)
		return []ciCostRun{
			{RunID: 1, WorkflowID: 1, Event: "pull_request", HeadBranch: "a", HeadSHA: "h", Base: "main", DefaultBranch: "main", Attempt: 1,
				Status: "completed", Conclusion: "success", CreatedAt: start, StartedAt: start, UpdatedAt: start.Add(10 * time.Minute)},
			{RunID: 2, WorkflowID: 1, Event: "push", HeadBranch: "main", HeadSHA: "m", Base: "main", DefaultBranch: "main", Attempt: 1,
				Status: "completed", Conclusion: "failure", CreatedAt: start, StartedAt: start, UpdatedAt: start.Add(10 * time.Minute)},
		}, false, nil
	}
	ciCostListJobs = func(context.Context, *Server, string, string, int64) ([]ciCostJob, error) { return nil, nil }
	ciCostParentTree = func(context.Context, *Server, string, string, string) (string, error) { return "", nil }
	prCalls := 0
	ciCostListMergedPRs = func(_ context.Context, _ *Server, owner, repo string, s time.Time) ([]ciCostPR, bool, error) {
		prCalls++
		if owner != "o" || repo != "r" || !s.Equal(since) {
			t.Fatalf("listed PRs of %s/%s since %v, want o/r since %v", owner, repo, s, since)
		}
		if prCalls == 1 {
			return nil, false, context.DeadlineExceeded
		}
		return []ciCostPR{{Number: 7, HeadSHA: "h", CreatedAt: s.Add(-time.Hour), MergedAt: s.Add(41 * time.Minute)}}, true, nil
	}
	prevAudit := prThroughputAuditPath
	prThroughputAuditPath = filepath.Join(t.TempDir(), "missing-audit.jsonl")
	t.Cleanup(func() { prThroughputAuditPath = prevAudit })
	s := &Server{audit: &AuditLog{}, deps: &Dependencies{Config: &config.Config{Project: config.ProjectConfig{Repos: []string{"o/r"}}}}}
	get := func() CICost {
		req := httptest.NewRequest(http.MethodGet, "/api/ci-cost?repo=o/r", nil)
		rec := httptest.NewRecorder()
		s.handleCICost(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET = %d, want 200; body=%q", rec.Code, rec.Body.String())
		}
		var body CICost
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("response is not JSON: %v", err)
		}
		return body
	}
	if first := get(); first.Latency != nil || first.MainHealth == nil || first.MainHealth.Branch != "main" {
		t.Fatalf("failed PR listing: latency = %+v main health = %+v, want no latency and main health", first.Latency, first.MainHealth)
	}
	// Inside the backoff window the failed listing is not re-attempted.
	if immediate := get(); immediate.Latency != nil || prCalls != 1 {
		t.Fatalf("read inside the backoff: latency = %+v listings = %d, want no latency and no retry", immediate.Latency, prCalls)
	}
	// Age the last attempt past the backoff; the next read retries.
	ciCostCacheMu.Lock()
	entry, ok := ciCostCache["o/r|"+strconv.Itoa(ciCostDefaultHours)]
	if !ok {
		ciCostCacheMu.Unlock()
		t.Fatalf("no cache entry after a failed PR listing")
	}
	entry.prsAttemptedAt = time.Now().UTC().Add(-ciCostPRRetryBackoff - time.Minute)
	ciCostCache["o/r|"+strconv.Itoa(ciCostDefaultHours)] = entry
	ciCostCacheMu.Unlock()
	body := get()
	if runCalls != 1 || prCalls != 2 {
		t.Fatalf("listings: runs %d PRs %d, want 1 and 2 (PRs retried)", runCalls, prCalls)
	}
	l := body.Latency
	if l == nil || l.MergedPRs != 1 || l.LastGreenPRs != 1 || !l.Truncated {
		t.Fatalf("latency = %+v, want 1 merged PR with last green, truncated", l)
	}
	if l.LastGreenToMergeP50Minutes == nil || math.Abs(*l.LastGreenToMergeP50Minutes-30) > 1e-6 {
		t.Fatalf("last green→merge p50 = %v, want 30", l.LastGreenToMergeP50Minutes)
	}
	if body.MainHealth == nil || body.MainHealth.RedMinutes <= 0 {
		t.Fatalf("main health = %+v, want red time from the failed push", body.MainHealth)
	}
	if again := get(); again.Latency == nil || prCalls != 2 {
		t.Fatalf("read after a successful retry made %d PR listings, want 2 (cached)", prCalls)
	}
}

// #22733: origin classification of a workflow run.
func TestClassifyCIOrigin(t *testing.T) {
	origins := ciCostOrigins{
		AppLogin:   "hivecommons-hive[bot]",
		RelayKnown: func(login string) bool { return strings.EqualFold(login, "relayer") },
	}
	tests := []struct {
		name string
		run  ciCostRun
		want string
	}{
		{"hive app", ciCostRun{Actor: "hivecommons-hive[bot]", ActorType: "Bot"}, ciOriginHiveApp},
		{"hive app without suffix or case", ciCostRun{Actor: "HiveCommons-Hive"}, ciOriginHiveApp},
		{"other app bot", ciCostRun{Actor: "dependabot[bot]", ActorType: "Bot"}, ciOriginBot},
		{"bot type without suffix", ciCostRun{Actor: "renovate", ActorType: "Bot"}, ciOriginBot},
		{"relay contributor", ciCostRun{Actor: "Relayer", ActorType: "User"}, ciOriginRelay},
		{"person", ciCostRun{Actor: "alice", ActorType: "User"}, ciOriginPerson},
		{"no actor", ciCostRun{}, ciOriginUnknown},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyCIOrigin(tc.run, origins); got != tc.want {
				t.Fatalf("classifyCIOrigin(%+v) = %q, want %q", tc.run, got, tc.want)
			}
		})
	}
	if got := classifyCIOrigin(ciCostRun{Actor: "hivecommons-hive[bot]", ActorType: "Bot"}, ciCostOrigins{}); got != ciOriginBot {
		t.Fatalf("App bot with no App login configured = %q, want bot", got)
	}
}

func TestCICostRunFromGitHubActor(t *testing.T) {
	triggered := ciCostRunFromGitHub(&gh.WorkflowRun{
		Actor:           &gh.User{Login: gh.Ptr("alice"), Type: gh.Ptr("User")},
		TriggeringActor: &gh.User{Login: gh.Ptr("hivecommons-hive[bot]"), Type: gh.Ptr("Bot")},
	})
	if triggered.Actor != "hivecommons-hive[bot]" || triggered.ActorType != "Bot" {
		t.Fatalf("actor = %q/%q, want the triggering actor", triggered.Actor, triggered.ActorType)
	}
	fallback := ciCostRunFromGitHub(&gh.WorkflowRun{Actor: &gh.User{Login: gh.Ptr("alice"), Type: gh.Ptr("User")}})
	if fallback.Actor != "alice" || fallback.ActorType != "User" {
		t.Fatalf("actor = %q/%q, want the run actor when no triggering actor", fallback.Actor, fallback.ActorType)
	}
}

func TestBuildCICostByOrigin(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return since.Add(time.Duration(m) * time.Minute) }
	run := func(actor, typ string, start, mins int) ciCostRun {
		return ciCostRun{Event: "push", Attempt: 1, Actor: actor, ActorType: typ, Status: "completed", Conclusion: "success",
			CreatedAt: at(start), StartedAt: at(start), UpdatedAt: at(start + mins)}
	}
	runs := []ciCostRun{
		run("hivecommons-hive[bot]", "Bot", 0, 10),
		run("hivecommons-hive[bot]", "Bot", 1, 5),
		run("relayer", "User", 2, 7),
		run("alice", "User", 3, 3),
		run("dependabot[bot]", "Bot", 4, 2),
	}
	lookups := 0
	origins := ciCostOrigins{AppLogin: "hivecommons-hive[bot]", RelayKnown: func(login string) bool {
		lookups++
		return login == "relayer"
	}}
	got := buildCICost(append(runs, run("relayer", "User", 5, 1)), 0, "o/r", 24, since, origins)
	want := map[string]CICostKind{
		ciOriginHiveApp: {Runs: 2, WallMinutes: 15},
		ciOriginRelay:   {Runs: 2, WallMinutes: 8},
		ciOriginPerson:  {Runs: 1, WallMinutes: 3},
		ciOriginBot:     {Runs: 1, WallMinutes: 2},
	}
	if len(got.ByOrigin) != len(want) {
		t.Fatalf("by origin = %+v, want %+v", got.ByOrigin, want)
	}
	for k, w := range want {
		if got.ByOrigin[k] != w {
			t.Fatalf("by origin[%s] = %+v, want %+v", k, got.ByOrigin[k], w)
		}
	}
	if lookups != 2 {
		t.Fatalf("registry lookups = %d, want 2 (once per login)", lookups)
	}
}

// #22733: the parent-tree read is capped, deduplicated by head and only
// covers heads that would otherwise count as a change.
func TestCICostTreeReadSHAs(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var runs []ciCostRun
	for i := 9; i >= 0; i-- {
		sha := "h" + strconv.Itoa(i)
		r := ciCostRun{Event: "pull_request", Base: "main", Message: "x", Attempt: 1, HeadSHA: sha, TreeID: "t" + strconv.Itoa(i), CreatedAt: since.Add(time.Duration(i) * time.Minute)}
		runs = append(runs, r)
		// A second workflow on the same head is not a second read.
		r.CreatedAt = r.CreatedAt.Add(time.Second)
		runs = append(runs, r)
	}
	runs = append(runs,
		ciCostRun{Event: "pull_request", Base: "main", Message: "x", Attempt: 1, HeadSHA: "old", TreeID: "t", CreatedAt: since.Add(-time.Minute)},
		ciCostRun{Event: "pull_request", Base: "main", Message: "Merge branch 'main' into a", Attempt: 1, HeadSHA: "sync", TreeID: "t", CreatedAt: since},
		ciCostRun{Event: "pull_request", Base: "main", Message: "x", Attempt: 2, HeadSHA: "rerun", TreeID: "t", CreatedAt: since},
		ciCostRun{Event: "merge_group", Attempt: 1, HeadSHA: "mg", TreeID: "t", CreatedAt: since},
		ciCostRun{Event: "push", Base: "main", Message: "x", Attempt: 1, HeadSHA: "notree", CreatedAt: since},
	)
	got, heads := ciCostTreeReadSHAs(runs, since, 4)
	want := []string{"h0", "h2", "h5", "h7"}
	if heads != 10 || len(got) != len(want) {
		t.Fatalf("shas = %v heads = %d, want %v and 10", got, heads, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("shas = %v, want %v", got, want)
		}
	}
	if none, n := ciCostTreeReadSHAs(runs, since, 0); none != nil || n != 10 {
		t.Fatalf("zero limit = %v/%d, want nil/10", none, n)
	}
}

func TestCICostWithParentTrees(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	mk := func(sha, tree string) ciCostRun {
		return ciCostRun{Event: "pull_request", Base: "main", Message: "x", Attempt: 1, HeadSHA: sha, TreeID: tree,
			Status: "completed", Conclusion: "success", CreatedAt: since, StartedAt: since, UpdatedAt: since.Add(time.Minute)}
	}
	runs := []ciCostRun{mk("empty", "t1"), mk("empty", "t1"), mk("changed", "t2"), mk("root", "t3"), mk("unread", "t4")}
	parents := map[string]string{"empty": "t1", "changed": "t1", "root": ""}
	got, check := ciCostWithParentTrees(runs, parents, since)
	if runs[0].ParentTreeID != "" {
		t.Fatal("ciCostWithParentTrees mutated its input (the cached runs)")
	}
	if check == nil || *check != (CICostRetriggerCheck{Heads: 4, Checked: 3, Empty: 1}) {
		t.Fatalf("check = %+v, want 4 heads, 3 checked, 1 empty", check)
	}
	out := buildCICost(got, 0, "o/r", 24, since, ciCostOrigins{})
	if k := out.ByHeadKind[ciHeadKindRetrigger]; k.Runs != 2 || k.WallMinutes != 2 {
		t.Fatalf("retrigger = %+v, want 2 runs, 2 min", k)
	}
	if k := out.ByHeadKind[ciHeadKindChange]; k.Runs != 3 {
		t.Fatalf("change = %+v, want 3 runs (changed, root commit, unread)", k)
	}
	if _, none := ciCostWithParentTrees(nil, nil, since); none != nil {
		t.Fatalf("no candidates = %+v, want nil", none)
	}
}

func TestHandleCICostOriginAndRetrigger(t *testing.T) {
	prevRuns, prevJobs, prevTree, prevRelay, prevPRs := ciCostListRuns, ciCostListJobs, ciCostParentTree, ciCostRelayKnown, ciCostListMergedPRs
	resetCache := func() {
		ciCostCacheMu.Lock()
		ciCostCache = map[string]ciCostCacheEntry{}
		ciCostCacheMu.Unlock()
	}
	t.Cleanup(func() {
		ciCostListRuns, ciCostListJobs, ciCostParentTree, ciCostRelayKnown, ciCostListMergedPRs = prevRuns, prevJobs, prevTree, prevRelay, prevPRs
		resetCache()
	})
	resetCache()
	ciCostListRuns = func(_ context.Context, _ *Server, _, _ string, since time.Time) ([]ciCostRun, bool, error) {
		start := since.Add(time.Minute)
		var runs []ciCostRun
		for i := 0; i < ciCostTreeReadHeads+5; i++ {
			at := start.Add(time.Duration(i) * time.Minute)
			runs = append(runs, ciCostRun{WorkflowID: 1, Event: "pull_request", HeadBranch: "a", HeadSHA: "h" + strconv.Itoa(i), TreeID: "same", Base: "main", Message: "x", Attempt: 1,
				Actor: "relayer", ActorType: "User", Status: "completed", Conclusion: "success", CreatedAt: at, StartedAt: at, UpdatedAt: at.Add(time.Minute)})
		}
		return runs, false, nil
	}
	ciCostListJobs = func(context.Context, *Server, string, string, int64) ([]ciCostJob, error) { return nil, nil }
	treeCalls := 0
	ciCostParentTree = func(_ context.Context, _ *Server, owner, repo, sha string) (string, error) {
		treeCalls++
		if owner != "o" || repo != "r" {
			t.Fatalf("tree read for %s/%s, want o/r", owner, repo)
		}
		if sha == "h0" {
			return "", errors.New("not found")
		}
		return "same", nil
	}
	ciCostRelayKnown = func(login string) bool { return login == "relayer" }
	ciCostListMergedPRs = func(context.Context, *Server, string, string, time.Time) ([]ciCostPR, bool, error) {
		return nil, false, nil
	}
	prevAudit := prThroughputAuditPath
	prThroughputAuditPath = filepath.Join(t.TempDir(), "missing-audit.jsonl")
	t.Cleanup(func() { prThroughputAuditPath = prevAudit })
	s := &Server{audit: &AuditLog{}, deps: &Dependencies{Config: &config.Config{Project: config.ProjectConfig{Repos: []string{"o/r"}}}}}

	get := func() CICost {
		req := httptest.NewRequest(http.MethodGet, "/api/ci-cost?repo=o/r", nil)
		rec := httptest.NewRecorder()
		s.handleCICost(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET = %d, want 200; body=%q", rec.Code, rec.Body.String())
		}
		var body CICost
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("response is not JSON: %v", err)
		}
		return body
	}
	body := get()
	if treeCalls != ciCostTreeReadHeads {
		t.Fatalf("tree reads = %d, want the cap %d", treeCalls, ciCostTreeReadHeads)
	}
	// One read head failed: it stays a change with the unread ones.
	wantEmpty := ciCostTreeReadHeads - 1
	if c := body.RetriggerCheck; c == nil || c.Heads != ciCostTreeReadHeads+5 || c.Checked != wantEmpty || c.Empty != wantEmpty {
		t.Fatalf("retrigger check = %+v, want %d heads, %d checked and empty", c, ciCostTreeReadHeads+5, wantEmpty)
	}
	if k := body.ByHeadKind[ciHeadKindRetrigger]; k.Runs != wantEmpty {
		t.Fatalf("retrigger = %+v, want %d runs", k, wantEmpty)
	}
	if o := body.ByOrigin[ciOriginRelay]; o.Runs != body.Runs {
		t.Fatalf("by origin = %+v, want all %d runs relay_contributor", body.ByOrigin, body.Runs)
	}
	if again := get(); again.RetriggerCheck == nil || treeCalls != ciCostTreeReadHeads {
		t.Fatalf("second read made %d tree reads, want %d (cached)", treeCalls, ciCostTreeReadHeads)
	}
}
