package tui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

var inspectKey = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("i")}

// agentDetailDashboard serves each agent's own output and kick history, and
// records which requests it saw. The returned func reads that record.
func agentDetailDashboard(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.RequestURI())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/pane/"):
			name := strings.TrimPrefix(r.URL.Path, "/api/pane/")
			_, _ = w.Write([]byte(`{"agent":"` + name + `","lines":["` + name + ` output"],"count":1}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/kick-outcomes":
			name := r.URL.Query().Get("agent")
			_, _ = w.Write([]byte(`{"detail":true,"agent":"` + name + `","kicks":[{"agent":"` + name + `","summary":"` + name + ` kick","at":"2026-12-12T10:00:00Z"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	pinDashboard(t, server.URL)
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func modelWithTwoAgents() model {
	m := newModel()
	m.width, m.height = 100, 30
	next, _ := m.Update(panes.AgentsMsg{Agents: []client.Agent{
		{Name: "scanner", Enabled: true, Backend: "claude"},
		{Name: "reviewer", Enabled: true, Backend: "claude"},
	}})
	return next.(model)
}

func applyDetailCmds(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	for _, msg := range drain(cmd) {
		next, _ := m.Update(msg)
		m = next.(model)
	}
	return m
}

func selectedName(t *testing.T, m model) string {
	t.Helper()
	name, _, ok := m.panes[paneAgentsIndex].(panes.Agents).SelectedAgent()
	if !ok {
		t.Fatal("no agent selected")
	}
	return name
}

func TestInspectShowsSelectedAgentOutputAndHistory(t *testing.T) {
	seen := agentDetailDashboard(t)
	m := modelWithTwoAgents()
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	m = next.(model)

	next, cmd := m.Update(inspectKey)
	m = next.(model)
	if m.agentDetail == nil || m.agentDetail.Agent() != "reviewer" {
		t.Fatalf("i did not open the detail view for the selected agent: %+v", m.agentDetail)
	}
	m = applyDetailCmds(t, m, cmd)

	view := m.View()
	for _, want := range []string{"reviewer output", "reviewer kick"} {
		if !strings.Contains(view, want) {
			t.Errorf("view does not show %q:\n%s", want, view)
		}
	}
	requests := seen()
	got := strings.Join(requests, " ")
	if !strings.Contains(got, "/api/pane/reviewer?lines=") || !strings.Contains(got, "/api/kick-outcomes?agent=reviewer") {
		t.Errorf("requests = %v, want both reads addressed to reviewer", requests)
	}

	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(model)
	if m.agentDetail != nil {
		t.Fatal("esc did not close the detail view")
	}
	if got := selectedName(t, m); got != "reviewer" {
		t.Errorf("selection after returning = %q, want reviewer", got)
	}
}

func TestInspectDropsResultsForAnotherAgentOrView(t *testing.T) {
	agentDetailDashboard(t)
	m := modelWithTwoAgents()
	next, firstCmd := m.Update(inspectKey)
	m = next.(model)
	stale := drain(firstCmd)

	// Moving the selection inside the view opens a fresh one for reviewer.
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	m = next.(model)
	if m.agentDetail == nil || m.agentDetail.Agent() != "reviewer" {
		t.Fatalf("j did not move the view to the next agent: %+v", m.agentDetail)
	}
	if got := selectedName(t, m); got != "reviewer" {
		t.Errorf("roster selection = %q, want reviewer", got)
	}

	// scanner's reads answer late, after the move.
	for _, msg := range stale {
		next, _ := m.Update(msg)
		m = next.(model)
	}
	if view := m.View(); strings.Contains(view, "scanner output") || strings.Contains(view, "scanner kick") {
		t.Fatalf("a late result for the previous agent was shown:\n%s", view)
	}

	m = applyDetailCmds(t, m, cmd)
	view := m.View()
	if !strings.Contains(view, "reviewer output") || strings.Contains(view, "scanner output") {
		t.Fatalf("view mixes agents:\n%s", view)
	}

	// A result naming another agent under the current view id is dropped too.
	next, _ = m.Update(agentDetailOutputMsg{detailID: m.agentDetailID, agent: "scanner",
		output: client.PaneOutput{Agent: "scanner", Lines: []string{"scanner output"}}})
	if view := next.(model).View(); strings.Contains(view, "scanner output") {
		t.Fatalf("a result for another agent was applied:\n%s", view)
	}
}

func TestInspectKeepsItsAgentAcrossRosterRefresh(t *testing.T) {
	agentDetailDashboard(t)
	m := modelWithTwoAgents()
	next, cmd := m.Update(inspectKey)
	m = next.(model)

	// The roster reorders while the view is open.
	next, _ = m.Update(panes.AgentsMsg{Agents: []client.Agent{
		{Name: "reviewer", Enabled: true},
		{Name: "scanner", Enabled: true},
	}})
	m = next.(model)
	m = applyDetailCmds(t, m, cmd)
	if m.agentDetail == nil || m.agentDetail.Agent() != "scanner" {
		t.Fatalf("view agent after refresh = %+v, want scanner", m.agentDetail)
	}
	if !strings.Contains(m.View(), "scanner output") {
		t.Fatalf("view lost scanner's output after a roster refresh:\n%s", m.View())
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if got := selectedName(t, next.(model)); got != "scanner" {
		t.Errorf("selection after returning = %q, want scanner", got)
	}
}

func TestInspectShowsDeniedReads(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	pinDashboard(t, server.URL)

	m := modelWithTwoAgents()
	next, cmd := m.Update(inspectKey)
	m = applyDetailCmds(t, next.(model), cmd)
	view := m.View()
	if !strings.Contains(view, "Output denied") || !strings.Contains(view, "Kick history denied") {
		t.Fatalf("denied reads are not shown as denied:\n%s", view)
	}
}

func TestInspectKeyRequiresFocusedSelectedAgent(t *testing.T) {
	m := modelWithTwoAgents()
	m.focus = paneRunsIndex
	next, cmd := m.Update(inspectKey)
	if cmd != nil || next.(model).agentDetail != nil {
		t.Fatal("i opened the detail view while another pane was focused")
	}

	empty := newModel()
	next, cmd = empty.Update(inspectKey)
	if cmd != nil || next.(model).agentDetail != nil {
		t.Fatal("i opened the detail view without a selected row")
	}
}

func TestInspectViewSwallowsOtherKeys(t *testing.T) {
	m := modelWithTwoAgents()
	m.agentDetail = func() *panes.AgentDetailOverlay { o := panes.NewAgentDetailOverlay("scanner", ""); return &o }()
	for _, key := range []string{"q", "p", "K"} {
		next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		got := next.(model)
		if cmd != nil || got.agentDetail == nil || got.confirm != nil || got.kickPending != "" {
			t.Fatalf("%q escaped the detail view", key)
		}
	}
}
