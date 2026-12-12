package tui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

const gateDraftPlan = `{"ok":true,"plan":{"epicId":"epic-7","epicTitle":"Draft plan","planStatus":"draft","approved":false,"designStatus":"requested","children":[
  {"id":"child-9","title":"Human task","execution":"human_required","planRef":"T1","status":"open"}
]}}`

// planGateServer answers the gate routes and records every request.
func planGateServer(t *testing.T, role, plan string, writeStatus int) *[]string {
	t.Helper()
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.EscapedPath())
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/role":
			_, _ = io.WriteString(w, role)
		case "/api/plan/epic-7":
			_, _ = io.WriteString(w, plan)
		case "/api/plan/epic-7/design/approve", "/api/plan/epic-7/child/child-9":
			if writeStatus != http.StatusOK {
				w.WriteHeader(writeStatus)
				_, _ = io.WriteString(w, `{"error":"refused"}`)
				return
			}
			_, _ = io.WriteString(w, `{"ok":true,"status":"approved"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	pinDashboard(t, server.URL)
	return &paths
}

func gateModel(t *testing.T, gates ...client.PlanGate) model {
	t.Helper()
	m := newModel()
	m.width, m.height = 100, 30
	m.focus = paneRunsIndex
	next, _ := m.Update(panes.RunsMsg{Runs: []client.Run{{Key: "hivecommons/hive#8309", WaitingOn: client.RunWaitingOnHuman, PlanEpicID: "epic-8309"}}})
	m = next.(model)
	next, _ = m.Update(panes.PlanGatesMsg{Gates: gates})
	m = next.(model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	return next.(model)
}

var (
	designGate = client.PlanGate{Kind: client.PlanGateDesign, EpicID: "epic-7", EpicTitle: "Draft plan"}
	childGate  = client.PlanGate{Kind: client.PlanGateChild, EpicID: "epic-7", EpicTitle: "Draft plan", ChildID: "child-9", ChildRef: "T1", ChildTitle: "Human task"}
)

func pressKey(m model, key string) (model, tea.Cmd) {
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
	return next.(model), cmd
}

func TestPlanGateApproveConfirmsChildThenSendsOnlyChildAction(t *testing.T) {
	paths := planGateServer(t, `{"role":"owner"}`, gateDraftPlan, http.StatusOK)
	m := gateModel(t, childGate)

	m, cmd := pressKey(m, "a")
	if cmd != nil || m.gateConfirm == nil {
		t.Fatalf("a on a child gate must only open the confirmation; cmd=%v confirm=%v", cmd != nil, m.gateConfirm)
	}
	view := m.View()
	for _, want := range []string{"Approve child work?", "Plan: epic-7 Draft plan", "Child: T1 child-9 Human task"} {
		if !strings.Contains(view, want) {
			t.Errorf("confirmation missing %q:\n%s", want, view)
		}
	}
	if len(*paths) != 0 {
		t.Fatalf("opening the confirmation sent requests: %v", *paths)
	}

	m, cmd = pressKey(m, "y")
	if cmd == nil {
		t.Fatal("y returned no command")
	}
	msg, ok := cmd().(planGateActionMsg)
	if !ok || msg.err != nil {
		t.Fatalf("gate action returned %#v", msg)
	}
	want := []string{"GET /api/role", "GET /api/plan/epic-7", "POST /api/plan/epic-7/child/child-9"}
	if strings.Join(*paths, ",") != strings.Join(want, ",") {
		t.Fatalf("paths = %v, want %v (the design gate on the same plan must not be touched)", *paths, want)
	}
	next, refresh := m.Update(msg)
	m = next.(model)
	if m.gateConfirm != nil {
		t.Error("confirmation still open after the result")
	}
	if !strings.Contains(m.footerStatus, "child-9") || !strings.Contains(m.footerStatus, "approved") {
		t.Errorf("footer = %q, want the approved child", m.footerStatus)
	}
	if refresh == nil {
		t.Error("gate approval did not refresh")
	}
}

func TestPlanGateApproveDesignUsesDesignRoute(t *testing.T) {
	paths := planGateServer(t, `{"role":"owner"}`, gateDraftPlan, http.StatusOK)
	m := gateModel(t, designGate)

	m, _ = pressKey(m, "a")
	if view := m.View(); !strings.Contains(view, "Approve design?") || strings.Contains(view, "Child:") {
		t.Fatalf("design confirmation:\n%s", view)
	}
	_, cmd := pressKey(m, "y")
	if msg := cmd().(planGateActionMsg); msg.err != nil {
		t.Fatalf("design approve err = %v", msg.err)
	}
	want := []string{"GET /api/role", "GET /api/plan/epic-7", "POST /api/plan/epic-7/design/approve"}
	if strings.Join(*paths, ",") != strings.Join(want, ",") {
		t.Fatalf("paths = %v, want %v", *paths, want)
	}
}

func TestPlanGateChangedIsNotSentAndRefreshes(t *testing.T) {
	approved := strings.Replace(gateDraftPlan, `"execution":"human_required"`, `"execution":"agent_suitable"`, 1)
	paths := planGateServer(t, `{"role":"owner"}`, approved, http.StatusOK)
	m := gateModel(t, childGate)

	m, _ = pressKey(m, "a")
	m, cmd := pressKey(m, "y")
	msg := cmd().(planGateActionMsg)
	for _, p := range *paths {
		if strings.HasPrefix(p, "POST ") {
			t.Fatalf("a changed gate was still written: %v", *paths)
		}
	}
	next, refresh := m.Update(msg)
	m = next.(model)
	if !strings.Contains(m.footerStatus, "gate changed") {
		t.Errorf("footer = %q, want the gate-changed result", m.footerStatus)
	}
	if refresh == nil {
		t.Error("a changed gate did not refresh")
	}
	runs := m.panes[paneRunsIndex].(panes.Runs)
	if gate, ok := runs.SelectedGate(); !ok || gate.ChildID != "child-9" {
		t.Error("the gate was removed locally; only the refresh may clear it")
	}
}

func TestPlanGatePermissionDeniedShowsResultAndRefreshes(t *testing.T) {
	planGateServer(t, `{"role":"owner"}`, gateDraftPlan, http.StatusForbidden)
	m := gateModel(t, designGate)

	m, _ = pressKey(m, "a")
	m, cmd := pressKey(m, "y")
	msg := cmd().(planGateActionMsg)
	if !client.IsForbidden(msg.err) {
		t.Fatalf("err = %v, want forbidden", msg.err)
	}
	next, refresh := m.Update(msg)
	m = next.(model)
	if !strings.Contains(m.footerStatus, "owner access required") {
		t.Errorf("footer = %q, want owner access required", m.footerStatus)
	}
	if strings.Contains(m.footerStatus, "approved") {
		t.Errorf("footer = %q reports approval after a refusal", m.footerStatus)
	}
	if refresh == nil {
		t.Error("a refused approval did not refresh")
	}
}

func TestPlanGateCancelAndRejectSendNothing(t *testing.T) {
	paths := planGateServer(t, `{"role":"owner"}`, gateDraftPlan, http.StatusOK)
	m := gateModel(t, childGate)

	m, _ = pressKey(m, "a")
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = next.(model)
	if cmd != nil || m.gateConfirm != nil {
		t.Fatal("esc did not cancel the gate confirmation")
	}
	m, cmd = pressKey(m, "x")
	if cmd != nil {
		t.Fatal("x on a plan gate returned a command")
	}
	if !strings.Contains(m.footerStatus, "No reject") {
		t.Errorf("footer = %q, want the no-reject explanation", m.footerStatus)
	}
	if len(*paths) != 0 {
		t.Fatalf("cancel/reject sent requests: %v", *paths)
	}
}
