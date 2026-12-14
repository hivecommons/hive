package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func canvasTestStatus() *StatusPayload {
	return &StatusPayload{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Governor:  FrontendGovernor{Mode: "BUSY"},
		Agents: []FrontendAgent{
			{Name: "scanner", State: "running", CLI: "claude", Model: "sonnet"},
			{Name: "reviewer", State: "running", CLI: "agy", Model: "hydrogen"},
			{Name: "zeta", State: "stopped", CLI: "claude", Model: "opus"},
			{Name: "alpha", State: "stopped", CLI: "agy", Model: "gemini", NeedsLogin: true},
			{Name: "booter", State: "stopped", Starting: true, CLI: "claude", Model: "sonnet"},
			{Name: "paused-one", State: "running", Paused: true, CLI: "claude", Model: "sonnet"},
			{Name: "sleeper", State: "stopped", OffByCadence: true, CLI: "claude", Model: "sonnet"},
			// Sandboxed and waiting between kicks: State is "idle" with no
			// session to be down; last run ok, so up — not stopped, not
			// attention (agentSessionDown in pkg/tui/agent_state.go).
			{Name: "boxed", State: "idle", Sandboxed: true, SandboxRun: &FrontendSandboxRun{Health: SandboxHealthOK}, CLI: "claude", Model: "sonnet"},
			// Sandboxed whose last run failed: down, so stopped + attention.
			{Name: "boxed-bad", State: "idle", Sandboxed: true, SandboxRun: &FrontendSandboxRun{Health: SandboxHealthFailed}, CLI: "claude", Model: "sonnet"},
			// On-demand overrides paused (liveAgentState): held, not
			// attention, and not counted in the Paused stat.
			{Name: "ondemand-paused", State: "stopped", Paused: true, OnDemand: true, CLI: "claude", Model: "sonnet"},
		},
	}
}

// TestBuildHealthCanvasCountsAndAttention pins the projection: running
// includes a paused-but-running agent in the count, starting agents are
// not "needing attention", needs-login/paused/stopped are, held-by-
// schedule agents are neither stopped nor attention, a healthy sandboxed
// agent waiting between kicks counts as running (a failed one does not),
// on-demand overrides paused, and rows come out sorted by name. If the
// attention rule regresses to "every stopped agent", booter and boxed
// appear and this fails.
func TestBuildHealthCanvasCountsAndAttention(t *testing.T) {
	comps := buildHealthCanvas(canvasTestStatus())
	stats := map[string]string{}
	var table *canvasComponent
	for i := range comps {
		switch comps[i].Type {
		case "stat":
			stats[comps[i].Label] = comps[i].Value
		case "table":
			table = &comps[i]
		}
	}
	if got := stats["Agents running"]; got != "4/10" {
		t.Errorf("Agents running = %q, want 4/10 (healthy sandboxed boxed counts as running)", got)
	}
	if got := stats["Stopped"]; got != "3" {
		t.Errorf("Stopped = %q, want 3 (zeta, alpha, failed boxed-bad; starting, held and healthy boxed are not stopped)", got)
	}
	if got := stats["Starting"]; got != "1" {
		t.Errorf("Starting = %q, want 1", got)
	}
	if got := stats["Held by schedule"]; got != "2" {
		t.Errorf("Held by schedule = %q, want 2 (sleeper parked by cadence, ondemand-paused held via on-demand)", got)
	}
	if got := stats["Needs login"]; got != "1" {
		t.Errorf("Needs login = %q, want 1", got)
	}
	if got := stats["Paused"]; got != "1" {
		t.Errorf("Paused = %q, want 1 (ondemand-paused excluded: on-demand overrides paused)", got)
	}
	if got := stats["Governor"]; got != "BUSY" {
		t.Errorf("Governor = %q, want BUSY", got)
	}
	if table == nil {
		t.Fatal("no attention table component")
	}
	var names []string
	for _, row := range table.Rows {
		names = append(names, row[0])
	}
	want := []string{"alpha", "boxed-bad", "paused-one", "zeta"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("attention rows = %v, want %v (sorted; starting, held, healthy boxed and ondemand-paused excluded)", names, want)
	}
	// The needs-login agent must say so in the state column, not merely
	// "stopped": that label is the actionable part of the card.
	for _, row := range table.Rows {
		if row[0] == "alpha" && row[1] != "needs login" {
			t.Errorf("alpha state = %q, want %q", row[1], "needs login")
		}
		// A down sandboxed agent's State is "idle" between kicks; the row
		// must say why it is down, not a word that sounds healthy.
		if row[0] == "boxed-bad" && row[1] != "run failed" {
			t.Errorf("boxed-bad state = %q, want %q", row[1], "run failed")
		}
	}
}

