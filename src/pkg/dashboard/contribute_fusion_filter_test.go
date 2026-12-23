package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// A Copilot Fusion relay (backend copilot, model auto) is checked by the Model
// Filter under the name copilot-fusion-<tier>, so an owner can accept it
// without accepting every other backend's "auto" model.

// TestContributeFusionFilterModelName: only backend copilot with model auto
// is renamed; every other relay keeps the model it reported.
func TestContributeFusionFilterModelName(t *testing.T) {
	for _, tc := range []struct{ backend, model, tier, want string }{
		{"copilot", "auto", "high", "copilot-fusion-high"},
		{"copilot", "auto", "max", "copilot-fusion-max"},
		{"Copilot", " AUTO ", " High ", "copilot-fusion-high"},
		{"copilot", "auto", "", "copilot-fusion-unknown"},
		{"copilot", "auto", "not a tier", "copilot-fusion-unknown"},
		{"copilot", "auto", strings.Repeat("a", 33), "copilot-fusion-unknown"},
		{"copilot", "claude-opus-5.5", "high", "claude-opus-5.5"},
		{"codex", "auto", "high", "auto"},
		{"copilot", "", "high", ""},
	} {
		if got := contributeFilterModel(tc.backend, tc.model, tc.tier); got != tc.want {
			t.Errorf("contributeFilterModel(%q, %q, %q) = %q, want %q", tc.backend, tc.model, tc.tier, got, tc.want)
		}
	}
}

// fusionFilterServer is a hive whose Model Filter accepts only Copilot Fusion
// at the high tier, with no effort floor.
func fusionFilterServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	s, ts := admissionCheckServer(t)
	hub := &s.deps.Config.Hub
	hub.ContributeAllowModels = []string{"copilot-fusion-high"}
	hub.ContributeAcceptedModelNames = nil
	hub.ContributeMinReasoningEffort = ""
	hub.ContributeRejectUnknownEffort = false
	return s, ts
}

// fusionPreview calls the launcher's preview with a fusion_tier parameter.
func fusionPreview(t *testing.T, s *Server, backend, model, tier string) contributeCheckResponse {
	t.Helper()
	q := url.Values{"backend": {backend}, "model": {model}, "effort": {""}}
	if tier != "" {
		q.Set("fusion_tier", tier)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/contribute/check?"+q.Encode(), nil)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("check got %d: %s", w.Code, w.Body.String())
	}
	var got contributeCheckResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode admission check: %v", err)
	}
	return got
}

// fusionHandshake connects a relay that declares a Fusion tier.
func fusionHandshake(t *testing.T, ts *httptest.Server, backend, model, tier, token string) WSMessage {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	readMsg(t, conn) // challenge
	if err := conn.WriteJSON(WSMessage{
		Type: "auth_response", RegistrationToken: token,
		CLIBackend: backend, Model: model, FusionTier: tier,
	}); err != nil {
		t.Fatalf("write auth response: %v", err)
	}
	return readUntil(t, conn, "auth_ok", "auth_failed")
}

// TestContributeFusionFilterPreviewAndHandshake: the launcher's preview and
// the handshake both check a Copilot Fusion relay under copilot-fusion-<tier>.
func TestContributeFusionFilterPreviewAndHandshake(t *testing.T) {
	s, ts := fusionFilterServer(t)
	token, _ := registerWSUser(t, s, "fusion-filter-user")
	for _, tc := range []struct {
		backend, model, tier string
		wantAllowed          bool
		wantReason           string
	}{
		{"copilot", "auto", "high", true, ""},
		{"copilot", "auto", "max", false, `Model "copilot-fusion-max" is not accepted by this hive`},
		{"copilot", "auto", "", false, `Model "copilot-fusion-unknown" is not accepted by this hive`},
		{"codex", "auto", "high", false, `Model "auto" is not accepted by this hive`},
		{"copilot", "claude-opus-5.5", "high", false, `Model "claude-opus-5.5" is not accepted by this hive`},
	} {
		got := fusionPreview(t, s, tc.backend, tc.model, tc.tier)
		if got.Allowed != tc.wantAllowed || got.Reason != tc.wantReason {
			t.Errorf("preview backend=%q model=%q fusion_tier=%q: got allowed=%v reason=%q, want allowed=%v reason=%q",
				tc.backend, tc.model, tc.tier, got.Allowed, got.Reason, tc.wantAllowed, tc.wantReason)
		}
		msg := fusionHandshake(t, ts, tc.backend, tc.model, tc.tier, token)
		wantType := "auth_failed"
		if tc.wantAllowed {
			wantType = "auth_ok"
		}
		if msg.Type != wantType || (!tc.wantAllowed && msg.Reason != tc.wantReason) {
			t.Errorf("handshake backend=%q model=%q fusion_tier=%q: got %s reason=%q, want %s reason=%q",
				tc.backend, tc.model, tc.tier, msg.Type, msg.Reason, wantType, tc.wantReason)
		}
	}
}

