package dashboard

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The per-repo quality-coverage section (per_repo_coverage.go): one row per
// watched repo, measured from the repo's own reporting, judged against the
// 85% floor, with the last-measured date visible. These tests pin the three
// halves that can break silently: the job-log shapes every org repo's CI
// prints, the fail-soft collection (a repo nothing could read is "no coverage
// reporting", never a fake number), and the payload assembly.

// TestCoverageTotalFromLog pins every coverage-statement shape the org's
// repos print in CI job logs (buzzsaw, dibs, hive-demo, quorum, hotshot,
// docs, rationguard), including the timestamp and ANSI wrappers GitHub puts
// around them. A repo changing its CI output is the silent failure this
// catches: the collector would report "no coverage reporting" for a repo
// that does measure coverage.
func TestCoverageTotalFromLog(t *testing.T) {
	cases := []struct {
		name string
		log  string
		want float64
	}{
		{
			name: "buzzsaw step-summary echo",
			log:  "2026-12-30T14:37:36.9094862Z Total statement coverage (measured): 81.3%\n",
			want: 81.3,
		},
		{
			name: "dibs total coverage line",
			log:  "2026-12-30T13:51:40.001Z total coverage: 99.0%\n",
			want: 99.0,
		},
		{
			name: "hive-demo go tool cover total",
			log:  "2026-12-30T01:51:51.7196281Z total:\t\t\t\t(statements)\t52.6%\n",
			want: 52.6,
		},
		{
			name: "quorum jest summary prefers lines",
			log:  "2026-12-30T14:39:52.7223174Z lines: 98.71%\n2026-12-30T14:39:52.7224409Z statements: 98.56%\n",
			want: 98.71,
		},
		{
			name: "hotshot pytest TOTAL row",
			log:  "2026-12-30T14:53:48.5430450Z TOTAL                                          559                 8    98.57%         202                 4    98.02%\n",
			want: 98.57,
		},
		{
			name: "docs vitest all-files row takes the lines column",
			log:  "2026-12-30T14:48:50.5594078Z -------------------|---------|----------|---------|---------|-------------------\n2026-12-30T14:48:50.5602774Z All files          |   99.24 |    97.16 |     100 |   99.78 |\n",
			want: 99.78,
		},
		{
			name: "rationguard node all-files row takes the lines column",
			log:  "2026-12-30T14:49:29.5299487Z ℹ all files       |  99.82 |    97.18 |  100.00 |\n",
			want: 99.82,
		},
		{
			name: "ANSI codes around the figure",
			log:  "2026-12-30T14:48:50.5602774Z \x1b[36;1mtotal coverage: 91.5%\x1b[0m\n",
			want: 91.5,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, detail := coverageTotalFromLog(tc.log)
			if got == nil {
				t.Fatalf("no total parsed from %q", tc.log)
			}
			if *got != tc.want {
				t.Errorf("coverage = %v, want %v", *got, tc.want)
			}
			if strings.TrimSpace(detail) == "" {
				t.Errorf("detail naming the parsed source is empty")
			}
		})
	}
	if got, _ := coverageTotalFromLog("go test ran fine\nno numbers here\n"); got != nil {
		t.Errorf("log without a coverage statement parsed %v", *got)
	}
}

// TestCoveragePackagesFromLog: a repo whose CI prints only per-package go
// test figures (crux) yields the package list whose minimum the collector
// reports — the same figure the repo's per-package floors gate.
func TestCoveragePackagesFromLog(t *testing.T) {
	log := "2026-12-30T14:42:34.7312804Z ok  \tgithub.com/hivecommons/crux\t3.319s\tcoverage: 97.2% of statements\n" +
		"2026-12-30T14:41:23.0198890Z ok  \tgithub.com/hivecommons/crux/agent/sessionbackend\t27.35s\tcoverage: 78.1% of statements\n" +
		"2026-12-30T14:43:38.3936995Z ok  \tgithub.com/hivecommons/crux/agent\t161.401s\tcoverage: 89.7% of statements\n"
	got := coveragePackagesFromLog(log)
	if len(got) != 3 {
		t.Fatalf("packages = %v, want 3 figures", got)
	}
	weakest := got[0]
	for _, p := range got[1:] {
		if p < weakest {
			weakest = p
		}
	}
	if weakest != 78.1 {
		t.Errorf("weakest package = %v, want 78.1", weakest)
	}
	if total, _ := coverageTotalFromLog(log); total != nil {
		t.Errorf("per-package-only log must not parse as a total, got %v", *total)
	}
}

// TestPerRepoMeasuredEntry pins the staleness stamp: a figure older than the
// window keeps its value but is marked "stale", so the dashboard shows the
// date rather than silently trusting it.
func TestPerRepoMeasuredEntry(t *testing.T) {
	fresh := perRepoMeasuredEntry(91.5, time.Now().Add(-time.Hour), "https://ci/run", "detail")
	if fresh["status"] != "ok" || fresh["coverage"] != 91.5 {
		t.Fatalf("fresh entry = %v", fresh)
	}
	if _, ok := fresh["lastMeasured"]; !ok {
		t.Errorf("fresh entry carries no lastMeasured")
	}
	old := perRepoMeasuredEntry(91.5, time.Now().Add(-perRepoCoverageStaleWindow-time.Hour), "https://ci/run", "")
	if old["status"] != "stale" {
		t.Errorf("old entry status = %v, want stale", old["status"])
	}
	if old["coverage"] != 91.5 {
		t.Errorf("stale entry must keep its value, got %v", old["coverage"])
	}
}

