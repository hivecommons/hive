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
		{"hosted", &spoke.HubTunnelReport{Up: true}, "hosted", false, ""},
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
	ws.Close()
	testutil.Eventually(t, 5*time.Second, func() bool { return !s.tunnels.Connected(id) }, "tunnel still connected")
	if got := s.tunnelContributeURL(s.registry.Hives[0]); got != "" {
		t.Fatalf("disconnected tunnel offer = %q", got)
	}
}
