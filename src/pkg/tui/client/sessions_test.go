package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
)

// sessionFixture stands in for the dashboard's session surfaces: the list,
// the handoff that binds a code to one session id, and the /terminal
// websocket that code opens.
type sessionFixture struct {
	server *httptest.Server

	// handoffStatus, when non-zero, refuses the handoff with this status —
	// 404 for a removed session, 409 for one that stopped.
	handoffStatus int

	mu          sync.Mutex
	handoffBody map[string]string
	wsDials     int
	wsArg       string
	wsCode      string
}

func newSessionFixture(t *testing.T, handoffStatus int) *sessionFixture {
	t.Helper()
	f := &sessionFixture{handoffStatus: handoffStatus}
	upgrader := websocket.Upgrader{Subprotocols: []string{"tty"}}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/sessions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"enabled":true,"sessions":[
				{"id":"aaaa1111","name":"triage","status":"running","vendor":"claude","creator":"ann","attached":2,"keyboard_holder":"ann"},
				{"id":"bbbb2222","name":"triage","status":"ended","vendor":"codex","creator":"bob"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/terminal/handoff":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.handoffBody = body
			f.mu.Unlock()
			if f.handoffStatus != 0 {
				http.Error(w, `{"error":"session not found"}`, f.handoffStatus)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"bound-code"}`))
		case r.URL.Path == TerminalWSPath:
			f.mu.Lock()
			f.wsDials++
			f.wsArg = r.URL.Query().Get("arg")
			f.wsCode = r.URL.Query().Get("code")
			f.mu.Unlock()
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
	t.Cleanup(f.server.Close)
	return f
}

func (f *sessionFixture) client(cookie string) *Client {
	c := New()
	c.baseURL = f.server.URL
	c.token = "tok"
	c.cookie = cookie
	return c
}

func TestSessionsDecodesTheList(t *testing.T) {
	f := newSessionFixture(t, 0)
	list, err := f.client("").Sessions(context.Background())
	if err != nil {
		t.Fatalf("Sessions: %v", err)
	}
	if !list.Enabled {
		t.Error("Enabled = false, want true")
	}
	if len(list.Sessions) != 2 {
		t.Fatalf("got %d sessions, want 2", len(list.Sessions))
	}
	first := list.Sessions[0]
	if first.ID != "aaaa1111" || first.Name != "triage" || !first.Running() || first.Attached != 2 || first.KeyboardHolder != "ann" {
		t.Errorf("first session decoded as %+v", first)
	}
	if list.Sessions[1].Running() {
		t.Error("an ended session reports Running")
	}
}

// TestDialSessionBindsTheHandoffToTheChosenID: two sessions share the name
// "triage"; the attach must be addressed by id at both hops — the handoff body
// the server binds the code to, and the ?arg= the code then opens.
func TestDialSessionBindsTheHandoffToTheChosenID(t *testing.T) {
	f := newSessionFixture(t, 0)
	sess, err := f.client("").DialSession(context.Background(), "bbbb2222")
	if err != nil {
		t.Fatalf("DialSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	f.mu.Lock()
	defer f.mu.Unlock()
	if got := f.handoffBody["session"]; got != "bbbb2222" {
		t.Errorf("handoff bound to session %q, want bbbb2222", got)
	}
	if f.wsArg != SessionTmuxPrefix+"bbbb2222" {
		t.Errorf("websocket ?arg= = %q, want %q", f.wsArg, SessionTmuxPrefix+"bbbb2222")
	}
	if f.wsCode != "bound-code" {
		t.Errorf("websocket ?code= = %q, want the session-bound code", f.wsCode)
	}
}

// TestDialSessionReportsASessionGoneBeforeAttach: the handoff is the server's
// check that the chosen session still exists. Its 404/409 must come back as a
// gone session, without dialling the websocket — even with a cookie, which
// lets an AGENT dial proceed past a failed handoff.
func TestDialSessionReportsASessionGoneBeforeAttach(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusConflict} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := newSessionFixture(t, status)
			_, err := f.client("hive_session=abc").DialSession(context.Background(), "aaaa1111")
			if err == nil {
				t.Fatal("DialSession succeeded against a refused handoff")
			}
			if !IsSessionGone(err) {
				t.Errorf("IsSessionGone(%v) = false, want true", err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.wsDials != 0 {
				t.Errorf("websocket dialled %d times after the handoff refused, want 0", f.wsDials)
			}
		})
	}
}

func TestDialSessionDeniedIsNotGone(t *testing.T) {
	f := newSessionFixture(t, http.StatusForbidden)
	_, err := f.client("").DialSession(context.Background(), "aaaa1111")
	if !IsForbidden(err) {
		t.Fatalf("err = %v, want a 403 APIError", err)
	}
	if IsSessionGone(err) {
		t.Error("a 403 was classified as a gone session")
	}
}

func TestDialSessionRequiresAnID(t *testing.T) {
	f := newSessionFixture(t, 0)
	if _, err := f.client("").DialSession(context.Background(), "  "); err == nil {
		t.Fatal("DialSession accepted an empty id")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.handoffBody != nil {
		t.Error("an empty id still minted a handoff")
	}
}
