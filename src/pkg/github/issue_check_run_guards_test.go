package github

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// actionRunJSON builds a workflow run payload for the issue check-run tests.
func actionRunJSON(id, workflowID int64, status, conclusion string, at time.Time) map[string]any {
	m := map[string]any{
		"id":             id,
		"name":           "Install set check",
		"status":         status,
		"conclusion":     conclusion,
		"html_url":       "https://github.com/o/r/actions/runs/" + jsonInt64String(id),
		"created_at":     at.UTC().Format(time.RFC3339),
		"run_started_at": at.UTC().Format(time.RFC3339),
		"updated_at":     at.Add(time.Minute).UTC().Format(time.RFC3339),
	}
	if workflowID > 0 {
		m["workflow_id"] = workflowID
	}
	return m
}

func actionRunsServer(t *testing.T, run map[string]any, list []map[string]any, listStatus int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/actions/runs/") && !strings.HasSuffix(r.URL.Path, "/runs"):
			if run == nil {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
				return
			}
			_ = json.NewEncoder(w).Encode(run)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/runs"):
			if listStatus != 0 {
				w.WriteHeader(listStatus)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "boom"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "workflow_runs": list})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCheckWorkflowRunSinceGuards(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 11, 5, 0, 0, 0, time.UTC)
	ref := IssueCheckRunRef{Owner: "o", Repo: "r", RunID: 7}

	var nilClient *Client
	if _, err := nilClient.CheckWorkflowRunSince(ctx, ref, time.Time{}); err == nil {
		t.Fatal("nil client must report ErrNoGitHubClient")
	}

	c := testClient(t, "http://127.0.0.1:1")
	out, err := c.CheckWorkflowRunSince(ctx, IssueCheckRunRef{}, time.Time{})
	if err != nil || out.State != IssueCheckRunNone {
		t.Fatalf("empty ref = %+v, %v; want none", out, err)
	}

	srv := actionRunsServer(t, nil, nil, 0)
	if _, err := testClient(t, srv.URL).CheckWorkflowRunSince(ctx, ref, time.Time{}); err == nil {
		t.Fatal("run lookup 404 must surface an error")
	}

	noWorkflow := actionRunJSON(7, 0, "completed", "success", at)
	srv2 := actionRunsServer(t, noWorkflow, nil, 0)
	out, err = testClient(t, srv2.URL).CheckWorkflowRunSince(ctx, ref, at.Add(-time.Hour))
	if err != nil || out.State != IssueCheckRunGreen {
		t.Fatalf("workflow-less run after cutoff = %+v, %v; want green", out, err)
	}
	out, err = testClient(t, srv2.URL).CheckWorkflowRunSince(ctx, ref, at.Add(time.Hour))
	if err != nil || out.State != IssueCheckRunPending {
		t.Fatalf("workflow-less run before cutoff = %+v, %v; want pending", out, err)
	}

	withWorkflow := actionRunJSON(7, 42, "completed", "failure", at)
	srv3 := actionRunsServer(t, withWorkflow, nil, http.StatusInternalServerError)
	if _, err := testClient(t, srv3.URL).CheckWorkflowRunSince(ctx, ref, time.Time{}); err == nil {
		t.Fatal("workflow list failure must surface an error")
	}
	srv4 := actionRunsServer(t, withWorkflow, []map[string]any{actionRunJSON(8, 42, "completed", "success", at.Add(time.Hour))}, 0)
	out, err = testClient(t, srv4.URL).CheckWorkflowRunSince(ctx, ref, time.Time{})
	if err != nil || out.State != IssueCheckRunGreen || out.LatestRunID != 8 {
		t.Fatalf("later green run = %+v, %v; want green run 8", out, err)
	}
}

func TestVerifyIssueCheckRun(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 11, 5, 0, 0, 0, time.UTC)
	body := "Install set does not resolve.\n\nLast seen: https://github.com/o/r/actions/runs/7\n\nThis closes itself on the next green run."
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/12"):
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 12, "state": "open", "body": body})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/actions/runs/"):
			_ = json.NewEncoder(w).Encode(actionRunJSON(7, 42, "completed", "failure", at))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/runs"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"workflow_runs": []map[string]any{
					actionRunJSON(9, 42, "completed", "failure", at.Add(time.Hour)),
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
		}
	}))
	t.Cleanup(srv.Close)

	out, err := testClient(t, srv.URL).VerifyIssueCheckRun(ctx, "o/r", 12, at.Add(-time.Hour))
	if err != nil || out.State != IssueCheckRunFailed || !out.BodySelfCloses || out.LatestRunID != 9 {
		t.Fatalf("verify = %+v, %v; want failed run 9 with self-closing body", out, err)
	}

	if out, err := testClient(t, srv.URL).VerifyIssueCheckRun(ctx, "/", 12, at); err != nil || out.State != IssueCheckRunNone {
		t.Fatalf("empty repo = %+v, %v; want none", out, err)
	}
	var nilClient *Client
	if _, err := nilClient.VerifyIssueCheckRun(ctx, "o/r", 12, at); err == nil {
		t.Fatal("nil client must report ErrNoGitHubClient")
	}
}