// TestBuildHealthCanvasNeedsAttentionCard pins the proactive card
// (hivecommons/hive#23502): a degraded snapshot leads with a "Needs
// attention" text card stating the counts, then a link to the page that
// fixes it, before any stat. canvasTestStatus has 3 stopped (zeta,
// alpha, boxed-bad), 1 needing login (alpha) and 1 paused (paused-one).
// The sentence counts alpha once, under needs login, so it reports 2
// stopped: three problem agents in all, not four.
func TestBuildHealthCanvasNeedsAttentionCard(t *testing.T) {
	comps := buildHealthCanvas(canvasTestStatus())
	if len(comps) < 2 {
		t.Fatalf("components = %+v, want at least the attention pair", comps)
	}
	first, second := comps[0], comps[1]
	if first.Type != "text" || first.Title != "Needs attention" {
		t.Fatalf("first component = %+v, want the Needs attention text card ordered first", first)
	}
	if want := "2 agents stopped, 1 needs login, 1 paused."; first.Text != want {
		t.Errorf("Needs attention text = %q, want %q", first.Text, want)
	}
	if second.Type != "link" || second.URL != canvasFixAgentsURL || second.Label == "" {
		t.Errorf("second component = %+v, want a link card to %s", second, canvasFixAgentsURL)
	}
	if want := canvasNeedsAttentionAskPrefix + first.Text; first.Ask != want {
		t.Errorf("Needs attention ask = %q, want %q", first.Ask, want)
	}
	for i, c := range comps {
		if c.Title == "Needs attention" && i != 0 {
			t.Errorf("Needs attention card at index %d, want only at 0", i)
		}
		if i != 0 && c.Ask != "" {
			t.Errorf("component %d = %+v carries an ask, want only the Needs attention card", i, c)
		}
	}
}

// TestCanvasNeedsAttentionAskCarriesNoWritePayload pins the one-tap
// action (hivecommons/hive#23529): the serialized Needs attention card
// carries the prefilled ask string and no URL, body, agent, section or
// field to write, so tapping it can only ask chat, which returns a
// proposal the owner confirms with Apply.
func TestCanvasNeedsAttentionAskCarriesNoWritePayload(t *testing.T) {
	comps := canvasNeedsAttention(2, 1, 0)
	if len(comps) != 2 {
		t.Fatalf("components = %+v, want the attention pair", comps)
	}
	raw, err := json.Marshal(comps[0])
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"type":  "text",
		"title": "Needs attention",
		"text":  "2 agents stopped, 1 needs login.",
		"ask":   canvasNeedsAttentionAskPrefix + "2 agents stopped, 1 needs login.",
	}
	if len(got) != len(want) {
		t.Errorf("card JSON = %s, want only keys type, title, text, ask", raw)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("card JSON %q = %v, want %v", k, got[k], v)
		}
	}
	if comps[1].Ask != "" {
		t.Errorf("link card = %+v, want no ask", comps[1])
	}
}