// TestPerRepoPrimaryEntry: the primary repo's row is the badge measurement,
// and an unreadable badge is an honest unknown that names the pipeline
// (#28644), never a fabricated figure.
func TestPerRepoPrimaryEntry(t *testing.T) {
	ok := perRepoPrimaryEntry(89, true)
	if ok["coverage"] != 89.0 || ok["status"] != "ok" || ok["source"] != qualityCoverageSource {
		t.Fatalf("measured primary entry = %v", ok)
	}
	unknown := perRepoPrimaryEntry(0, false)
	if _, present := unknown["coverage"]; present {
		t.Errorf("unknown primary entry must omit coverage, got %v", unknown["coverage"])
	}
	if unknown["status"] != "unknown" {
		t.Errorf("unknown primary entry status = %v", unknown["status"])
	}
	if reason, _ := unknown["reason"].(string); !strings.Contains(reason, "#28644") {
		t.Errorf("unknown primary reason should name the badge pipeline issue, got %q", reason)
	}
}

// TestCollectPerRepoCoverage drives the whole collection through collect():
// the primary repo from the badge, another watched repo from codecov, and a
// repo nothing could read as an honest unknown. The codecov API is stood in
// for by a local server (codecovBaseURL); with no GitHub client the CI path
// fails soft, which is the deployed behaviour for repos the App client
// cannot read.
func TestCollectPerRepoCoverage(t *testing.T) {
	badge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"message": "89%"}`))
	}))
	defer badge.Close()
	codecov := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hivecommons/repos/forager" {
			_, _ = w.Write([]byte(`{"totals": {"coverage": 91.54}, "updatestamp": "2026-12-29T22:53:42.827853Z"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer codecov.Close()

	mc := &MetricsCollector{
		badgeURL:       badge.URL,
		codecovBaseURL: codecov.URL,
		metrics:        make(map[string]any),
		logger:         covBLogger(),
	}
	mc.scopeMu.Lock()
	mc.org = "hivecommons"
	mc.repo = "hive"
	mc.repos = []string{"forager", "buzzsaw", "hive-demo"}
	mc.scopeMu.Unlock()
	mc.collect(context.Background())

	quality, ok := mc.Get()[qualityAgentName].(map[string]any)
	if !ok {
		t.Fatalf("collect did not publish %q metrics", qualityAgentName)
	}
	perRepo, ok := quality[perRepoCoverageKey].(map[string]any)
	if !ok {
		t.Fatalf("collect did not publish %q: %v", perRepoCoverageKey, quality)
	}
	primary, ok := perRepo["hive"].(map[string]any)
	if !ok || primary["coverage"] != 89.0 {
		t.Errorf("primary repo row = %v, want the badge's 89", perRepo["hive"])
	}
	forager, ok := perRepo["forager"].(map[string]any)
	if !ok || forager["coverage"] != 91.54 {
		t.Errorf("forager row = %v, want codecov's 91.54", perRepo["forager"])
	}
	if forager["source"] != "codecov.io" {
		t.Errorf("forager source = %v, want codecov.io", forager["source"])
	}
	if _, ok := forager["lastMeasured"]; !ok {
		t.Errorf("forager row carries no lastMeasured")
	}
	unknown, ok := perRepo["hive-demo"].(map[string]any)
	if !ok {
		t.Fatalf("hive-demo row missing: %v", perRepo)
	}
	if _, present := unknown["coverage"]; present {
		t.Errorf("unreadable repo must have no coverage figure, got %v", unknown["coverage"])
	}
	if unknown["status"] != "unknown" {
		t.Errorf("unreadable repo status = %v, want unknown", unknown["status"])
	}
	if reason, _ := unknown["reason"].(string); reason == "" {
		t.Errorf("unreadable repo must carry a reason")
	}
}

