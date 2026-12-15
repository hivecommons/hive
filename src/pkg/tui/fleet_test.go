package tui

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

var fleetKey = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("F")}

func runeKey(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

// fakeFleet is a dashboard holding the three controls' state. Writes flip it
// the way the real handlers do and are recorded; reads are counted. forbid
// makes every write a 403, and forbidReads makes the two owner-only reads 403.
type fakeFleet struct {
	mu          sync.Mutex
	breaker     bool
	drain       bool
	boost       bool
	forbid      bool
	forbidReads bool
	writes      []string
	reads       int
}

func (f *fakeFleet) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	write := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Method == http.MethodGet {
		f.reads++
		switch r.URL.Path {
		case "/api/breaker":
			write(map[string]any{"ok": true, "engaged": f.breaker, "agents": []string{"scanner"}})
			return
		case "/api/producers/hold", "/api/governor/boost":
			if f.forbidReads {
				http.Error(w, "owner role required", http.StatusForbidden)
				return
			}
			if r.URL.Path == "/api/producers/hold" {
				write(map[string]any{"engaged": f.drain})
			} else {
				write(map[string]any{"active": f.boost, "expiresAt": "2026-12-13T10:00:00Z"})
			}
			return
		}
		http.NotFound(w, r)
		return
	}
	key := r.Method + " " + r.URL.Path + " " + string(body)
	switch key {
	case "POST /api/breaker/engage ", "POST /api/breaker/release ",
		`POST /api/producers/hold {"action":"hold"}`, `POST /api/producers/hold {"action":"release"}`,
		"POST /api/governor/boost {}", "DELETE /api/governor/boost ":
	default:
		http.NotFound(w, r)
		return
	}
	f.writes = append(f.writes, key)
	if f.forbid {
		http.Error(w, "owner role required", http.StatusForbidden)
		return
	}
	switch key {
	case "POST /api/breaker/engage ":
		f.breaker = true
	case "POST /api/breaker/release ":
		f.breaker = false
	case `POST /api/producers/hold {"action":"hold"}`:
		f.drain = true
	case `POST /api/producers/hold {"action":"release"}`:
		f.drain = false
	case "POST /api/governor/boost {}":
		f.boost = true
	case "DELETE /api/governor/boost ":
		f.boost = false
	}
	write(map[string]any{"ok": true})
}

func (f *fakeFleet) snapshot() (writes []string, reads int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...), f.reads
}

// fleetModel serves f, opens the overlay and loads its first read.
func fleetModel(t *testing.T, f *fakeFleet) model {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(server.Close)
	pinDashboard(t, server.URL)
	m := newModel()
	m.width, m.height = 100, 30
	next, cmd := m.Update(fleetKey)
	m = runFleetCmd(t, next.(model), cmd)
	if m.fleet == nil || m.fleet.Refreshing() {
		t.Fatal("F did not open and load the fleet overlay")
	}
	return m
}

// runFleetCmd runs cmd and feeds the fleet overlay's own messages back,
// following batches. Every other message (the panes' poll) is discarded.
func runFleetCmd(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			m = runFleetCmd(t, m, c)
		}
	case fleetSnapshotMsg, fleetActionMsg:
		next, follow := m.Update(msg)
		m = runFleetCmd(t, next.(model), follow)
	}
	return m
}

func pressFleet(t *testing.T, m model, keys ...tea.KeyMsg) (model, tea.Cmd) {
	t.Helper()
	var cmd tea.Cmd
	for _, k := range keys {
		var next tea.Model
		next, cmd = m.Update(k)
		m = next.(model)
	}
	return m, cmd
}

// TestFleetOverlayShowsStateBeforeOfferingAnAction: nothing is offered until the
// server has reported the state, and then each row offers the action that
// state allows.
func TestFleetOverlayShowsStateBeforeOfferingAnAction(t *testing.T) {
	m := newModel()
	m.width, m.height = 100, 30
	next, _ := m.Update(fleetKey)
	m, cmd := pressFleet(t, next.(model), enterKey)
	if cmd != nil || m.fleet.Confirming() {
		t.Fatal("enter before the first read opened a confirmation for an unknown state")
	}

	m = fleetModel(t, &fakeFleet{breaker: true, boost: true})
	view := m.View()
	for _, want := range []string{"ENGAGED — holding 1: scanner", "off", "ACTIVE until 2026-12-13 10:00 UTC", "enter release"} {
		if !strings.Contains(view, want) {
			t.Errorf("overlay does not show %q:\n%s", want, view)
		}
	}
	want := map[panes.FleetControl]panes.FleetAction{
		panes.FleetBreaker: panes.FleetReleaseBreaker,
		panes.FleetDrain:   panes.FleetEnableDrain,
		panes.FleetBoost:   panes.FleetClearBoost,
	}
	for control, action := range want {
		if got, ok := m.fleet.ActionFor(control); !ok || got != action {
			t.Errorf("ActionFor(%d) = %d, %v; want %d", control, got, ok, action)
		}
	}
}

