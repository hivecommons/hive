package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/gfi"
)

func TestParseIssueCheckRunRef(t *testing.T) {
	cases := []struct {
		name        string
		body        string
		defaultRepo string
		wantOK      bool
		wantRepo    string
		wantID      int64
	}{
		{
			name:        "utah-packages last seen run",
			body:        "Utah installs does not resolve.\n\nLast seen: https://github.com/projectbluefin/utah-packages/actions/runs/48706389204\n\nThis issue closes itself on the first run in which it resolves.",
			defaultRepo: "projectbluefin/utah-packages",
			wantOK:      true,
			wantRepo:    "projectbluefin/utah-packages",
			wantID:      48706389204,
		},
		{
			name:        "run URL with job segment",
			body:        "Fails contract check: https://github.com/projectbluefin/utah/actions/runs/48804119427/job/150049707226",
			defaultRepo: "projectbluefin/utah",
			wantOK:      true,
			wantRepo:    "projectbluefin/utah",
			wantID:      48804119427,
		},
		{
			name:        "prefers last same-repo run over earlier and cross-repo links",
			body:        "First seen: https://github.com/o/r/actions/runs/100\nOther repo: https://github.com/o/other/actions/runs/999\nLast seen: https://github.com/o/r/actions/runs/200",
			defaultRepo: "o/r",
			wantOK:      true,
			wantRepo:    "o/r",
			wantID:      200,
		},
		{
			name:        "falls back to cross-repo run when no same-repo link exists",
			body:        "See https://github.com/o/downstream/actions/runs/555/job/12",
			defaultRepo: "o/r",
			wantOK:      true,
			wantRepo:    "o/downstream",
			wantID:      555,
		},
		{
			name:        "no actions run link",
			body:        "Plain bug report referencing PR #1464 only.",
			defaultRepo: "o/r",
			wantOK:      false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseIssueCheckRunRef(tc.body, tc.defaultRepo)
			if ok != tc.wantOK {
				t.Fatalf("ParseIssueCheckRunRef ok = %v, want %v (got %+v)", ok, tc.wantOK, got)
			}
			if !tc.wantOK {
				return
			}
			if got.RepoFull() != tc.wantRepo || got.RunID != tc.wantID {
				t.Fatalf("got %s#%d, want %s#%d", got.RepoFull(), got.RunID, tc.wantRepo, tc.wantID)
			}
		})
	}
}

func TestAwaitsNextGreenRun(t *testing.T) {
	positive := []string{
		"already fixed by #1464; closes on the next green run",
		"merged PR #1464 fixes this; this issue will close on its own after the next build",
		"This issue closes itself on the first run in which it resolves.",
		"already fixed by PR #1464; will self-close on the next scheduled run",
		"fixed in #1464; waiting for the next green run",
		"already resolved by #1464; pending the next scheduled build",
		"Once a new package build runs from the latest code, this issue will close on its own.",
		"Scheduled check failed.\n\n" + gfi.ClosesOnNextRunMarker + "\n",
	}
	for _, s := range positive {
		if !AwaitsNextGreenRun(s) {
			t.Errorf("AwaitsNextGreenRun(%q) = false, want true", s)
		}
	}

	negative := []string{
		"",
		"merged PR #123 already resolves this",
		"already fixed by commit abc1234 on main",
		"already implemented in #532",
		"fixed in #123; CI run passed",
	}
	for _, s := range negative {
		if AwaitsNextGreenRun(s) {
			t.Errorf("AwaitsNextGreenRun(%q) = true, want false", s)
		}
	}
}

// checkRunTestServer serves an issue, its events/comments/labels, and a GitHub
// Actions workflow's runs for hivecommons/hive#23245 tests.
type checkRunTestServer struct {
	mu           sync.Mutex
	number       int
	body         string
	labels       []string
	events       []map[string]any
	comments     []string
	removed      []string
	runByID      map[int64]map[string]any
	workflowRuns []map[string]any
}