// TestBuildHealthCanvasHealthyHasNoAttentionCard: a healthy hive (every
// agent running, held by schedule or starting; none needs login or is
// paused) gets no proactive card and opens with the headline stats.
func TestBuildHealthCanvasHealthyHasNoAttentionCard(t *testing.T) {
	st := &StatusPayload{
		Governor: FrontendGovernor{Mode: "idle"},
		Agents: []FrontendAgent{
			{Name: "scanner", State: "running"},
			{Name: "sleeper", State: "stopped", OffByCadence: true},
			{Name: "booter", State: "stopped", Starting: true},
		},
	}
	comps := buildHealthCanvas(st)
	for _, c := range comps {
		if c.Type == "text" || c.Type == "link" {
			t.Errorf("healthy snapshot emitted %+v, want no attention card", c)
		}
		if c.Ask != "" {
			t.Errorf("healthy snapshot emitted an ask on %+v, want none", c)
		}
	}
	if len(comps) == 0 || comps[0].Type != "stat" || comps[0].Label != "Agents running" {
		t.Errorf("first component = %+v, want the Agents running stat", comps)
	}
}

func TestCanvasNeedsAttentionWording(t *testing.T) {
	for _, tc := range []struct {
		stopped, login, paused int
		want                   string
	}{
		{1, 0, 0, "1 agent stopped."},
		{0, 2, 0, "2 need login."},
		{0, 0, 3, "3 paused."},
		{2, 1, 0, "2 agents stopped, 1 needs login."},
	} {
		got := canvasNeedsAttention(tc.stopped, tc.login, tc.paused)
		if len(got) != 2 || got[0].Text != tc.want {
			t.Errorf("canvasNeedsAttention(%d,%d,%d) = %+v, want text %q", tc.stopped, tc.login, tc.paused, got, tc.want)
		}
	}
	if got := canvasNeedsAttention(0, 0, 0); got != nil {
		t.Errorf("healthy = %+v, want nil, so no one-tap ask either", got)
	}
}

// TestBuildCICanvasSortsAndCaps pins the CI projection
// (hivecommons/hive#23503): total runs as a stat, a runs-per-repo chart
// and table sorted busiest first with ties by name, the table capped
// like the attention table, and only closed-catalog types.
func TestBuildCICanvasSortsAndCaps(t *testing.T) {
	comps := buildCICanvas([]canvasCIRepoRuns{
		{Repo: "o/b", Runs: 3, Completed: 3},
		{Repo: "o/c", Runs: 10, Completed: 8, Truncated: true},
		{Repo: "o/a", Runs: 3, Completed: 2},
		{Repo: "o/quiet", Runs: 0},
	}, 24, nil)
	if len(comps) != 3 {
		t.Fatalf("components = %+v, want stat + chart + table", comps)
	}
	if comps[0].Type != "stat" || comps[0].Value != "16" || comps[0].Label != "CI runs, last 24h" {
		t.Errorf("stat = %+v, want 16 runs in the last 24h", comps[0])
	}
	if comps[0].Hint == "" {
		t.Error("a truncated repo must hint that the total is a lower bound")
	}
	var order []string
	for _, row := range comps[2].Rows {
		order = append(order, row[0]+"="+row[1])
	}
	if got, want := strings.Join(order, ","), "o/c=10+,o/a=3,o/b=3,o/quiet=0"; got != want {
		t.Errorf("rows = %s, want %s", got, want)
	}
	for _, c := range comps {
		switch c.Type {
		case "stat", "table", "text", "link", "chart":
		default:
			t.Errorf("component type %q outside the closed catalog", c.Type)
		}
	}

	var many []canvasCIRepoRuns
	for i := range canvasCIRowCap + 10 {
		many = append(many, canvasCIRepoRuns{Repo: fmt.Sprintf("o/r%03d", i), Runs: i})
	}
	capped := buildCICanvas(many, 24, nil)
	if len(capped) != 3 || len(capped[2].Rows) != canvasCIRowCap {
		t.Fatalf("capped = %d components, want stat + chart + table of %d rows", len(capped), canvasCIRowCap)
	}
	if top := capped[2].Rows[0][0]; top != fmt.Sprintf("o/r%03d", canvasCIRowCap+9) {
		t.Errorf("top row = %s, want the busiest repo kept by the cap", top)
	}
	chart := capped[1]
	if chart.Type != "chart" || len(chart.Labels) != canvasChartPointCap || len(chart.Values) != canvasChartPointCap {
		t.Fatalf("capped chart = %+v, want %d points", chart, canvasChartPointCap)
	}
	if chart.Labels[0] != fmt.Sprintf("o/r%03d", canvasCIRowCap+9) || chart.Values[0] != float64(canvasCIRowCap+9) {
		t.Errorf("capped chart first point = %s=%v, want the busiest repo kept by the cap", chart.Labels[0], chart.Values[0])
	}
	if want := fmt.Sprintf("busiest %d of %d repos", canvasChartPointCap, canvasCIRowCap+10); chart.Hint != want {
		t.Errorf("capped chart hint = %q, want %q", chart.Hint, want)
	}
}

