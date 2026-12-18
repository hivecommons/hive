package hub

import (
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/askai"
	"github.com/hivecommons/hive/pkg/config"
)

// Ask hub relay (phase 4, #19183). Hosted hives ask through the hub so the
// Kapa key never leaves it. A hive authenticates with the per-hive heartbeat
// bearer it already holds; no new secret is issued. The route exists only when
// Ask is on at the hub. With ask.relay.hives=registered (opt-in by the hub
// admin, #21395) self-hosted hives registered with this hub are served too,
// under a lower hourly cap; the key still never leaves the hub.

// relayAllowsHive reports whether the relay serves hiveID and whether it is
// served as a registered self-hosted hive (lower cap). The caller has already
// authenticated hiveID by its heartbeat bearer, which is what makes a
// non-hosted hive "registered" with this hub. A hive the operator disabled is
// refused in every scope.
func (s *HubServer) relayAllowsHive(hiveID string) (allowed, registered bool) {
	if s.ask == nil {
		return false, false
	}
	settings := s.ask.settings
	if settings.DisabledHives[hiveID] {
		return false, false
	}
	switch settings.RelayHives {
	case config.AskRelayNone:
		return false, false
	case config.AskRelayRegistered:
		if askHiveIsHosted(hiveID) {
			return true, false
		}
		return true, true
	}
	return askHiveIsHosted(hiveID), false
}

// askHiveIsHosted: a hive this hub provisioned and runs, never a self-service
// (byo-) registration.
func askHiveIsHosted(hiveID string) bool {
	if strings.HasPrefix(hiveID, SelfServiceHiveIDPrefix) {
		return false
	}
	return loadSaaSHive(hiveID) != nil
}

// handleAskRelay answers POST /api/hub/ask/relay for a hive.
func (s *HubServer) handleAskRelay(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth := r.Header.Get("Authorization")
	hiveID := r.Header.Get(askai.RelayHiveIDHeader)
	if !strings.HasPrefix(auth, "Bearer ") || hiveID == "" || hiveID != sanitizeHeartbeatField(hiveID) || !isValidName(hiveID) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if s.hubSecret == "" || !s.verifyHeartbeatBearer(strings.TrimPrefix(auth, "Bearer "), hiveID) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var req askai.Request
	if !decodeAskBody(w, r, &req) {
		return
	}
	allowed, registered := s.relayAllowsHive(hiveID)
	if !allowed {
		s.logger.Info("audit: ask request", "hive", hiveID, "outcome", string(askai.OutcomeRelayDisabled))
		writeAskJSON(w, http.StatusOK, s.ask.svc.RelayDisabledResult())
		return
	}
	// The hive is the bearer's hive; the person is never sent.
	req.Person, req.HiveID, req.HiveHourlyCap = "", hiveID, 0
	if registered {
		req.HiveHourlyCap = s.ask.settings.Limits.RegisteredHivePerHour
	}
	s.logger.Info("audit: ask relay", "hive", hiveID, "registered_self_hosted", registered)
	writeAskJSON(w, http.StatusOK, s.ask.svc.Relay(r.Context(), req))
}
