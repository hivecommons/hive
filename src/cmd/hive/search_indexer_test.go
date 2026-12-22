package main

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/search"
)

func withSearchIndexDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "search")
	prev := searchIndexDir
	searchIndexDir = dir
	t.Cleanup(func() { searchIndexDir = prev })
	return dir
}

// search.enabled defaults off: no indexer is built and no index directory
// is created (#14635).
func TestNewSearchIndexerDisabledByDefault(t *testing.T) {
	dir := withSearchIndexDir(t)
	for _, cfg := range []*config.Config{nil, {}} {
		ix, err := newSearchIndexer(cfg, nil, nil, slog.Default())
		if err != nil || ix != nil {
			t.Fatalf("newSearchIndexer(disabled) = %v, %v; want nil, nil", ix, err)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("disabled search created %s (stat err %v)", dir, err)
	}
	b := &boot{cfg: &config.Config{}, logger: slog.Default()}
	b.startSearchIndexer()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("startSearchIndexer with search disabled created %s", dir)
	}
}

func TestNewSearchIndexerEnabled(t *testing.T) {
	dir := withSearchIndexDir(t)
	on := true
	cfg := &config.Config{}
	cfg.Project.Org = "o"
	cfg.Project.Repos = []string{"a", "x/b"}
	cfg.Search = config.SearchConfig{Enabled: &on, Retention: 6}
	ix, err := newSearchIndexer(cfg, nil, nil, slog.Default())
	if err != nil || ix == nil {
		t.Fatalf("newSearchIndexer(enabled) = %v, %v", ix, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("index dir not created: %v", err)
	}
	if ix.HomeRepo != "o/a" || ix.RetentionMonths != 6 || ix.StartupBudget <= 0 {
		t.Errorf("indexer = home %q retention %d budget %v", ix.HomeRepo, ix.RetentionMonths, ix.StartupBudget)
	}
	if h := ix.HealthOptions; h.StaleAfter != search.DefaultHealthStaleAfter || h.SecurityDocMaxAge != search.DefaultHealthSecurityDocMaxAge || !maps.Equal(h.Weights, search.DefaultHealthWeights()) {
		t.Errorf("health options = %+v, want search.health defaults", h)
	}
	cfg.Project.PrimaryRepo = "x/b"
	if got := searchHomeRepo(cfg); got != "x/b" {
		t.Errorf("searchHomeRepo = %q, want primary repo", got)
	}
}

// With search on, the dashboard health endpoint is served from the indexer
// (#14638). "search is not enabled" answers 404, never 503 (the hosted Ingress
// swaps 503 bodies for its generic "hive unavailable" page), so both the
// unwired source and a repo with no indexed evidence answer 404; only the
// body distinguishes "no source" from "source wired, nothing indexed yet".
func TestStartSearchIndexerWiresRepoHealth(t *testing.T) {
	withSearchIndexDir(t)
	on := true
	cfg := &config.Config{}
	cfg.Search = config.SearchConfig{Enabled: &on}
	srv := dashboard.NewServer(0, slog.Default())
	srv.RegisterAPI(&dashboard.Dependencies{Config: &config.Config{}})
	get := func() (int, string) {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/repos/o/a/health", nil))
		return rec.Code, rec.Body.String()
	}
	if code, body := get(); code != http.StatusNotFound || !strings.Contains(body, "search is not enabled") {
		t.Fatalf("before wiring: code %d body %q, want 404 search-not-enabled", code, body)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := &boot{cfg: cfg, logger: slog.Default(), ctx: ctx, dashSrv: srv}
	b.startSearchIndexer()
	if code, body := get(); code != http.StatusNotFound || !strings.Contains(body, "no health computed") {
		t.Fatalf("after wiring: code %d body %q, want 404 no-health-computed (source wired)", code, body)
	}
}

// The config package duplicates the search package's health defaults so
// that search.health documents them without importing pkg/search; keep the
// two copies from drifting (#14638).
func TestSearchHealthDefaultsMatchConfig(t *testing.T) {
	if config.DefaultSearchHealthStaleAfter != search.DefaultHealthStaleAfter {
		t.Errorf("stale_after: config %v, search %v", config.DefaultSearchHealthStaleAfter, search.DefaultHealthStaleAfter)
	}
	if config.DefaultSearchHealthSecurityDocMaxAge != search.DefaultHealthSecurityDocMaxAge {
		t.Errorf("security_doc_max_age: config %v, search %v", config.DefaultSearchHealthSecurityDocMaxAge, search.DefaultHealthSecurityDocMaxAge)
	}
	if !maps.Equal(config.DefaultSearchHealthWeights, search.DefaultHealthWeights()) {
		t.Errorf("weights: config %v, search %v", config.DefaultSearchHealthWeights, search.DefaultHealthWeights())
	}
}

// The started indexer's backend is what the dashboard's GET /api/search
// reads (#14637).
func TestStartSearchIndexerWiresDashboardBackend(t *testing.T) {
	withSearchIndexDir(t)
	on := true
	cfg := &config.Config{}
	cfg.Project.Repos = []string{"o/a"}
	cfg.Search = config.SearchConfig{Enabled: &on}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b := &boot{cfg: cfg, ctx: ctx, logger: slog.Default(), dashSrv: dashboard.NewServer(0, slog.Default())}
	b.startSearchIndexer()
	defer b.preShutdownHooks.run(slog.Default())
	if b.dashSrv.SearchBackend() == nil {
		t.Fatal("startSearchIndexer did not wire the dashboard search backend")
	}
}
