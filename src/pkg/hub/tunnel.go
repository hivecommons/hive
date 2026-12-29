package hub

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
)

// tunnelContributePrefix is the only public path tree. The generic proxy
// otherwise serves the owner's dashboard; Ask has its own exact routes.
const tunnelContributePrefix = "api/contribute"

// registerTunnelRoutes wires the spoke tunnel: the hive dials GET /api/tunnel
// (authenticated with its per-hive heartbeat bearer), and the hub forwards
// /h/<hive-id>/... (relay paths only) over it. HIVE_HUB_TUNNEL_DISABLED=1
// turns it all off. With HIVE_HUB_TUNNEL_DASHBOARD_DOMAIN set, the owner's
// dashboard is served on <hive-id>.<domain> (tunnel_dashboard.go).
func (s *HubServer) registerTunnelRoutes() {
	s.tunnels.Disabled = os.Getenv("HIVE_HUB_TUNNEL_DISABLED") == "1"
	s.tunnelDomain = tunnelDashboardDomainFromEnv()
	s.mux.HandleFunc("GET "+tunnelDashboardOpenPattern, s.handleTunnelDashboardOpen)
	s.tunnels.BytesPerSecond = tunnelLimitEnv("HIVE_HUB_TUNNEL_MAX_BYTES_PER_SEC")
	s.tunnels.MaxStreams = tunnelLimitEnv("HIVE_HUB_TUNNEL_MAX_STREAMS")
	s.tunnels.OnEvent = func(hiveID, event, detail string) {
		s.logger.Info("audit: hub tunnel", "hive", hiveID, "event", event, "detail", detail)
	}
	s.mux.Handle("GET /api/tunnel", s.tunnels.AcceptHandler(s.authenticateTunnel))
	// Method-qualified: a bare "/h/" conflicts with the "GET /" catch-all
	// (ServeMux rejects overlapping patterns where neither is more specific).
	// "GET /h/" also serves HEAD.
	proxy := s.tunnels.ProxyHandler(s.authorizeTunnelRequest)
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		s.mux.Handle(m+" /h/", proxy)
	}
}

// authenticateTunnel binds the tunnel to the hive the bearer verifies for.
// Only self-service (self-hosted) hives may tunnel; hosted hives have ingress.
func (s *HubServer) authenticateTunnel(r *http.Request) (string, bool) {
	hiveID := r.URL.Query().Get("hive_id")
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || hiveID == "" || !isValidName(hiveID) || !IsSelfServiceHiveID(hiveID) {
		return "", false
	}
	if s.hubSecret == "" || !s.verifyHeartbeatBearer(bearer, hiveID) {
		return "", false
	}
	return hiveID, true
}

// authorizeTunnelRequest returns 0 to forward, or the status to answer with.
// Only relay paths pass (the spoke authenticates them). The hive's dashboard is
// never served under the hub's own address: pages there would share the hub's
// cookies and storage, and the dashboard expects to sit at the root of its
// host. It is served on the hive's own host instead (tunnel_dashboard.go).
// Ask has its own, more specific routes under /h/<hive-id>/ (ask.go).
func (s *HubServer) authorizeTunnelRequest(r *http.Request, hiveID string) int {
	rest := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/h/"+hiveID), "/")
	if rest == tunnelContributePrefix || strings.HasPrefix(rest, tunnelContributePrefix+"/") {
		return 0
	}
	return http.StatusNotFound
}

// tunnelUsable is the one rule for "this hive's tunnel can carry traffic":
// the spoke reports it up, tunnels are enabled, and it is connected now.
// Shared by the Ask path and the relay offer so they cannot drift.
func (s *HubServer) tunnelUsable(h RegistryEntry) bool {
	return h.HubTunnel != nil && h.HubTunnel.Up && !s.tunnels.Disabled && s.tunnels.Connected(h.ID)
}

// tunnelContributeURL is the relay's configured URL. The relay converts the
// /contribute suffix into /api/contribute/ws while retaining the hive prefix.
func (s *HubServer) tunnelContributeURL(h RegistryEntry) string {
	if !IsSelfServiceHiveID(h.ID) || !isValidName(h.ID) || !s.tunnelUsable(h) {
		return ""
	}
	return hubPublicURL() + "/h/" + h.ID + "/contribute"
}

// tunnelLimitEnv reads a hub tunnel limit from the environment. Unset or invalid
// returns 0 (the hubtunnel default); a negative bytes value means unlimited.
// A set but unparseable value is logged so the operator knows it was ignored.
func tunnelLimitEnv(name string) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		slog.Default().Warn(fmt.Sprintf("hub: ignoring %s=%q (not an integer); using the default", name, raw))
		return 0
	}
	return n
}
