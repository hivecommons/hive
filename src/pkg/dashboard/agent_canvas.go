package dashboard

import (
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/webstatic"
)

// Agent-first GUI canvas (hivecommons/hive#23416, phase 1).
//
// The /ask page is the RFC's front door: a natural-language ask bar
// (typed or spoken) whose answers and generated views land on a canvas
// of composable cards instead of sending the user hunting through the
// classic dashboard. The classic dashboard stays at / as the fallback
// for browsing and audit; it is not replaced here.
//
// The canvas speaks a closed component catalog — the phase-1 slice of
// the RFC's A2UI sketch. A component is plain data with a type from a
// fixed vocabulary (stat, table, text, link, chart, log, form; config
// proposals render as a separate diff card, not a catalog component); the
// page renders every field with textContent, never as HTML, draws a
// chart from its labels and numeric values only, renders log lines in
// a scrollable monospace block, submits forms only by composing an ask
// for POST /api/chat, and ignores unknown types. Narrowing the catalog
// now keeps the sandboxing question the RFC leaves open small: nothing
// the agent side emits can inject markup, scripts, or arbitrary UI into
// the page.
//
// Answers come from the existing Hive Chat endpoint (POST /api/chat):
// grounded read answers and config proposals. A config proposal
// renders here as a diff card and applies only through its own explicit
// Apply click, through the same checked endpoint the chat card uses —
// typing or speaking a request never applies a write. Read actions are
// free; writes show the exact before → after change and confirm first;
// secrets are never part of a component (the health projection below
// carries only agent name, state, backend and model, the same fields
// /api/status summary already serves).

// canvasComponent is one card in the closed catalog.
type canvasComponent struct {
	Type    string     `json:"type"`
	Title   string     `json:"title,omitempty"`
	Label   string     `json:"label,omitempty"`
	Value   string     `json:"value,omitempty"`
	Hint    string     `json:"hint,omitempty"`
	Text    string     `json:"text,omitempty"`
	URL     string     `json:"url,omitempty"`
	Columns []string   `json:"columns,omitempty"`
	Rows    [][]string `json:"rows,omitempty"`
	// Chart fields (hivecommons/hive#23515): data only. Unit is an
	// optional suffix for the values; Labels and Values are parallel,
	// one bar per point. No colours, scales or markup: the page owns
	// how a chart looks.
	Unit   string    `json:"unit,omitempty"`
	Labels []string  `json:"labels,omitempty"`
	Values []float64 `json:"values,omitempty"`
	// Ask is an optional one-tap action (hivecommons/hive#23529): a
	// prefilled ask string and nothing else. The page shows a fixed
	// button that submits it through POST /api/chat exactly as if the
	// owner had typed it, so a write still comes back as a proposal card
	// confirmed with Apply. No endpoint, body or field to write: the
	// action can only ask, never apply.
	Ask string `json:"ask,omitempty"`
	// Log fields (hivecommons/hive#23530): bounded lines of plain text,
	// rendered with textContent in a scrollable monospace block.
	Lines []string `json:"lines,omitempty"`
	// Form fields (hivecommons/hive#23530): closed-catalog inputs that
	// only compose an ask string for POST /api/chat. Never an endpoint
	// or write target: any write still returns a proposal card.
	Fields      []canvasFormField `json:"fields,omitempty"`
	SubmitLabel string            `json:"submit_label,omitempty"`
	AskTemplate string            `json:"ask_template,omitempty"`
}

// canvasFormField is one input in a closed-catalog `form` component.
type canvasFormField struct {
	Name        string   `json:"name"`
	Label       string   `json:"label,omitempty"`
	Type        string   `json:"type,omitempty"`
	Placeholder string   `json:"placeholder,omitempty"`
	Value       string   `json:"value,omitempty"`
	Options     []string `json:"options,omitempty"`
}

// canvasLogLineCap and canvasFormFieldCap bound log and form payloads
// server-side, like canvasChartPointCap for charts.
const (
	canvasLogLineCap   = 200
	canvasFormFieldCap = 12
)

// newCanvasLog builds a `log` component capped at canvasLogLineCap
// trailing lines.
func newCanvasLog(title string, lines []string) canvasComponent {
	total := len(lines)
	capped := lines
	var hint string
	if total > canvasLogLineCap {
		capped = lines[total-canvasLogLineCap:]
		hint = fmt.Sprintf("showing last %d of %d lines", canvasLogLineCap, total)
	}
	out := make([]string, len(capped))
	copy(out, capped)
	return canvasComponent{
		Type:  "log",
		Title: title,
		Lines: out,
		Hint:  hint,
	}
}

// newCanvasForm builds a `form` component capped at canvasFormFieldCap
// fields. Submitting the form only composes an ask for POST /api/chat.
func newCanvasForm(title, submitLabel, askTemplate string, fields []canvasFormField) canvasComponent {
	total := len(fields)
	capped := fields
	var hint string
	if total > canvasFormFieldCap {
		capped = fields[:canvasFormFieldCap]
		hint = fmt.Sprintf("showing first %d of %d fields", canvasFormFieldCap, total)
	}
	out := make([]canvasFormField, len(capped))
	for i, f := range capped {
		if len(f.Options) > 0 {
			opts := make([]string, len(f.Options))
			copy(opts, f.Options)
			f.Options = opts
		}
		out[i] = f
	}
	return canvasComponent{
		Type:        "form",
		Title:       title,
		SubmitLabel: submitLabel,
		AskTemplate: askTemplate,
		Fields:      out,
		Hint:        hint,
	}
}