// fusionFilterConn is a connected Copilot Fusion relay at the given tier, on
// a hive whose Model Filter accepts only copilot-fusion-high.
func fusionFilterConn(t *testing.T, user, tier string, now time.Time) (*ContributeWSHub, *ContributorConnection) {
	t.Helper()
	hub, _ := covK2Hub(t)
	hub.server.deps.Config.Hub.ContributeAllowModels = []string{"copilot-fusion-high"}
	hub.server.deps.Config.Hub.ContributeRejectUnknownModels = true
	c := fixConn(hub, user, nil, now)
	c.mu.Lock()
	c.cliBackend = "copilot"
	c.model = "auto"
	c.fusionTier = tier
	c.mu.Unlock()
	return hub, c
}

// TestContributeFusionFilterHoldUsesFusionName: the re-check of a connected
// relay uses the same name, so an accepted Fusion relay is not held and one at
// a tier that is not listed is.
func TestContributeFusionFilterHoldUsesFusionName(t *testing.T) {
	hub, c := fusionFilterConn(t, "fusion-hold", "high", time.Now())
	s := &wsSession{h: hub, contributor: c}
	s.recheckReportedModel(WSMessage{Type: "ready"})
	if gate := hub.modelHoldGate(c); gate != nil {
		t.Fatalf("a Copilot Fusion relay at an accepted tier must not be held, got %q", gate.Reason)
	}
	c.mu.Lock()
	c.fusionTier = "max"
	c.mu.Unlock()
	s.recheckReportedModel(WSMessage{Type: "ready"})
	if gate := hub.modelHoldGate(c); gate == nil || gate.Reason != taskUnavailableModelNotAccepted {
		t.Fatalf("a Copilot Fusion relay at a tier that is not listed must be held, got %+v", gate)
	}
}

// TestContributeFusionFilterPaceRosterAcceptsFusion: the budget pace roster
// counts an accepted Fusion relay as running an accepted model.
func TestContributeFusionFilterPaceRosterAcceptsFusion(t *testing.T) {
	now := time.Now()
	hub, _ := fusionFilterConn(t, "fusion-pace", "high", now)
	roster := hub.PaceOffloadRoster(now)
	if len(roster) != 1 {
		t.Fatalf("want one roster entry, got %d", len(roster))
	}
	if roster[0].ID != "fusion-pace" || !roster[0].Online || !roster[0].ModelAccepted {
		t.Fatalf("a connected Copilot Fusion relay at an accepted tier must count as running an accepted model, got id=%q online=%v model_accepted=%v",
			roster[0].ID, roster[0].Online, roster[0].ModelAccepted)
	}
}

// TestContributeFusionFilterKeepsBareAutoPattern: a hive that already lists
// the bare name auto keeps accepting a Copilot Fusion relay at any tier.
func TestContributeFusionFilterKeepsBareAutoPattern(t *testing.T) {
	s, _ := fusionFilterServer(t)
	s.deps.Config.Hub.ContributeAllowModels = []string{"/^auto$/"}
	for _, tier := range []string{"high", "max", ""} {
		if got := fusionPreview(t, s, "copilot", "auto", tier); !got.Allowed {
			t.Errorf("fusion_tier=%q: a hive that lists auto must keep accepting Copilot Fusion, got reason=%q", tier, got.Reason)
		}
	}
}
