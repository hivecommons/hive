package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func sessionTaintRequest(t *testing.T, s *Server, method, role string, verified bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/api/session-taint", nil)
	if role != "" {
		req.Header.Set("X-Hive-Role", role)
	}
	if verified {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
		req.Header.Set("X-Hive-User", "alice")
	}
	rr := httptest.NewRecorder()
	s.handleSessionTaint(rr, req)
	return rr
}

func decodeSessionTaint(t *testing.T, rr *httptest.ResponseRecorder) SessionTaintView {
	t.Helper()
	var v SessionTaintView
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode: %v (body=%s)", err, rr.Body.String())
	}
	return v
}

func sessionTaintEnabledServer() *Server {
	s := newTestServer()
	at := time.Unix(1_700_000_000, 0).UTC()
	s.SetSessionTaintView(func() SessionTaintView {
		return SessionTaintView{
			Enabled: true,
			Sessions: []SessionTaintSession{{
				Agent:  "agent-a",
				Labels: []SessionTaintLabel{{Kind: "secret", Origin: "hive-canary", Source: "canary-hit", FirstSeen: at}},
			}},
			Recent: []SessionTaintDecision{{
				At: at, Agent: "agent-a", Rule: "secret-public-write", Verdict: "hold",
				Sink: "relay-comment", DestRepo: "o/pub", Label: "secret", Origin: "hive-canary",
			}},
			WouldAct: map[string]uint64{"secret-public-write": 3},
		}
	})
	return s
}

func TestHandleSessionTaintOwnerOnly(t *testing.T) {
	cases := []struct {
		name     string
		role     string
		verified bool
		want     int
	}{
		{name: "anonymous", want: http.StatusForbidden},
		{name: "read", role: config.RoleRead, want: http.StatusForbidden},
		{name: "read-write", role: config.RoleReadWrite, want: http.StatusForbidden},
		{name: "merger", role: config.RoleMerger, want: http.StatusForbidden},
		{name: "unverified owner", role: config.RoleOwner, want: http.StatusForbidden},
		{name: "verified owner", role: config.RoleOwner, verified: true, want: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := sessionTaintRequest(t, sessionTaintEnabledServer(), http.MethodGet, tc.role, tc.verified)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d (body=%s)", rr.Code, tc.want, rr.Body.String())
			}
			if tc.want != http.StatusOK && strings.Contains(rr.Body.String(), "agent-a") {
				t.Fatalf("a refused caller saw session data: %s", rr.Body.String())
			}
		})
	}
}

func TestHandleSessionTaintDisabled(t *testing.T) {
	for name, s := range map[string]*Server{
		"no provider": newTestServer(),
		"provider reports off": func() *Server {
			s := newTestServer()
			// A provider that reports disabled must not leak whatever else it
			// returned.
			s.SetSessionTaintView(func() SessionTaintView {
				return SessionTaintView{Sessions: []SessionTaintSession{{Agent: "agent-a"}}}
			})
			return s
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			rr := sessionTaintRequest(t, s, http.MethodGet, config.RoleOwner, true)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body=%s)", rr.Code, rr.Body.String())
			}
			v := decodeSessionTaint(t, rr)
			if v.Enabled || v.Status != SessionTaintStatusDisabled {
				t.Fatalf("enabled=%v status=%q, want disabled", v.Enabled, v.Status)
			}
			if len(v.Sessions) != 0 || len(v.Recent) != 0 || len(v.WouldAct) != 0 {
				t.Fatalf("disabled view carries data: %+v", v)
			}
			if !strings.Contains(rr.Body.String(), `"sessions":[]`) || !strings.Contains(rr.Body.String(), `"recent":[]`) {
				t.Errorf("disabled lists should be empty arrays, not null: %s", rr.Body.String())
			}
		})
	}
}

func TestHandleSessionTaintEnabledListsSessionsAndDecisions(t *testing.T) {
	rr := sessionTaintRequest(t, sessionTaintEnabledServer(), http.MethodGet, config.RoleOwner, true)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d (body=%s)", rr.Code, rr.Body.String())
	}
	v := decodeSessionTaint(t, rr)
	if !v.Enabled || v.Status != SessionTaintStatusObserve {
		t.Fatalf("enabled=%v status=%q, want observe", v.Enabled, v.Status)
	}
	if len(v.Sessions) != 1 || v.Sessions[0].Agent != "agent-a" || len(v.Sessions[0].Labels) != 1 {
		t.Fatalf("sessions = %+v", v.Sessions)
	}
	if l := v.Sessions[0].Labels[0]; l.Kind != "secret" || l.Origin != "hive-canary" || l.Source != "canary-hit" || l.FirstSeen.IsZero() {
		t.Fatalf("label = %+v", l)
	}
	if len(v.Recent) != 1 || v.Recent[0].Rule != "secret-public-write" || v.Recent[0].DestRepo != "o/pub" {
		t.Fatalf("recent = %+v", v.Recent)
	}
	if v.WouldAct["secret-public-write"] != 3 {
		t.Fatalf("would_act = %v", v.WouldAct)
	}
}
