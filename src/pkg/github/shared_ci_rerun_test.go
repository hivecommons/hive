package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

type sharedCIRerunIssue struct {
	Number      int
	Title       string
	StateReason string
	ClosedAt    time.Time
	IsPR        bool
	// Open serves the issue from the open listing (CreatedAt, Body) instead
	// of the closed one.
	Open      bool
	CreatedAt time.Time
	Body      string
	// Author is the issue's author; empty means the hive's App, hive[bot].
	Author string
}

func (is sharedCIRerunIssue) author() string {
	if is.Author != "" {
		return is.Author
	}
	return "hive[bot]"
}

type sharedCIRerunRun struct {
	ID         int64
	WorkflowID int64
	RunNumber  int
	Attempt    int
	Status     string
	Conclusion string
}

type sharedCIRerunPR struct {
	Number   int
	SHA      string
	Base     string
	Author   string
	Labels   []string
	Comments []string
	Runs     []sharedCIRerunRun
}

type sharedCIRerunFake struct {
	mu           sync.Mutex
	issues       []sharedCIRerunIssue
	prs          map[int]*sharedCIRerunPR
	reruns       []int64
	fullReruns   []int64
	posted       map[int][]string
	commentLists map[int]int
	forbidRerun  bool
	forbidAfter  int
	openLists    int
	// closingPRs maps a closed incident to the merged PR that closed it
	// (served over /graphql); prFiles maps a PR number to its changed files.
	closingPRs map[int]int
	prFiles    map[int][]string
	// baseHead is the base branch tip; behindBy maps a head SHA to how many
	// base commits it lacks; updates and expectHeads record update-branch
	// calls (PR number and pinned expected head).
	baseHead    string
	behindBy    map[string]int
	updates     []int
	expectHeads []string
	// failPath makes matching requests fail until the next sweep.
	failPath string
	// jobs are the jobs a run's attempt lists, by run ID (none: no jobs), and
	// annotations the annotation messages of a job, by job ID.
	jobs        map[int64][]map[string]any
	annotations map[int64][]string
}

func newSharedCIRerunFake(t *testing.T, issues []sharedCIRerunIssue, prs []*sharedCIRerunPR) (*httptest.Server, *sharedCIRerunFake) {
	t.Helper()
	f := &sharedCIRerunFake{issues: issues, prs: map[int]*sharedCIRerunPR{}, posted: map[int][]string{}, commentLists: map[int]int{}}
	for _, pr := range prs {
		f.prs[pr.Number] = pr
	}
	commentsRE := regexp.MustCompile(`^/repos/org/repo/issues/(\d+)/comments$`)
	rerunRE := regexp.MustCompile(`^/repos/org/repo/actions/runs/(\d+)/rerun-failed-jobs$`)
	fullRerunRE := regexp.MustCompile(`^/repos/org/repo/actions/runs/(\d+)/rerun$`)
	jobsAttemptRE := regexp.MustCompile(`^/repos/org/repo/actions/runs/(\d+)/attempts/(\d+)/jobs$`)
	annotationsRE := regexp.MustCompile(`^/repos/org/repo/check-runs/(\d+)/annotations$`)
	prFilesRE := regexp.MustCompile(`^/repos/org/repo/pulls/(\d+)/files$`)
	prGetRE := regexp.MustCompile(`^/repos/org/repo/pulls/(\d+)$`)
	updateBranchRE := regexp.MustCompile(`^/repos/org/repo/pulls/(\d+)/update-branch$`)
	updated := "2026-10-15T00:00:00Z"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failPath != "" && strings.HasPrefix(r.URL.Path, f.failPath) {
			http.Error(w, `{"message":"temporarily unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		switch {
		case r.URL.Path == "/repos/org/repo/issues" && r.Method == http.MethodGet:
			if r.URL.Query().Get("state") == "open" {
				f.openLists++
				out := []map[string]any{}
				for _, is := range f.issues {
					if is.Open {
						out = append(out, map[string]any{"number": is.Number, "title": is.Title, "state": "open", "created_at": is.CreatedAt.Format(time.RFC3339), "body": is.Body, "user": map[string]any{"login": is.author()}})
					}
				}
				_ = json.NewEncoder(w).Encode(out)
				return
			}
			if r.URL.Query().Get("state") != "closed" || r.URL.Query().Get("since") == "" {
				t.Errorf("issue list query = %q, want state=closed with since", r.URL.RawQuery)
			}
			out := []map[string]any{}
			for _, is := range f.issues {
				if is.Open {
					continue
				}
				item := map[string]any{"number": is.Number, "title": is.Title, "state": "closed", "closed_at": is.ClosedAt.Format(time.RFC3339), "body": is.Body, "user": map[string]any{"login": is.author()}}
				if is.StateReason != "" {
					item["state_reason"] = is.StateReason
				}
				if is.IsPR {
					item["pull_request"] = map[string]any{"url": "x"}
				}
				out = append(out, item)
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.URL.Path == "/repos/org/repo/pulls" && r.Method == http.MethodGet:
			out := []map[string]any{}
			for n := 1; n <= 100; n++ {
				pr, ok := f.prs[n]
				if !ok {
					continue
				}
				labels := []map[string]any{}
				for _, l := range pr.Labels {
					labels = append(labels, map[string]any{"name": l})
				}
				base := pr.Base
				if base == "" {
					base = "main"
				}
				author := pr.Author
				if author == "" {
					author = "contributor"
				}
				out = append(out, map[string]any{"number": pr.Number, "state": "open", "updated_at": updated, "labels": labels, "head": map[string]any{"sha": pr.SHA}, "base": map[string]any{"ref": base}, "user": map[string]any{"login": author}})
			}
			_ = json.NewEncoder(w).Encode(out)
		case commentsRE.MatchString(r.URL.Path):
			n, _ := strconv.Atoi(commentsRE.FindStringSubmatch(r.URL.Path)[1])
			pr := f.prs[n]
			if pr == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.Method == http.MethodPost {
				var body struct {
					Body string `json:"body"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				pr.Comments = append(pr.Comments, body.Body)
				f.posted[n] = append(f.posted[n], body.Body)
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "body": body.Body})
				return
			}
			f.commentLists[n]++
			out := []map[string]any{}
			for _, body := range pr.Comments {
				out = append(out, map[string]any{"body": body})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.URL.Path == "/repos/org/repo/actions/runs" && r.Method == http.MethodGet:
			sha := r.URL.Query().Get("head_sha")
			runs := []map[string]any{}
			for _, pr := range f.prs {
				if pr.SHA != sha {
					continue
				}
				for _, run := range pr.Runs {
					runs = append(runs, map[string]any{
						"id": run.ID, "workflow_id": run.WorkflowID, "run_number": run.RunNumber, "run_attempt": run.Attempt,
						"status": run.Status, "conclusion": run.Conclusion, "head_sha": sha, "name": "CI",
						"html_url": "https://github.com/org/repo/actions/runs/" + strconv.FormatInt(run.ID, 10),
					})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "workflow_runs": runs})
		case jobsAttemptRE.MatchString(r.URL.Path) && r.Method == http.MethodGet:
			// No job logs to read: runRedOnGitTransport answers false.
			id, _ := strconv.ParseInt(jobsAttemptRE.FindStringSubmatch(r.URL.Path)[1], 10, 64)
			jobs := f.jobs[id]
			if jobs == nil {
				jobs = []map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(jobs), "jobs": jobs})
		case annotationsRE.MatchString(r.URL.Path) && r.Method == http.MethodGet:
			id, _ := strconv.ParseInt(annotationsRE.FindStringSubmatch(r.URL.Path)[1], 10, 64)
			out := []map[string]any{}
			for _, msg := range f.annotations[id] {
				out = append(out, map[string]any{"message": msg, "annotation_level": "failure"})
			}
			_ = json.NewEncoder(w).Encode(out)
		case rerunRE.MatchString(r.URL.Path) && r.Method == http.MethodPost:
			id, _ := strconv.ParseInt(rerunRE.FindStringSubmatch(r.URL.Path)[1], 10, 64)
			f.reruns = append(f.reruns, id)
			if f.forbidRerun || (f.forbidAfter > 0 && len(f.reruns) > f.forbidAfter) {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "Resource not accessible by integration"})
				return
			}
			w.WriteHeader(http.StatusCreated)
		case fullRerunRE.MatchString(r.URL.Path) && r.Method == http.MethodPost:
			id, _ := strconv.ParseInt(fullRerunRE.FindStringSubmatch(r.URL.Path)[1], 10, 64)
			f.fullReruns = append(f.fullReruns, id)
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/graphql" && r.Method == http.MethodPost:
			var payload struct {
				Variables struct {
					Issue int `json:"issue"`
				} `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			nodes := []map[string]any{}
			if n, ok := f.closingPRs[payload.Variables.Issue]; ok {
				nodes = append(nodes, map[string]any{
					"number": n, "url": "https://github.com/org/repo/pull/" + strconv.Itoa(n),
					"merged": true, "mergedAt": updated,
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"issue": map[string]any{
				"closedByPullRequestsReferences": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes},
			}}}})
		case prFilesRE.MatchString(r.URL.Path) && r.Method == http.MethodGet:
			n, _ := strconv.Atoi(prFilesRE.FindStringSubmatch(r.URL.Path)[1])
			out := []map[string]any{}
			for _, file := range f.prFiles[n] {
				out = append(out, map[string]any{"filename": file})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.URL.Path == "/repos/org/repo/git/ref/heads/main" && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]any{"sha": f.baseHead}})
		case strings.HasPrefix(r.URL.Path, "/repos/org/repo/compare/") && r.Method == http.MethodGet:
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/repos/org/repo/compare/"), "...")
			behind := 0
			if len(parts) == 2 {
				behind = f.behindBy[parts[1]]
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"behind_by": behind, "ahead_by": 2, "base_commit": map[string]any{"sha": f.baseHead}})
		case updateBranchRE.MatchString(r.URL.Path) && r.Method == http.MethodPut:
			n, _ := strconv.Atoi(updateBranchRE.FindStringSubmatch(r.URL.Path)[1])
			var body struct {
				ExpectedHeadSHA string `json:"expected_head_sha"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.updates = append(f.updates, n)
			f.expectHeads = append(f.expectHeads, body.ExpectedHeadSHA)
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Updating pull request branch."})
		case prGetRE.MatchString(r.URL.Path) && r.Method == http.MethodGet:
			n, _ := strconv.Atoi(prGetRE.FindStringSubmatch(r.URL.Path)[1])
			sha := ""
			if pr := f.prs[n]; pr != nil {
				sha = pr.SHA
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "head": map[string]any{"sha": sha}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, f
}

// snap returns copies of the observations under the lock.
func (f *sharedCIRerunFake) snap() (reruns []int64, posted map[int][]string, lists map[int]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reruns = append([]int64(nil), f.reruns...)
	posted = map[int][]string{}
	for k, v := range f.posted {
		posted[k] = append([]string(nil), v...)
	}
	lists = map[int]int{}
	for k, v := range f.commentLists {
		lists[k] = v
	}
	return reruns, posted, lists
}

func sharedCIRerunNow() time.Time { return time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC) }