// TestCollectPerRepoCoverageServesCacheWithinInterval: the scan walks every
// watched repo's CI, so it must not repeat on each five-minute collect — a
// fresh scan serves from cache, and the primary repo's badge reading still
// refreshes.
func TestCollectPerRepoCoverageServesCacheWithinInterval(t *testing.T) {
	calls := 0
	codecov := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"totals": {"coverage": 91.54}, "updatestamp": "2026-12-29T22:53:42Z"}`))
	}))
	defer codecov.Close()

	mc := &MetricsCollector{
		codecovBaseURL: codecov.URL,
		metrics:        make(map[string]any),
		logger:         covBLogger(),
	}
	mc.scopeMu.Lock()
	mc.org = "hivecommons"
	mc.repo = "hive"
	mc.repos = []string{"forager"}
	mc.scopeMu.Unlock()

	first := mc.collectPerRepoCoverage(context.Background(), 0, false)
	if calls != 1 {
		t.Fatalf("first scan made %d codecov calls, want 1", calls)
	}
	second := mc.collectPerRepoCoverage(context.Background(), 0, false)
	if calls != 1 {
		t.Errorf("second collect within the refresh interval rescanned (%d calls), want the cache", calls)
	}
	if first["forager"] == nil || second["forager"] == nil {
		t.Fatalf("forager row missing: %v / %v", first, second)
	}
	// The primary row follows the badge reading of each collect, not the cache.
	if primary, _ := second["hive"].(map[string]any); primary == nil || primary["status"] != "unknown" {
		t.Errorf("primary row should follow this collect's failed badge reading, got %v", second["hive"])
	}
}

// TestBuildPerRepoCoverage pins the payload assembly: every watched repo
// keeps a row, the target defaults to the 85% floor, numbers that round-trip
// the metrics disk cache (float64 / json.Number) still read, an unmeasured
// repo carries its reason instead of a figure, and a last-good figure the
// fail-soft path keeps serving is re-stamped "stale" at assembly once it
// ages past the window — the entry's own stamp was judged when it was
// measured, so the payload is where the flip has to happen.
func TestBuildPerRepoCoverage(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Org = "hivecommons"
	agentMetrics := map[string]any{
		qualityAgentName: map[string]any{
			perRepoCoverageKey: map[string]any{
				"hive": map[string]any{
					"coverage":     89.6,
					"status":       "ok",
					"source":       qualityCoverageSource,
					"lastMeasured": "2026-12-30T14:00:00Z",
				},
				"buzzsaw": map[string]any{
					"coverage": json.Number("81.3"),
					"status":   "ok",
					"source":   "https://github.com/hivecommons/buzzsaw/actions/runs/1",
				},
				"quorum": map[string]any{
					"coverage":     98.7,
					"status":       "ok",
					"source":       "codecov.io",
					"lastMeasured": "2026-11-01T00:00:00Z",
				},
				"colony": map[string]any{
					"status": "unknown",
					"reason": "no coverage statement found in the latest CI runs' job logs",
				},
			},
		},
	}
	got := buildPerRepoCoverage(agentMetrics, cfg)
	if got == nil {
		t.Fatal("perRepoCoverage payload missing")
	}
	if len(got) != 4 {
		t.Fatalf("payload rows = %d, want 4", len(got))
	}
	hive := got["hive"]
	if hive.Coverage == nil || *hive.Coverage != 89.6 || hive.Target != 85 || hive.LastMeasured != "2026-12-30T14:00:00Z" {
		t.Errorf("hive row = %+v", hive)
	}
	buzzsaw := got["buzzsaw"]
	if buzzsaw.Coverage == nil || *buzzsaw.Coverage != 81.3 {
		t.Errorf("buzzsaw row (json.Number) = %+v", buzzsaw)
	}
	quorum := got["quorum"]
	if quorum.Coverage == nil || *quorum.Coverage != 98.7 || quorum.LastMeasured != "2026-11-01T00:00:00Z" {
		t.Errorf("aged row = %+v, want the figure and date kept", quorum)
	}
	if quorum.Status != "stale" {
		t.Errorf("aged row status = %q, want stale re-stamped at assembly", quorum.Status)
	}
	colony := got["colony"]
	if colony.Coverage != nil {
		t.Errorf("unmeasured row must carry no figure, got %v", *colony.Coverage)
	}
	if colony.Status != "unknown" || colony.Reason == "" {
		t.Errorf("unmeasured row = %+v", colony)
	}
	if buildPerRepoCoverage(map[string]any{qualityAgentName: map[string]any{}}, cfg) != nil {
		t.Errorf("no per-repo metrics must hide the section")
	}
}

// TestPerRepoMergeUnscanned: a walk cut short mid-scan must not blank the
// repos after the break — each keeps its last-good cached entry until the
// next full scan — while a repo removed from the watched list is not
// resurrected and the primary row is never taken from the cache.
func TestPerRepoMergeUnscanned(t *testing.T) {
	scan := map[string]any{
		"forager": map[string]any{"coverage": 91.54, "status": "ok"},
	}
	cached := map[string]any{
		"forager": map[string]any{"coverage": 70.1, "status": "ok"},
		"buzzsaw": map[string]any{"coverage": 81.3, "status": "ok"},
		"hive":    map[string]any{"coverage": 89.6, "status": "ok"},
		"retired": map[string]any{"coverage": 50.0, "status": "ok"},
	}
	watched := []string{"hive", "forager", "buzzsaw"}
	perRepoMergeUnscanned(scan, cached, watched, "hive")
	if got, _ := scan["forager"].(map[string]any); got == nil || got["coverage"] != 91.54 {
		t.Errorf("freshly scanned repo = %v, want the scan's own figure", scan["forager"])
	}
	if got, _ := scan["buzzsaw"].(map[string]any); got == nil || got["coverage"] != 81.3 {
		t.Errorf("unscanned repo = %v, want the last-good cached figure", scan["buzzsaw"])
	}
	if _, have := scan["hive"]; have {
		t.Errorf("primary row must come from this collect's badge reading, not the cache")
	}
	if _, have := scan["retired"]; have {
		t.Errorf("repo removed from the watched list must not be resurrected")
	}
	// A first scan with nothing cached merges nothing and harms no one.
	fresh := map[string]any{"forager": map[string]any{"coverage": 91.54, "status": "ok"}}
	perRepoMergeUnscanned(fresh, nil, watched, "hive")
	if len(fresh) != 1 {
		t.Errorf("merge against a nil cache changed the scan: %v", fresh)
	}
}

// TestCollectPerRepoCoverageKeepsUnscannedReposOnInterruptedWalk drives the
// real walk into the break: forager measures fresh from codecov, the context
// ends while the next repo (quorum) is probed, and buzzsaw — never visited —
// must still keep its last-good cached figure rather than vanishing for a
// refresh interval.
//
// The break is ordered, not timed, so no sleep is involved: the walk is
// single-threaded, so quorum's codecov probe only happens once forager's
// measurement has fully completed — cancelling there cannot race forager's
// response read. Every path out of quorum's probe (the aborted request or the
// 404 both end in "nothing could be read", and quorum has nothing cached)
// falls through to the pause, which sees the done context and breaks the walk
// before buzzsaw. Quorum's own row is whichever of unknown/measured the
// cancelled probe leaves behind and is deliberately not asserted; the promise
// under test is buzzsaw's kept figure.
func TestCollectPerRepoCoverageKeepsUnscannedReposOnInterruptedWalk(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	codecov := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hivecommons/repos/forager":
			_, _ = w.Write([]byte(`{"totals": {"coverage": 91.54}, "updatestamp": "2026-12-29T22:53:42Z"}`))
		case "/hivecommons/repos/quorum":
			// Forager's measurement is complete (the walk moved on), so this
			// is the safe moment to end the context — mid-probe, with the
			// pause after quorum the point where the walk observes it.
			cancel()
			w.WriteHeader(http.StatusNotFound)
		case "/hivecommons/repos/buzzsaw":
			t.Error("buzzsaw was probed: the walk must break at the paused, cancelled context before it")
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer codecov.Close()

	mc := &MetricsCollector{
		codecovBaseURL: codecov.URL,
		metrics:        make(map[string]any),
		logger:         covBLogger(),
	}
	mc.scopeMu.Lock()
	mc.org = "hivecommons"
	mc.repo = "hive"
	mc.repos = []string{"forager", "quorum", "buzzsaw"}
	mc.scopeMu.Unlock()
	mc.perRepoCovMu.Lock()
	mc.perRepoCov = map[string]any{
		"buzzsaw": map[string]any{"coverage": 81.3, "status": "ok", "source": "https://ci/buzzsaw"},
	}
	mc.perRepoCovAt = time.Now().Add(-2 * perRepoCoverageRefreshInterval())
	mc.perRepoCovMu.Unlock()

	got := mc.collectPerRepoCoverage(ctx, 0, false)
	forager, _ := got["forager"].(map[string]any)
	if forager == nil || forager["coverage"] != 91.54 {
		t.Fatalf("forager row = %v, want the fresh codecov figure", got["forager"])
	}
	buzzsaw, _ := got["buzzsaw"].(map[string]any)
	if buzzsaw == nil || buzzsaw["coverage"] != 81.3 {
		t.Fatalf("buzzsaw row = %v, want the last-good cached figure kept for the unscanned repo", got["buzzsaw"])
	}
}

// TestCollectPerRepoCoverageStopsAtScanBudget: the scan runs inline on the
// collect goroutine, so it carries an overall deadline — a repo whose probes
// never answer must not hold the walk (and the five-minute collect) hostage.
// The walk stops when the budget ends: the repo mid-probe reports unknown,
// and the repos after it keep their last-good entries without being probed.
func TestCollectPerRepoCoverageStopsAtScanBudget(t *testing.T) {
	t.Setenv(perRepoCoverageScanBudgetEnv, "500ms")
	codecov := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/hivecommons/repos/forager":
			_, _ = w.Write([]byte(`{"totals": {"coverage": 91.54}, "updatestamp": "2026-12-29T22:53:42Z"}`))
		case "/hivecommons/repos/quorum":
			// Hold the probe open until the scan budget ends it mid-request;
			// the failed read is the fail-soft path, not an error.
			<-r.Context().Done()
			w.WriteHeader(http.StatusNotFound)
		case "/hivecommons/repos/buzzsaw":
			t.Error("buzzsaw was probed: the walk must stop at the spent budget before it")
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer codecov.Close()

	mc := &MetricsCollector{
		codecovBaseURL: codecov.URL,
		metrics:        make(map[string]any),
		logger:         covBLogger(),
	}
	mc.scopeMu.Lock()
	mc.org = "hivecommons"
	mc.repo = "hive"
	mc.repos = []string{"forager", "quorum", "buzzsaw"}
	mc.scopeMu.Unlock()
	mc.perRepoCovMu.Lock()
	mc.perRepoCov = map[string]any{
		"buzzsaw": map[string]any{"coverage": 81.3, "status": "ok", "source": "https://ci/buzzsaw"},
	}
	mc.perRepoCovAt = time.Now().Add(-2 * perRepoCoverageRefreshInterval())
	mc.perRepoCovMu.Unlock()

	got := mc.collectPerRepoCoverage(context.Background(), 0, false)
	forager, _ := got["forager"].(map[string]any)
	if forager == nil || forager["coverage"] != 91.54 {
		t.Fatalf("forager row = %v, want the codecov figure read before the budget ends", got["forager"])
	}
	quorum, _ := got["quorum"].(map[string]any)
	if quorum == nil || quorum["status"] != "unknown" {
		t.Fatalf("quorum row = %v, want the fail-soft unknown for the probe the budget cut short", got["quorum"])
	}
	buzzsaw, _ := got["buzzsaw"].(map[string]any)
	if buzzsaw == nil || buzzsaw["coverage"] != 81.3 {
		t.Fatalf("buzzsaw row = %v, want the last-good cached figure kept for the repo past the budget", got["buzzsaw"])
	}
}

// TestCollectPerRepoCoverageKeepsLastGoodAcrossFailedRescan: a repo whose
// re-scan cannot read anything (codecov 404, no GitHub client for CI logs)
// keeps its last-good figure — the fail-soft promise the section's honesty
// rests on.
func TestCollectPerRepoCoverageKeepsLastGoodAcrossFailedRescan(t *testing.T) {
	codecov := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer codecov.Close()

	mc := &MetricsCollector{
		codecovBaseURL: codecov.URL,
		metrics:        make(map[string]any),
		logger:         covBLogger(),
	}
	mc.scopeMu.Lock()
	mc.org = "hivecommons"
	mc.repo = "hive"
	mc.repos = []string{"forager"}
	mc.scopeMu.Unlock()
	mc.perRepoCovMu.Lock()
	mc.perRepoCov = map[string]any{
		"forager": map[string]any{"coverage": 91.54, "status": "ok", "source": "codecov.io"},
	}
	mc.perRepoCovAt = time.Now().Add(-2 * perRepoCoverageRefreshInterval())
	mc.perRepoCovMu.Unlock()

	got := mc.collectPerRepoCoverage(context.Background(), 0, false)
	forager, _ := got["forager"].(map[string]any)
	if forager == nil || forager["coverage"] != 91.54 || forager["status"] != "ok" {
		t.Fatalf("forager row = %v, want the last-good figure kept across the failed re-scan", got["forager"])
	}
}

// TestPerRepoReposOrder: measured repos weakest-first, unmeasured repos
// last — the section leads with what is furthest below the floor and closes
// with the gaps.
func TestPerRepoReposOrder(t *testing.T) {
	rows := map[string]FrontendPerRepoCoverage{
		"quorum":  {Coverage: ptrFloat(98.7)},
		"buzzsaw": {Coverage: ptrFloat(81.3)},
		"crux":    {Coverage: ptrFloat(78.1)},
		"colony":  {},
		"pluk":    {},
	}
	got := perRepoReposOrder(rows)
	want := []string{"crux", "buzzsaw", "quorum", "colony", "pluk"}
	if len(got) != len(want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

// TestPerRepoCoverageUIRendersThroughRealDashboardJS runs the per-repo
// section's pure functions out of the real index.html in node, the same way
// the quality coverage card is executed: an unmeasured repo renders "no
// coverage reporting", the floor colours come through as data-state, and the
// rows order weakest-first with the date visible.
func TestPerRepoCoverageUIRendersThroughRealDashboardJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: per-repo coverage rendering was not executed")
	}
	html := indexHTML(t)
	var script strings.Builder
	script.WriteString(`