// canvasAttentionRowCap bounds the attention table so a hive with many
// stopped agents cannot push an unbounded payload at the canvas.
const canvasAttentionRowCap = 50

// canvasAgentClass buckets one agent for the health canvas, following
// pkg/tui/agent_state.go (liveAgentState/agentSessionDown):
//
//   - on-demand overrides paused (paused := Paused && !OnDemand);
//   - a sandboxed agent has no session between kicks (State "idle"), so it
//     is up unless its last run's health is failed, node_unhealthy or
//     overdue — never "stopped" merely for waiting between kicks;
//   - starting agents are neither down nor held.
//
// Canvas-specific folding, where this differs from the TUI on purpose:
// on-demand counts as held instead of its own state, and the Paused stat
// counts effective paused (above), not the raw flag. running, starting
// and held are disjoint, so Stopped = total-running-starting-held >= 0.
func canvasAgentClass(a FrontendAgent) (running, starting, held, attn bool) {
	running = strings.EqualFold(strings.TrimSpace(a.State), "running")
	// Sandboxed agents have no session between kicks (State is "idle");
	// judge them by the last run's health, as agentSessionDown does.
	if run := a.SandboxRun; a.Sandboxed && run != nil && run.Health != "" {
		running = run.Health != SandboxHealthFailed &&
			run.Health != SandboxHealthNodeUnhealthy &&
			run.Health != SandboxHealthOverdue
	}
	paused := a.Paused && !a.OnDemand
	starting = a.Starting && !running
	held = !running && !a.Starting && !paused &&
		(a.OffByCadence || a.UnscheduledInMode || a.OnDemand)
	attn = a.NeedsLogin || paused || (!a.Starting && !running && !held)
	return
}

// canvasSandboxDownLabel is the short label sandboxDownLabel gives in
// pkg/tui/agent_state.go, for a sandboxed agent whose last run explains
// why it is down. A down sandboxed agent's State is "idle" between kicks,
// so the attention row shows this reason instead of a healthy-sounding
// state. Empty when the last run does not explain the downtime.
func canvasSandboxDownLabel(a FrontendAgent) string {
	run := a.SandboxRun
	if !a.Sandboxed || run == nil || run.Health == "" {
		return ""
	}
	switch run.Health {
	case SandboxHealthNodeUnhealthy:
		return "node unhealthy"
	case SandboxHealthOverdue:
		return "run overdue"
	case SandboxHealthFailed:
		switch {
		case run.FailReason == "waiting_for_node":
			return "no node"
		case run.FailReason == "setup_failed":
			return "setup failed"
		case run.TimedOut:
			return "run timed out"
		default:
			return "run failed"
		}
	}
	return ""
}

// buildHealthCanvas projects the current status snapshot onto the
// catalog: stat cards for the headline counts plus a table of the
// agents that need attention. Pure and deterministic (rows sorted by
// agent name) so the page can cache and diff it like any other view.
func buildHealthCanvas(status *StatusPayload) []canvasComponent {
	if status == nil {
		return nil
	}
	var running, needsLogin, paused, starting, held, stoppedOnly int
	type attention struct{ name, state, backend, model string }
	var rows []attention
	for _, a := range status.Agents {
		isRunning, isStarting, heldByMode, attn := canvasAgentClass(a)
		if isRunning {
			running++
		}
		if a.NeedsLogin {
			needsLogin++
		}
		if a.Paused && !a.OnDemand {
			paused++
		}
		if isStarting {
			starting++
		}
		if heldByMode {
			held++
		}
		// stoppedOnly is the stopped figure the Needs attention sentence
		// uses: stopped agents that neither need login nor are paused, so
		// the sentence counts each problem agent once.
		if !isRunning && !isStarting && !heldByMode && !a.NeedsLogin && !(a.Paused && !a.OnDemand) {
			stoppedOnly++
		}
		if !attn {
			continue
		}
		state := a.State
		sandboxLabel := ""
		if a.Sandboxed && !isRunning {
			sandboxLabel = canvasSandboxDownLabel(a)
		}
		switch {
		case a.NeedsLogin:
			state = "needs login"
		case sandboxLabel != "":
			state = sandboxLabel
		case a.Paused && !a.OnDemand:
			state = "paused"
		}
		rows = append(rows, attention{a.Name, state, a.CLI, a.Model})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].name < rows[j].name })

	stopped := len(status.Agents) - running - starting - held
	out := canvasNeedsAttention(stoppedOnly, needsLogin, paused)
	out = append(out,
		canvasComponent{Type: "stat", Title: "Health", Label: "Agents running",
			Value: fmt.Sprintf("%d/%d", running, len(status.Agents))},
		canvasComponent{Type: "stat", Label: "Stopped", Value: fmt.Sprintf("%d", stopped)},
		canvasComponent{Type: "stat", Label: "Starting", Value: fmt.Sprintf("%d", starting)},
		canvasComponent{Type: "stat", Label: "Held by schedule", Value: fmt.Sprintf("%d", held)},
		canvasComponent{Type: "stat", Label: "Needs login", Value: fmt.Sprintf("%d", needsLogin)},
		canvasComponent{Type: "stat", Label: "Paused", Value: fmt.Sprintf("%d", paused)},
	)
	if mode := strings.TrimSpace(status.Governor.Mode); mode != "" {
		out = append(out, canvasComponent{Type: "stat", Label: "Governor", Value: mode})
	}
	if len(rows) > 0 {
		if len(rows) > canvasAttentionRowCap {
			rows = rows[:canvasAttentionRowCap]
		}
		table := canvasComponent{
			Type:    "table",
			Title:   "Agents needing attention",
			Columns: []string{"Agent", "State", "Backend", "Model"},
		}
		for _, r := range rows {
			table.Rows = append(table.Rows, []string{r.name, r.state, r.backend, r.model})
		}
		out = append(out, table)
	}
	return out
}