func failedRun(id, workflow int64) sharedCIRerunRun {
	return sharedCIRerunRun{ID: id, WorkflowID: workflow, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "failure"}
}

func TestSweepSharedCIReruns_RerunsStampedPRsOncePerIncident(t *testing.T) {
	now := sharedCIRerunNow()
	issues := []sharedCIRerunIssue{
		{Number: 500, Title: "[shared-ci] test (rest 1/5) failing across org/repo", ClosedAt: now.Add(-time.Hour)},
		{Number: 501, Title: "unrelated bug", ClosedAt: now.Add(-time.Hour)},
	}
	prs := []*sharedCIRerunPR{
		{Number: 1, SHA: "aaaaaaaaaa", Comments: []string{"deferring\n<!-- hive-shared-ci-500 -->"}, Runs: []sharedCIRerunRun{failedRun(11, 1), {ID: 12, WorkflowID: 2, RunNumber: 1, Attempt: 1, Status: "completed", Conclusion: "success"}}},
		{Number: 2, SHA: "bbbbbbbbbb", Comments: []string{"no marker here"}, Runs: []sharedCIRerunRun{failedRun(21, 1)}},
		{Number: 3, SHA: "cccccccccc", Comments: []string{"<!-- hive-shared-ci-500 -->", "<!-- hive-shared-ci-rerun-500 -->"}, Runs: []sharedCIRerunRun{failedRun(31, 1)}},
		{Number: 4, SHA: "dddddddddd", Comments: []string{"<!-- hive-shared-ci-501 -->"}, Runs: []sharedCIRerunRun{failedRun(41, 1)}},
		{Number: 5, SHA: "eeeeeeeeee", Labels: []string{"hold"}, Comments: []string{"<!-- hive-shared-ci-500 -->"}, Runs: []sharedCIRerunRun{failedRun(51, 1)}},
	}
	srv, fake := newSharedCIRerunFake(t, issues, prs)
	c := newTestClient(t, srv, "org", []string{"org/repo"})

	var audited []SharedCIRerunEvent
	opts := SharedCIRerunOptions{Now: sharedCIRerunNow, Audit: func(e SharedCIRerunEvent) { audited = append(audited, e) }}
	res, err := c.SweepSharedCIReruns(context.Background(), opts)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	reruns, posted, lists := fake.snap()
	if !reflect.DeepEqual(reruns, []int64{11}) {
		t.Fatalf("reruns = %v, want [11] (only PR 1's failed workflow)", reruns)
	}
	if res.Incidents != 1 || len(res.Rerun) != 1 || res.Rerun[0].Number != 1 {
		t.Fatalf("result = %+v", res)
	}
	if len(audited) != 1 || !reflect.DeepEqual(audited[0].Incidents, []int{500}) || !reflect.DeepEqual(audited[0].RunIDs, []int64{11}) {
		t.Fatalf("audit = %+v", audited)
	}
	if len(posted[1]) != 1 || !strings.Contains(posted[1][0], "<!-- hive-shared-ci-rerun-500 -->") || !strings.Contains(posted[1][0], "#500") {
		t.Fatalf("PR 1 marker comment = %q", posted[1])
	}
	for _, n := range []int{2, 3, 4, 5} {
		if len(posted[n]) != 0 {
			t.Fatalf("PR %d got a comment: %q", n, posted[n])
		}
	}
	if lists[5] != 0 {
		t.Fatalf("held PR 5 comments were listed %d times", lists[5])
	}

	listsBefore := lists[2]
	res, err = c.SweepSharedCIReruns(context.Background(), opts)
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	reruns, _, lists = fake.snap()
	if len(reruns) != 1 || len(res.Rerun) != 0 {
		t.Fatalf("second pass re-ran again: reruns=%v result=%+v", reruns, res)
	}
	if lists[2] != listsBefore {
		t.Fatalf("unchanged PR 2 comments re-listed on second pass")
	}
}

