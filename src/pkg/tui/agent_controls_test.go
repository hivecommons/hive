package tui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// enterKey and escKey are shared with modelpicker_test.go.
var controlsKey = runeKey("c")

// fakeControls is a dashboard serving agent settings and recording every
// request. writeStatus, when non-zero, makes every write fail with that status
// and writeError as the body.
type fakeControls struct {
	mu          sync.Mutex
	agents      []client.AgentSettings
	catalog     []client.BackendCatalogEntry
	gateways    []string
	writeStatus int
	writeError  string
	writes      []string
	gets        []string
}

func (f *fakeControls) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	write := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Method == http.MethodGet {
		f.gets = append(f.gets, r.URL.Path)
		switch r.URL.Path {
		case "/api/status":
			write(map[string]any{"agents": f.agents})
		case "/api/config/backends":
			write(f.catalog)
		case "/api/config/governor/gateways":
			gws := []map[string]string{}
			for _, g := range f.gateways {
				gws = append(gws, map[string]string{"name": g})
			}
			write(map[string]any{"gateways": gws})
		default:
			http.NotFound(w, r)
		}
		return
	}
	f.writes = append(f.writes, r.Method+" "+r.URL.Path)
	if f.writeStatus != 0 {
		http.Error(w, f.writeError, f.writeStatus)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/"), "/")
	resp := map[string]any{"ok": true, "agent": parts[1]}
	switch parts[0] {
	case "restart":
		resp["status"] = "restarted"
	case "effort":
		resp["status"] = "effort_set"
		if parts[2] != "default" {
			resp["reasoning_effort"] = parts[2]
		}
	case "switch":
		resp["status"] = "switched"
		resp["backend"] = parts[2]
	case "unpin":
		resp["status"] = "unpinned"
		resp["dimension"] = parts[2]
	}
	write(resp)
}

func (f *fakeControls) record() (writes, gets []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...), append([]string(nil), f.gets...)
}

func serveControls(t *testing.T, f *fakeControls) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(server.Close)
	pinDashboard(t, server.URL)
}

// runControlsCmd runs cmd and feeds the overlay's own messages back, following
// batches. Every other message (the frame's poll) is run and discarded, so its
// requests still reach the fake.
func runControlsCmd(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			m = runControlsCmd(t, m, c)
		}
	case agentControlsSnapshotMsg, agentControlsActionMsg:
		next, follow := m.Update(msg)
		m = runControlsCmd(t, next.(model), follow)
	}
	return m
}

func pressControls(t *testing.T, m model, keys ...tea.KeyMsg) model {
	t.Helper()
	for _, k := range keys {
		next, cmd := m.Update(k)
		m = runControlsCmd(t, next.(model), cmd)
	}
	return m
}

func twoAgentSettings() []client.AgentSettings {
	return []client.AgentSettings{
		{Name: "scanner", CLI: "claude", Model: "claude-opus-4-6", Restarts: 2},
		{Name: "reviewer", CLI: "claude", Model: "claude-sonnet-4-6", ReasoningEffort: "high", PinnedCli: true},
	}
}

func TestAgentControlsCancelSendsNoWrite(t *testing.T) {
	f := &fakeControls{agents: twoAgentSettings()}
	serveControls(t, f)
	m := pressControls(t, modelWithTwoAgents(), controlsKey)
	if m.agentControls == nil || m.agentControls.Refreshing() {
		t.Fatal("c did not open and load the agent controls")
	}

	m = pressControls(t, m, enterKey)
	if !m.agentControls.Confirming() {
		t.Fatal("enter on Restart did not open the confirmation")
	}
	if q := m.agentControls.Proposed().Question(client.AgentSettings{}); q != "Restart scanner?" {
		t.Errorf("question = %q, want it to name the agent", q)
	}
	if v := m.View(); !strings.Contains(v, "Restart scanner?") {
		t.Errorf("confirmation does not show the target:\n%s", v)
	}
	m = pressControls(t, m, escKey)
	m = pressControls(t, m, enterKey, runeKey("n"))
	if m.agentControls == nil || m.agentControls.Confirming() {
		t.Fatal("cancelling should close only the confirmation")
	}
	if writes, _ := f.record(); len(writes) != 0 {
		t.Errorf("cancelled confirmations sent writes: %v", writes)
	}
}

func TestAgentControlsWriteStaysOnOpenedAgentAcrossRosterRefresh(t *testing.T) {
	f := &fakeControls{agents: twoAgentSettings()}
	serveControls(t, f)
	m := pressControls(t, modelWithTwoAgents(), runeKey("j"), controlsKey)
	if got := m.agentControls.Agent(); got != "reviewer" {
		t.Fatalf("overlay opened for %q, want reviewer", got)
	}
	m = pressControls(t, m, enterKey)

	// A roster refresh lands while the question is open and no longer lists
	// reviewer, so the pane's selection moves to another agent.
	next, _ := m.Update(panes.AgentsMsg{Agents: []client.Agent{
		{Name: "scanner", Enabled: true, Backend: "claude"},
		{Name: "planner", Enabled: true, Backend: "claude"},
	}})
	m = next.(model)
	if got := selectedName(t, m); got == "reviewer" {
		t.Fatal("test setup: the refresh should have moved the selection off reviewer")
	}
	_, getsBefore := f.record()

	m = pressControls(t, m, runeKey("y"))
	writes, gets := f.record()
	if len(writes) != 1 || writes[0] != "POST /api/restart/reviewer" {
		t.Fatalf("writes = %v, want exactly POST /api/restart/reviewer", writes)
	}
	if !strings.Contains(m.footerStatus, "reviewer restarted") {
		t.Errorf("footer = %q, want the restart receipt", m.footerStatus)
	}
	newGets := gets[len(getsBefore):]
	if !containsPath(newGets, "/api/agents") || !containsPath(newGets, "/api/status") {
		t.Errorf("a successful write must re-read the overlay and re-poll the roster; GETs after it: %v", newGets)
	}
	if m.agentControls == nil || m.agentControls.Pending() || m.agentControls.Refreshing() {
		t.Error("the overlay should stay open with the write answered and the agent re-read")
	}
}