func TestDropAlreadyDoneForFailingCheckGuards(t *testing.T) {
	ctx := context.Background()
	out := IssueCheckRunOutcome{State: IssueCheckRunFailed, LatestRunID: 9}

	var nilClient *Client
	if _, err := nilClient.DropAlreadyDoneForFailingCheck(ctx, "o/r", 1, "", out); err == nil {
		t.Fatal("nil client must report ErrNoGitHubClient")
	}
	c := testClient(t, "http://127.0.0.1:1")
	if dropped, err := c.DropAlreadyDoneForFailingCheck(ctx, "/", 1, "", out); err != nil || dropped {
		t.Fatalf("empty repo = %v, %v; want false, nil", dropped, err)
	}

	// The label is absent: nothing is removed, but the heredoc note is still
	// posted so the issue is not silently marked done.
	labels := []string{LikelyDoneLabel}
	var comments []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/issues/12"):
			wire := make([]map[string]any, 0, len(labels))
			for _, l := range labels {
				wire = append(wire, map[string]any{"name": l})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 12, "state": "open", "user": map[string]any{"login": "someone"}, "labels": wire})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
			_ = json.NewEncoder(w).Encode([]any{})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			comments = append(comments, payload.Body)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": len(comments), "body": payload.Body})
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/"):
			labels = nil
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
		}
	}))
	t.Cleanup(srv.Close)
	dropped, err := testClient(t, srv.URL).DropAlreadyDoneForFailingCheck(ctx, "o/r", 12, "", out)
	if err != nil || dropped {
		t.Fatalf("absent label = %v, %v; want false, nil", dropped, err)
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "not marking") || !strings.Contains(comments[0], "run 9") {
		t.Fatalf("comments = %v, want one not-marking note citing run 9", comments)
	}
}

func TestReconcileAlreadyDoneCheckFailureSkips(t *testing.T) {
	ctx := context.Background()
	var logger *slog.Logger
	if reconcileAlreadyDoneCheckFailure(ctx, nil, IssueStageInput{Repo: "o/r", Number: 1}, logger) {
		t.Fatal("nil client must not reconcile")
	}
	c := testClient(t, "http://127.0.0.1:1")
	if reconcileAlreadyDoneCheckFailure(ctx, c, IssueStageInput{Repo: "o/r", Number: 0}, logger) {
		t.Fatal("invalid issue number must not reconcile")
	}
	if reconcileAlreadyDoneCheckFailure(ctx, c, IssueStageInput{Repo: "o/r", Number: 1, Labels: []string{"bug"}}, logger) {
		t.Fatal("issue without the label must not reconcile")
	}
	if reconcileAlreadyDoneCheckFailure(ctx, c, IssueStageInput{Repo: "/", Number: 1, Labels: []string{AlreadyDoneLabel}, Body: "x"}, logger) {
		t.Fatal("empty repo must not reconcile")
	}
	if reconcileAlreadyDoneCheckFailure(ctx, c, IssueStageInput{Repo: "o/r", Number: 1, Labels: []string{AlreadyDoneLabel}, Body: "no run url here"}, logger) {
		t.Fatal("body without a run URL must not reconcile")
	}
}

func TestReconcileFailingCheckVerdictClaimsGuards(t *testing.T) {
	ctx := context.Background()
	var nilLedger *ClaimLedger
	c := testClient(t, "http://127.0.0.1:1")
	result := &ActionableResult{Issues: IssueResult{Items: []Issue{{Repo: "o/r", Number: 1}}}}
	if got := nilLedger.ReconcileFailingCheckVerdictClaims(ctx, c, result, nil); got != 0 {
		t.Fatalf("nil ledger voided = %d, want 0", got)
	}
	ledger := NewClaimLedger(t.TempDir()+"/claims.json", nil)
	if got := ledger.ReconcileFailingCheckVerdictClaims(ctx, nil, result, nil); got != 0 {
		t.Fatalf("nil client voided = %d, want 0", got)
	}
	if got := ledger.ReconcileFailingCheckVerdictClaims(ctx, c, nil, nil); got != 0 {
		t.Fatalf("nil result voided = %d, want 0", got)
	}
	// Issues with no merged verdict claim and no already-done label cost no API calls.
	if got := ledger.ReconcileFailingCheckVerdictClaims(ctx, c, result, nil); got != 0 {
		t.Fatalf("unclaimed issue voided = %d, want 0", got)
	}
}

func TestClaimLedgerDelete(t *testing.T) {
	var nilLedger *ClaimLedger
	if nilLedger.Delete("o/r", 1) {
		t.Fatal("nil ledger delete must be false")
	}
	ledger := NewClaimLedger(t.TempDir()+"/claims.json", nil)
	if ledger.Delete("o/r", 0) || ledger.Delete("", 1) || ledger.Delete("o/r", 1) {
		t.Fatal("invalid or absent delete must be false")
	}
	if err := ledger.Record(IssueClaim{Repo: "o/r", Issue: 1, PRNumber: 2}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if !ledger.Delete("o/r", 1) {
		t.Fatal("present claim must delete")
	}
	if _, ok := ledger.Lookup("o/r", 1); ok {
		t.Fatal("claim must be gone after delete")
	}
}

func TestAwaitsNextGreenRunEmpty(t *testing.T) {
	if AwaitsNextGreenRun("   ") {
		t.Fatal("blank text must not await a run")
	}
	if !AwaitsNextGreenRun("This issue closes itself on the next green build.") {
		t.Fatal("self-closing prose must await a run")
	}
}