func TestSweepSharedCIReruns_IgnoresNotPlannedStaleAndPRIncidents(t *testing.T) {
	now := sharedCIRerunNow()
	issues := []sharedCIRerunIssue{
		{Number: 600, Title: "[shared-ci] build failing across org/repo", StateReason: "not_planned", ClosedAt: now.Add(-time.Hour)},
		{Number: 601, Title: "[shared-ci] lint failing across org/repo", ClosedAt: now.Add(-10 * 24 * time.Hour)},
		{Number: 602, Title: "[shared-ci] fix the thing", ClosedAt: now.Add(-time.Hour), IsPR: true},
	}
	prs := []*sharedCIRerunPR{
		{Number: 1, SHA: "aaaaaaaaaa", Comments: []string{"<!-- hive-shared-ci-600 -->", "<!-- hive-shared-ci-601 -->", "<!-- hive-shared-ci-602 -->"}, Runs: []sharedCIRerunRun{failedRun(11, 1)}},
	}
	srv, fake := newSharedCIRerunFake(t, issues, prs)
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	res, err := c.SweepSharedCIReruns(context.Background(), SharedCIRerunOptions{Now: sharedCIRerunNow})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	reruns, _, lists := fake.snap()
	if res.Incidents != 0 || len(reruns) != 0 || lists[1] != 0 {
		t.Fatalf("expected no work: result=%+v reruns=%v lists=%d", res, reruns, lists[1])
	}
}

func TestSweepSharedCIReruns_SkipsWorkflowWhoseNewestRunPassed(t *testing.T) {
	now := sharedCIRerunNow()
	issues := []sharedCIRerunIssue{{Number: 700, Title: "[shared-ci] test failing across org/repo", ClosedAt: now.Add(-time.Hour)}}
	prs := []*sharedCIRerunPR{{
		Number: 1, SHA: "aaaaaaaaaa", Comments: []string{"<!-- hive-shared-ci-700 -->"},
		Runs: []sharedCIRerunRun{
			failedRun(11, 1),
			{ID: 12, WorkflowID: 1, RunNumber: 1, Attempt: 2, Status: "completed", Conclusion: "success"},
			{ID: 13, WorkflowID: 2, RunNumber: 3, Attempt: 1, Status: "in_progress"},
		},
	}}
	srv, fake := newSharedCIRerunFake(t, issues, prs)
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	res, err := c.SweepSharedCIReruns(context.Background(), SharedCIRerunOptions{Now: sharedCIRerunNow})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	reruns, posted, _ := fake.snap()
	if len(reruns) != 0 || len(res.Rerun) != 0 || len(posted[1]) != 0 {
		t.Fatalf("expected no rerun: reruns=%v result=%+v posted=%q", reruns, res, posted[1])
	}
}

// hivecommons/hive#17500: a job cut off by its timeout-minutes is recorded
// as a cancelled run, not a failed one; hive#17471 sat "Deferred" after
// incident #17463 closed because the sweep saw nothing red. A cancelled
// newest run is red: the whole workflow is re-run once, the PR is told the
// deferral lifted, and the next pass does nothing.
func TestSweepSharedCIReruns_LiftsDeferralWhenTheRedRunWasCancelled(t *testing.T) {
	now := sharedCIRerunNow()
	issues := []sharedCIRerunIssue{{Number: 17463, Title: "[shared-ci] mutation failing across org/repo", ClosedAt: now.Add(-time.Hour)}}
	prs := []*sharedCIRerunPR{{
		Number: 1, SHA: "41dda120fa", Comments: []string{"tracked in #17463; deferring until that incident closes.\n\n<!-- hive-shared-ci-17463 -->"},
		Runs: []sharedCIRerunRun{{ID: 59, WorkflowID: 7, RunNumber: 59, Attempt: 1, Status: "completed", Conclusion: "cancelled"}},
	}}
	srv, fake := newSharedCIRerunFake(t, issues, prs)
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	opts := SharedCIRerunOptions{Now: sharedCIRerunNow}
	res, err := c.SweepSharedCIReruns(context.Background(), opts)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	reruns, posted, _ := fake.snap()
	fake.mu.Lock()
	full := append([]int64(nil), fake.fullReruns...)
	fake.mu.Unlock()
	if len(reruns) != 0 || !reflect.DeepEqual(full, []int64{59}) || len(res.Rerun) != 1 {
		t.Fatalf("a cancelled run is re-run whole: failed-jobs=%v full=%v result=%+v", reruns, full, res)
	}
	if len(posted[1]) != 1 {
		t.Fatalf("one lift comment, got %q", posted[1])
	}
	for _, want := range []string{"<!-- hive-shared-ci-lifted-17463 -->", "<!-- hive-shared-ci-rerun-17463 -->", "Shared-CI incident #17463 closed — re-running `CI`"} {
		if !strings.Contains(posted[1][0], want) {
			t.Fatalf("lift comment misses %q: %q", want, posted[1][0])
		}
	}

	res, err = c.SweepSharedCIReruns(context.Background(), opts)
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	_, posted, _ = fake.snap()
	fake.mu.Lock()
	full = append([]int64(nil), fake.fullReruns...)
	fake.mu.Unlock()
	if len(full) != 1 || len(posted[1]) != 1 || len(res.Rerun) != 0 {
		t.Fatalf("second pass must lift nothing: full=%v posted=%d result=%+v", full, len(posted[1]), res)
	}

	// The memo is per process; a fresh client sees the lifted marker and stays quiet too.
	c2 := newTestClient(t, srv, "org", []string{"org/repo"})
	if res, err = c2.SweepSharedCIReruns(context.Background(), opts); err != nil || len(res.Rerun) != 0 {
		t.Fatalf("fresh client re-lifted: err=%v result=%+v", err, res)
	}
}

