package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// hubGateServer builds a hub server with one registry hive whose
// DashboardURL points at upstream, plus a mux that binds the {id} path value
// the way production routing does. The SSRF guard override is the caller's
// business (see TestHubOnboardingStatusSSRFGuardRefuses for the production
// behavior).
func hubGateServer(t *testing.T, owner string, upstreamURL string) *http.ServeMux {
	t.Helper()
	// helperSetupTempDirs swaps the SaaS user/hive dirs mkUser writes to;
	// newHubServerForTest alone does not cover them (the config proxy tests
	// pair them the same way).
	cleanup := helperSetupTempDirs(t)
	t.Cleanup(cleanup)
	srv := newHubServerForTest(t)
	srv.setHubSecret(testHubSecret)
	mkUser(t, owner)
	mkUser(t, "stranger")

	srv.mu.Lock()
	srv.registry.Hives = []RegistryEntry{
		{ID: "gate-hive", Owner: owner, DashboardURL: upstreamURL},
	}
	srv.mu.Unlock()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/saas/hives/{id}/onboarding", srv.handleHiveOnboardingStatus)
	return mux
}

func hubGateGet(mux *http.ServeMux, user, hiveID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/saas/hives/"+hiveID+"/onboarding", nil)
	req.AddCookie(testAuthCookie(user))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// The happy path: the hive's owner gets the spoke's onboarding status
// verbatim, and the spoke sees the verified caller as X-Hive-User — the same
// vouching the auth-signin gateway does for a browser session.
func TestHubOnboardingStatusProxiesSpokeContract(t *testing.T) {
	orig := hiveConfigSSRFGuard
	hiveConfigSSRFGuard = func(context.Context, string) bool { return false }
	defer func() { hiveConfigSSRFGuard = orig }()

	const body = `{"done":false,"steps":[{"id":"github-app","done":false,"reason":"app not installed"}]}`
	var gotPath, gotUser string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotUser = r.Header.Get("X-Hive-User")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer upstream.Close()

	mux := hubGateServer(t, "alice", upstream.URL)
	rec := hubGateGet(mux, "alice", "gate-hive")

	if rec.Code != http.StatusOK {
		t.Fatalf("owner GET = %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != body {
		t.Fatalf("proxied body = %q, want the spoke's verbatim JSON", rec.Body.String())
	}
	if gotPath != "/api/onboarding/status" {
		t.Errorf("spoke saw path %q, want /api/onboarding/status", gotPath)
	}
	if gotUser != "alice" {
		t.Errorf("spoke saw X-Hive-User %q, want the verified caller alice", gotUser)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
}

// A stored access grant is enough (the hive is visible in the caller's My
// Hives table); a stranger is refused.
func TestHubOnboardingStatusAccessScoping(t *testing.T) {
	orig := hiveConfigSSRFGuard
	hiveConfigSSRFGuard = func(context.Context, string) bool { return false }
	defer func() { hiveConfigSSRFGuard = orig }()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"done":true,"steps":[]}`))
	}))
	defer upstream.Close()

	mux := hubGateServer(t, "alice", upstream.URL)
	mustSaveAccessOwnerRoleUser(t, "writer", map[string]string{"gate-hive": "read-write"})

	if rec := hubGateGet(mux, "writer", "gate-hive"); rec.Code != http.StatusOK {
		t.Errorf("granted user GET = %d, want 200", rec.Code)
	}
	rec := hubGateGet(mux, "stranger", "gate-hive")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("stranger GET = %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "not authorized") {
		t.Errorf("stranger body = %q", rec.Body.String())
	}
	if rec := hubGateGet(mux, "alice", "no-such-hive"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown hive GET = %d, want 404", rec.Code)
	}
}

// A DashboardURL the SSRF guard rejects is refused with 403 BEFORE any
// fetch, even for the hive's owner — the same guard the config proxy uses.
func TestHubOnboardingStatusSSRFGuardRefuses(t *testing.T) {
	reached := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
	}))
	defer upstream.Close()

	// Production guard behavior: loopback (the httptest server) is private,
	// so the real isPrivateURL default refuses it. No override here.
	mux := hubGateServer(t, "alice", upstream.URL)
	rec := hubGateGet(mux, "alice", "gate-hive")

	if rec.Code != http.StatusForbidden {
		t.Errorf("SSRF-guarded URL: expected 403, got %d", rec.Code)
	}
	if reached {
		t.Error("upstream was fetched despite the SSRF guard")
	}
}

// An unreachable spoke is a 502, which the browser gate reads as unknown and
// fails open on — never a reason to hide the page.
func TestHubOnboardingStatusUnreachableSpokeIsBadGateway(t *testing.T) {
	orig := hiveConfigSSRFGuard
	hiveConfigSSRFGuard = func(context.Context, string) bool { return false }
	defer func() { hiveConfigSSRFGuard = orig }()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	upstream.Close() // dead on arrival

	mux := hubGateServer(t, "alice", upstream.URL)
	if rec := hubGateGet(mux, "alice", "gate-hive"); rec.Code != http.StatusBadGateway {
		t.Errorf("unreachable spoke GET = %d, want 502", rec.Code)
	}
}

// The My Hives dashboard carries the gate: the markup, the body-class
// takeover, and the state machine that mirrors the spoke gate (unknown never
// gates; exactly one real hive gates; the actions link into the spoke).
func TestHubDashboardCarriesOnboardingGate(t *testing.T) {
	for _, want := range []string{
		`id="hub-onboarding-gate"`,
		`id="hub-gate-steps"`,
		`id="hub-gate-open"`,
		`body.hub-gate-open .content > *:not(#hub-onboarding-gate) { display: none; }`,
		`function hubGateEvaluate(`,
		`function hubGateApply(`,
		`function hubGateStateOf(`,
		`/api/saas/hives/' + encodeURIComponent(_hubGateHive.id) + '/onboarding`,
		`hubGateEvaluate();`,
		`if (state === 'unknown') return;`,
		`hives.length !== 1`,
		`!isPlaceholderHive(h) && h.dashboardUrl`,
	} {
		if !strings.Contains(dashboardHTML, want) {
			t.Errorf("dashboard.html missing %q", want)
		}
	}
}
