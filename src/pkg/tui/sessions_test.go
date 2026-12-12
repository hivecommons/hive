package tui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/gorilla/websocket"

	"github.com/hivecommons/hive/pkg/tui/client"
)

var sessionsKey = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("S")}

// sessionsDashboard serves GET /api/sessions, the session handoff and the
// /terminal websocket. handoffStatus non-zero refuses the handoff, which is
// how the real dashboard reports a session that vanished after the list.
type sessionsDashboard struct {
	server        *httptest.Server
	handoffStatus int

	mu        sync.Mutex
	handoffID string
	wsArg     string
}

func newSessionsDashboard(t *testing.T, list string, handoffStatus int) *sessionsDashboard {
	t.Helper()
	d := &sessionsDashboard{handoffStatus: handoffStatus}
	upgrader := websocket.Upgrader{Subprotocols: []string{"tty"}}
	d.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/sessions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(list))
		case r.Method == http.MethodPost && r.URL.Path == "/api/terminal/handoff":
			var body struct {
				Session string `json:"session"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			d.mu.Lock()
			d.handoffID = body.Session
			d.mu.Unlock()
			if d.handoffStatus != 0 {
				http.Error(w, "session is not running", d.handoffStatus)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"bound"}`))
		case r.URL.Path == client.TerminalWSPath:
			d.mu.Lock()
			d.wsArg = r.URL.Query().Get("arg")
			d.mu.Unlock()
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(d.server.Close)
	t.Setenv(client.BaseURLEnv, d.server.URL)
	t.Setenv(client.TokenEnv, "tok")
	return d
}

const twoTriageSessions = `{"enabled":true,"sessions":[
	{"id":"aaaa1111","name":"triage","status":"running"},
	{"id":"bbbb2222","name":"triage","status":"running"}]}`

// openSessionsOverlay presses S and delivers the list the command fetched.
func openSessionsOverlay(t *testing.T) model {
	t.Helper()
	m := newModel()
	m.width, m.height = 120, 40
	next, cmd := m.Update(sessionsKey)
	m = next.(model)
	if m.sessions == nil || cmd == nil {
		t.Fatal("S did not open the sessions overlay and fetch the list")
	}
	next, _ = m.Update(cmd())
	m = next.(model)
	if m.sessions.Loading() {
		t.Fatal("the list did not reach the overlay")
	}
	return m
}

// TestSessionsAttachReachesTheChosenSessionAndReturns drives the whole loop:
// S lists two sessions with the same name, j selects the second, enter dials
// it — by id, at the handoff and the websocket — and the detach lands back on
// the overlay with the list being re-read.
func TestSessionsAttachReachesTheChosenSessionAndReturns(t *testing.T) {
	d := newSessionsDashboard(t, twoTriageSessions, 0)
	m := openSessionsOverlay(t)

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	next, cmd := next.(model).Update(enterKey)
	m = next.(model)
	if cmd == nil || !m.attachPending || !m.sessions.Pending() {
		t.Fatal("enter on a running session did not start an attach")
	}

	ready, ok := cmd().(sessionAttachReadyMsg)
	if !ok {
		t.Fatalf("attach command returned %T, want sessionAttachReadyMsg", ready)
	}
	if ready.err != nil {
		t.Fatalf("attach failed: %v", ready.err)
	}
	defer func() { _ = ready.remote.session.Close() }()
	d.mu.Lock()
	handoffID, wsArg := d.handoffID, d.wsArg
	d.mu.Unlock()
	if handoffID != "bbbb2222" {
		t.Errorf("handoff bound to %q, want the selected bbbb2222", handoffID)
	}
	if wsArg != "hive-sess-bbbb2222" || ready.remote.tmuxName != "hive-sess-bbbb2222" {
		t.Errorf("attached to arg %q / bridge %q, want hive-sess-bbbb2222", wsArg, ready.remote.tmuxName)
	}

	next, cmd = m.Update(ready)
	m = next.(model)
	if cmd == nil || !m.attachPending {
		t.Fatal("a dialled session did not suspend the TUI into the bridge")
	}

	next, cmd = m.Update(sessionAttachDoneMsg{overlayID: m.sessionsID, session: ready.session})
	m = next.(model)
	if m.attachPending || m.sessions == nil || m.sessions.Pending() {
		t.Fatal("detach did not return to an idle sessions overlay")
	}
	if !m.sessions.Loading() || cmd == nil {
		t.Error("detach did not re-read the session list")
	}
	if m.sessions.Notice() != "" {
		t.Errorf("a clean detach left notice %q", m.sessions.Notice())
	}
}

// TestSessionsAttachToAVanishedSessionSaysSoAndReloads: the session stopped
// between the list and enter. The overlay must say which one and that it is
// gone — not a generic failure — and re-read the list.
func TestSessionsAttachToAVanishedSessionSaysSoAndReloads(t *testing.T) {
	cases := map[int]string{
		http.StatusConflict: "stopped running before attach",
		http.StatusNotFound: "no longer exists",
	}
	for status, want := range cases {
		t.Run(http.StatusText(status), func(t *testing.T) {
			newSessionsDashboard(t, twoTriageSessions, status)
			m := openSessionsOverlay(t)
			next, cmd := m.Update(enterKey)
			m = next.(model)

			next, reload := m.Update(cmd())
			m = next.(model)
			if m.attachPending || m.sessions.Pending() {
				t.Error("a failed attach left the TUI pending")
			}
			notice := m.sessions.Notice()
			if !strings.Contains(notice, want) || !strings.Contains(notice, "aaaa1111") {
				t.Errorf("notice %q does not say session aaaa1111 %s", notice, want)
			}
			if reload == nil || !m.sessions.Loading() {
				t.Error("a vanished session did not trigger a re-read of the list")
			}
		})
	}
}

func TestSessionsAttachDeniedIsNotReportedAsGone(t *testing.T) {
	newSessionsDashboard(t, twoTriageSessions, http.StatusForbidden)
	m := openSessionsOverlay(t)
	next, cmd := m.Update(enterKey)
	next, reload := next.(model).Update(cmd())
	m = next.(model)
	notice := m.sessions.Notice()
	if !strings.Contains(notice, "denied") || strings.Contains(notice, "before attach") {
		t.Errorf("403 notice = %q, want a denial, not a vanished session", notice)
	}
	if reload != nil {
		t.Error("a denial re-read the list; nothing about it changed")
	}
}

// TestSessionsOverlayIsModal: keys bound on the frame do nothing while the
// overlay is open, and esc closes it.
func TestSessionsOverlayIsModal(t *testing.T) {
	newSessionsDashboard(t, twoTriageSessions, 0)
	m := openSessionsOverlay(t)
	for _, key := range []string{"q", "p", "K", "a", "A", "H", "x"} {
		next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
		got := next.(model)
		if cmd != nil || got.sessions == nil || got.acmm != nil || got.hives != nil {
			t.Errorf("%q leaked out of the sessions overlay", key)
		}
	}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if next.(model).sessions != nil {
		t.Error("esc did not close the sessions overlay")
	}
}
