package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// Three PRs on one base SHA fail job "unit" at the same step while the base
// tip's run of it is still in progress: all three are base red. A fourth
// PR fails a different step, a fifth is on another base SHA, a sixth touches
// a workflow.
func TestEnrichSignatureBaseRed(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget/commits/main/check-runs", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []map[string]any{
			{"id": 1, "name": "unit", "status": "in_progress", "started_at": "2026-12-09T10:00:00Z"},
		}})
	})
	mux.HandleFunc("/repos/acme/widget/actions/jobs/", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:], 10, 64)
		step := "Run go test"
		if id == 104 {
			step = "Set up job"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "name": "unit", "steps": []map[string]any{
			{"name": "Checkout", "conclusion": "success"},
			{"name": step, "conclusion": "failure"},
		}})
	})
	mux.HandleFunc("/repos/acme/widget/pulls/", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		if strings.Contains(r.URL.Path, "/106/") {
			out = append(out, map[string]any{"filename": ".github/workflows/ci.yml"})
		} else {
			out = append(out, map[string]any{"filename": "README.md"})
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})

	mk := func(n int, sha string) PullRequest {
		return PullRequest{Repo: "acme/widget", Number: n, BaseRef: "main", BaseSHA: sha, CIStatus: "failure",
			FailingChecks: []string{"unit"}, FailingCheckRunIDs: []int64{int64(n)}}
	}
	prs := []PullRequest{mk(101, "aaa"), mk(102, "aaa"), mk(103, "aaa"), mk(104, "aaa"), mk(105, "bbb"), mk(106, "aaa")}
	c.enrichBaseBranchRed(context.Background(), prs)

	for _, n := range []int{0, 1, 2} {
		if !reflect.DeepEqual(prs[n].BaseRedChecks, []string{"unit"}) || !prs[n].AllFailuresBaseRed() {
			t.Fatalf("PR %d: BaseRedChecks=%v, want [unit]", prs[n].Number, prs[n].BaseRedChecks)
		}
	}
	for _, n := range []int{3, 4, 5} {
		if len(prs[n].BaseRedChecks) != 0 {
			t.Fatalf("PR %d must stay author-facing, got %v", prs[n].Number, prs[n].BaseRedChecks)
		}
	}
}

// Two PRs are below the threshold, and a green tip answer is never overridden.
func TestEnrichSignatureBaseRedThresholdAndGreenTip(t *testing.T) {
	green := false
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget/commits/main/check-runs", func(w http.ResponseWriter, r *http.Request) {
		run := map[string]any{"id": 1, "name": "unit", "status": "in_progress", "started_at": "2026-12-09T10:00:00Z"}
		if green {
			run = map[string]any{"id": 1, "name": "unit", "status": "completed", "conclusion": "success", "started_at": "2026-12-09T10:00:00Z"}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []map[string]any{run}})
	})
	mux.HandleFunc("/repos/acme/widget/actions/jobs/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "unit", "steps": []map[string]any{{"name": "Run go test", "conclusion": "failure"}}})
	})
	mux.HandleFunc("/repos/acme/widget/pulls/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"filename": "a.go"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})
	mk := func(n int) PullRequest {
		return PullRequest{Repo: "acme/widget", Number: n, BaseRef: "main", BaseSHA: "aaa", CIStatus: "failure",
			FailingChecks: []string{"unit"}, FailingCheckRunIDs: []int64{int64(n)}}
	}
	prs := []PullRequest{mk(1), mk(2)}
	c.enrichBaseBranchRed(context.Background(), prs)
	if len(prs[0].BaseRedChecks)+len(prs[1].BaseRedChecks) != 0 {
		t.Fatalf("two PRs are below min_prs: %v %v", prs[0].BaseRedChecks, prs[1].BaseRedChecks)
	}
	green = true
	prs = []PullRequest{mk(1), mk(2), mk(3)}
	c.enrichBaseBranchRed(context.Background(), prs)
	for _, pr := range prs {
		if len(pr.BaseRedChecks) != 0 {
			t.Fatalf("a green tip is a settled answer; PR %d got %v", pr.Number, pr.BaseRedChecks)
		}
	}
}

// Four PRs on one base SHA fail the AI credit check and the base has no run of
// it: it is each PR's own verdict, never red on the base (#29016). An ordinary
// check failing the same way is still marked.
func TestEnrichSignatureBaseRedSkipsMessageRewriteChecks(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget/commits/main/check-runs", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "check_runs": []map[string]any{}})
	})
	mux.HandleFunc("/repos/acme/widget/actions/jobs/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "name": "job", "steps": []map[string]any{
			{"name": "Check", "conclusion": "failure"},
		}})
	})
	mux.HandleFunc("/repos/acme/widget/pulls/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"filename": "README.md"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})

	var prs []PullRequest
	for n := 201; n <= 204; n++ {
		prs = append(prs, PullRequest{Repo: "acme/widget", Number: n, BaseRef: "main", BaseSHA: "aaa", CIStatus: "failure",
			FailingChecks: []string{AICreditCheck, "unit"}, FailingCheckRunIDs: []int64{int64(n), int64(n)}})
	}
	c.enrichBaseBranchRed(context.Background(), prs)
	for _, pr := range prs {
		if !reflect.DeepEqual(pr.BaseRedChecks, []string{"unit"}) {
			t.Fatalf("PR %d: BaseRedChecks=%v, want [unit] only", pr.Number, pr.BaseRedChecks)
		}
		// No run on the base was read for it, so a tracker may not call the
		// base branch red for the signature rule's mark (#29016).
		if len(pr.BaseRedChecksRunRead) != 0 {
			t.Fatalf("PR %d: BaseRedChecksRunRead=%v, want none", pr.Number, pr.BaseRedChecksRunRead)
		}
	}
}
