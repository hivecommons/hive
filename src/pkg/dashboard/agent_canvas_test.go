package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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
}
