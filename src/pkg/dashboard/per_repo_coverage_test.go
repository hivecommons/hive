package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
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
// the metrics disk cache (float64 / json.Number) still read, and an
// unmeasured repo carries its reason instead of a figure.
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
	if len(got) != 3 {
		t.Fatalf("payload rows = %d, want 3", len(got))
	}
	hive := got["hive"]
	if hive.Coverage == nil || *hive.Coverage != 89.6 || hive.Target != 85 || hive.LastMeasured != "2026-12-30T14:00:00Z" {
		t.Errorf("hive row = %+v", hive)
	}
	buzzsaw := got["buzzsaw"]
	if buzzsaw.Coverage == nil || *buzzsaw.Coverage != 81.3 {
		t.Errorf("buzzsaw row (json.Number) = %+v", buzzsaw)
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
  hive2: { coverage: 80.1, target: 85, status: 'stale', lastMeasured: '2026-11-01T00:00:00Z' }
} } };
function esc(s) { return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])); }
`)
	for _, name := range []string{"perRepoCoverageRows", "perRepoCoverageState", "perRepoCoverageValue", "perRepoCoverageSubline", "perRepoCoverageTitle", "perRepoCoverageTileHTML", "perRepoCoverageStyles", "renderOverviewPerRepoCoverage"} {
		script.WriteString(jsFunc(t, html, name))
		script.WriteByte('\n')
	}
	script.WriteString(`
const rows = perRepoCoverageRows();
const section = renderOverviewPerRepoCoverage();
process.stdout.write(JSON.stringify({ rows: rows.map(r => ({repo: r.repo, state: perRepoCoverageState(r), value: perRepoCoverageValue(r), subline: perRepoCoverageSubline(r)})), section }));
`)
	out, err := exec.Command(node, "-e", script.String()).CombinedOutput()
	if err != nil {
		t.Fatalf("node render failed: %v\n%s", err, strings.TrimSpace(string(out)))
	}
	var got struct {
		Rows    []struct{ Repo, State, Value, Subline string }
		Section string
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
	// Weakest measured first, unmeasured last.
	order := make([]string, 0, len(got.Rows))
	for _, r := range got.Rows {
		order = append(order, r.Repo)
	}
	want := "crux,hive2,buzzsaw,hive,colony" // 78.1 < 80.1 < 81.3 < 89.6, unmeasured last
	if strings.Join(order, ",") != want {
		t.Errorf("row order = %v, want %v", order, want)
	}
	for _, want := range []string{"Quality coverage by repo", "no coverage reporting", `data-coverage-state="danger"`, `data-coverage-state="success"`, "stale", "measured 2026-11-01", "4 of 5 measured", "overview-kpi-coverage"} {
		if !strings.Contains(got.Section, want) {
			t.Errorf("section render missing %q: %s", want, got.Section)
		}
	}
}