const window = { _lastStatus: { perRepoCoverage: {
  hive: { coverage: 89.6, target: 85, status: 'ok', source: 'coverage badge' },
  buzzsaw: { coverage: 81.3, target: 85, status: 'ok', source: 'ci' },
  crux: { coverage: 78.1, target: 85, status: 'ok', source: 'ci' },
  colony: { status: 'unknown', reason: 'no coverage statement found', target: 85 },
  hive2: { coverage: 80.1, target: 85, status: 'stale', lastMeasured: '2026-11-01T00:00:00Z' },
  pluk: { coverage: 70.2, target: 90, status: 'ok', source: 'ci' },
  forager: { coverage: 91.5, target: 85, status: 'ok', source: 'hive-coverage.json from the hive-coverage branch (go test -cover)', lastMeasured: '2026-12-30T12:00:00Z' }
} } };
function esc(s) { return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])); }
`)
	for _, name := range []string{"perRepoCoverageRows", "perRepoCoverageState", "perRepoCoverageValue", "perRepoCoverageSubline", "perRepoCoverageTitle", "perRepoCoverageTileHTML", "renderOverviewPerRepoCoverage"} {
		script.WriteString(jsFunc(t, html, name))
		script.WriteByte('\n')
	}
	script.WriteString(`
const rows = perRepoCoverageRows();
const section = renderOverviewPerRepoCoverage();
process.stdout.write(JSON.stringify({ rows: rows.map(r => ({repo: r.repo, state: perRepoCoverageState(r), value: perRepoCoverageValue(r), subline: perRepoCoverageSubline(r)})), section, foragerTitle: perRepoCoverageTitle(rows.find(r => r.repo === 'forager')) }));
`)
	out, err := exec.Command(node, "-e", script.String()).CombinedOutput()
	if err != nil {
		t.Fatalf("node render failed: %v\n%s", err, strings.TrimSpace(string(out)))
	}
	var got struct {
		Rows         []struct{ Repo, State, Value, Subline string }
		Section      string
		ForagerTitle string
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode render output: %v\n%s", err, out)
	}
	byRepo := map[string]struct{ Repo, State, Value, Subline string }{}
	for _, r := range got.Rows {
		byRepo[r.Repo] = r
	}
	if s := byRepo["crux"]; s.State != "danger" || s.Value != "78.1%" {
		t.Errorf("crux row = %+v, want danger below the floor", s)
	}
	if s := byRepo["buzzsaw"]; s.State != "warn" {
		t.Errorf("buzzsaw row = %+v, want warn within 5 points below the floor", s)
	}
	if s := byRepo["hive"]; s.State != "success" || s.Value != "89.6%" {
		t.Errorf("hive row = %+v, want success", s)
	}
	if s := byRepo["colony"]; s.State != "none" || s.Value != "—" || s.Subline != "no coverage reporting" {
		t.Errorf("colony row = %+v, want none / — / no coverage reporting", s)
	}
	if s := byRepo["hive2"]; s.Subline != "measured 2026-11-01" {
		t.Errorf("hive2 row subline = %q, want the last-measured date", s.Subline)
	}
	// A contract-sourced row surfaces the measuring tool through its source:
	// the tooltip is where a reader sees what produced the figure.
	if !strings.Contains(got.ForagerTitle, "source: hive-coverage.json from the hive-coverage branch (go test -cover)") {
		t.Errorf("forager title = %q, want the contract source with its tool surfaced", got.ForagerTitle)
	}
	if s := byRepo["forager"]; s.State != "success" || s.Subline != "measured 2026-12-30" {
		t.Errorf("forager row = %+v, want success with the contract's last-measured date", s)
	}
	// Weakest measured first, unmeasured last.
	order := make([]string, 0, len(got.Rows))
	for _, r := range got.Rows {
		order = append(order, r.Repo)
	}
	want := "pluk,crux,hive2,buzzsaw,hive,forager,colony" // 70.2 < 78.1 < 80.1 < 81.3 < 89.6 < 91.5, unmeasured last
	if strings.Join(order, ",") != want {
		t.Errorf("row order = %v, want %v", order, want)
	}
	// The subtitle renders the rows' target, not a hardcoded 85: pluk leads
	// the sorted rows carrying a 90 floor, so the header must say floor 90%.
	for _, want := range []string{"Quality coverage by repo", "no coverage reporting", `data-coverage-state="danger"`, `data-coverage-state="success"`, "stale", "measured 2026-11-01", "6 of 7 measured", "floor 90%", "overview-kpi-coverage"} {
		if !strings.Contains(got.Section, want) {
			t.Errorf("section render missing %q: %s", want, got.Section)
		}
	}
}

// TestCollectPerRepoCoverageMeasuresFromCIJobLogs drives the CI-log walk —
// the measurement path for repos that do not upload to codecov — through a
// GitHub API stood in for by a local server (NewClientForTest): the repo's
// default branch, the configured workflows tried in order (ci.yml answers
// 404 for buzzsaw, so vitest.yml measures), pull_request-event and failed
// runs skipped, the failed job skipped, the log read through the redirect
// link GitHub's logs endpoint hands out, and a repo whose CI prints only
// per-package figures reporting its weakest package. The codecov probe is
// tried first and falls through on 404, never reaching the network.
func TestCollectPerRepoCoverageMeasuresFromCIJobLogs(t *testing.T) {
	measured := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	codecovProbes := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		// The hive-coverage contract probe: neither repo publishes one to the
		// conventional branch, so both fall through to the fallbacks.
		case "/repos/hivecommons/buzzsaw/contents/hive-coverage.json",
			"/repos/hivecommons/crux/contents/hive-coverage.json":
			w.WriteHeader(http.StatusNotFound)
		// codecov's public per-repo totals, stood in for by the same server:
		// neither repo uploads there, so both fall through to the CI walk.
		case "/hivecommons/repos/buzzsaw", "/hivecommons/repos/crux":
			codecovProbes++
			w.WriteHeader(http.StatusNotFound)
		case "/repos/hivecommons/buzzsaw", "/repos/hivecommons/crux":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"default_branch": "main"}`))
		// buzzsaw has no ci.yml workflow: the ordered walk falls through to
		// vitest.yml.
		case "/repos/hivecommons/buzzsaw/actions/workflows/ci.yml/runs":
			http.NotFound(w, r)
		case "/repos/hivecommons/buzzsaw/actions/workflows/vitest.yml/runs":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"total_count": 3, "workflow_runs": [
				{"id": 100, "event": "pull_request", "conclusion": "success", "html_url": "https://github.com/hivecommons/buzzsaw/actions/runs/100", "updated_at": %q},
				{"id": 101, "event": "push", "conclusion": "failure", "html_url": "https://github.com/hivecommons/buzzsaw/actions/runs/101", "updated_at": %q},
				{"id": 102, "event": "push", "conclusion": "success", "html_url": "https://github.com/hivecommons/buzzsaw/actions/runs/102", "updated_at": %q}
			]}`, measured, measured, measured)
		case "/repos/hivecommons/buzzsaw/actions/runs/102/jobs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"total_count": 2, "jobs": [
				{"id": 201, "conclusion": "failure"},
				{"id": 202, "conclusion": "success"}
			]}`))
		case "/repos/hivecommons/buzzsaw/actions/jobs/202/logs":
			// GitHub's logs endpoint answers a short-lived redirect link.
			w.Header().Set("Location", srv.URL+"/download/buzzsaw")
			w.WriteHeader(http.StatusFound)
		case "/download/buzzsaw":
			_, _ = w.Write([]byte("2026-12-30T14:36:40.4561907Z \x1b[36;1mtotal coverage: 81.3%\x1b[0m\n"))
		// crux measures from the first configured workflow.
		case "/repos/hivecommons/crux/actions/workflows/ci.yml/runs":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"total_count": 1, "workflow_runs": [
				{"id": 300, "event": "push", "conclusion": "success", "html_url": "https://github.com/hivecommons/crux/actions/runs/300", "updated_at": %q}
			]}`, measured)
		case "/repos/hivecommons/crux/actions/runs/300/jobs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"total_count": 1, "jobs": [{"id": 301, "conclusion": "success"}]}`))
		case "/repos/hivecommons/crux/actions/jobs/301/logs":
			w.Header().Set("Location", srv.URL+"/download/crux")
			w.WriteHeader(http.StatusFound)
		case "/download/crux":
			// Per-package figures only: the row reports the weakest package.
			_, _ = w.Write([]byte(
				"2026-12-30T14:42:34.7312804Z ok  \tgithub.com/hivecommons/crux\t3.319s\tcoverage: 97.2% of statements\n" +
					"2026-12-30T14:41:23.0198890Z ok  \tgithub.com/hivecommons/crux/agent/sessionbackend\t27.35s\tcoverage: 78.1% of statements\n" +
					"2026-12-30T14:43:38.3936995Z ok  \tgithub.com/hivecommons/crux/agent\t161.401s\tcoverage: 89.7% of statements\n"))
		default:
			// A pull_request run must never be walked: its jobs stay unread.
			if r.URL.Path == "/repos/hivecommons/buzzsaw/actions/runs/100/jobs" {
				t.Errorf("the pull_request run's jobs were read: %s", r.URL.Path)
			} else {
				t.Errorf("unexpected request %s", r.URL.Path)
			}
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mc := &MetricsCollector{
		ghClient:       ghpkg.NewClientForTest(srv.URL, "hivecommons", []string{"buzzsaw", "crux"}, covBLogger()),
		codecovBaseURL: srv.URL,
		metrics:        make(map[string]any),
		logger:         covBLogger(),
	}
	mc.scopeMu.Lock()
	mc.org = "hivecommons"
	mc.repo = "hive"
	mc.repos = []string{"buzzsaw", "crux"}
	mc.scopeMu.Unlock()

	got := mc.collectPerRepoCoverage(context.Background(), 0, false)
	if codecovProbes != 2 {
		t.Errorf("codecov probes = %d, want one per watched repo before the CI walk", codecovProbes)
	}
	buzzsaw, ok := got["buzzsaw"].(map[string]any)
	if !ok {
		t.Fatalf("buzzsaw row missing: %v", got["buzzsaw"])
	}
	if buzzsaw["coverage"] != 81.3 || buzzsaw["status"] != "ok" {
		t.Errorf("buzzsaw row = %v, want 81.3 measured from the job log", buzzsaw)
	}
	if buzzsaw["source"] != "https://github.com/hivecommons/buzzsaw/actions/runs/102" {
		t.Errorf("buzzsaw source = %v, want the green push run's URL", buzzsaw["source"])
	}
	if stamp, _ := buzzsaw["lastMeasured"].(string); stamp == "" {
		t.Errorf("buzzsaw row carries no lastMeasured: %v", buzzsaw)
	}
	crux, ok := got["crux"].(map[string]any)
	if !ok {
		t.Fatalf("crux row missing: %v", got["crux"])
	}
	if crux["coverage"] != 78.1 || crux["status"] != "ok" {
		t.Errorf("crux row = %v, want the weakest per-package figure 78.1", crux)
	}
	if detail, _ := crux["detail"].(string); !strings.Contains(detail, "weakest of 3") {
		t.Errorf("crux detail = %q, want the weakest-of-3-packages note", detail)
	}
}