// TestBuildCICanvasChart pins the chart component (hivecommons/hive#23515):
// a bar chart of runs per repo next to the stat and table, data only
// (title, unit, parallel labels and numeric values), in the table's
// busiest-first order, with no cap hint when every repo fits.
func TestBuildCICanvasChart(t *testing.T) {
	comps := buildCICanvas([]canvasCIRepoRuns{
		{Repo: "o/b", Runs: 3, Completed: 3},
		{Repo: "o/c", Runs: 10, Completed: 8, Truncated: true},
		{Repo: "o/a", Runs: 3, Completed: 2},
	}, 6, nil)
	if len(comps) != 3 || comps[0].Type != "stat" || comps[1].Type != "chart" || comps[2].Type != "table" {
		t.Fatalf("components = %+v, want stat, chart, table", comps)
	}
	chart := comps[1]
	if chart.Title != "CI runs per repo, last 6h" || chart.Unit != "runs" {
		t.Errorf("chart = %+v, want titled runs per repo in runs", chart)
	}
	if got, want := strings.Join(chart.Labels, ","), "o/c,o/a,o/b"; got != want {
		t.Errorf("chart labels = %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(chart.Values), "[10 3 3]"; got != want {
		t.Errorf("chart values = %s, want %s", got, want)
	}
	if chart.Hint != "" {
		t.Errorf("chart hint = %q, want none when every repo fits", chart.Hint)
	}
	if len(chart.Rows) != 0 || len(chart.Columns) != 0 || chart.Text != "" || chart.URL != "" {
		t.Errorf("chart = %+v, want data only: labels and values", chart)
	}
	raw, err := json.Marshal(chart)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if want := `"labels":["o/c","o/a","o/b"],"values":[10,3,3]`; !strings.Contains(string(raw), want) {
		t.Errorf("chart JSON = %s, want %s", raw, want)
	}
}

func TestBuildCICanvasEmpty(t *testing.T) {
	comps := buildCICanvas(nil, 24, nil)
	if len(comps) != 1 || comps[0].Type != "stat" || comps[0].Value != "0" {
		t.Errorf("empty = %+v, want a single zero stat and no table", comps)
	}
	withMissing := buildCICanvas(nil, 6, []string{"o/z", "o/y"})
	last := withMissing[len(withMissing)-1]
	if last.Type != "text" || last.Text != "Workflow runs could not be read for: o/y, o/z." {
		t.Errorf("unavailable card = %+v, want the unread repos named", last)
	}
}

func TestHandleCanvasCINoData(t *testing.T) {
	s := newTestServer()
	rec := httptest.NewRecorder()
	s.handleCanvasCI(rec, httptest.NewRequest(http.MethodGet, "/api/canvas/ci", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no managed repos = %d, want 503 (no data, not fabricated zeros)", rec.Code)
	}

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
	ciCostListRuns = func(context.Context, *Server, string, string, time.Time) ([]ciCostRun, bool, error) {
		return nil, false, errors.New("github down")
	}
	s = &Server{deps: &Dependencies{Config: &config.Config{Project: config.ProjectConfig{Repos: []string{"o/canvas-down"}}}}}
	rec = httptest.NewRecorder()
	s.handleCanvasCI(rec, httptest.NewRequest(http.MethodGet, "/api/canvas/ci", nil))
	if rec.Code != http.StatusBadGateway {
		t.Errorf("runs unreadable = %d, want 502", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.handleCanvasCI(rec, httptest.NewRequest(http.MethodGet, "/api/canvas/ci?hours=x", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("hours=x = %d, want 400", rec.Code)
	}
}

func TestHandleCanvasCIServesComponents(t *testing.T) {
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
	ciCostListRuns = func(_ context.Context, _ *Server, _, repo string, since time.Time) ([]ciCostRun, bool, error) {
		start := since.Add(time.Minute)
		runs := []ciCostRun{
			{RunID: 1, Status: "completed", CreatedAt: start},
			// Before the window: not counted, as buildCICost filters.
			{RunID: 2, Status: "completed", CreatedAt: since.Add(-time.Minute)},
		}
		if repo == "busy" {
			runs = append(runs, ciCostRun{RunID: 3, Status: "in_progress", CreatedAt: start})
		}
		return runs, false, nil
	}
	s := &Server{deps: &Dependencies{Config: &config.Config{Project: config.ProjectConfig{Org: "o", Repos: []string{"calm", "busy"}}}}}
	rec := httptest.NewRecorder()
	s.handleCanvasCI(rec, httptest.NewRequest(http.MethodGet, "/api/canvas/ci", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Hours      int               `json:"hours"`
		Components []canvasComponent `json:"components"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Hours != ciCostDefaultHours || len(payload.Components) != 3 {
		t.Fatalf("payload = %+v, want default hours and stat + chart + table", payload)
	}
	if v := payload.Components[0].Value; v != "3" {
		t.Errorf("total runs = %q, want 3", v)
	}
	if chart := payload.Components[1]; chart.Type != "chart" || fmt.Sprint(chart.Labels, chart.Values) != "[o/busy o/calm] [2 1]" {
		t.Errorf("chart = %+v, want o/busy=2, o/calm=1", chart)
	}
	rows := payload.Components[2].Rows
	if len(rows) != 2 || rows[0][0] != "o/busy" || rows[0][1] != "2" || rows[0][2] != "1" || rows[1][0] != "o/calm" {
		t.Errorf("rows = %v, want o/busy (2 runs, 1 completed) then o/calm", rows)
	}
}

func TestCanvasSandboxDownLabel(t *testing.T) {
	boxed := func(run *FrontendSandboxRun) FrontendAgent {
		return FrontendAgent{Name: "boxed", State: "idle", Sandboxed: true, SandboxRun: run}
	}
	for _, tc := range []struct {
		name string
		a    FrontendAgent
		want string
	}{
		{"failed", boxed(&FrontendSandboxRun{Health: SandboxHealthFailed}), "run failed"},
		{"failed waiting for node", boxed(&FrontendSandboxRun{Health: SandboxHealthFailed, FailReason: "waiting_for_node"}), "no node"},
		{"failed setup", boxed(&FrontendSandboxRun{Health: SandboxHealthFailed, FailReason: "setup_failed"}), "setup failed"},
		{"failed timed out", boxed(&FrontendSandboxRun{Health: SandboxHealthFailed, TimedOut: true}), "run timed out"},
		{"node unhealthy", boxed(&FrontendSandboxRun{Health: SandboxHealthNodeUnhealthy}), "node unhealthy"},
		{"overdue", boxed(&FrontendSandboxRun{Health: SandboxHealthOverdue}), "run overdue"},
		{"healthy", boxed(&FrontendSandboxRun{Health: SandboxHealthOK}), ""},
		{"no run", boxed(nil), ""},
		{"not sandboxed", FrontendAgent{Name: "plain", State: "stopped", SandboxRun: &FrontendSandboxRun{Health: SandboxHealthFailed}}, ""},
	} {
		if got := canvasSandboxDownLabel(tc.a); got != tc.want {
			t.Errorf("%s: canvasSandboxDownLabel = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestBuildHealthCanvasNilStatus(t *testing.T) {
	if comps := buildHealthCanvas(nil); comps != nil {
		t.Errorf("nil status = %v, want nil", comps)
	}
}

// TestBuildHealthCanvasCapsAttentionRows: a hive with more stopped agents
// than the cap must not emit an unbounded table.
func TestBuildHealthCanvasCapsAttentionRows(t *testing.T) {
	st := &StatusPayload{}
	for i := range canvasAttentionRowCap + 10 {
		st.Agents = append(st.Agents, FrontendAgent{
			Name:  fmt.Sprintf("agent-%03d", i),
			State: "stopped",
		})
	}
	for _, c := range buildHealthCanvas(st) {
		if c.Type == "table" && len(c.Rows) != canvasAttentionRowCap {
			t.Errorf("rows = %d, want cap %d", len(c.Rows), canvasAttentionRowCap)
		}
	}
}

func TestHandleCanvasHealthNoStatus(t *testing.T) {
	s := newTestServer()
	rec := httptest.NewRecorder()
	s.handleCanvasHealth(rec, httptest.NewRequest(http.MethodGet, "/api/canvas/health", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503 (no snapshot yet, not fabricated zeros)", rec.Code)
	}
}

func TestHandleCanvasHealthServesComponents(t *testing.T) {
	s := newTestServer()
	s.status = canvasTestStatus()
	rec := httptest.NewRecorder()
	s.handleCanvasHealth(rec, httptest.NewRequest(http.MethodGet, "/api/canvas/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Components []canvasComponent `json:"components"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	found := false
	for _, c := range payload.Components {
		if c.Type == "table" && c.Title == "Agents needing attention" {
			found = true
		}
		// Closed catalog: an unknown type here would be dropped by the
		// page silently; refuse to serve one.
		switch c.Type {
		case "stat", "table", "text", "link":
		default:
			t.Errorf("component type %q outside the closed catalog", c.Type)
		}
	}
	if !found {
		t.Errorf("components = %+v, want an Agents needing attention table", payload.Components)
	}
}

// TestAgentCanvasPageContract pins the RFC phase-1 surface: ask bar for
// typing, a voice button that the script only enables when the browser
// offers speech recognition, the canvas grid, saved views, and the
// classic-dashboard fallback link. It also pins the guardrail that
// answers are never injected as HTML (no innerHTML on the answer path).
func TestAgentCanvasPageContract(t *testing.T) {
	s := newTestServer()
	rec := httptest.NewRecorder()
	s.handleAgentCanvasPage(rec, httptest.NewRequest(http.MethodGet, "/ask", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`id="agent-canvas-ask-input"`,
		`id="agent-canvas-voice-btn"`,
		`id="agent-canvas-grid"`,
		`id="agent-canvas-saved-grid"`,
		`href="/"`,
		`/api/chat`,
		`/api/canvas/health`,
		`/api/canvas/ci`,
		`data-canvas="ci"`,
		`SpeechRecognition`,
		`webkitSpeechRecognition`,
		`X-Hive-Chat-Proposal`,
		`hive-canvas-pinned`,
		`data.restart_error`,
		`{ role: 'user', text: q }`,
		`{ role: 'assistant', text: String(data.answer) }`,
		`a.href = /^(https?:|\/)/i.test(String(c.url || ''))`,
		`if (!data.answer && data.accepted)`,
		`Sent to Hive Chat (#' + data.seq + '); open the dashboard chat for the reply.`,
		`component: comp`,
		`renderComponent(c.component, true)`,
		// Chart renders from data only (hivecommons/hive#23515): SVG
		// nodes via createElementNS, labels via textContent, values
		// coerced to numbers before they size anything.
		`c.type === 'chart'`,
		`document.createElementNS(SVG_NS, tag)`,
		`label.textContent = String(labels[j])`,
		`var v = Number(values[i]);`,
		`if (!isFinite(v) || v < 0) v = 0;`,
		`Math.min(labels.length, values.length, CHART_POINT_CAP)`,
		// One-tap ask (hivecommons/hive#23529): the action submits its
		// prefilled ask through the same ask() a typed question uses, so
		// a write still comes back as a proposal card needing Apply.
		`if (!skipPin && typeof c.ask === 'string' && c.ask.trim())`,
		`el('button', 'ask-action', 'Ask Hive to fix it')`,
		`ask(prefilled)`,
		// Log viewer (hivecommons/hive#23530): scrollable monospace block
		// rendered with textContent only and capped client-side too.
		`c.type === 'log'`,
		`LOG_LINE_CAP`,
		`el('pre', 'log-lines'`,
		// Form (hivecommons/hive#23530): closed-catalog inputs that only
		// compose an ask string and submit through POST /api/chat.
		`c.type === 'form'`,
		`FORM_FIELD_CAP`,
		`composeFormAsk`,
		`ask(composed)`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if strings.Contains(body, "content: q") || strings.Contains(body, "content: String(data.answer)") {
		t.Error("chat history must use {role, text} like chat.js, not {role, content}")
	}
	if strings.Contains(body, "innerHTML") {
		t.Error("page must render agent/server text via textContent only, never innerHTML")
	}
	for _, banned := range []string{"outerHTML", "insertAdjacentHTML", "DOMParser", "createContextualFragment", "document.write"} {
		if strings.Contains(body, banned) {
			t.Errorf("page must not build markup from strings (%s): the chart renders from data only", banned)
		}
	}
}

// TestCanvasNeedsAttentionAskReachesConfigProposal posts the exact
// prefilled ask from the Needs attention card through POST /api/chat
// (hivecommons/hive#23529). With config assist on, a verified owner's ask
// must reach the config-proposal path and come back as a proposal card,
// not the deterministic agent roster. With config assist off it falls
// back to an ordinary answer, runs no config turn, and carries the hint.
func TestCanvasNeedsAttentionAskReachesConfigProposal(t *testing.T) {
	for _, counts := range [][3]int{{2, 1, 0}, {0, 1, 0}, {1, 0, 3}, {0, 0, 1}} {
		comps := canvasNeedsAttention(counts[0], counts[1], counts[2])
		if len(comps) == 0 || comps[0].Ask == "" {
			t.Fatalf("counts %v: no ask on %+v", counts, comps)
		}
		ask := comps[0].Ask
		if !chatConfigShapedRE.MatchString(ask) {
			t.Fatalf("ask %q is not config-shaped", ask)
		}

		s, deps, g := chatConfigServer(t, `{"agent":"scanner","section":"cadences","set":{"idle":1800},"why":"Run the stopped agent again."}`)
		resp := chatConfigAsk(t, s, ask, true)
		if p, _ := resp["config_proposal"].(map[string]any); p == nil || p["id"] == "" {
			t.Fatalf("ask %q: resp = %v, want a config_proposal", ask, resp)
		}
		ran := false
		for _, c := range g.calls {
			if c.profile == chatConfigProfile {
				ran = true
			}
		}
		if !ran {
			t.Fatalf("ask %q: config turn did not run", ask)
		}

		off := false
		deps.Config.Chat.ConfigAssist.Enabled = &off
		g.calls = nil
		resp = chatConfigAsk(t, s, ask, true)
		if resp["config_proposal"] != nil {
			t.Fatalf("ask %q with config assist off: resp = %v, want no proposal", ask, resp)
		}
		if resp["config_assist_hint"] == nil {
			t.Errorf("ask %q with config assist off: resp = %v, want the config assist hint", ask, resp)
		}
		for _, c := range g.calls {
			if c.profile == chatConfigProfile {
				t.Fatalf("ask %q: config turn ran with config assist off", ask)
			}
		}
	}
}

// TestNewCanvasLogCapsAndCopies pins the log component projection
// (hivecommons/hive#23530): bounded at canvasLogLineCap trailing lines,
// hint set only when truncated, and caller slice mutations do not alias.
func TestNewCanvasLogCapsAndCopies(t *testing.T) {
	short := []string{"line 1", "line 2"}
	comp := newCanvasLog("Recent log", short)
	short[0] = "mutated"
	if comp.Type != "log" || comp.Title != "Recent log" {
		t.Fatalf("comp = %+v, want type=log with title", comp)
	}
	if len(comp.Lines) != 2 || comp.Lines[0] != "line 1" || comp.Hint != "" {
		t.Errorf("short log = %+v, want 2 copied lines and no hint", comp)
	}

	many := make([]string, canvasLogLineCap+25)
	for i := range many {
		many[i] = fmt.Sprintf("line-%03d", i)
	}
	capped := newCanvasLog("Agent log", many)
	if len(capped.Lines) != canvasLogLineCap {
		t.Fatalf("capped lines = %d, want %d", len(capped.Lines), canvasLogLineCap)
	}
	if capped.Lines[0] != "line-025" || capped.Lines[canvasLogLineCap-1] != fmt.Sprintf("line-%03d", canvasLogLineCap+24) {
		t.Errorf("capped range = [%s..%s], want trailing %d lines", capped.Lines[0], capped.Lines[canvasLogLineCap-1], canvasLogLineCap)
	}
	if want := fmt.Sprintf("showing last %d of %d lines", canvasLogLineCap, len(many)); capped.Hint != want {
		t.Errorf("capped hint = %q, want %q", capped.Hint, want)
	}
}

// TestNewCanvasFormCapsAndNoWriteEndpoint pins the form component
// projection (hivecommons/hive#23530): bounded at canvasFormFieldCap
// fields, carries no URL or write target, and only composes an ask.
func TestNewCanvasFormCapsAndNoWriteEndpoint(t *testing.T) {
	fields := []canvasFormField{
		{Name: "agent", Label: "Agent", Type: "text", Placeholder: "scanner"},
		{Name: "backend", Label: "Backend", Type: "select", Options: []string{"claude", "agy"}, Value: "agy"},
	}
	comp := newCanvasForm("Switch backend", "Propose change", "Change {agent} backend to {backend}", fields)
	if comp.Type != "form" || comp.Title != "Switch backend" || comp.SubmitLabel != "Propose change" {
		t.Fatalf("comp = %+v, want type=form with title and submit label", comp)
	}
	if comp.URL != "" || comp.AskTemplate != "Change {agent} backend to {backend}" || len(comp.Fields) != 2 || comp.Hint != "" {
		t.Errorf("form = %+v, want 2 fields, ask template, no URL, no hint", comp)
	}
	raw, err := json.Marshal(comp)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, hasURL := decoded["url"]; hasURL {
		t.Errorf("form JSON = %s, must never carry url", raw)
	}

	var many []canvasFormField
	for i := range canvasFormFieldCap + 5 {
		many = append(many, canvasFormField{Name: fmt.Sprintf("f%d", i), Label: fmt.Sprintf("Field %d", i)})
	}
	capped := newCanvasForm("Big form", "", "", many)
	if len(capped.Fields) != canvasFormFieldCap {
		t.Fatalf("capped fields = %d, want %d", len(capped.Fields), canvasFormFieldCap)
	}
	if want := fmt.Sprintf("showing first %d of %d fields", canvasFormFieldCap, len(many)); capped.Hint != want {
		t.Errorf("capped hint = %q, want %q", capped.Hint, want)
	}
}
