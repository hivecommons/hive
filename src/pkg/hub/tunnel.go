package hub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/metric"
)

// tunnelContributePrefix is the only public path tree. The generic proxy
// otherwise serves the owner's dashboard; Ask has its own exact routes.
const tunnelContributePrefix = "api/contribute"

const (
	// tunnelFailureGateRejected is the failure reason for a request the hive
	// host's gate refuses; the others are hubtunnel's Failure constants.
	tunnelFailureGateRejected = "gate_rejected"
	// The fleet report's log feed matches this message (slogfeed), keep in sync.
	tunnelFailureMessage = "hub tunnel request failed"
)

// noteTunnelFailure logs and counts a tunnel request the hub refused or could
// not deliver. reason is one of a fixed set, so it is safe as a metric label.
func (s *HubServer) noteTunnelFailure(ctx context.Context, hiveID, reason string, err error) {
	s.logger.Warn(tunnelFailureMessage, "hive", hiveID, "reason", reason, "error", err)
	globalHubRequestMetrics().tunnelFailures.Add(ctx, 1, metric.WithAttributes(attrHubReason.String(reason)))
}

// rejectTunnelGate answers a request the hive host's gate refuses.
func (s *HubServer) rejectTunnelGate(w http.ResponseWriter, r *http.Request, hiveID string, status int, why string) {
	s.noteTunnelFailure(r.Context(), hiveID, tunnelFailureGateRejected, errors.New(why))
	http.Error(w, http.StatusText(status), status)
}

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
	s.tunnels.OnFailure = s.noteTunnelFailure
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