// TestFleetConfirmedActionSendsOnlyThatRequestAndRefreshes covers all six
// writes: enter only asks, y sends exactly the one request for the row's
// state, and the overlay then shows the state the server reports afterwards.
func TestFleetConfirmedActionSendsOnlyThatRequestAndRefreshes(t *testing.T) {
	// on is the state the control in row starts in.
	tests := []struct {
		name  string
		row   int
		on    bool
		write string
		after string
		done  string
	}{
		{"engage breaker", 0, false, "POST /api/breaker/engage ", "ENGAGED", "Circuit breaker engaged"},
		{"release breaker", 0, true, "POST /api/breaker/release ", "enter engage", "Circuit breaker released"},
		{"enable drain", 1, false, `POST /api/producers/hold {"action":"hold"}`, "ENABLED until released", "Drain mode enabled"},
		{"disable drain", 1, true, `POST /api/producers/hold {"action":"release"}`, "enter enable", "Drain mode disabled"},
		{"set boost", 2, false, "POST /api/governor/boost {}", "ACTIVE until", "Governor boost set"},
		{"clear boost", 2, true, "DELETE /api/governor/boost ", "enter set", "Governor boost cleared"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeFleet{breaker: tt.row == 0 && tt.on, drain: tt.row == 1 && tt.on, boost: tt.row == 2 && tt.on}
			m := fleetModel(t, f)
			for range tt.row {
				m, _ = pressFleet(t, m, runeKey("j"))
			}
			m, cmd := pressFleet(t, m, enterKey)
			if cmd != nil || !m.fleet.Confirming() {
				t.Fatal("enter did not open a confirmation, or sent something")
			}
			if writes, _ := f.snapshot(); len(writes) != 0 {
				t.Fatalf("writes before y = %v, want none", writes)
			}
			_, readsBefore := f.snapshot()

			m, cmd = pressFleet(t, m, runeKey("y"))
			if !m.fleet.Pending() {
				t.Fatal("y did not put the overlay in a pending state")
			}
			// A second y and an esc while the write is in flight do nothing.
			m, extra := pressFleet(t, m, runeKey("y"), escKey)
			if extra != nil || m.fleet == nil {
				t.Fatal("a key while pending sent another request or closed the overlay")
			}
			m = runFleetCmd(t, m, cmd)

			writes, readsAfter := f.snapshot()
			if len(writes) != 1 || writes[0] != tt.write {
				t.Fatalf("writes = %q, want exactly [%q]", writes, tt.write)
			}
			if readsAfter <= readsBefore {
				t.Error("the state was not re-read from the server after the write")
			}
			if m.fleet.Refreshing() {
				t.Fatal("the refresh after the write never landed")
			}
			view := m.View()
			for _, want := range []string{tt.after, tt.done} {
				if !strings.Contains(view, want) {
					t.Errorf("overlay does not show %q after the write:\n%s", want, view)
				}
			}
			if m.footerStatus != tt.done {
				t.Errorf("footerStatus = %q, want %q", m.footerStatus, tt.done)
			}
		})
	}
}

// TestFleetCancelSendsNothing: n and esc close the confirmation without a
// request, and esc then closes the overlay.
func TestFleetCancelSendsNothing(t *testing.T) {
	f := &fakeFleet{}
	m := fleetModel(t, f)
	for _, cancel := range []tea.KeyMsg{runeKey("n"), escKey} {
		var cmd tea.Cmd
		m, cmd = pressFleet(t, m, enterKey, cancel)
		if cmd != nil || m.fleet == nil || m.fleet.Confirming() {
			t.Fatalf("%s did not cancel the confirmation cleanly", cancel)
		}
	}
	if writes, _ := f.snapshot(); len(writes) != 0 {
		t.Fatalf("writes = %v, want none after cancelling", writes)
	}
	if strings.Contains(m.View(), "engaged") {
		t.Error("a cancelled action is reported as done")
	}
	m, _ = pressFleet(t, m, escKey)
	if m.fleet != nil {
		t.Error("esc did not close the overlay")
	}
}