// canvasFixAgentsURL is the classic dashboard page that fixes what the
// "Needs attention" card reports: the control panel lists every agent
// with its start, login and resume actions.
const canvasFixAgentsURL = "/#section-agents-section"

// canvasNeedsAttentionAskPrefix leads the one-tap ask on the Needs
// attention card (hivecommons/hive#23529); the sentence with the counts
// follows, so chat sees the same problem the card states. The wording
// must match chatConfigShapedRE ("change ... agent") so a verified owner
// with config assist on reaches chatConfigProposalReply, which runs
// before the deterministic agent roster; with config assist off the ask
// falls through to the usual read-only answer plus the config assist hint.
const canvasNeedsAttentionAskPrefix = "Change the agent configuration to fix: "

// canvasNeedsAttention is the proactive card pair (hivecommons/hive#23502)
// that leads the health view when the snapshot shows a problem: a `text`
// card stating it in one sentence with counts, then a `link` card to the
// dashboard page that fixes it. stopped excludes agents held by schedule,
// starting ones, and those already counted as needing login or paused, so
// each problem agent is counted once. paused counts effective pauses
// (Paused && !OnDemand) whatever set them: governor, operator or
// watchdog, so the sentence does not name who paused them. Nil when
// the hive is healthy, so a healthy canvas opens with the headline stats.
// The text card carries a one-tap Ask (hivecommons/hive#23529): a
// prefilled ask the page submits through POST /api/chat, so any write
// comes back as a proposal the owner confirms with Apply (option A on
// hivecommons/hive#23416). No auto-apply, closed catalog only.
func canvasNeedsAttention(stopped, needsLogin, paused int) []canvasComponent {
	var parts []string
	if stopped > 0 {
		parts = append(parts, fmt.Sprintf("%d %s stopped", stopped, canvasPlural(stopped, "agent", "agents")))
	}
	if needsLogin > 0 {
		parts = append(parts, fmt.Sprintf("%d %s login", needsLogin, canvasPlural(needsLogin, "needs", "need")))
	}
	if paused > 0 {
		parts = append(parts, fmt.Sprintf("%d paused", paused))
	}
	if len(parts) == 0 {
		return nil
	}
	sentence := strings.Join(parts, ", ") + "."
	return []canvasComponent{
		{Type: "text", Title: "Needs attention", Text: sentence,
			Ask: canvasNeedsAttentionAskPrefix + sentence},
		{Type: "link", Label: "Open the control panel to fix it", URL: canvasFixAgentsURL},
	}
}