func (s *checkRunTestServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/actions/runs/"):
			raw := strings.TrimPrefix(r.URL.Path, "/repos/o/r/actions/runs/")
			for id, payload := range s.runByID {
				if raw == strings.TrimSpace(jsonInt64String(id)) {
					_ = json.NewEncoder(w).Encode(payload)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/o/r/actions/workflows/") && strings.HasSuffix(r.URL.Path, "/runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count":   len(s.workflowRuns),
				"workflow_runs": s.workflowRuns,
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
			evs := s.events
			if evs == nil {
				evs = []map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(evs)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
			out := make([]map[string]any, 0, len(s.comments))
			for i, body := range s.comments {
				out = append(out, map[string]any{"id": i + 1, "body": body})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			s.comments = append(s.comments, payload.Body)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": len(s.comments), "body": payload.Body})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/labels"):
			_ = json.NewEncoder(w).Encode(wireLabelsOf(s.labels))
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/"):
			name := r.URL.Path[strings.LastIndex(r.URL.Path, "/labels/")+len("/labels/"):]
			s.removed = append(s.removed, name)
			s.labels = removeIssueLabel(s.labels, name)
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/issues/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": s.number,
				"state":  "open",
				"title":  "Utah install set does not resolve",
				"body":   s.body,
				"labels": wireLabelsOf(s.labels),
				"user":   map[string]any{"login": "github-actions[bot]", "type": "Bot"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func jsonInt64String(id int64) string {
	b, _ := json.Marshal(id)
	return string(b)
}
func fakeWorkflowRun(id, workflowID int64, branch, status, conclusion string, startedAt, updatedAt time.Time) map[string]any {
	return map[string]any{
		"id":             id,
		"name":           "Install set check",
		"workflow_id":    workflowID,
		"head_branch":    branch,
		"status":         status,
		"conclusion":     conclusion,
		"html_url":       "https://github.com/o/r/actions/runs/" + jsonInt64String(id),
		"created_at":     startedAt.UTC().Format(time.RFC3339),
		"run_started_at": startedAt.UTC().Format(time.RFC3339),
		"updated_at":     updatedAt.UTC().Format(time.RFC3339),
	}
}

func TestCheckWorkflowRunSince(t *testing.T) {
	mergedAt := time.Date(2026, 12, 11, 4, 52, 0, 0, time.UTC)
	preMergeRun := fakeWorkflowRun(100, 42, "main", "completed", "failure", mergedAt.Add(-6*time.Hour), mergedAt.Add(time.Hour))
	postMergeFail := fakeWorkflowRun(101, 42, "main", "completed", "failure", mergedAt.Add(2*time.Hour), mergedAt.Add(3*time.Hour))
	postMergePass := fakeWorkflowRun(102, 42, "main", "completed", "success", mergedAt.Add(4*time.Hour), mergedAt.Add(5*time.Hour))
	ref := IssueCheckRunRef{Owner: "o", Repo: "r", RunID: 100, URL: "https://github.com/o/r/actions/runs/100"}

	t.Run("later failing run after merge reports failed", func(t *testing.T) {
		s := &checkRunTestServer{
			runByID:      map[int64]map[string]any{100: preMergeRun},
			workflowRuns: []map[string]any{postMergeFail, preMergeRun},
		}
		c := testClient(t, s.start(t).URL)
		got, err := c.CheckWorkflowRunSince(context.Background(), ref, mergedAt)
		if err != nil {
			t.Fatalf("CheckWorkflowRunSince: %v", err)
		}
		if got.State != IssueCheckRunFailed || got.LatestRunID != 101 || got.Conclusion != "failure" {
			t.Fatalf("got %+v, want failed run 101", got)
		}
	})

	t.Run("run started before merge does not count as post-merge failure", func(t *testing.T) {
		s := &checkRunTestServer{
			runByID:      map[int64]map[string]any{100: preMergeRun},
			workflowRuns: []map[string]any{preMergeRun},
		}
		c := testClient(t, s.start(t).URL)
		got, err := c.CheckWorkflowRunSince(context.Background(), ref, mergedAt)
		if err != nil {
			t.Fatalf("CheckWorkflowRunSince: %v", err)
		}
		if got.State != IssueCheckRunPending {
			t.Fatalf("got state %q, want %q", got.State, IssueCheckRunPending)
		}
	})

	t.Run("newer passing run supersedes earlier failure", func(t *testing.T) {
		s := &checkRunTestServer{
			runByID:      map[int64]map[string]any{100: preMergeRun},
			workflowRuns: []map[string]any{postMergePass, postMergeFail, preMergeRun},
		}
		c := testClient(t, s.start(t).URL)
		got, err := c.CheckWorkflowRunSince(context.Background(), ref, mergedAt)
		if err != nil {
			t.Fatalf("CheckWorkflowRunSince: %v", err)
		}
		if got.State != IssueCheckRunGreen || got.LatestRunID != 102 {
			t.Fatalf("got %+v, want green run 102", got)
		}
	})
}

func TestReconcileAlreadyDoneCheckFailureDropsLabelAndComments(t *testing.T) {
	mergedAt := time.Date(2026, 12, 11, 4, 52, 0, 0, time.UTC)
	issueBody := "Install set does not resolve.\n\nLast seen: https://github.com/o/r/actions/runs/100\n\nThis issue closes itself on the first run in which it resolves."
	preMergeRun := fakeWorkflowRun(100, 42, "main", "completed", "failure", mergedAt.Add(-6*time.Hour), mergedAt.Add(time.Hour))
	postMergeFail := fakeWorkflowRun(101, 42, "main", "completed", "failure", mergedAt.Add(3*time.Hour), mergedAt.Add(4*time.Hour))

	t.Run("drops hive/already-done and posts reason when later run fails", func(t *testing.T) {
		s := &checkRunTestServer{
			number:       1466,
			body:         issueBody,
			labels:       []string{AlreadyDoneLabel, LikelyDoneLabel},
			runByID:      map[int64]map[string]any{100: preMergeRun},
			workflowRuns: []map[string]any{postMergeFail, preMergeRun},
		}
		c := testClient(t, s.start(t).URL)
		in := IssueStageInput{
			Repo:   "o/r",
			Number: 1466,
			Body:   issueBody,
			Labels: []string{AlreadyDoneLabel, LikelyDoneLabel},
			Claim:  &IssueClaimContext{PRNumber: 1464, MergedPR: true, MergedAt: mergedAt},
		}
		if !reconcileAlreadyDoneCheckFailure(context.Background(), c, in, nil) {
			t.Fatal("reconcileAlreadyDoneCheckFailure = false, want true")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if !issueHasLabel(s.removed, AlreadyDoneLabel) || !issueHasLabel(s.removed, LikelyDoneLabel) {
			t.Fatalf("removed labels = %v, want %s and %s", s.removed, AlreadyDoneLabel, LikelyDoneLabel)
		}
		if len(s.comments) != 1 || !strings.Contains(s.comments[0], "https://github.com/o/r/actions/runs/101") || !strings.Contains(s.comments[0], AlreadyDoneCheckFailedMarker(101)) {
			t.Fatalf("comments = %v, want one comment citing failing run 101", s.comments)
		}
	})

	t.Run("keeps hive/already-done when later run passed", func(t *testing.T) {
		postMergePass := fakeWorkflowRun(102, 42, "main", "completed", "success", mergedAt.Add(3*time.Hour), mergedAt.Add(4*time.Hour))
		s := &checkRunTestServer{
			number:       1466,
			body:         issueBody,
			labels:       []string{AlreadyDoneLabel},
			runByID:      map[int64]map[string]any{100: preMergeRun},
			workflowRuns: []map[string]any{postMergePass, preMergeRun},
		}
		c := testClient(t, s.start(t).URL)
		in := IssueStageInput{
			Repo:   "o/r",
			Number: 1466,
			Body:   issueBody,
			Labels: []string{AlreadyDoneLabel},
			Claim:  &IssueClaimContext{PRNumber: 1464, MergedPR: true, MergedAt: mergedAt},
		}
		if reconcileAlreadyDoneCheckFailure(context.Background(), c, in, nil) {
			t.Fatal("reconcileAlreadyDoneCheckFailure = true, want false for green run")
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.removed) != 0 || len(s.comments) != 0 {
			t.Fatalf("unexpected writes for green run: removed=%v comments=%v", s.removed, s.comments)
		}
	})
}

func TestReconcileFailingCheckVerdictClaimsVoidsClaimAndDropsLabel(t *testing.T) {
	mergedAt := time.Date(2026, 12, 11, 4, 52, 0, 0, time.UTC)
	issueBody := "Install set does not resolve.\n\nLast seen: https://github.com/o/r/actions/runs/100"
	preMergeRun := fakeWorkflowRun(100, 42, "main", "completed", "failure", mergedAt.Add(-6*time.Hour), mergedAt.Add(time.Hour))
	postMergeFail := fakeWorkflowRun(101, 42, "main", "completed", "failure", mergedAt.Add(3*time.Hour), mergedAt.Add(4*time.Hour))

	s := &checkRunTestServer{
		number:       1466,
		body:         issueBody,
		labels:       []string{AlreadyDoneLabel, LikelyDoneLabel},
		runByID:      map[int64]map[string]any{100: preMergeRun},
		workflowRuns: []map[string]any{postMergeFail, preMergeRun},
	}
	c := testClient(t, s.start(t).URL)
	ledger := NewClaimLedger(filepath.Join(t.TempDir(), "claims.json"), nil)
	if err := ledger.Record(IssueClaim{
		Repo:       "o/r",
		Issue:      1466,
		PRNumber:   1464,
		PRRepo:     "o/r",
		MergedPR:   true,
		MergedAt:   mergedAt,
		ObservedAt: mergedAt.Add(time.Hour),
		Source:     ClaimSourceVerdict,
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	result := &ActionableResult{
		Issues: IssueResult{
			Items: []Issue{{
				Repo:   "o/r",
				Number: 1466,
				Title:  "Utah install set does not resolve",
				Body:   issueBody,
				Labels: []string{AlreadyDoneLabel, LikelyDoneLabel},
			}},
		},
	}

	if got := ledger.ReconcileFailingCheckVerdictClaims(context.Background(), c, result, nil); got != 1 {
		t.Fatalf("voided = %d, want 1", got)
	}
	if _, ok := ledger.Lookup("o/r", 1466); ok {
		t.Fatal("merged verdict claim must be voided when a later check run fails")
	}
	if issueHasLabel(result.Issues.Items[0].Labels, AlreadyDoneLabel) || issueHasLabel(result.Issues.Items[0].Labels, LikelyDoneLabel) {
		t.Fatalf("in-memory labels still carry done labels: %v", result.Issues.Items[0].Labels)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !issueHasLabel(s.removed, AlreadyDoneLabel) {
		t.Fatalf("removed = %v, want %s", s.removed, AlreadyDoneLabel)
	}
	if len(s.comments) != 1 || !strings.Contains(s.comments[0], "https://github.com/o/r/actions/runs/101") {
		t.Fatalf("comments = %v, want explanation citing failing run 101", s.comments)
	}
}
