package dashboard

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	hubUpgradePauseTimeout  = 30 * time.Second
	hubUpgradePauseMaxBytes = 1 << 16
)

// handleUpgradePause relays the owner's request to pause (PUT) or resume
// (DELETE) this hive's automatic upgrades to the hub, which holds the pause.
// The spoke proves itself with its dashboard token, as handleSelfUpgrade does,
// and the hub's answer comes back unchanged.
func (s *Server) handleUpgradePause(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config not loaded", http.StatusInternalServerError)
		return
	}
	var payload []byte
	if r.Method == http.MethodPut {
		var body struct {
			Minutes int `json:"minutes"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
			jsonError(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		payload, _ = json.Marshal(body)
	}
	hubURL := strings.TrimRight(s.deps.Config.HubView().URL, "/")
	hiveID := s.deps.Config.HiveID
	if hubURL == "" || hiveID == "" {
		jsonError(w, "hub URL or hive ID not configured", http.StatusBadRequest)
		return
	}
	proof := s.authToken
	if proof == "" {
		proof = s.deps.Config.Dashboard.AuthToken
	}
	if proof == "" {
		jsonError(w, "pausing upgrades needs this spoke's dashboard token to prove itself to the hub: set DASHBOARD_AUTH_TOKEN and restart the spoke", http.StatusBadRequest)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, hubURL+"/api/saas/hives/"+url.PathEscape(hiveID)+"/upgrade-pause", bytes.NewReader(payload))
	if err != nil {
		jsonError(w, "failed to create the upgrade pause request", http.StatusInternalServerError)
		return
	}
	// The shared-token caller is not a hub user. With no name sent, the hub
	// attributes the change to the hive's registered owner.
	user := strings.TrimSpace(r.Header.Get("X-Hive-User"))
	if user != "" && (user != dashboardInternalActorUser || s.configuredOwnerUser() != "") {
		req.Header.Set("X-Hive-User", user)
	}
	req.Header.Set("X-Hive-Role", "owner")
	req.Header.Set(proxyAuthHeader, proof)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://hive.hivecommons.dev")

	resp, err := (&http.Client{Timeout: hubUpgradePauseTimeout}).Do(req)
	if err != nil {
		s.logger.Warn("upgrade pause: hub request failed", "error", err)
		jsonError(w, "hub unreachable", http.StatusBadGateway)
		return
	}
	defer closeHTTPBody(resp.Body)
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, hubUpgradePauseMaxBytes))
	if resp.StatusCode < http.StatusMultipleChoices {
		action := "upgrade_pause"
		if r.Method == http.MethodDelete {
			action = "upgrade_resume"
		}
		s.auditFromRequest(r, action, string(payload), "")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(answer)
}