// TestPerRepoContractDocument pins the contract validation the collector
// applies before trusting a published hive-coverage.json: every rule
// read_contract() in .github/scripts/hive-coverage.py enforces has a Go-side
// twin here, because a file that fails any of them is not a contract — it is
// absent, and the repo falls through to the fallbacks. Unknown fields stay
// tolerated so the contract can grow without breaking deployed collectors.
func TestPerRepoContractDocument(t *testing.T) {
	valid := `{"version":1,"percent":82.4,"basis":"statement","tool":"go test -cover","timestamp":"2026-12-30T12:00:00Z"}`
	if doc, ok := perRepoContractDocument([]byte(valid)); !ok {
		t.Fatalf("valid contract rejected: %s", valid)
	} else if doc.Percent == nil || *doc.Percent != 82.4 || doc.Tool != "go test -cover" || doc.Basis != "statement" {
		t.Errorf("parsed contract = %+v", doc)
	} else if doc.Measured.IsZero() || !doc.Measured.Equal(time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("contract timestamp = %v, want the parsed measurement time", doc.Measured)
	}
	// Unknown fields are forward-compatible additions, not refusals.
	if _, ok := perRepoContractDocument([]byte(`{"version":1,"percent":1,"basis":"line","tool":"vitest","timestamp":"2026-12-30T12:00:00Z","future":"ignored"}`)); !ok {
		t.Errorf("contract with an unknown field rejected; the collector must tolerate additions")
	}
	for name, raw := range map[string]string{
		"not json":             `nope`,
		"not an object":        `[1,2]`,
		"version 2":            `{"version":2,"percent":1,"basis":"line","tool":"t","timestamp":"2026-12-30T12:00:00Z"}`,
		"version missing":      `{"percent":1,"basis":"line","tool":"t","timestamp":"2026-12-30T12:00:00Z"}`,
		"percent over 100":     `{"version":1,"percent":150,"basis":"line","tool":"t","timestamp":"2026-12-30T12:00:00Z"}`,
		"percent negative":     `{"version":1,"percent":-1,"basis":"line","tool":"t","timestamp":"2026-12-30T12:00:00Z"}`,
		"percent not a number": `{"version":1,"percent":true,"basis":"line","tool":"t","timestamp":"2026-12-30T12:00:00Z"}`,
		"percent null":         `{"version":1,"percent":null,"basis":"line","tool":"t","timestamp":"2026-12-30T12:00:00Z"}`,
		"percent missing":      `{"version":1,"basis":"line","tool":"t","timestamp":"2026-12-30T12:00:00Z"}`,
		"basis unknown":        `{"version":1,"percent":1,"basis":"mutant","tool":"t","timestamp":"2026-12-30T12:00:00Z"}`,
		"basis missing":        `{"version":1,"percent":1,"tool":"t","timestamp":"2026-12-30T12:00:00Z"}`,
		"tool empty":           `{"version":1,"percent":1,"basis":"line","tool":"  ","timestamp":"2026-12-30T12:00:00Z"}`,
		"tool missing":         `{"version":1,"percent":1,"basis":"line","timestamp":"2026-12-30T12:00:00Z"}`,
		"timestamp not 3339":   `{"version":1,"percent":1,"basis":"line","tool":"t","timestamp":"30/12/2026"}`,
		"timestamp missing":    `{"version":1,"percent":1,"basis":"line","tool":"t"}`,
	} {
		if doc, ok := perRepoContractDocument([]byte(raw)); ok {
			t.Errorf("%s: contract accepted (%+v), want treated as absent", name, doc)
		}
	}
}