func TestPendingSharedCIReruns(t *testing.T) {
	closed := map[int]bool{10: true, 11: true}
	cases := []struct {
		name  string
		texts []string
		want  []int
	}{
		{"no marker", []string{"hello"}, nil},
		{"closed incident pending", []string{"<!-- hive-shared-ci-10 -->"}, []int{10}},
		{"already rerun", []string{"<!-- hive-shared-ci-10 -->", "<!-- hive-shared-ci-rerun-10 -->"}, nil},
		{"already lifted", []string{"<!-- hive-shared-ci-10 -->", "<!-- hive-shared-ci-lifted-10 -->"}, nil},
		{"newest marker still open", []string{"<!-- hive-shared-ci-10 -->", "<!-- hive-shared-ci-12 -->"}, nil},
		{"two closed incidents", []string{"<!-- hive-shared-ci-11 -->", "<!-- hive-shared-ci-10 -->"}, []int{10, 11}},
		{"rerun marker alone is not a deferral", []string{"<!-- hive-shared-ci-rerun-10 -->"}, nil},
	}
	for _, tc := range cases {
		if got := pendingSharedCIReruns(tc.texts, closed); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSweepSharedCIReruns_ForbiddenStopsAndIsRememberedPerRepo(t *testing.T) {
	now := sharedCIRerunNow()
	issues := []sharedCIRerunIssue{{Number: 800, Title: "[shared-ci] test failing across org/repo", ClosedAt: now.Add(-time.Hour)}}
	marker := []string{"<!-- hive-shared-ci-800 -->"}
	prs := []*sharedCIRerunPR{
		{Number: 1, SHA: "aaaaaaaaaa", Comments: marker, Runs: []sharedCIRerunRun{failedRun(11, 1), failedRun(12, 2), failedRun(13, 3)}},
		{Number: 2, SHA: "bbbbbbbbbb", Comments: marker, Runs: []sharedCIRerunRun{failedRun(21, 1), failedRun(22, 2)}},
	}
	srv, fake := newSharedCIRerunFake(t, issues, prs)
	fake.forbidRerun = true
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	res, err := c.SweepSharedCIReruns(context.Background(), SharedCIRerunOptions{Now: sharedCIRerunNow})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	reruns, posted, _ := fake.snap()
	if len(reruns) != 1 {
		t.Fatalf("reruns = %v, want exactly one POST across both PRs", reruns)
	}
	if len(res.Rerun) != 0 || len(posted[1]) != 0 || len(posted[2]) != 0 {
		t.Fatalf("expected no rerun result or marker comment: result=%+v posted=%v", res, posted)
	}
	if block, ok := c.SharedCIRerunBlocked("org/repo", 1, "aaaaaaaaaa"); !ok || block.RunID == 0 {
		t.Fatalf("permission refusal was not recorded: %+v %v", block, ok)
	}
	if _, ok := c.SharedCIRerunBlocked("org/repo", 1, "new-head"); ok {
		t.Fatal("old-head refusal applied to a new head")
	}
	if _, err := c.SweepSharedCIReruns(context.Background(), SharedCIRerunOptions{Now: sharedCIRerunNow}); err != nil {
		t.Fatal(err)
	}
	reruns, _, _ = fake.snap()
	if len(reruns) != 1 {
		t.Fatalf("cooldown allowed another POST: %v", reruns)
	}

	fake.mu.Lock()
	fake.forbidRerun = false
	fake.mu.Unlock()
	c.sharedCIRerunMu.Lock()
	c.sharedCIRerunForbidden["org/repo"] = time.Now().Add(-sharedCIRerunForbiddenTTL - time.Second)
	c.sharedCIRerunMu.Unlock()
	res, err = c.SweepSharedCIReruns(context.Background(), SharedCIRerunOptions{Now: sharedCIRerunNow})
	if err != nil || len(res.Rerun) != 2 {
		t.Fatalf("unchanged PRs did not recover after permission change: %+v %v", res, err)
	}
	if _, ok := c.SharedCIRerunBlocked("org/repo", 1, "aaaaaaaaaa"); ok {
		t.Fatal("successful recovery retained permission block")
	}
}

func TestSharedCIRerunManualRecoveryClearsBlockDuringCooldown(t *testing.T) {
	now := sharedCIRerunNow()
	pr := &sharedCIRerunPR{Number: 1, SHA: "aaa", Comments: []string{"<!-- hive-shared-ci-800 -->"}, Runs: []sharedCIRerunRun{failedRun(11, 1)}}
	srv, fake := newSharedCIRerunFake(t, []sharedCIRerunIssue{{Number: 800, Title: "[shared-ci] incident", ClosedAt: now.Add(-time.Hour)}}, []*sharedCIRerunPR{pr})
	fake.forbidRerun = true
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	opts := SharedCIRerunOptions{Now: sharedCIRerunNow}
	if _, err := c.SweepSharedCIReruns(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	pr.Runs[0].Conclusion = "success"
	fake.mu.Unlock()
	opts.Now = func() time.Time { return now.Add(DefaultSharedCIRerunLookback + time.Hour) }
	if _, err := c.SweepSharedCIReruns(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.SharedCIRerunBlocked("org/repo", 1, "aaa"); ok {
		t.Fatal("manual recovery must clear the block without a PR edit or TTL expiry")
	}
	reruns, posted, _ := fake.snap()
	if len(reruns) != 1 || len(posted[1]) != 0 {
		t.Fatalf("manual recovery retried or stamped an automated success: %v %v", reruns, posted)
	}
}

func TestSharedCIRerunPartialPermissionFailureDoesNotFinishIncident(t *testing.T) {
	now := sharedCIRerunNow()
	pr := &sharedCIRerunPR{Number: 1, SHA: "aaa", Comments: []string{"<!-- hive-shared-ci-800 -->"}, Runs: []sharedCIRerunRun{failedRun(11, 1), failedRun(12, 2)}}
	srv, fake := newSharedCIRerunFake(t, []sharedCIRerunIssue{{Number: 800, Title: "[shared-ci] incident", ClosedAt: now.Add(-time.Hour)}}, []*sharedCIRerunPR{pr})
	fake.forbidAfter = 1
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	res, err := c.SweepSharedCIReruns(context.Background(), SharedCIRerunOptions{Now: sharedCIRerunNow})
	if err != nil || len(res.Rerun) != 1 || len(res.Rerun[0].RunIDs) != 1 {
		t.Fatalf("partial recovery audit = %+v, %v", res, err)
	}
	_, posted, _ := fake.snap()
	if len(posted[1]) != 0 {
		t.Fatalf("partial recovery stamped incident complete: %v", posted)
	}
	if _, ok := c.SharedCIRerunBlocked("org/repo", 1, "aaa"); !ok {
		t.Fatal("partial recovery hid outstanding permission block")
	}
}

// openOutageIncident is projectbluefin/utah#1336 in miniature: the scanner's
// open tracker for `contract`, filed while codeberg.org did not resolve,
// listing the PRs it found red.
func openOutageIncident(now time.Time, body string) sharedCIRerunIssue {
	return sharedCIRerunIssue{Number: 1336, Title: "[shared-ci] contract failing across org/repo", Open: true, CreatedAt: now.Add(-6 * time.Hour), Body: body}
}

// With the tracker still open, once `contract` has completed green on the
// base tip after the tracker was filed, the PRs it lists (no marker needed:
// a Renovate PR and a 072 PR included) and the PRs deferred to it get their
// failed jobs re-run once each. An unlisted, unmarked PR is left alone, and
// the tracker is never closed.
func TestSweepSharedCIReruns_OpenIncidentRecoveredOnBase(t *testing.T) {
	now := sharedCIRerunNow()
	issues := []sharedCIRerunIssue{openOutageIncident(now, "**Summary:** codeberg.org does not resolve.\n\nAffected PRs: #2, #3, #9.\n")}
	prs := []*sharedCIRerunPR{
		{Number: 1, SHA: "aaaaaaaaaa", Comments: []string{"deferring\n<!-- hive-shared-ci-1336 -->"}, Runs: []sharedCIRerunRun{failedRun(11, 1)}},
		{Number: 2, SHA: "bbbbbbbbbb", Author: "renovate[bot]", Runs: []sharedCIRerunRun{failedRun(21, 1)}},
		{Number: 3, SHA: "cccccccccc", Labels: []string{"stage/072-returned-to-contributor"}, Runs: []sharedCIRerunRun{failedRun(31, 1)}},
		{Number: 4, SHA: "dddddddddd", Runs: []sharedCIRerunRun{failedRun(41, 1)}},
	}
	srv, fake := newSharedCIRerunFake(t, issues, prs)
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	c.SetAppBotLogin("hive[bot]")
	c.baseRed.now = sharedCIRerunNow
	c.baseRed.noteGreen(baseRedMemoryKey("org", "repo", "main"), map[string]time.Time{"contract": now.Add(-time.Hour)})

	opts := SharedCIRerunOptions{Now: sharedCIRerunNow}
	res, err := c.SweepSharedCIReruns(context.Background(), opts)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	reruns, posted, _ := fake.snap()
	if !reflect.DeepEqual(reruns, []int64{11, 21, 31}) {
		t.Fatalf("reruns = %v, want PRs 1 (marker), 2 (listed, Renovate) and 3 (listed, 072)", reruns)
	}
	if res.Incidents != 1 || len(res.Rerun) != 3 {
		t.Fatalf("result = %+v", res)
	}
	for _, n := range []int{1, 2, 3} {
		if len(posted[n]) != 1 || !strings.Contains(posted[n][0], "<!-- hive-shared-ci-rerun-1336 -->") || !strings.Contains(posted[n][0], "still open; `contract` has passed on the base branch") {
			t.Fatalf("PR %d rerun comment = %q", n, posted[n])
		}
	}
	if len(posted[4]) != 0 {
		t.Fatalf("unlisted, unmarked PR 4 got %q", posted[4])
	}

	// Once per PR per incident: the next pass, with the checks still red
	// for a reason of their own, re-runs nothing.
	if res, err = c.SweepSharedCIReruns(context.Background(), opts); err != nil || len(res.Rerun) != 0 {
		t.Fatalf("second pass: result=%+v err=%v", res, err)
	}
	if reruns, _, _ = fake.snap(); len(reruns) != 3 {
		t.Fatalf("second pass re-ran again: %v", reruns)
	}
}

// No recovery, no rerun: the base tip's check has not passed since the
// tracker was filed (its last green run predates the outage), or it passed
// only on another base; with no green recorded at all the sweep does not
// even list the open incidents.
func TestSweepSharedCIReruns_OpenIncidentNotRecovered(t *testing.T) {
	now := sharedCIRerunNow()
	body := "Affected PRs: #1, #2.\n"
	for _, tc := range []struct {
		name      string
		greenKey  string
		greenAt   time.Time
		base      string
		wantLists int
	}{
		{name: "no green recorded", wantLists: 0},
		{name: "green before the tracker was filed", greenKey: "main", greenAt: now.Add(-8 * time.Hour), wantLists: 1},
		{name: "green on another base", greenKey: "main", greenAt: now.Add(-time.Hour), base: "v5", wantLists: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prs := []*sharedCIRerunPR{
				{Number: 1, SHA: "aaaaaaaaaa", Base: tc.base, Comments: []string{"<!-- hive-shared-ci-1336 -->"}, Runs: []sharedCIRerunRun{failedRun(11, 1)}},
				{Number: 2, SHA: "bbbbbbbbbb", Base: tc.base, Runs: []sharedCIRerunRun{failedRun(21, 1)}},
			}
			srv, fake := newSharedCIRerunFake(t, []sharedCIRerunIssue{openOutageIncident(now, body)}, prs)
			c := newTestClient(t, srv, "org", []string{"org/repo"})
			c.SetAppBotLogin("hive[bot]")
			c.baseRed.now = sharedCIRerunNow
			if tc.greenKey != "" {
				c.baseRed.noteGreen(baseRedMemoryKey("org", "repo", tc.greenKey), map[string]time.Time{"contract": tc.greenAt})
			}
			if _, err := c.SweepSharedCIReruns(context.Background(), SharedCIRerunOptions{Now: sharedCIRerunNow}); err != nil {
				t.Fatalf("sweep: %v", err)
			}
			reruns, posted, _ := fake.snap()
			if len(reruns) != 0 || len(posted) != 0 {
				t.Fatalf("reruns=%v posted=%v, want nothing before the base recovers", reruns, posted)
			}
			fake.mu.Lock()
			lists := fake.openLists
			fake.mu.Unlock()
			if lists != tc.wantLists {
				t.Fatalf("open incident listings = %d, want %d", lists, tc.wantLists)
			}
		})
	}
}

// A closed incident's tracker list counts too: a listed PR no fix lane ever
// stamped is re-run after the close, like a stamped one.
func TestSweepSharedCIReruns_ClosedIncidentRerunsListedPRs(t *testing.T) {
	now := sharedCIRerunNow()
	issues := []sharedCIRerunIssue{{Number: 500, Title: "[shared-ci] lint failing across org/repo", ClosedAt: now.Add(-time.Hour),
		Body: RenderSharedCIIssueBody(SharedCICluster{Repo: "org/repo", Check: "lint", PRs: []int{1}})}}
	prs := []*sharedCIRerunPR{
		{Number: 1, SHA: "aaaaaaaaaa", Author: "dependabot[bot]", Runs: []sharedCIRerunRun{failedRun(11, 1)}},
		{Number: 2, SHA: "bbbbbbbbbb", Runs: []sharedCIRerunRun{failedRun(21, 1)}},
	}
	srv, fake := newSharedCIRerunFake(t, issues, prs)
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	c.SetAppBotLogin("hive[bot]")
	if _, err := c.SweepSharedCIReruns(context.Background(), SharedCIRerunOptions{Now: sharedCIRerunNow}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	reruns, posted, _ := fake.snap()
	if !reflect.DeepEqual(reruns, []int64{11}) || len(posted[1]) != 1 || !strings.Contains(posted[1][0], "Shared-CI incident #500 closed") {
		t.Fatalf("reruns=%v posted=%v, want listed PR 1 only", reruns, posted)
	}
}

func TestSharedCITrackerListedPRs(t *testing.T) {
	hive := RenderSharedCIIssueBody(SharedCICluster{Repo: "o/r", Check: "contract", PRs: []int{1274, 1295}})
	scanner := "Check: `contract` on projectbluefin/utah.\n\nAffected PRs: #1274, #1295, #1296.\n\nRelated: open PR #1191 (retry transient Codeberg submodule fetch failures)."
	bold := "**Affected PRs:** #7, #8"
	for _, tc := range []struct {
		name, body string
		want       []int
	}{
		{name: "hive tracker", body: hive, want: []int{1274, 1295}},
		{name: "scanner tracker", body: scanner, want: []int{1274, 1295, 1296}},
		{name: "bold label", body: bold, want: []int{7, 8}},
		{name: "no list", body: "Related: open PR #1191", want: nil},
	} {
		got := sharedCITrackerListedPRs(tc.body)
		var nums []int
		for n := range got {
			nums = append(nums, n)
		}
		sort.Ints(nums)
		if !reflect.DeepEqual(nums, tc.want) {
			t.Errorf("%s: listed = %v, want %v", tc.name, nums, tc.want)
		}
	}
}

func TestPendingSharedCIRerunsListed(t *testing.T) {
	over := map[int]bool{1336: true}
	if got := pendingSharedCIReruns(nil, over, 1336); !reflect.DeepEqual(got, []int{1336}) {
		t.Fatalf("listed, unmarked = %v", got)
	}
	if got := pendingSharedCIReruns([]string{"<!-- hive-shared-ci-rerun-1336 -->"}, over, 1336); got != nil {
		t.Fatalf("listed, already re-run = %v", got)
	}
	if got := pendingSharedCIReruns([]string{"<!-- hive-shared-ci-900 -->"}, over, 1336); got != nil {
		t.Fatalf("listed but deferred to another incident still open = %v", got)
	}
	if got := pendingSharedCIReruns(nil, map[int]bool{}, 1336); got != nil {
		t.Fatalf("listed by an incident that is not over = %v", got)
	}
}

// A PR on a base that has not recovered yet is looked at again once that
// base goes green, though neither the PR nor the repo's incident set changed
// (#18946 review): the "nothing to do" memo is keyed on the incidents over
// for the PR's own base.
func TestSweepSharedCIReruns_SecondBaseRecoversLater(t *testing.T) {
	now := sharedCIRerunNow()
	prs := []*sharedCIRerunPR{
		{Number: 1, SHA: "aaaaaaaaaa", Base: "main", Runs: []sharedCIRerunRun{failedRun(11, 1)}},
		{Number: 2, SHA: "bbbbbbbbbb", Base: "v5", Runs: []sharedCIRerunRun{failedRun(21, 1)}},
	}
	srv, fake := newSharedCIRerunFake(t, []sharedCIRerunIssue{openOutageIncident(now, "Affected PRs: #1, #2.\n")}, prs)
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	c.SetAppBotLogin("hive[bot]")
	c.baseRed.now = sharedCIRerunNow
	c.baseRed.noteGreen(baseRedMemoryKey("org", "repo", "main"), map[string]time.Time{"contract": now.Add(-time.Hour)})
	opts := SharedCIRerunOptions{Now: sharedCIRerunNow}
	if _, err := c.SweepSharedCIReruns(context.Background(), opts); err != nil {
		t.Fatalf("first sweep: %v", err)
	}
	if reruns, _, _ := fake.snap(); !reflect.DeepEqual(reruns, []int64{11}) {
		t.Fatalf("first sweep reruns = %v, want only PR 1 (main recovered, v5 not yet)", reruns)
	}
	c.baseRed.noteGreen(baseRedMemoryKey("org", "repo", "v5"), map[string]time.Time{"contract": now.Add(-time.Minute)})
	if _, err := c.SweepSharedCIReruns(context.Background(), opts); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if reruns, _, _ := fake.snap(); !reflect.DeepEqual(reruns, []int64{11, 21}) {
		t.Fatalf("second sweep reruns = %v, want PR 2 re-run once v5 recovered", reruns)
	}
}

// Anyone can open an issue under the [shared-ci] title: a tracker the hive's
// own accounts did not write does not pick PRs to re-run (#18946 review),
// though a PR deferred to it by marker still is.
func TestSweepSharedCIReruns_StrangerTrackerListIgnored(t *testing.T) {
	now := sharedCIRerunNow()
	issue := openOutageIncident(now, "Affected PRs: #1, #2.\n")
	issue.Author = "stranger"
	prs := []*sharedCIRerunPR{
		{Number: 1, SHA: "aaaaaaaaaa", Comments: []string{"<!-- hive-shared-ci-1336 -->"}, Runs: []sharedCIRerunRun{failedRun(11, 1)}},
		{Number: 2, SHA: "bbbbbbbbbb", Runs: []sharedCIRerunRun{failedRun(21, 1)}},
	}
	srv, fake := newSharedCIRerunFake(t, []sharedCIRerunIssue{issue}, prs)
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	c.SetAppBotLogin("hive[bot]")
	c.baseRed.now = sharedCIRerunNow
	c.baseRed.noteGreen(baseRedMemoryKey("org", "repo", "main"), map[string]time.Time{"contract": now.Add(-time.Hour)})
	if _, err := c.SweepSharedCIReruns(context.Background(), SharedCIRerunOptions{Now: sharedCIRerunNow}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if reruns, _, _ := fake.snap(); !reflect.DeepEqual(reruns, []int64{11}) {
		t.Fatalf("reruns = %v, want only the marker-stamped PR 1", reruns)
	}
}

// updateCalls returns copies of the update-branch observations under the lock.
func (f *sharedCIRerunFake) updateCalls() (updates []int, expectHeads []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int(nil), f.updates...), append([]string(nil), f.expectHeads...)
}

// hivecommons/hive#27773: a closed incident whose fix merged through a build
// file cannot be repaired by a re-run, which reuses the merge ref the failed
// run already computed. A PR one of the hive's own accounts authored gets its
// base merged in (pinned to the evaluated head, through the gated base
// refresh) with the same rerun and lifted markers; a contributor's PR is
// re-run as before; neither is acted on twice for one incident.
func TestSweepSharedCIReruns_BuildFileFixUpdatesHivePRBase(t *testing.T) {
	now := sharedCIRerunNow()
	issues := []sharedCIRerunIssue{{Number: 500, Title: "[shared-ci] lint failing across org/repo", ClosedAt: now.Add(-time.Hour),
		Body: RenderSharedCIIssueBody(SharedCICluster{Repo: "org/repo", Check: "lint", PRs: []int{1, 2}})}}
	prs := []*sharedCIRerunPR{
		{Number: 1, SHA: "aaaaaaaaaa", Author: "hive[bot]", Runs: []sharedCIRerunRun{failedRun(11, 1)}},
		{Number: 2, SHA: "bbbbbbbbbb", Runs: []sharedCIRerunRun{failedRun(21, 1)}},
	}
	srv, fake := newSharedCIRerunFake(t, issues, prs)
	fake.closingPRs = map[int]int{500: 900}
	fake.prFiles = map[int][]string{900: {".github/workflows/ci.yml", "src/main.go"}}
	fake.baseHead = "ffffffffff"
	fake.behindBy = map[string]int{"aaaaaaaaaa": 3}
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	c.SetAppBotLogin("hive[bot]")
	var audited []SharedCIRerunEvent
	opts := SharedCIRerunOptions{Now: sharedCIRerunNow, Audit: func(e SharedCIRerunEvent) { audited = append(audited, e) }}
	res, err := c.SweepSharedCIReruns(context.Background(), opts)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	reruns, posted, _ := fake.snap()
	updates, expectHeads := fake.updateCalls()
	if !reflect.DeepEqual(reruns, []int64{21}) {
		t.Fatalf("reruns = %v, want only the contributor PR's run 21 (the hive PR is updated, not re-run)", reruns)
	}
	if !reflect.DeepEqual(updates, []int{1}) || !reflect.DeepEqual(expectHeads, []string{"aaaaaaaaaa"}) {
		t.Fatalf("update-branch calls = %v (expected heads %v), want one on PR 1 pinned to its head", updates, expectHeads)
	}
	if len(res.Rerun) != 2 {
		t.Fatalf("result = %+v, want both PRs acted on", res)
	}
	if !res.Rerun[0].BaseUpdated || res.Rerun[0].Number != 1 || len(res.Rerun[0].RunIDs) != 0 {
		t.Fatalf("PR 1 event = %+v, want the base updated and no runs re-run", res.Rerun[0])
	}
	if res.Rerun[1].BaseUpdated || !reflect.DeepEqual(res.Rerun[1].RunIDs, []int64{21}) {
		t.Fatalf("PR 2 event = %+v, want run 21 re-run and no base update", res.Rerun[1])
	}
	if len(audited) != 2 || !audited[0].BaseUpdated || audited[1].BaseUpdated {
		t.Fatalf("audit = %+v", audited)
	}
	for _, want := range []string{"<!-- hive-shared-ci-rerun-500 -->", "<!-- hive-shared-ci-lifted-500 -->", "merging the base", "#900"} {
		if len(posted[1]) != 1 || !strings.Contains(posted[1][0], want) {
			t.Fatalf("PR 1 base-update comment misses %q: %q", want, posted[1])
		}
	}
	if len(posted[2]) != 1 || !strings.Contains(posted[2][0], "re-running") {
		t.Fatalf("PR 2 rerun comment = %q", posted[2])
	}

	// Neither PR is acted on twice for one incident.
	if _, err := c.SweepSharedCIReruns(context.Background(), opts); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	reruns, posted, _ = fake.snap()
	updates, _ = fake.updateCalls()
	if len(reruns) != 1 || len(updates) != 1 || len(posted[1]) != 1 || len(posted[2]) != 1 {
		t.Fatalf("second pass acted again: reruns=%v updates=%v posted1=%d posted2=%d", reruns, updates, len(posted[1]), len(posted[2]))
	}
}

func newSharedCIBuildFileFixture(t *testing.T) (*Client, *sharedCIRerunFake, SharedCIRerunOptions) {
	t.Helper()
	now := sharedCIRerunNow()
	issues := []sharedCIRerunIssue{{Number: 500, Title: "[shared-ci] lint failing across org/repo", ClosedAt: now.Add(-time.Hour),
		Body: RenderSharedCIIssueBody(SharedCICluster{Repo: "org/repo", Check: "lint", PRs: []int{1}})}}
	prs := []*sharedCIRerunPR{{Number: 1, SHA: "aaaaaaaaaa", Author: "hive[bot]", Runs: []sharedCIRerunRun{failedRun(11, 1)}}}
	srv, fake := newSharedCIRerunFake(t, issues, prs)
	fake.closingPRs = map[int]int{500: 900}
	fake.prFiles = map[int][]string{900: {".github/workflows/ci.yml"}}
	fake.baseHead = "ffffffffff"
	fake.behindBy = map[string]int{"aaaaaaaaaa": 3}
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	c.SetAppBotLogin("hive[bot]")
	return c, fake, SharedCIRerunOptions{Now: sharedCIRerunNow}
}

func TestSweepSharedCIReruns_BuildFileFixRetriesRefreshErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{"base tip", "/repos/org/repo/git/ref/heads/main"},
		{"compare", "/repos/org/repo/compare/"},
		{"update branch", "/repos/org/repo/pulls/1/update-branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, fake, opts := newSharedCIBuildFileFixture(t)
			fake.failPath = tc.path
			res, err := c.SweepSharedCIReruns(t.Context(), opts)
			if err == nil || len(res.Rerun) != 0 {
				t.Fatalf("first sweep = %+v, %v, want an error and no recovery event", res, err)
			}
			if reruns, posted, _ := fake.snap(); len(reruns) != 0 || len(posted) != 0 {
				t.Fatalf("failed refresh re-ran jobs or stamped the incident: reruns=%v posted=%v", reruns, posted)
			}

			// The PR and incident are unchanged. Neither a marker nor the
			// seen cache should suppress the next attempt.
			fake.mu.Lock()
			fake.failPath = ""
			fake.mu.Unlock()
			res, err = c.SweepSharedCIReruns(t.Context(), opts)
			if err != nil || len(res.Rerun) != 1 || !res.Rerun[0].BaseUpdated {
				t.Fatalf("second sweep = %+v, %v, want a base update", res, err)
			}
			if updates, heads := fake.updateCalls(); !reflect.DeepEqual(updates, []int{1}) || !reflect.DeepEqual(heads, []string{"aaaaaaaaaa"}) {
				t.Fatalf("updates = %v heads = %v, want one update pinned to the original head", updates, heads)
			}
			reruns, posted, _ := fake.snap()
			if len(reruns) != 0 || len(posted[1]) != 1 || !strings.Contains(posted[1][0], sharedCIRerunMarker(500)) ||
				!strings.Contains(posted[1][0], sharedCILiftedMarker(500)) {
				t.Fatalf("second sweep: reruns=%v posted=%v, want only the base update markers", reruns, posted)
			}
		})
	}
}

// A native-stack layer's base refresh is deferred on every pass until the
// stack clears, so it must not end the pass for the PRs behind it.
func TestSweepSharedCIReruns_BuildFileFixAwaitingAdmission(t *testing.T) {
	c, fake, opts := newSharedCIBuildFileFixture(t)
	fake.prs[2] = &sharedCIRerunPR{Number: 2, SHA: "bbbbbbbbbb", Comments: []string{"<!-- hive-shared-ci-500 -->"}, Runs: []sharedCIRerunRun{failedRun(21, 1)}}
	c.stacked.repos = map[string]*stackRepoState{
		"org/repo": {native: map[int]NativeStackEntry{1: {Stack: 7, Position: 2}}},
	}
	res, err := c.SweepSharedCIReruns(t.Context(), opts)
	if err != nil {
		t.Fatalf("sweep error = %v, want the deferred PR skipped", err)
	}
	if res.Skipped != 1 || len(res.Rerun) != 1 || res.Rerun[0].Number != 2 {
		t.Fatalf("result = %+v, want PR 1 skipped and PR 2 re-run", res)
	}
	reruns, posted, _ := fake.snap()
	updates, _ := fake.updateCalls()
	if !reflect.DeepEqual(reruns, []int64{21}) || len(posted[1]) != 0 || len(updates) != 0 {
		t.Fatalf("reruns=%v posted=%v updates=%v, want only PR 2 acted on", reruns, posted, updates)
	}

	// Once the stack clears, the deferred PR still gets its base update.
	c.stacked.repos = nil
	res, err = c.SweepSharedCIReruns(t.Context(), opts)
	if err != nil || len(res.Rerun) != 1 || res.Rerun[0].Number != 1 || !res.Rerun[0].BaseUpdated {
		t.Fatalf("sweep after the stack cleared = %+v, %v, want PR 1's base updated", res, err)
	}
}

func TestSweepSharedCIReruns_BuildFileFixRefusedUpdateFallsBackToRerun(t *testing.T) {
	t.Run("write-back gate refusal", func(t *testing.T) {
		c, fake, opts := newSharedCIBuildFileFixture(t)
		c.SetWritebackGate(writeback.New(writeback.Config{PerRepo: map[string]writeback.RepoOverride{
			"org/repo": {Mode: writeback.RepoModeOff},
		}}, writeback.Deps{}, ""))
		if _, err := c.SweepSharedCIReruns(context.Background(), opts); err != nil {
			t.Fatalf("sweep: %v", err)
		}
		reruns, posted, _ := fake.snap()
		updates, _ := fake.updateCalls()
		if !reflect.DeepEqual(reruns, []int64{11}) || len(updates) != 0 {
			t.Fatalf("reruns = %v updates = %v, want the failed job re-run after the gate refused the update", reruns, updates)
		}
		if len(posted[1]) != 1 || !strings.Contains(posted[1][0], "re-running") {
			t.Fatalf("PR 1 comment = %q, want the rerun comment", posted[1])
		}
	})

	t.Run("branch already current", func(t *testing.T) {
		c, fake, opts := newSharedCIBuildFileFixture(t)
		fake.behindBy = map[string]int{"aaaaaaaaaa": 0}
		if _, err := c.SweepSharedCIReruns(context.Background(), opts); err != nil {
			t.Fatalf("sweep: %v", err)
		}
		reruns, posted, _ := fake.snap()
		updates, _ := fake.updateCalls()
		if !reflect.DeepEqual(reruns, []int64{11}) || len(updates) != 0 {
			t.Fatalf("reruns = %v updates = %v, want the failed job re-run when the branch is current", reruns, updates)
		}
		if len(posted[1]) != 1 || !strings.Contains(posted[1][0], "re-running") {
			t.Fatalf("PR 1 comment = %q, want the rerun comment", posted[1])
		}
	})
}

// A closing pull request that touches no build file changes nothing the old
// merge ref misses, so every PR — the hive's own included — is re-run as
// today.
func TestSweepSharedCIReruns_NonBuildFileFixStillRerunsHivePR(t *testing.T) {
	now := sharedCIRerunNow()
	issues := []sharedCIRerunIssue{{Number: 500, Title: "[shared-ci] lint failing across org/repo", ClosedAt: now.Add(-time.Hour),
		Body: RenderSharedCIIssueBody(SharedCICluster{Repo: "org/repo", Check: "lint", PRs: []int{1}})}}
	prs := []*sharedCIRerunPR{{Number: 1, SHA: "aaaaaaaaaa", Author: "hive[bot]", Runs: []sharedCIRerunRun{failedRun(11, 1)}}}
	srv, fake := newSharedCIRerunFake(t, issues, prs)
	fake.closingPRs = map[int]int{500: 900}
	fake.prFiles = map[int][]string{900: {"src/main.go", "docs/README.md"}}
	fake.baseHead = "ffffffffff"
	c := newTestClient(t, srv, "org", []string{"org/repo"})
	c.SetAppBotLogin("hive[bot]")
	if _, err := c.SweepSharedCIReruns(context.Background(), SharedCIRerunOptions{Now: sharedCIRerunNow}); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	reruns, posted, _ := fake.snap()
	updates, _ := fake.updateCalls()
	if !reflect.DeepEqual(reruns, []int64{11}) || len(updates) != 0 {
		t.Fatalf("reruns = %v updates = %v, want the re-run and no branch update", reruns, updates)
	}
	if len(posted[1]) != 1 || !strings.Contains(posted[1][0], "re-running") {
		t.Fatalf("PR 1 comment = %q, want the rerun comment", posted[1])
	}
}
