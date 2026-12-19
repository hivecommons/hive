package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/hub/spoke"
)

func TestTunnelRelayOffer(t *testing.T) {
	t.Setenv("HIVE_HUB_PUBLIC_URL", "https://hub.example.com")
	origUsers := saasUsersDir
	saasUsersDir = t.TempDir() + "/users"
	t.Cleanup(func() { saasUsersDir = origUsers })
	defer helperSetupAuthUser(t, "ghp_tunnel_offer", "alice")()
	s := newHubServerForTest(t)
	const id = "byo-alice--home"
	h := RegistryEntry{ID: id, HiveType: SelfServiceHiveType, DashboardURL: "http://10.0.0.1:3001", Online: true, IsPublic: true, LastHeartbeat: time.Now().Format(time.RFC3339)}
	s.registry.Hives = []RegistryEntry{h}
	srv := httptest.NewServer(s.tunnels.AcceptHandler(func(*http.Request) (string, bool) { return id, true }))
	defer srv.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+srv.URL[4:], nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	testutil.Eventually(t, 5*time.Second, func() bool { return s.tunnels.Connected(id) }, "tunnel not connected")
	for _, tc := range []struct {
		name     string
		report   *spoke.HubTunnelReport
		hiveType string
		disabled bool
		want     string
	}{
		{"unreported", nil, SelfServiceHiveType, false, ""},
		{"down", &spoke.HubTunnelReport{}, SelfServiceHiveType, false, ""},
		{"up", &spoke.HubTunnelReport{Up: true}, SelfServiceHiveType, false, "https://hub.example.com/h/" + id + "/contribute"},
		{"disabled", &spoke.HubTunnelReport{Up: true}, SelfServiceHiveType, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.registry.Hives[0].HubTunnel = tc.report
			s.registry.Hives[0].HiveType = tc.hiveType
			s.tunnels.Disabled = tc.disabled
			w := httptest.NewRecorder()
			s.handleRegistry(w, httptest.NewRequest(http.MethodGet, "/api/registry", nil))
			var got Registry
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Hives) != 1 || got.Hives[0].TunnelContributeURL != tc.want {
				t.Fatalf("registry = %s, want tunnel URL %q", w.Body.String(), tc.want)
			}
		})
	}
	s.tunnels.Disabled = false
	s.registry.Hives[0].HubTunnel = &spoke.HubTunnelReport{Up: true}
	s.registry.Hives[0].HiveType = SelfServiceHiveType
	// The preferred contributor-setup source, /api/saas/my-hives, must carry
	// the same offer through its embedded-RegistryEntry JSON shape.
	saveSaaSUser(&SaaSUser{GitHubUsername: "alice", Hives: map[string]string{id: "owner"}})
	s.registry.Hives[0].Owner = "alice"
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/saas/my-hives", nil)
	req.Header.Set("Authorization", "Bearer ghp_tunnel_offer")
	s.handleMyHives(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("my-hives status = %d, body %s", rec.Code, rec.Body.String())
	}
	var mine struct {
		Hives []struct {
			ID                  string `json:"id"`
			TunnelContributeURL string `json:"tunnelContributeUrl"`
		} `json:"hives"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &mine); err != nil {
		t.Fatal(err)
	}
	wantMine := "https://hub.example.com/h/" + id + "/contribute"
	if len(mine.Hives) != 1 || mine.Hives[0].TunnelContributeURL != wantMine {
		t.Fatalf("my-hives = %s, want tunnel URL %q", rec.Body.String(), wantMine)
	}
	// A non-self-service id never gets an offer, whatever its tunnel state.
	if got := s.tunnelContributeURL(RegistryEntry{ID: "hosted-acme", HubTunnel: &spoke.HubTunnelReport{Up: true}}); got != "" {
		t.Fatalf("hosted offer = %q", got)
	}
	ws.Close()
	testutil.Eventually(t, 5*time.Second, func() bool { return !s.tunnels.Connected(id) }, "tunnel still connected")
	if got := s.tunnelContributeURL(s.registry.Hives[0]); got != "" {
		t.Fatalf("disconnected tunnel offer = %q", got)
	}
}