// TestCollectPerRepoCoverageMeasuresFromContract: a repo that publishes the
// hive-coverage contract to the conventional branch is measured from it —
// ahead of codecov, which is never probed for that repo — with the source
// naming the tool so the dashboard tooltip surfaces it; a repo whose
// published contract fails validation is treated as absent and falls through
// to the codecov fallback.
func TestCollectPerRepoCoverageMeasuresFromContract(t *testing.T) {
	measured := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	contract := fmt.Sprintf(`{"version":1,"percent":82.4,"basis":"statement","tool":"go test -cover","timestamp":%q}`, measured)
	codecovProbes := map[string]int{}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		// buzzsaw's contract on the conventional branch. The read must name
		// that ref; a file on any other ref is not the contract.
		case "/repos/hivecommons/buzzsaw/contents/hive-coverage.json":
			if r.URL.Query().Get("ref") != perRepoCoverageContractBranch {
				t.Errorf("contract read with ref %q, want the conventional %q branch", r.URL.Query().Get("ref"), perRepoCoverageContractBranch)
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"name":"hive-coverage.json","path":"hive-coverage.json","type":"file","encoding":"base64","content":%q}`,
				base64.StdEncoding.EncodeToString([]byte(contract)))
		// crux publishes an invalid contract (percent over 100): treated as
		// absent, so crux is measured by the codecov fallback.
		case "/repos/hivecommons/crux/contents/hive-coverage.json":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"name":"hive-coverage.json","path":"hive-coverage.json","type":"file","encoding":"base64","content":%q}`,
				base64.StdEncoding.EncodeToString([]byte(`{"version":1,"percent":150,"basis":"line","tool":"t","timestamp":"2026-12-30T12:00:00Z"}`)))
		case "/hivecommons/repos/buzzsaw":
			codecovProbes["buzzsaw"]++
			w.WriteHeader(http.StatusNotFound)
		case "/hivecommons/repos/crux":
			codecovProbes["crux"]++
			_, _ = w.Write([]byte(`{"totals": {"coverage": 91.0}, "updatestamp": "2026-12-29T22:53:42Z"}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mc := &MetricsCollector{
		ghClient:       ghpkg.NewClientForTest(srv.URL, "hivecommons", []string{"buzzsaw", "crux"}, covBLogger()),
		codecovBaseURL: srv.URL,
		metrics:        make(map[string]any),
		logger:         covBLogger(),
	}
	mc.scopeMu.Lock()
	mc.org = "hivecommons"
	mc.repo = "hive"
	mc.repos = []string{"buzzsaw", "crux"}
	mc.scopeMu.Unlock()

	got := mc.collectPerRepoCoverage(context.Background(), 0, false)
	if codecovProbes["buzzsaw"] != 0 {
		t.Errorf("codecov probed buzzsaw %d times; a published contract must be measured without the fallbacks", codecovProbes["buzzsaw"])
	}
	buzzsaw, ok := got["buzzsaw"].(map[string]any)
	if !ok {
		t.Fatalf("buzzsaw row missing: %v", got["buzzsaw"])
	}
	if buzzsaw["coverage"] != 82.4 || buzzsaw["status"] != "ok" {
		t.Errorf("buzzsaw row = %v, want the contract's 82.4", buzzsaw)
	}
	source, _ := buzzsaw["source"].(string)
	if !strings.Contains(source, perRepoCoverageContractPath) || !strings.Contains(source, "go test -cover") {
		t.Errorf("buzzsaw source = %q, want the contract path and the tool it names", source)
	}
	if stamp, _ := buzzsaw["lastMeasured"].(string); stamp != measured {
		t.Errorf("buzzsaw lastMeasured = %q, want the contract's timestamp %q", stamp, measured)
	}
	if detail, _ := buzzsaw["detail"].(string); !strings.Contains(detail, "statement basis") {
		t.Errorf("buzzsaw detail = %q, want the contract's basis named", detail)
	}
	crux, ok := got["crux"].(map[string]any)
	if !ok {
		t.Fatalf("crux row missing: %v", got["crux"])
	}
	if crux["coverage"] != 91.0 || crux["source"] != "codecov.io" {
		t.Errorf("crux row = %v, want the codecov fallback after the invalid contract", crux)
	}
	if codecovProbes["crux"] != 1 {
		t.Errorf("codecov probes for crux = %d, want 1", codecovProbes["crux"])
	}
}