func TestAgentControlsEffortSendsChosenLevel(t *testing.T) {
	f := &fakeControls{agents: twoAgentSettings()}
	serveControls(t, f)
	m := pressControls(t, modelWithTwoAgents(), controlsKey, runeKey("j"), runeKey("j"), enterKey)
	if !m.agentControls.Choosing() {
		t.Fatal("enter on Reasoning effort did not open the level list")
	}
	// The list starts on the current value (default); the next entry is low.
	m = pressControls(t, m, runeKey("j"), enterKey)
	want := "Set scanner's reasoning effort to low?"
	if q := m.agentControls.Proposed().Question(client.AgentSettings{}); q != want {
		t.Fatalf("question = %q, want %q", q, want)
	}
	m = pressControls(t, m, runeKey("y"))
	if writes, _ := f.record(); len(writes) != 1 || writes[0] != "POST /api/effort/scanner/low" {
		t.Fatalf("writes = %v, want POST /api/effort/scanner/low", writes)
	}
	if !strings.Contains(m.footerStatus, "scanner reasoning effort → low") {
		t.Errorf("footer = %q", m.footerStatus)
	}
}

func TestAgentControlsBackendSwitchOffersConfiguredGateways(t *testing.T) {
	f := &fakeControls{agents: twoAgentSettings(), gateways: []string{"team-gw", "Claude"}}
	serveControls(t, f)
	m := modelWithTwoAgents()
	m.height = 60 // tall enough to show the whole list without windowing
	m = pressControls(t, m, controlsKey)
	m = pressControls(t, m, runeKey("j"), runeKey("j"), runeKey("j"), enterKey)
	if !m.agentControls.Choosing() {
		t.Fatal("enter on Backend did not open the backend list")
	}
	view := m.View()
	if !strings.Contains(view, "team-gw") {
		t.Errorf("a configured gateway is not offered:\n%s", view)
	}
	if strings.Contains(view, "Claude") {
		t.Errorf("a gateway named like a known backend must not be listed twice:\n%s", view)
	}
	// Step to the end of the list, which is the gateway.
	for range 20 {
		m = pressControls(t, m, runeKey("j"))
	}
	m = pressControls(t, m, enterKey, runeKey("y"))
	if writes, _ := f.record(); len(writes) != 1 || writes[0] != "POST /api/switch/scanner/team-gw" {
		t.Fatalf("writes = %v, want POST /api/switch/scanner/team-gw", writes)
	}
}

func TestAgentControlsUnpinsWhatTheHiveReportsPinned(t *testing.T) {
	f := &fakeControls{agents: twoAgentSettings()}
	serveControls(t, f)
	m := pressControls(t, modelWithTwoAgents(), runeKey("j"), controlsKey)
	m = pressControls(t, m, runeKey("j"), runeKey("j"), runeKey("j"), runeKey("j"), enterKey)
	if q := m.agentControls.Proposed().Question(client.AgentSettings{}); q != "Unpin reviewer's backend?" {
		t.Fatalf("question = %q, want the unpin the pinned backend offers", q)
	}
	m = pressControls(t, m, runeKey("y"))
	if writes, _ := f.record(); len(writes) != 1 || writes[0] != "POST /api/unpin/reviewer/cli" {
		t.Fatalf("writes = %v, want POST /api/unpin/reviewer/cli", writes)
	}
}

func TestAgentControlsShowsServerErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"rejected", http.StatusBadRequest, `{"error":"refused"}`, "refused"},
		{"forbidden", http.StatusForbidden, `{"error":"owner access required"}`, "failed: owner access required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeControls{agents: twoAgentSettings(), writeStatus: tc.status, writeError: tc.body}
			serveControls(t, f)
			m := pressControls(t, modelWithTwoAgents(), controlsKey, enterKey, runeKey("y"))
			if writes, _ := f.record(); len(writes) != 1 {
				t.Fatalf("writes = %v, want the one confirmed write", writes)
			}
			if v := m.View(); !strings.Contains(v, tc.want) {
				t.Errorf("overlay does not show the server's answer %q:\n%s", tc.want, v)
			}
			if m.footerStatus != "" {
				t.Errorf("a failed write must not leave a receipt, footer = %q", m.footerStatus)
			}
		})
	}
}

func TestAgentControlsNeedAgentsPaneFocus(t *testing.T) {
	m := modelWithTwoAgents()
	m.focus = (paneAgentsIndex + 1) % paneCount
	next, cmd := m.Update(controlsKey)
	if next.(model).agentControls != nil || cmd != nil {
		t.Error("c opened the agent controls without the Agents pane focused")
	}
}

func containsPath(paths []string, want string) bool {
	for _, p := range paths {
		if p == want {
			return true
		}
	}
	return false
}
