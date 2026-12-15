package tui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

var (
	approvalsKey = runeKey("D")
	spaceKey     = tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")}
)

// fakeDesk is a dashboard approval inbox. Resolutions remove resolved ids the
// way the real inbox does and are recorded; gone lists ids a bulk call reports
// as already resolved (another operator got there first) without the request
// failing. forbid makes every call a 403, as for a non-owner.
type fakeDesk struct {
	mu      sync.Mutex
	pending []string
	gone    map[string]bool
	forbid  bool
	writes  []string
	reads   int
}

func (f *fakeDesk) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	write := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/approvals" {
		f.reads++
		if f.forbid {
			http.Error(w, `{"error":"owner access required"}`, http.StatusForbidden)
			return
		}
		items := make([]map[string]any, 0, len(f.pending))
		for _, id := range f.pending {
			items = append(items, map[string]any{"id": id, "agent": "agent-" + id, "tool": "gh-merge",
				"repo": "acme/app", "title": "Merge " + id, "queued_at": "2026-12-12T10:00:00Z"})
		}
		write(map[string]any{"enabled": true, "count": len(items), "items": items})
		return
	}
	var body struct {
		ID       string   `json:"id"`
		IDs      []string `json:"ids"`
		Approved bool     `json:"approved"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	switch r.Method + " " + r.URL.Path {
	case "POST /api/approvals/resolve":
		body.IDs = []string{body.ID}
	case "POST /api/approvals/bulk":
	default:
		http.NotFound(w, r)
		return
	}
	verb := "deny"
	if body.Approved {
		verb = "approve"
	}
	f.writes = append(f.writes, r.URL.Path+" "+verb+" "+strings.Join(body.IDs, ","))
	if f.forbid {
		http.Error(w, `{"error":"owner access required"}`, http.StatusForbidden)
		return
	}
	results := make([]map[string]any, 0, len(body.IDs))
	for _, id := range body.IDs {
		if f.gone[id] {
			results = append(results, map[string]any{"id": id, "ok": false, "error": "already resolved"})
		} else {
			results = append(results, map[string]any{"id": id, "ok": true})
		}
		f.pending = slices.DeleteFunc(f.pending, func(p string) bool { return p == id })
	}
	if r.URL.Path == "/api/approvals/resolve" {
		write(map[string]any{"ok": true, "id": body.ID, "approved": body.Approved, "pending": len(f.pending)})
		return
	}
	write(map[string]any{"ok": true, "results": results, "pending": len(f.pending)})
}

func (f *fakeDesk) snapshot() (writes []string, reads int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.writes...), f.reads
}

// approvalsModel serves f, opens the desk with D and loads its first read.
func approvalsModel(t *testing.T, f *fakeDesk) model {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(server.Close)
	pinDashboard(t, server.URL)
	m := newModel()
	m.width, m.height = 100, 30
	next, cmd := m.Update(approvalsKey)
	m = runApprovalsCmd(t, next.(model), cmd)
	if m.approvals == nil || m.approvals.Refreshing() {
		t.Fatal("D did not open and load the approvals desk")
	}
	return m
}

// runApprovalsCmd runs cmd and feeds the desk's own messages back, following
// batches. Every other message is discarded.
func runApprovalsCmd(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		return m
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			m = runApprovalsCmd(t, m, c)
		}
	case approvalsLoadedMsg, approvalsActionMsg:
		next, follow := m.Update(msg)
		m = runApprovalsCmd(t, next.(model), follow)
	}
	return m
}

func pressApprovals(t *testing.T, m model, keys ...tea.KeyMsg) model {
	t.Helper()
	for _, k := range keys {
		next, cmd := m.Update(k)
		m = runApprovalsCmd(t, next.(model), cmd)
	}
	return m
}

// TestApprovalsDeskResolvesOneRequestAfterConfirmation: x only asks, n sends
// nothing, y sends a single resolve for the cursor's request, and the list is
// re-read so the resolved request is gone.
func TestApprovalsDeskResolvesOneRequestAfterConfirmation(t *testing.T) {
	f := &fakeDesk{pending: []string{"a1", "a2"}}
	m := approvalsModel(t, f)
	if view := m.View(); !strings.Contains(view, "agent-a1 · gh-merge · acme/app — Merge a1") {
		t.Fatalf("desk does not list the pending requests:\n%s", view)
	}

	m = pressApprovals(t, m, runeKey("j"), runeKey("x"))
	if !strings.Contains(m.View(), "Deny 1 request?") || !strings.Contains(m.View(), "• agent-a2") {
		t.Fatalf("x did not ask about the cursor's request:\n%s", m.View())
	}
	m = pressApprovals(t, m, runeKey("n"))
	if writes, _ := f.snapshot(); len(writes) != 0 {
		t.Fatalf("a cancelled confirmation sent %v", writes)
	}

	m = pressApprovals(t, m, runeKey("x"), runeKey("y"))
	writes, reads := f.snapshot()
	if want := []string{"/api/approvals/resolve deny a2"}; !slices.Equal(writes, want) {
		t.Fatalf("writes = %v, want %v", writes, want)
	}
	if reads != 2 {
		t.Errorf("reads = %d, want the opening read and one after the resolution", reads)
	}
	view := m.View()
	if !strings.Contains(view, "Denied 1 request") || strings.Contains(view, "agent-a2") {
		t.Errorf("after deny the desk does not show the receipt and the refreshed list:\n%s", view)
	}
}

// TestApprovalsDeskBulkResolvesTheSelectionAndNamesFailures: a selected group
// goes in one bulk request, and an id the server could not resolve is named as
// a failure rather than counted in a receipt.
func TestApprovalsDeskBulkResolvesTheSelectionAndNamesFailures(t *testing.T) {
	f := &fakeDesk{pending: []string{"a1", "a2", "a3"}, gone: map[string]bool{"a3": true}}
	m := approvalsModel(t, f)
	m = pressApprovals(t, m, spaceKey, runeKey("j"), runeKey("j"), spaceKey, runeKey("a"))
	view := m.View()
	if !strings.Contains(view, "Approve 2 requests?") || !strings.Contains(view, "• agent-a1") ||
		!strings.Contains(view, "• agent-a3") || strings.Contains(view, "• agent-a2") {
		t.Fatalf("confirmation does not name the selection:\n%s", view)
	}
	m = pressApprovals(t, m, runeKey("y"))
	writes, _ := f.snapshot()
	if want := []string{"/api/approvals/bulk approve a1,a3"}; !slices.Equal(writes, want) {
		t.Fatalf("writes = %v, want %v", writes, want)
	}
	view = m.View()
	for _, want := range []string{"Approved 1 of 2 requests; 1 not resolved:", "a3: already resolved", "1 pending"} {
		if !strings.Contains(view, want) {
			t.Errorf("view does not show %q:\n%s", want, view)
		}
	}

	// Select-all then approve sends the whole remaining list.
	m = pressApprovals(t, m, runeKey("*"), runeKey("a"), runeKey("y"))
	writes, _ = f.snapshot()
	if got := writes[len(writes)-1]; got != "/api/approvals/resolve approve a2" {
		t.Errorf("select-all over one remaining request sent %q", got)
	}
	if !strings.Contains(m.View(), "No pending approvals.") {
		t.Errorf("desk not empty after resolving everything:\n%s", m.View())
	}
}

// TestApprovalsDeskReadOnlyOperatorSeesNoSuccess: a non-owner is told why the
// list is unavailable, is offered nothing, and a key press sends no write.
func TestApprovalsDeskReadOnlyOperatorSeesNoSuccess(t *testing.T) {
	f := &fakeDesk{pending: []string{"a1"}, forbid: true}
	m := approvalsModel(t, f)
	m = pressApprovals(t, m, runeKey("a"), runeKey("y"), runeKey("x"), runeKey("y"))
	view := m.View()
	if !strings.Contains(view, "unavailable: owner access required") {
		t.Errorf("a 403 read is not explained:\n%s", view)
	}
	if strings.Contains(view, "Approved") || strings.Contains(view, "Denied") {
		t.Errorf("a read-only operator is shown a resolution:\n%s", view)
	}
	if writes, _ := f.snapshot(); len(writes) != 0 {
		t.Errorf("writes = %v for an operator with nothing offered", writes)
	}
}

// TestApprovalsDeskRefusedWriteIsAFailure: a write the server refuses is shown
// as a failure with no receipt, and the list is re-read.
func TestApprovalsDeskRefusedWriteIsAFailure(t *testing.T) {
	f := &fakeDesk{pending: []string{"a1"}}
	m := approvalsModel(t, f)
	f.mu.Lock()
	f.forbid = true
	f.mu.Unlock()
	m = pressApprovals(t, m, runeKey("a"), runeKey("y"))
	view := m.View()
	if !strings.Contains(view, "Approve 1 request failed: owner access required") || strings.Contains(view, "Approved") {
		t.Errorf("refused write not shown as a failure:\n%s", view)
	}
	if _, reads := f.snapshot(); reads != 2 {
		t.Errorf("reads = %d, want a re-read after the refused write", reads)
	}
}

// TestApprovalsDeskIsModal: while open, the desk consumes the frame's keys —
// q does not quit and esc closes only the desk; r re-reads the list; a late
// answer for a closed desk is ignored.
func TestApprovalsDeskIsModal(t *testing.T) {
	f := &fakeDesk{pending: []string{"a1"}}
	m := approvalsModel(t, f)
	next, cmd := m.Update(runeKey("q"))
	m = next.(model)
	if cmd != nil || m.approvals == nil {
		t.Fatal("q leaked out of the approvals desk")
	}
	m = pressApprovals(t, m, runeKey("r"))
	if _, reads := f.snapshot(); reads != 2 {
		t.Errorf("r did not re-read: reads = %d", reads)
	}
	staleID := m.approvalsID
	m = pressApprovals(t, m, tea.KeyMsg{Type: tea.KeyEsc})
	if m.approvals != nil {
		t.Fatal("esc did not close the desk")
	}
	next, _ = m.Update(approvalsLoadedMsg{overlayID: staleID, refreshID: 1})
	if next.(model).approvals != nil {
		t.Fatal("a late read reopened a closed desk")
	}
}
