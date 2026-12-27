package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// On 2026-12-27 v6 was red on one dashboard test shard. The `coverage` check
// of every pull request then failed only to say so, while v6's own run
// skipped it, so the hive sent the pull requests back to their authors.
func TestEnrichBaseBranchRedCoversACheckThatOnlyReportsFailedShards(t *testing.T) {
	const exitLine = "Process completed with exit code 1."
	const shardLine = "Failing shard(s): test-sliced. Coverage cannot be scored until every test shard passes; fix the failing test, not the coverage floor."
	annotations := map[string][]string{
		"/repos/acme/widget/check-runs/12/annotations": {exitLine, shardLine},
		"/repos/acme/widget/check-runs/22/annotations": {exitLine, "pkg/github coverage 61.0% is below the 70% floor"},
		"/repos/acme/widget/check-runs/32/annotations": {exitLine, shardLine},
		"/repos/acme/widget/check-runs/33/annotations": {exitLine, "--- FAIL: TestOwn (0.01s)"},
		"/repos/acme/widget/check-runs/42/annotations": {exitLine},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widget/commits/main/check-runs", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "check_runs": []map[string]any{
			{"id": 1, "name": "test (dashboard 5/7)", "status": "completed", "conclusion": "failure", "started_at": "2026-12-27T01:21:00Z"},
			{"id": 2, "name": "coverage", "status": "completed", "conclusion": "skipped", "started_at": "2026-12-27T01:28:00Z"},
		}})
	})
	mux.HandleFunc("/repos/acme/widget/check-runs/", func(w http.ResponseWriter, r *http.Request) {
		var out []map[string]any
		for _, msg := range annotations[strings.TrimSuffix(r.URL.Path, "/")] {
			out = append(out, map[string]any{"annotation_level": "failure", "message": msg})
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("/repos/acme/widget/pulls/", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"filename": "a.go"}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := newTestClient(t, srv, "acme", []string{"widget"})

	mk := func(n int, ids []int64, checks ...string) PullRequest {
		return PullRequest{Repo: "acme/widget", Number: n, BaseRef: "main", BaseSHA: "aaa", CIStatus: "failure",
			FailingChecks: checks, FailingCheckRunIDs: ids}
	}
	const shard = "test (dashboard 5/7)"
	prs := []PullRequest{
		mk(1, []int64{11, 12}, shard, "coverage"),
		mk(2, []int64{21, 22}, shard, "coverage"),
		mk(3, []int64{31, 32, 33}, shard, "coverage", "test (github 1/3)"),
		mk(4, []int64{41, 42}, shard, "coverage"),
	}
	c.enrichBaseBranchRed(context.Background(), prs)

	if want := []string{"coverage", shard}; !reflect.DeepEqual(prs[0].BaseRedChecks, want) || !prs[0].AllFailuresBaseRed() {
		t.Errorf("a coverage check that only reports the base's failing shard is blamed on the PR: BaseRedChecks = %v, want %v", prs[0].BaseRedChecks, want)
	}
	for i, why := range []string{"its own coverage shortfall", "a shard of its own that fails", "a coverage failure with no reason given"} {
		if pr := prs[i+1]; pr.AllFailuresBaseRed() {
			t.Errorf("PR %d has %s and must stay with its author; BaseRedChecks = %v", pr.Number, why, pr.BaseRedChecks)
		}
	}
}