func canvasPlural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// handleCanvasHealth serves the health view as canvas components:
// GET /api/canvas/health. Read-only; registered on the same mux as
// /api/status summary, so it sits behind the same authentication.
func (s *Server) handleCanvasHealth(w http.ResponseWriter, r *http.Request) {
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"no data yet"}`))
		return
	}
	jsonResponse(w, map[string]any{
		"timestamp":  status.Timestamp,
		"components": buildHealthCanvas(status),
	})
}

// canvasCIRowCap bounds the CI runs-per-repo table like the health
// attention table.
const canvasCIRowCap = canvasAttentionRowCap

// canvasChartPointCap bounds a chart's points server-side, so a hive
// with many repos cannot push an unbounded chart at the canvas; it is
// lower than the table cap because a bar chart stops being readable
// long before a table does. The table still lists up to canvasCIRowCap.
const canvasChartPointCap = 20

// canvasCIRepoRuns is one managed repo's CI run count for the window,
// read from the same cached workflow-runs listing /api/ci-cost serves.
type canvasCIRepoRuns struct {
	Repo      string
	Runs      int
	Completed int
	Truncated bool
}

// buildCICanvas projects per-repo CI run counts onto the catalog
// (hivecommons/hive#23503): a `stat` of total runs in the window, a bar
// `chart` of runs per repo capped at canvasChartPointCap points
// (hivecommons/hive#23515), and a `table` of runs per repo capped at
// canvasCIRowCap rows, both busiest first (ties by repo name). The table
// stays: it carries the completed count and the truncation mark the
// chart does not. unavailable counts repos whose runs could not be
// read; they are named in a `text` card rather than shown as zero. Pure
// and deterministic, like buildHealthCanvas.
func buildCICanvas(repos []canvasCIRepoRuns, hours int, unavailable []string) []canvasComponent {
	rows := append([]canvasCIRepoRuns(nil), repos...)
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Runs != rows[j].Runs {
			return rows[i].Runs > rows[j].Runs
		}
		return rows[i].Repo < rows[j].Repo
	})
	total := 0
	truncated := false
	for _, r := range rows {
		total += r.Runs
		truncated = truncated || r.Truncated
	}
	window := fmt.Sprintf("last %dh", hours)
	stat := canvasComponent{Type: "stat", Title: "CI", Label: "CI runs, " + window,
		Value: fmt.Sprintf("%d", total)}
	if truncated {
		stat.Hint = "at least: a busy repo hit the runs read cap"
	}
	out := []canvasComponent{stat}
	if len(rows) > 0 {
		points := rows
		if len(points) > canvasChartPointCap {
			points = points[:canvasChartPointCap]
		}
		chart := canvasComponent{
			Type:  "chart",
			Title: "CI runs per repo, " + window,
			Unit:  "runs",
		}
		if len(rows) > len(points) {
			chart.Hint = fmt.Sprintf("busiest %d of %d repos", len(points), len(rows))
		}
		for _, r := range points {
			chart.Labels = append(chart.Labels, r.Repo)
			chart.Values = append(chart.Values, float64(r.Runs))
		}
		out = append(out, chart)
		if len(rows) > canvasCIRowCap {
			rows = rows[:canvasCIRowCap]
		}
		table := canvasComponent{
			Type:    "table",
			Title:   "CI runs by repo, " + window,
			Columns: []string{"Repo", "Runs", "Completed"},
		}
		for _, r := range rows {
			runs := fmt.Sprintf("%d", r.Runs)
			if r.Truncated {
				runs += "+"
			}
			table.Rows = append(table.Rows, []string{r.Repo, runs, fmt.Sprintf("%d", r.Completed)})
		}
		out = append(out, table)
	}
	if len(unavailable) > 0 {
		names := append([]string(nil), unavailable...)
		sort.Strings(names)
		out = append(out, canvasComponent{Type: "text", Title: "CI runs unavailable",
			Text: "Workflow runs could not be read for: " + strings.Join(names, ", ") + "."})
	}
	return out
}

// canvasCIRepos lists the hive's managed repos as owner/name, the same
// set /api/ci-cost accepts (prQueueRepoAllowed).
func (s *Server) canvasCIRepos() []string {
	if s.deps == nil || s.deps.Config == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, configured := range s.deps.Config.Project.Repos {
		full := strings.TrimSpace(configured)
		if s.deps.Config.Project.Org != "" && !strings.Contains(full, "/") {
			full = s.deps.Config.Project.Org + "/" + full
		}
		if !validPRThroughputRepo(full) || seen[strings.ToLower(full)] {
			continue
		}
		seen[strings.ToLower(full)] = true
		out = append(out, full)
	}
	return out
}

// canvasCIRunsInWindow counts the runs created at or after since, the
// window rule buildCICost applies.
func canvasCIRunsInWindow(runs []ciCostRun, since time.Time) (all, completed int) {
	for _, r := range runs {
		if r.CreatedAt.Before(since) {
			continue
		}
		all++
		if r.Status == "completed" {
			completed++
		}
	}
	return all, completed
}

// handleCanvasCI serves the CI view as canvas components:
// GET /api/canvas/ci?hours=N (default 24, capped like /api/ci-cost).
// Read-only; each managed repo's runs come from the same cached listing
// /api/ci-cost reads (ciCostRuns), so it costs no extra API calls while
// that cache is warm. Registered next to /api/canvas/health on the same
// mux, behind the same authentication. 503 when the hive manages no
// repos; 502 when no repo's runs could be read.
func (s *Server) handleCanvasCI(w http.ResponseWriter, r *http.Request) {
	hours := ciCostDefaultHours
	if raw := strings.TrimSpace(r.URL.Query().Get("hours")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			jsonError(w, "hours must be a positive integer", http.StatusBadRequest)
			return
		}
		hours = n
	}
	if hours > ciCostMaxHours {
		hours = ciCostMaxHours
	}
	repos := s.canvasCIRepos()
	if len(repos) == 0 {
		jsonError(w, "no managed repos", http.StatusServiceUnavailable)
		return
	}
	now := time.Now().UTC()
	since := now.Add(-time.Duration(hours) * time.Hour)
	var counts []canvasCIRepoRuns
	var unavailable []string
	for _, repo := range repos {
		entry, err := s.ciCostRuns(r.Context(), repo, hours, now)
		if err != nil {
			slog.Warn("canvas ci: workflow runs unavailable", "repo", repo, "error", err)
			unavailable = append(unavailable, repo)
			continue
		}
		all, completed := canvasCIRunsInWindow(entry.runs, since)
		counts = append(counts, canvasCIRepoRuns{Repo: repo, Runs: all, Completed: completed, Truncated: entry.truncated})
	}
	if len(counts) == 0 {
		jsonError(w, "workflow runs unavailable", http.StatusBadGateway)
		return
	}
	jsonResponse(w, map[string]any{
		"timestamp":  now.Format(time.RFC3339),
		"hours":      hours,
		"components": buildCICanvas(counts, hours, unavailable),
	})
}

// handleAgentCanvasPage serves the agent-first front page at GET /ask.
// The document is a fixed constant, so it could join the startup hash
// set; it uses the per-response webstatic.ApplyDocumentScriptSrcElem
// path (built for rendered documents like /snapshot and /contribute)
// so its hash stays pinned by TestDynamicHTMLHandlersStampDocumentCSP.
func (s *Server) handleAgentCanvasPage(w http.ResponseWriter, r *http.Request) {
	doc := []byte(agentCanvasPageHTML)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	webstatic.ApplyDocumentScriptSrcElem(w, doc)
	_, _ = w.Write(doc)
}

const agentCanvasPageHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Hive — Ask</title>
<style>
:root{color-scheme:dark light}
body{font-family:system-ui,sans-serif;margin:0;background:#0a0a0a;color:#e6edf3}
main{max-width:1100px;margin:0 auto;padding:24px 16px 64px}
h1{font-size:1.4rem;margin:0 0 4px}
.sub{color:#8b949e;margin:0 0 16px}
.sub a{color:#58a6ff}
#agent-canvas-ask-form{display:flex;gap:8px;flex-wrap:wrap;margin:16px 0}
#agent-canvas-ask-input{flex:1 1 320px;padding:12px;border-radius:8px;border:1px solid #30363d;background:#0d1117;color:inherit;font-size:1rem}
button{padding:10px 16px;border-radius:8px;border:1px solid #30363d;background:#21262d;color:inherit;cursor:pointer}
button:disabled{opacity:.45;cursor:not-allowed}
.suggestions{display:flex;gap:8px;flex-wrap:wrap;margin:0 0 20px}
.suggestions button{background:transparent;color:#58a6ff}
#agent-canvas-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(240px,1fr));gap:12px}
.card{border:1px solid #30363d;border-radius:8px;padding:14px;background:#0d1117;overflow-wrap:anywhere}
.card h2{font-size:.95rem;margin:0 0 8px}
.card .value{font-size:1.6rem;font-weight:600}
.card .hint,.card .meta{color:#8b949e;font-size:.85rem}
.card table{border-collapse:collapse;width:100%;font-size:.9rem}
.card th,.card td{border-bottom:1px solid #21262d;padding:4px 6px;text-align:left}
.card.chart,.card.log{grid-column:1/-1}
.card pre.log-lines{margin:0;padding:10px;border-radius:6px;border:1px solid #21262d;background:#010409;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:.82rem;line-height:1.45;max-height:280px;overflow:auto;white-space:pre-wrap;overflow-wrap:anywhere}
.card .canvas-form{display:flex;flex-direction:column;gap:8px}
.card .canvas-form label{display:flex;flex-direction:column;gap:4px;font-size:.85rem;color:#8b949e}
.card .canvas-form input,.card .canvas-form select{padding:8px;border-radius:6px;border:1px solid #30363d;background:#010409;color:#e6edf3;font-size:.9rem}
.card svg{display:block;width:100%;height:auto}
.card svg text{fill:#e6edf3;font-size:11px}
.card svg .bar-value{fill:#8b949e}
.card svg rect{fill:#58a6ff}
.card .ask-action{margin-top:8px}
.card .pin{float:right;background:transparent;border:none;color:#58a6ff;padding:2px 4px}
.diff-old{color:#f85149;text-decoration:line-through}
.diff-new{color:#3fb950}
#agent-canvas-saved{margin-top:32px}
#agent-canvas-status{color:#8b949e;min-height:1.2em}
</style>
</head>
<body>
<main>
<h1>🐝 Ask Hive</h1>
<p class="sub">Ask by typing or speaking. Answers and reports appear as cards below.
Prefer the classic layout? <a href="/">Open the dashboard</a>.</p>

<form id="agent-canvas-ask-form">
<input id="agent-canvas-ask-input" type="text" autocomplete="off"
  placeholder="Are my hives healthy? Switch internal lanes to agy hydrogen…">
<button id="agent-canvas-ask-submit" type="submit">Ask</button>
<button id="agent-canvas-voice-btn" type="button" title="Voice input">🎙 Speak</button>
</form>

<div class="suggestions">
<button type="button" data-prompt="Are my hives healthy?">Are my hives healthy?</button>
<button type="button" data-prompt="Show CI queue by repo last 24h" data-canvas="ci">CI queue by repo, last 24h</button>
<button type="button" data-prompt="Why is this hive not listed publicly in the directory?">Why isn't this hive listed publicly?</button>
</div>

<p id="agent-canvas-status" role="status"></p>

<section aria-label="Canvas">
<div id="agent-canvas-grid"></div>
</section>

<section id="agent-canvas-saved" aria-label="Saved views">
<h2>Saved views</h2>
<div id="agent-canvas-saved-grid"></div>
<p class="meta">Pinned cards live in this browser only.</p>
</section>
</main>

<script>
(function () {
  'use strict';
  var grid = document.getElementById('agent-canvas-grid');
  var savedGrid = document.getElementById('agent-canvas-saved-grid');
  var statusEl = document.getElementById('agent-canvas-status');
  var input = document.getElementById('agent-canvas-ask-input');
  var form = document.getElementById('agent-canvas-ask-form');
  var voiceBtn = document.getElementById('agent-canvas-voice-btn');
  var PINNED_KEY = 'hive-canvas-pinned';
  var history = [];

  function authHeaders(extra) {
    var h = { 'Content-Type': 'application/json' };
    var t = localStorage.getItem('hive-token');
    if (t) h['Authorization'] = 'Bearer ' + t;
    return Object.assign(h, extra || {});
  }
  function setStatus(msg) { statusEl.textContent = msg || ''; }
  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text != null) n.textContent = String(text);
    return n;
  }
  function pinnedCards() {
    try { return JSON.parse(localStorage.getItem(PINNED_KEY) || '[]'); }
    catch (e) { return []; }
  }
  function savePinned(cards) {
    try { localStorage.setItem(PINNED_KEY, JSON.stringify(cards)); } catch (e) {}
  }
  function addPinButton(card, title, bodyText, comp) {
    var pin = el('button', 'pin', 'Pin');
    pin.type = 'button';
    pin.addEventListener('click', function () {
      var cards = pinnedCards();
      cards.push({ title: title, text: bodyText, component: comp });
      savePinned(cards);
      renderSaved();
    });
    card.appendChild(pin);
  }
  function renderSaved() {
    savedGrid.textContent = '';
    pinnedCards().forEach(function (c, i) {
      var unpin = el('button', 'pin', 'Unpin');
      unpin.type = 'button';
      unpin.addEventListener('click', function () {
        var cards = pinnedCards();
        cards.splice(i, 1);
        savePinned(cards);
        renderSaved();
      });
      if (c.component && typeof c.component === 'object') {
        var rescued = renderComponent(c.component, true);
        if (rescued) {
          rescued.appendChild(unpin);
          savedGrid.appendChild(rescued);
          return;
        }
      }
      var card = el('article', 'card');
      card.appendChild(el('h2', null, c.title || 'Saved card'));
      card.appendChild(el('p', null, c.text || ''));
      card.appendChild(unpin);
      savedGrid.appendChild(card);
    });
  }

  // Bar chart from data only (hivecommons/hive#23515): labels become SVG
  // text nodes via textContent, values are coerced to numbers and only
  // size the bars. Nothing from the payload reaches markup, attributes
  // other than numeric geometry, or styles.
  var SVG_NS = 'http://www.w3.org/2000/svg';
  var CHART_POINT_CAP = 50;
  function svgEl(tag, attrs) {
    var n = document.createElementNS(SVG_NS, tag);
    Object.keys(attrs || {}).forEach(function (k) { n.setAttribute(k, String(attrs[k])); });
    return n;
  }
  function renderChart(c) {
    var labels = Array.isArray(c.labels) ? c.labels : [];
    var values = Array.isArray(c.values) ? c.values : [];
    var n = Math.min(labels.length, values.length, CHART_POINT_CAP);
    var nums = [];
    var max = 0;
    for (var i = 0; i < n; i++) {
      var v = Number(values[i]);
      if (!isFinite(v) || v < 0) v = 0;
      nums.push(v);
      if (v > max) max = v;
    }
    var width = 400, rowH = 28, barW = 330;
    var svg = svgEl('svg', { viewBox: '0 0 ' + width + ' ' + Math.max(rowH * n, rowH), role: 'img' });
    svg.setAttribute('aria-label', String(c.title || 'Chart'));
    var unit = c.unit ? ' ' + String(c.unit) : '';
    for (var j = 0; j < n; j++) {
      var y = j * rowH;
      var label = svgEl('text', { x: 0, y: y + 11 });
      label.textContent = String(labels[j]);
      svg.appendChild(label);
      var w = max > 0 ? Math.round(nums[j] / max * barW) : 0;
      var bar = svgEl('rect', { x: 0, y: y + 14, width: w, height: 10 });
      var tip = svgEl('title');
      tip.textContent = String(labels[j]) + ': ' + nums[j] + unit;
      bar.appendChild(tip);
      svg.appendChild(bar);
      var val = svgEl('text', { x: w + 4, y: y + 23, 'class': 'bar-value' });
      val.textContent = nums[j] + unit;
      svg.appendChild(val);
    }
    return { node: svg, points: n };
  }

  // Closed catalog renderer: stat | table | text | link | chart | log | form.
  // Unknown types are dropped, and every value is set via textContent.
  var LOG_LINE_CAP = 200;
  var FORM_FIELD_CAP = 12;
  function renderLog(c) {
    var lines = Array.isArray(c.lines) ? c.lines : [];
    if (lines.length > LOG_LINE_CAP) lines = lines.slice(lines.length - LOG_LINE_CAP);
    var pre = el('pre', 'log-lines', lines.map(function (l) { return String(l); }).join('\n'));
    return { node: pre, count: lines.length };
  }
  function composeFormAsk(c, values) {
    if (typeof c.ask_template === 'string' && c.ask_template.trim()) {
      var out = c.ask_template;
      values.forEach(function (v) {
        out = out.split('{' + v.name + '}').join(v.value);
      });
      return out.trim();
    }
    var parts = [];
    values.forEach(function (v) {
      if (v.value) parts.push((v.label || v.name) + ': ' + v.value);
    });
    if (!parts.length) return '';
    return ((c.title ? c.title + ': ' : '') + parts.join(', ')).trim();
  }
  function renderForm(c) {
    var fields = Array.isArray(c.fields) ? c.fields.slice(0, FORM_FIELD_CAP) : [];
    var f = el('form', 'canvas-form');
    var controls = [];
    fields.forEach(function (field) {
      if (!field || typeof field !== 'object') return;
      var name = String(field.name || '');
      var labelText = String(field.label || name);
      var lbl = el('label', null, labelText);
      var ctrl;
      if (field.type === 'select' && Array.isArray(field.options)) {
        ctrl = document.createElement('select');
        field.options.forEach(function (opt) {
          var o = el('option', null, opt);
          o.value = String(opt);
          ctrl.appendChild(o);
        });
        if (field.value != null) ctrl.value = String(field.value);
      } else {
        ctrl = document.createElement('input');
        ctrl.type = field.type === 'number' ? 'number' : 'text';
        if (field.placeholder) ctrl.placeholder = String(field.placeholder);
        if (field.value != null) ctrl.value = String(field.value);
      }
      lbl.appendChild(ctrl);
      f.appendChild(lbl);
      controls.push({ name: name, label: labelText, node: ctrl });
    });
    var submit = el('button', null, c.submit_label || 'Ask');
    submit.type = 'submit';
    f.appendChild(submit);
    f.addEventListener('submit', function (ev) {
      ev.preventDefault();
      var vals = controls.map(function (item) {
        return { name: item.name, label: item.label, value: String(item.node.value || '').trim() };
      });
      var composed = composeFormAsk(c, vals);
      if (!composed) return;
      submit.disabled = true;
      ask(composed)
        .catch(function (e) { setStatus('Ask failed: ' + e.message); })
        .then(function () { submit.disabled = false; });
    });
    return { node: f, count: controls.length };
  }
  function renderComponent(c, skipPin) {
    if (!c || typeof c !== 'object') return null;
    var card = el('article', 'card');
    if (c.title) card.appendChild(el('h2', null, c.title));
    var bodyText = '';
    if (c.type === 'stat') {
      if (c.label) card.appendChild(el('div', 'meta', c.label));
      card.appendChild(el('div', 'value', c.value || ''));
      if (c.hint) card.appendChild(el('div', 'hint', c.hint));
      bodyText = (c.label || '') + ': ' + (c.value || '');
    } else if (c.type === 'table') {
      var table = document.createElement('table');
      var cols = Array.isArray(c.columns) ? c.columns : [];
      var head = document.createElement('tr');
      cols.forEach(function (name) { head.appendChild(el('th', null, name)); });
      table.appendChild(head);
      (Array.isArray(c.rows) ? c.rows : []).forEach(function (row) {
        var tr = document.createElement('tr');
        (Array.isArray(row) ? row : []).forEach(function (cell) {
          tr.appendChild(el('td', null, cell));
        });
        table.appendChild(tr);
      });
      card.appendChild(table);
      bodyText = (c.title || 'Table') + ': ' + (Array.isArray(c.rows) ? c.rows.length : 0) + ' rows';
    } else if (c.type === 'text') {
      card.appendChild(el('p', null, c.text || ''));
      bodyText = c.text || '';
    } else if (c.type === 'link') {
      var a = el('a', null, c.label || c.url || '');
      a.href = /^(https?:|\/)/i.test(String(c.url || '')) ? String(c.url) : '#';
      card.appendChild(a);
      bodyText = c.url || '';
    } else if (c.type === 'chart') {
      card.classList.add('chart');
      var chart = renderChart(c);
      card.appendChild(chart.node);
      if (c.hint) card.appendChild(el('div', 'hint', c.hint));
      bodyText = (c.title || 'Chart') + ': ' + chart.points + ' points';
    } else if (c.type === 'log') {
      card.classList.add('log');
      var logView = renderLog(c);
      card.appendChild(logView.node);
      if (c.hint) card.appendChild(el('div', 'hint', c.hint));
      bodyText = (c.title || 'Log') + ': ' + logView.count + ' lines';
    } else if (c.type === 'form') {
      var formView = renderForm(c);
      card.appendChild(formView.node);
      if (c.hint) card.appendChild(el('div', 'hint', c.hint));
      bodyText = (c.title || 'Form') + ': ' + formView.count + ' fields';
    } else {
      return null;
    }
    // One-tap action (hivecommons/hive#23529): the component carries only
    // a prefilled ask string; the button label is fixed here and the ask
    // goes through the same ask() a typed question does, so a write comes
    // back as a proposal card that still needs Apply. Pinned copies skip
    // it, since their ask describes an older snapshot.
    if (!skipPin && typeof c.ask === 'string' && c.ask.trim()) {
      var prefilled = c.ask.trim();
      var act = el('button', 'ask-action', 'Ask Hive to fix it');
      act.type = 'button';
      act.title = prefilled;
      act.addEventListener('click', function () {
        act.disabled = true;
        ask(prefilled)
          .catch(function (e) { setStatus('Ask failed: ' + e.message); })
          .then(function () { act.disabled = false; });
      });
      card.appendChild(act);
    }
    if (!skipPin) addPinButton(card, c.title || c.label || c.type, bodyText, c);
    return card;
  }

  function renderAnswerCard(answer) {
    var comp = { type: 'text', title: 'Answer', text: answer };
    var card = renderComponent(comp);
    if (card) grid.prepend(card);
    return card;
  }

  // Diff/confirm card for a chat config proposal. Applying is the only
  // write path and happens only on this explicit click, through the
  // same checked endpoint the dashboard chat card uses.
  function renderProposalCard(p) {
    var card = el('article', 'card');
    card.appendChild(el('h2', null, 'Proposed change'));
    var who = el('div', null, '');
    who.appendChild(el('strong', null, p.agent || ''));
    who.appendChild(document.createTextNode(
      ': ' + (p.section || '') + ' · ' + (p.field || '')));
    card.appendChild(who);
    var diff = el('div', null, '');
    diff.appendChild(el('code', 'diff-old', p.before || '(unset)'));
    diff.appendChild(document.createTextNode(' → '));
    diff.appendChild(el('code', 'diff-new', p.after || '(unset)'));
    card.appendChild(diff);
    if (p.effect) card.appendChild(el('div', 'meta', p.effect));
    if (p.why) card.appendChild(el('div', 'meta', p.why));
    var actions = el('div', null, '');
    var apply = el('button', null, 'Apply');
    var dismiss = el('button', null, 'Dismiss');
    apply.type = 'button'; dismiss.type = 'button';
    apply.addEventListener('click', async function () {
      apply.disabled = true; dismiss.disabled = true;
      try {
        var res = await fetch('/api/config/agent/' +
          encodeURIComponent(String(p.agent || '')) + '/' +
          encodeURIComponent(String(p.section || '')), {
          method: 'PUT',
          headers: authHeaders({ 'X-Hive-Chat-Proposal': String(p.id || '') }),
          body: JSON.stringify((p.body && typeof p.body === 'object') ? p.body : {})
        });
        var data = await res.json().catch(function () { return {}; });
        if (res.ok) {
          actions.textContent = data.restart_error
            ? 'Saved; restart failed. Restart the agent to pick it up.' : 'Applied.';
        } else if (res.status === 409) {
          actions.textContent = 'Not applied: ' + (data.error || 'stale proposal') + '. Ask again.';
        } else {
          setStatus('Apply failed: ' + (data.error || ('HTTP ' + res.status)));
          apply.disabled = false; dismiss.disabled = false;
        }
      } catch (e) {
        actions.textContent = 'Not applied: network error.';
        apply.disabled = false; dismiss.disabled = false;
      }
    });
    dismiss.addEventListener('click', async function () {
      dismiss.disabled = true;
      try {
        await fetch('/api/chat/config-proposals/' +
          encodeURIComponent(String(p.id || '')) + '/decline',
          { method: 'POST', headers: authHeaders() });
      } catch (e) { /* the proposal expires on its own */ }
      actions.textContent = 'Dismissed.';
    });
    actions.appendChild(document.createTextNode(' '));
    actions.appendChild(apply);
    actions.appendChild(document.createTextNode(' '));
    actions.appendChild(dismiss);
    card.appendChild(actions);
    grid.prepend(card);
  }

  async function ask(q) {
    setStatus('Asking…');
    var res = await fetch('/api/chat', {
      method: 'POST',
      headers: authHeaders(),
      body: JSON.stringify({ query: q, history: history.slice(-10) })
    });
    var data = await res.json().catch(function () { return {}; });
    if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
    history.push({ role: 'user', text: q });
    if (!data.answer && data.accepted) {
      renderAnswerCard('Sent to Hive Chat (#' + data.seq + '); open the dashboard chat for the reply.');
    }
    if (data.answer) {
      history.push({ role: 'assistant', text: String(data.answer) });
      renderAnswerCard(String(data.answer));
    }
    if (data.config_proposal && typeof data.config_proposal === 'object') {
      renderProposalCard(data.config_proposal);
    }
    setStatus('');
  }

  form.addEventListener('submit', function (ev) {
    ev.preventDefault();
    var q = input.value.trim();
    if (!q) return;
    input.value = '';
    ask(q).catch(function (e) { setStatus('Ask failed: ' + e.message); });
  });

  // Generated CI view: the "CI queue" prompt renders GET /api/canvas/ci
  // (runs per repo from the /api/ci-cost data) without an LLM in the
  // loop. Cards land at the top of the canvas and pin like any other.
  async function loadCIView() {
    setStatus('Loading CI runs…');
    try {
      var res = await fetch('/api/canvas/ci', { headers: authHeaders() });
      var data = await res.json().catch(function () { return {}; });
      if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
      var comps = Array.isArray(data.components) ? data.components : [];
      for (var i = comps.length - 1; i >= 0; i--) {
        var card = renderComponent(comps[i]);
        if (card) grid.prepend(card);
      }
      setStatus('');
    } catch (e) {
      setStatus('');
      var failed = renderComponent({
        type: 'text', title: 'CI view unavailable', text: String(e.message || e)
      });
      if (failed) grid.prepend(failed);
    }
  }

  document.querySelectorAll('.suggestions button').forEach(function (b) {
    b.addEventListener('click', function () {
      if (b.getAttribute('data-canvas') === 'ci') { loadCIView(); return; }
      ask(b.getAttribute('data-prompt'))
        .catch(function (e) { setStatus('Ask failed: ' + e.message); });
    });
  });

  // Voice input via the Web Speech API when the browser offers it;
  // the button disables itself otherwise, so typing always works.
  var Ctor = window.SpeechRecognition || window.webkitSpeechRecognition || null;
  if (!Ctor) {
    voiceBtn.disabled = true;
    voiceBtn.title = 'Voice input is not supported in this browser';
  } else {
    var recog = null;
    voiceBtn.addEventListener('click', function () {
      if (recog) { recog.stop(); return; }
      recog = new Ctor();
      recog.lang = document.documentElement.lang || 'en-US';
      recog.interimResults = false;
      recog.onresult = function (ev) {
        var text = '';
        for (var i = 0; i < ev.results.length; i++) {
          if (ev.results[i].isFinal) text += ev.results[i][0].transcript;
        }
        recog = null;
        voiceBtn.textContent = '🎙 Speak';
        text = text.trim();
        if (text) {
          input.value = text;
          ask(text).catch(function (e) { setStatus('Ask failed: ' + e.message); });
        }
      };
      recog.onerror = function () {
        recog = null;
        voiceBtn.textContent = '🎙 Speak';
        setStatus('Voice input failed; typing still works.');
      };
      recog.onend = function () {
        if (recog) { recog = null; voiceBtn.textContent = '🎙 Speak'; }
      };
      voiceBtn.textContent = '⏹ Stop';
      try { recog.start(); }
      catch (e) { recog = null; voiceBtn.textContent = '🎙 Speak'; }
    });
  }

  async function loadHealth() {
    try {
      var res = await fetch('/api/canvas/health', { headers: authHeaders() });
      var data = await res.json().catch(function () { return {}; });
      if (!res.ok) throw new Error(data.error || ('HTTP ' + res.status));
      (Array.isArray(data.components) ? data.components : []).forEach(function (c) {
        var card = renderComponent(c);
        if (card) grid.appendChild(card);
      });
    } catch (e) {
      var card = renderComponent({
        type: 'text', title: 'Health view unavailable', text: String(e.message || e)
      });
      if (card) grid.appendChild(card);
    }
  }

  renderSaved();
  loadHealth();
})();
</script>
</body>
</html>
`
