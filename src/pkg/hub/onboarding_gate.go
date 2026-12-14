package hub

import (
	"io"
	"net/http"
	"strings"
	"time"
)

// Hub-side getting-started gate (RFC hivecommons/hive#22969, the hub half of
// the spoke gate that #23061 landed for the spoke surface): while a hive's
// forge app is not configured and no model provider is signed in, the My
// Hives page shows only the setup path instead of the fleet table. The state
// is the spoke's own onboarding status contract ({done, steps:[{id, done,
// reason}]}), read the same way the hub will read a spoke's skin — a
// server-side fetch of the spoke's dashboard URL — and handed to the browser
// through this endpoint. Presentation only: every hub API keeps answering
// while the gate is up.

const (
	// hubOnboardingPath is the spoke endpoint this proxies (the contract
	// #22982/#23061 established; see pkg/dashboard/onboarding_status.go).
	hubOnboardingPath = "/api/onboarding/status"
	// hubOnboardingTimeout bounds one spoke fetch, and
	// hubOnboardingMaxBytes caps the passthrough body.
	hubOnboardingTimeout  = 10 * time.Second
	hubOnboardingMaxBytes = 64 << 10
)

// handleHiveOnboardingStatus proxies one hive's getting-started status from
// its spoke. Signed-in hub users only (requireAuth), and only for a hive the
// caller can already see in My Hives: the canonical owner, a stored access
// grant, or a hub admin. The status is setup progress (step ids and one-line
// reasons), not configuration, so it gets the table's visibility rather than
// the config proxy's owner-only gate.
func (s *HubServer) handleHiveOnboardingStatus(w http.ResponseWriter, r *http.Request) {
	hiveID := r.PathValue("id")
	caller := s.getAuthUser(r)
	if caller == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	s.mu.RLock()
	var dashURL, owner string
	for _, h := range s.registry.Hives {
		if h.ID == hiveID {
			dashURL, owner = h.DashboardURL, h.Owner
			break
		}
	}
	s.mu.RUnlock()
	if dashURL == "" {
		writeJSONError(w, http.StatusNotFound, "hive not found or no dashboard URL")
		return
	}
	if !isHubAdmin(caller) && !canonicalEqual(caller, owner) {
		user := loadSaaSUser(caller)
		if user == nil || user.Hives[hiveID] == "" {
			writeJSONError(w, http.StatusForbidden, "not authorized for this hive")
			return
		}
	}
	// SSRF guard: the spoke's DashboardURL is self-reported, so refuse to
	// fetch internal / link-local / private targets, exactly like the config
	// proxy (#18992). The pinned transport re-checks at dial time so a name
	// that rebinds after the guard ran is still refused.
	if hiveConfigSSRFGuard(r.Context(), dashURL) {
		writeJSONError(w, http.StatusForbidden, "dashboard URL not permitted")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, strings.TrimRight(dashURL, "/")+hubOnboardingPath, nil)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The spoke's onboarding status is signed-in only; the hub vouches for
	// the verified caller the same way the auth-signin gateway does when it
	// injects the per-user header on a hub-proxied spoke.
	req.Header.Set("X-Hive-User", caller)
	client := &http.Client{
		Timeout: hubOnboardingTimeout,
		// Do NOT follow redirects — a 30x could send us from a public
		// DashboardURL to an internal host, re-opening the SSRF the guard
		// closes.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     hiveConfigTransport,
	}
	resp, err := client.Do(req)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "could not reach hive")
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, hubOnboardingMaxBytes))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}