// TestFleetForbiddenActionIsNotReportedAsSuccess: a 403 is shown as a failure
// naming the cause, with no receipt and no footer success, and the state stays
// what the server reports.
func TestFleetForbiddenActionIsNotReportedAsSuccess(t *testing.T) {
	f := &fakeFleet{forbid: true}
	m := fleetModel(t, f)
	m, cmd := pressFleet(t, m, enterKey, runeKey("y"))
	m = runFleetCmd(t, m, cmd)

	if writes, _ := f.snapshot(); len(writes) != 1 {
		t.Fatalf("writes = %v, want the one refused request", writes)
	}
	view := m.View()
	if !strings.Contains(view, "Engage the circuit breaker failed: owner access required") {
		t.Errorf("overlay does not report the refusal:\n%s", view)
	}
	if strings.Contains(view, "Circuit breaker engaged") || m.footerStatus != "" {
		t.Errorf("a refused write is reported as done (footer %q):\n%s", m.footerStatus, view)
	}
	if got, ok := m.fleet.ActionFor(panes.FleetBreaker); !ok || got != panes.FleetEngageBreaker {
		t.Errorf("after the refusal the breaker offers %d, %v; want engage again", got, ok)
	}
}

// TestFleetUnreadableControlOffersNoAction: a non-owner can read the breaker
// but not the owner-only Drain and boost state; those rows say why and offer
// nothing.
func TestFleetUnreadableControlOffersNoAction(t *testing.T) {
	m := fleetModel(t, &fakeFleet{forbidReads: true})
	if !strings.Contains(m.View(), "unavailable: owner access required") {
		t.Errorf("an unreadable row does not say why:\n%s", m.View())
	}
	m, _ = pressFleet(t, m, runeKey("j"), enterKey)
	if m.fleet.Confirming() {
		t.Error("enter on a row with unknown state opened a confirmation")
	}
	if _, ok := m.fleet.ActionFor(panes.FleetBreaker); !ok {
		t.Error("the readable breaker row offers no action")
	}
}

// TestFleetOverlayConsumesGlobalKeys: q, p and A do nothing underneath the
// overlay.
func TestFleetOverlayConsumesGlobalKeys(t *testing.T) {
	m := fleetModel(t, &fakeFleet{})
	for _, k := range []string{"q", "p", "A", "H", "K"} {
		var cmd tea.Cmd
		m, cmd = pressFleet(t, m, runeKey(k))
		if cmd != nil || m.fleet == nil || m.acmm != nil || m.hives != nil || m.confirm != nil {
			t.Fatalf("%q leaked out of the fleet overlay", k)
		}
	}
}

// TestFleetSupersededReadIsDropped: a read issued before a newer one cannot
// overwrite it, and responses for a closed overlay are ignored.
func TestFleetSupersededReadIsDropped(t *testing.T) {
	o, first := panes.NewFleetOverlay().BeginRefresh()
	o, second := o.BeginRefresh()
	o = o.SetSnapshot(first, panes.FleetSnapshot{Breaker: client.BreakerState{Engaged: true}})
	if !o.Refreshing() {
		t.Fatal("a superseded read was accepted")
	}
	o = o.SetSnapshot(second, panes.FleetSnapshot{})
	if got, _ := o.ActionFor(panes.FleetBreaker); got != panes.FleetEngageBreaker {
		t.Errorf("breaker offers %d, want engage from the newest read", got)
	}

	m := fleetModel(t, &fakeFleet{})
	stale := fleetActionMsg{overlayID: m.fleetID + 1, action: panes.FleetEngageBreaker}
	next, _ := m.Update(stale)
	if next.(model).footerStatus == "" {
		// A write the server accepted is still reported in the footer...
		t.Error("an accepted write for a closed overlay was not reported")
	}
	if next.(model).fleet.Pending() || strings.Contains(next.(model).fleet.View(100), "Circuit breaker engaged") {
		// ...but never lands on an overlay it was not sent from.
		t.Error("a write from another overlay changed this one")
	}
}
