package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

func TestMixedForgeIssueStages(t *testing.T) {
	t.Setenv(forgejoTestTokenEnv, forgejoTestToken)
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		call := r.Method + " " + r.URL.Path
		requests = append(requests, call)
		switch call {
		case "GET /api/v1/repos/acme/widgets/issues/7":
			fmt.Fprint(w, `{"number":7,"state":"open","created_at":"2026-01-02T03:04:05Z","labels":[{"id":42,"name":"stage/020-claimed"},{"id":19,"name":"keep"}]}`)
		case "DELETE /api/v1/repos/acme/widgets/issues/7/labels/42":
			w.WriteHeader(http.StatusNoContent)
		case "POST /api/v1/repos/acme/widgets/issues/7/labels":
			fmt.Fprint(w, `[{"name":"stage/010-actionable"},{"name":"keep"}]`)
		default:
			t.Errorf("unexpected forge request: %s", call)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := mixedHiveConfig(srv.URL)
	cfg.Governor.WorkSource.RunStages = true
	result := &github.ActionableResult{Issues: github.IssueResultFromItems([]github.Issue{
		{Repo: "widgets", Number: 7},
		{Repo: "widgets", Number: 8, SourceType: "github_projects"},
		{Repo: "gh-repo", Number: 9},
	}), Hold: github.HoldResult{Items: []github.HoldItem{
		{Repo: "widgets", Type: "pr", Number: 10, Labels: []string{"hold", "stage/050-review-pending"}},
	}}}
	gh := fakeGitHubClient(t)
	gh.SetWritebackGate(writeback.New(cfg.WritebackPolicy(), cfg.WritebackGateDeps(), ""))
	logger := discardLogger()
	stageEngineReconciler(cfg, gh, logger)
	store := stagelabels.NewStore("", nil)
	r := gh.StageReconciler(store, stageEngineOptions(cfg, logger), logger)
	run := func() {
		t.Helper()
		if err := reconcileForgeIssueStages(t.Context(), cfg, result, r, store); err != nil {
			t.Fatal(err)
		}
	}
	enabled := false
	cfg.Governor.Labels.Stage.Enabled = &enabled
	run()
	enabled = true
	cfg.Governor.Labels.Stage.Engine.Mode = "shadow"
	run()
	cfg.Governor.Labels.Stage.Engine.Mode = "enforce"
	result.StaleRepos = []string{"widgets"}
	run()
	mu.Lock()
	if len(requests) != 0 {
		t.Errorf("disabled, shadow or stale pass made forge requests: %v", requests)
	}
	mu.Unlock()

	result.StaleRepos = nil
	// No opt-in: the item is re-read, but even its stale stage is not removed.
	run()
	mu.Lock()
	if !slices.Equal(requests, []string{"GET /api/v1/repos/acme/widgets/issues/7"}) {
		t.Errorf("write-back gate refusal made requests %v", requests)
	}
	requests = nil
	mu.Unlock()
	level := writeback.DefaultMinLevel
	cfg.ACMMLevel = &level
	cfg.Review.RequireLabels = []string{"keep"}
	run()
	mu.Lock()
	defer mu.Unlock()
	want := []string{
		"GET /api/v1/repos/acme/widgets/issues/7",
		"DELETE /api/v1/repos/acme/widgets/issues/7/labels/42",
		"POST /api/v1/repos/acme/widgets/issues/7/labels",
	}
	if !slices.Equal(requests, want) {
		t.Errorf("forge requests = %v, want %v", requests, want)
	}
	key := "forgejo:acme/widgets#7"
	if rec, ok := store.Get(key); !ok || rec.Stage != stagelabels.Actionable {
		t.Errorf("source-qualified stage record: %+v, found %t", rec, ok)
	}
}
