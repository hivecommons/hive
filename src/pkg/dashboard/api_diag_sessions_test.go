package dashboard

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/adminmcp"
)

// The tool descriptions quote the limits of GET /api/sessions/{id}/log, so
// they must not drift from the endpoint's own.
func TestDiagSessionLogLimitsMatchEndpoint(t *testing.T) {
	if adminmcp.SessionLogDefaultLines != sessionsLogDefaultLines || adminmcp.SessionLogMaxLines != sessionsLogMaxLines {
		t.Fatalf("adminmcp limits %d/%d differ from the endpoint's %d/%d",
			adminmcp.SessionLogDefaultLines, adminmcp.SessionLogMaxLines, sessionsLogDefaultLines, sessionsLogMaxLines)
	}
}

func TestDiagSessionLogReadsTextAsTheCaller(t *testing.T) {
	e := newSessionTestEnv(t, true)
	e.s.registerDiagRoutes()
	id := e.create(t, callerRW, "private")
	e.rt.setCapture("first line\nghp_abcdefghijklmnopqrstuvwxyz0123456789 token\nlast line\n")

	rec := e.do(t, callerRW, "GET", "/api/diag/sessions/"+id+"/log", nil)
	res := decodeDiagText(t, rec)
	if res.Read != "session_log" || res.Session != id || res.SessionStatus != "running" {
		t.Fatalf("result = read %q session %q status %q", res.Read, res.Session, res.SessionStatus)
	}
	if !strings.Contains(res.Text, "first line") || !strings.Contains(res.Text, "last line") {
		t.Errorf("text lost the terminal output: %q", res.Text)
	}
	if strings.Contains(rec.Body.String(), "ghp_abcdefghijklmnopqrstuvwxyz0123456789") {
		t.Errorf("result leaked a GitHub token: %s", rec.Body.String())
	}
	if res.Untrusted == "" {
		t.Error("result does not carry the untrusted_content marker")
	}

	// lines is passed through to the endpoint, which keeps the newest ones.
	res = decodeDiagText(t, e.do(t, callerRW, "GET", "/api/diag/sessions/"+id+"/log?lines=2", nil))
	if strings.Contains(res.Text, "first line") || !strings.Contains(res.Text, "last line") {
		t.Errorf("lines=2 text = %q", res.Text)
	}

	// A private session keeps the dashboard's visibility rule.
	if rec := e.do(t, callerRW2, "GET", "/api/diag/sessions/"+id+"/log", nil); rec.Code != http.StatusNotFound {
		t.Errorf("another user's read of a private session = %d, want 404", rec.Code)
	}
	if rec := e.do(t, callerOwner, "GET", "/api/diag/sessions/"+id+"/log", nil); rec.Code != http.StatusOK {
		t.Errorf("owner read = %d, want 200", rec.Code)
	}
	if rec := e.do(t, callerRW, "GET", "/api/diag/sessions/zzz/log", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown session = %d, want 404", rec.Code)
	}
	if rec := e.do(t, callerRW, "GET", "/api/diag/sessions/"+id+"/log?max_bytes=0", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("max_bytes=0 = %d, want 400", rec.Code)
	}
}

// The session fields are set before the result is fitted, so a capture bigger
// than the cap still answers under it.
func TestDiagSessionLogStaysUnderTheCap(t *testing.T) {
	e := newSessionTestEnv(t, true)
	e.s.registerDiagRoutes()
	id := e.create(t, callerOwner, "big")
	e.rt.setCapture(strings.Repeat(strings.Repeat("x", 39)+"\n", 6000))

	res := decodeDiagText(t, e.do(t, callerOwner, "GET", "/api/diag/sessions/"+id+"/log?lines=5000&max_bytes=131072", nil))
	if !res.Truncated || res.Session != id || res.SessionStatus != "running" {
		t.Errorf("truncated=%v session=%q status=%q", res.Truncated, res.Session, res.SessionStatus)
	}
}

func TestDiagSessionsListKeepsVisibility(t *testing.T) {
	e := newSessionTestEnv(t, true)
	e.s.registerDiagRoutes()
	private := e.create(t, callerRW, "mine")
	shared := e.createShared(t, callerRW, "ours")

	ids := func(c sessionCaller) map[string]bool {
		t.Helper()
		rec := e.do(t, c, "GET", "/api/diag/sessions", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s list = %d: %s", c.user, rec.Code, rec.Body.String())
		}
		m := decodeSessionJSON(t, rec)
		if m["untrusted_content"] == "" || m["read"] != "sessions_list" {
			t.Errorf("result meta = %v", m)
		}
		resp, _ := m["response"].(map[string]any)
		out := map[string]bool{}
		for _, v := range resp["sessions"].([]any) {
			out[v.(map[string]any)["id"].(string)] = true
		}
		return out
	}
	if got := ids(callerRW2); got[private] || !got[shared] {
		t.Errorf("another user sees %v, want only the shared session", got)
	}
	if got := ids(callerOwner); !got[private] || !got[shared] {
		t.Errorf("owner sees %v, want both", got)
	}
}
