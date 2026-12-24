package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/rotation"
)

func TestSanitizeFleetHeadroom(t *testing.T) {
	t.Run("nil stays nil", func(t *testing.T) {
		if got := sanitizeFleetHeadroom(nil); got != nil {
			t.Fatalf("sanitizeFleetHeadroom(nil) = %v, want nil", got)
		}
	})

	t.Run("clamps and closes the vocabulary", func(t *testing.T) {
		in := []spoke.FleetProviderHeadroom{{
			Provider:   "anthropic",
			PoolKey:    "/data/home/.claude/.credentials.json",
			PoolSource: "credential",
			Available:  true,
			Limits: []rotation.LimitWindow{{
				Kind:         "session",
				PercentUsed:  150,
				PctRemaining: -3,
				DurationMins: -5,
				Scope:        map[string]string{"model": "fable"},
			}},
			CapturedAt: "2026-12-24T00:00:00Z",
		}, {
			Provider:   "openai",
			PoolSource: "injected-source",
			Available:  false,
		}, {
			Provider: " ", // drops entirely
		}}
		got := sanitizeFleetHeadroom(in)
		if len(got) != 2 {
			t.Fatalf("len = %d, want 2 (blank provider dropped)", len(got))
		}
		if got[0].PoolKey != "/data/home/.claude/.credentials.json" {
			t.Errorf("pool key mangled: %q", got[0].PoolKey)
		}
		if got[0].PoolSource != spoke.FleetPoolSourceCredential {
			t.Errorf("pool source = %q, want credential", got[0].PoolSource)
		}
		w := got[0].Limits[0]
		if w.PercentUsed != 100 || w.PctRemaining != 0 || w.DurationMins != 0 {
			t.Errorf("window not clamped: %+v", w)
		}
		if w.Scope["model"] != "fable" {
			t.Errorf("scope lost: %+v", w.Scope)
		}
		if got[1].PoolSource != spoke.FleetPoolSourceProvider {
			t.Errorf("unknown pool source = %q, want provider fallback", got[1].PoolSource)
		}
	})
}

func TestComputeFleetHeadroom(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour).UTC()
	longReset := now.Add(6 * time.Hour).UTC()
	sharedPool := "/data/home/.claude/.credentials.json"

	hives := []RegistryEntry{
		{ID: "hive-a", ProviderHeadroom: []spoke.FleetProviderHeadroom{
			{
				Provider: "anthropic", PoolKey: sharedPool, PoolSource: spoke.FleetPoolSourceCredential,
				Available: true, CapturedAt: now.Format(time.RFC3339),
				Limits: []rotation.LimitWindow{
					// 37% left over 2h -> 18.5 %/h.
					{Kind: "session", PercentUsed: 63, PctRemaining: 37, ResetAt: reset, DurationMins: 300},
					// A scoped 100% cap: must not make the provider read as
					// exhausted nor bind the pool pace.
					{Kind: "weekly_scoped", PercentUsed: 100, PctRemaining: 0, ResetAt: longReset, Scope: map[string]string{"model": "fable"}},
				},
			},
		}},
		{ID: "hive-b", ProviderHeadroom: []spoke.FleetProviderHeadroom{
			{
				// Same credential, same pool: aggregates with hive-a.
				Provider: "anthropic", PoolKey: sharedPool, PoolSource: spoke.FleetPoolSourceCredential,
				Available: true, CapturedAt: now.Format(time.RFC3339),
				Limits: []rotation.LimitWindow{
					// 67% left over 2h -> 33.5 %/h; the 18.5 above binds.
					{Kind: "session", PercentUsed: 33, PctRemaining: 67, ResetAt: reset, DurationMins: 300},
					// 33% left over 6h -> 5.5 %/h; this is the true binding window.
					{Kind: "weekly", PercentUsed: 67, PctRemaining: 33, ResetAt: longReset, DurationMins: 10080},
				},
			},
			{
				// A different credential: a separate pool.
				Provider: "anthropic", PoolKey: "/other/.claude/.credentials.json", PoolSource: spoke.FleetPoolSourceCredential,
				Available: false, CapturedAt: now.Format(time.RFC3339),
			},
		}},
		{ID: "hive-c", ProviderHeadroom: []spoke.FleetProviderHeadroom{
			{
				// No derivable identity: provider-only, low confidence.
				Provider: "github", PoolSource: spoke.FleetPoolSourceProvider,
				Available: true, CapturedAt: now.Format(time.RFC3339),
				ErrorCause: "",
			},
		}},
		{ID: "hive-d", ProviderHeadroom: []spoke.FleetProviderHeadroom{
			{
				// A rate-limited probe with no last-good: distinguishable
				// from exhaustion.
				Provider: "openai", PoolKey: "/data/home/.codex/auth.json", PoolSource: spoke.FleetPoolSourceCredential,
				Available: false, ErrorCause: "rate_limited",
			},
		}},
	}

	pools := computeFleetHeadroom(hives, now)
	if len(pools) != 4 {
		t.Fatalf("len(pools) = %d, want 4: %+v", len(pools), pools)
	}

	byKey := map[string]FleetHeadroomPool{}
	for _, p := range pools {
		byKey[p.Provider+"|"+p.PoolKey] = p
	}

	shared := byKey["anthropic|"+sharedPool]
	if len(shared.Spokes) != 2 {
		t.Fatalf("shared pool spokes = %d, want 2", len(shared.Spokes))
	}
	if shared.LowConfidence {
		t.Error("credential-derived pool must not be low-confidence")
	}
	if shared.State != fleetHeadroomStateOK {
		t.Errorf("shared pool state = %q, want ok (scoped cap ignored)", shared.State)
	}
	if shared.BindingPacePctPerHour == nil {
		t.Fatal("binding pace missing")
	}
	// min(37/2, 67/2, 33/6) = 5.5 %/h — the weekly window binds.
	if got := *shared.BindingPacePctPerHour; got < 5.49 || got > 5.51 {
		t.Errorf("binding pace = %v, want 5.5", got)
	}
	if shared.BindingWindow == nil || shared.BindingWindow.Kind != "weekly" {
		t.Errorf("binding window = %+v, want the weekly window", shared.BindingWindow)
	}

	other := byKey["anthropic|/other/.claude/.credentials.json"]
	if other.State != fleetHeadroomStateExhausted {
		t.Errorf("separate pool state = %q, want exhausted", other.State)
	}

	providerOnly := byKey["github|"]
	if !providerOnly.LowConfidence {
		t.Error("provider-only pool must be marked low-confidence")
	}

	rateLimited := byKey["openai|/data/home/.codex/auth.json"]
	if rateLimited.State != fleetHeadroomStateRateLimited {
		t.Errorf("rate-limited pool state = %q, want rate_limited", rateLimited.State)
	}
}

func TestFleetHeadroomReadingStates(t *testing.T) {
	cases := []struct {
		name string
		in   spoke.FleetProviderHeadroom
		aged bool
		want string
	}{
		{"healthy", spoke.FleetProviderHeadroom{Available: true}, false, fleetHeadroomStateOK},
		{"exhausted", spoke.FleetProviderHeadroom{Available: false}, false, fleetHeadroomStateExhausted},
		{"unauthenticated", spoke.FleetProviderHeadroom{Available: false, ErrorCause: "no_credentials"}, false, fleetHeadroomStateUnauthenticated},
		{"rate limited", spoke.FleetProviderHeadroom{Available: false, ErrorCause: "rate_limited"}, false, fleetHeadroomStateRateLimited},
		{"unknown cause", spoke.FleetProviderHeadroom{Available: false, ErrorCause: "probe_failed"}, false, fleetHeadroomStateUnknown},
		// A stale reading is a kept last-good measurement: the transient
		// rate-limit cause rides with it but must not read as a dead probe.
		{"stale beats cause", spoke.FleetProviderHeadroom{Available: true, Stale: true, ErrorCause: "rate_limited"}, false, fleetHeadroomStateStale},
		// The hub's freshness bound: a reading nobody has refreshed within
		// fleetHeadroomFreshBound is stale whatever it measured — a dead
		// spoke's final ok must not keep the pool ok (#26737 review).
		{"aged healthy", spoke.FleetProviderHeadroom{Available: true}, true, fleetHeadroomStateStale},
		{"aged exhausted", spoke.FleetProviderHeadroom{Available: false}, true, fleetHeadroomStateStale},
		{"aged beats cause", spoke.FleetProviderHeadroom{Available: false, ErrorCause: "no_credentials"}, true, fleetHeadroomStateStale},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := fleetHeadroomReadingState(c.in, c.aged); got != c.want {
				t.Errorf("state = %q, want %q", got, c.want)
			}
		})
	}
}

func TestFleetHeadroomReadingAged(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		f    spoke.FleetProviderHeadroom
		want bool
	}{
		// Failed probes carry no capture time: they cannot be aged and keep
		// their error classification.
		{"no captured_at", spoke.FleetProviderHeadroom{Available: false, ErrorCause: "rate_limited"}, false},
		{"garbage captured_at", spoke.FleetProviderHeadroom{Available: true, CapturedAt: "not-a-time"}, false},
		{"fresh", spoke.FleetProviderHeadroom{Available: true, CapturedAt: now.Add(-5 * time.Minute).Format(time.RFC3339)}, false},
		{"exactly at the bound", spoke.FleetProviderHeadroom{Available: true, CapturedAt: now.Add(-fleetHeadroomFreshBound).Format(time.RFC3339)}, false},
		{"past the bound", spoke.FleetProviderHeadroom{Available: true, CapturedAt: now.Add(-fleetHeadroomFreshBound - time.Second).Format(time.RFC3339)}, true},
		{"dead spoke", spoke.FleetProviderHeadroom{Available: true, CapturedAt: now.Add(-2 * time.Hour).Format(time.RFC3339)}, true},
		// Clock skew: a spoke ahead of the hub is never aged.
		{"future captured_at", spoke.FleetProviderHeadroom{Available: true, CapturedAt: now.Add(10 * time.Minute).Format(time.RFC3339)}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := fleetHeadroomReadingAged(c.f, now); got != c.want {
				t.Errorf("aged = %v, want %v", got, c.want)
			}
		})
	}
}

// TestComputeFleetHeadroomDeadSpoke pins the freshness bound end to end: a
// spoke that stopped heartbeating keeps its last readings in the registry,
// and they must not keep the pool ok nor feed the binding pace (#26737
// review).
func TestComputeFleetHeadroomDeadSpoke(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour).UTC()
	sharedPool := "/data/home/.claude/.credentials.json"

	hives := []RegistryEntry{
		{ID: "hive-alive", ProviderHeadroom: []spoke.FleetProviderHeadroom{{
			Provider: "anthropic", PoolKey: sharedPool, PoolSource: spoke.FleetPoolSourceCredential,
			Available: true, CapturedAt: now.Format(time.RFC3339),
			Limits: []rotation.LimitWindow{
				{Kind: "weekly", PercentUsed: 67, PctRemaining: 33, ResetAt: reset, DurationMins: 10080},
			},
		}}},
		{ID: "hive-dead", ProviderHeadroom: []spoke.FleetProviderHeadroom{{
			// Died 2h ago mid-burn: 10% left over a window whose reset is
			// still in the future. Without the bound this reading would
			// read ok and bind the pace at 5%/h forever.
			Provider: "anthropic", PoolKey: sharedPool, PoolSource: spoke.FleetPoolSourceCredential,
			Available: true, CapturedAt: now.Add(-2 * time.Hour).Format(time.RFC3339),
			Limits: []rotation.LimitWindow{
				{Kind: "session", PercentUsed: 90, PctRemaining: 10, ResetAt: reset, DurationMins: 300},
			},
		}}},
	}

	pools := computeFleetHeadroom(hives, now)
	if len(pools) != 1 {
		t.Fatalf("pools = %d, want 1: %+v", len(pools), pools)
	}
	pool := pools[0]
	// The dead spoke's stale reading is the worst in the pool.
	if pool.State != fleetHeadroomStateStale {
		t.Errorf("pool state = %q, want stale", pool.State)
	}
	if len(pool.Spokes) != 2 {
		t.Fatalf("spokes = %d, want 2", len(pool.Spokes))
	}
	for _, s := range pool.Spokes {
		if s.HiveID == "hive-dead" {
			if s.State != fleetHeadroomStateStale || !s.Stale {
				t.Errorf("dead spoke reading = %+v, want state stale and stale flag set", s)
			}
		}
		if s.HiveID == "hive-alive" {
			if s.State != fleetHeadroomStateOK || s.Stale {
				t.Errorf("alive spoke reading = %+v, want state ok and no stale flag", s)
			}
		}
	}
	// The pace comes from the alive spoke's window only (33% over 2h =
	// 16.5 %/h); the dead spoke's 10%-over-2h must not bind at 5 %/h.
	if pool.BindingPacePctPerHour == nil {
		t.Fatal("binding pace missing")
	}
	if got := *pool.BindingPacePctPerHour; got < 16.49 || got > 16.51 {
		t.Errorf("binding pace = %v, want 16.5 (dead spoke excluded)", got)
	}
	if pool.BindingWindow == nil || pool.BindingWindow.Kind != "weekly" {
		t.Errorf("binding window = %+v, want the alive spoke's weekly window", pool.BindingWindow)
	}

	// A pool whose every spoke is dead has no pace at all: nil, not a
	// pace extrapolated from measurements nobody refreshed.
	pools = computeFleetHeadroom(hives[1:], now)
	if len(pools) != 1 {
		t.Fatalf("pools = %d, want 1: %+v", len(pools), pools)
	}
	if pools[0].State != fleetHeadroomStateStale {
		t.Errorf("all-dead pool state = %q, want stale", pools[0].State)
	}
	if pools[0].BindingPacePctPerHour != nil || pools[0].BindingWindow != nil {
		t.Errorf("all-dead pool pace = %+v/%+v, want nil", pools[0].BindingPacePctPerHour, pools[0].BindingWindow)
	}
}

// beatFleetHeadroom posts one heartbeat for hiveID carrying the given
// provider_headroom wire fragment ("" = omit the field entirely, like an
// older spoke or one that runs no headroom reporter).
func beatFleetHeadroom(t *testing.T, srv *HubServer, hiveID, wire string) {
	t.Helper()
	body := `{"hive_id":"` + hiveID + `","org":"testorg","primary_repo":"testrepo","is_public":true` + wire + `}`
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("heartbeat status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestFleetHeadroomHeartbeatFlow(t *testing.T) {
	t.Setenv(hubAdminsEnv, "") // default admin set: hubAdminUsername is admin
	// mkUser saves through the package-level saasUsersDir, whose production
	// default (/data/saas/users) is not creatable on a CI runner: point it at
	// a temp dir first (the authorized_users_heartbeat_test pattern).
	origUsers := saasUsersDir
	saasUsersDir = filepath.Join(t.TempDir(), "users")
	t.Cleanup(func() { saasUsersDir = origUsers })
	srv := newHubServerForTest(t)
	srv.setHubSecret("")
	mkUser(t, hubAdminUsername)
	mkUser(t, "somebody")

	reset := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	reading := `,"provider_headroom":[{"provider":"anthropic","pool_key":"/data/home/.claude/.credentials.json","pool_source":"credential","available":true,"captured_at":"` +
		time.Now().UTC().Format(time.RFC3339) + `","limits":[{"kind":"session","percent_used":63,"pct_remaining":37,"resets_at":"` + reset + `","duration_mins":300}]}]`

	beatFleetHeadroom(t, srv, "fleet-hive-a", reading)

	// Stored on the registry entry.
	srv.mu.RLock()
	var stored []spoke.FleetProviderHeadroom
	for _, h := range srv.registry.Hives {
		if h.ID == "fleet-hive-a" {
			stored = h.ProviderHeadroom
		}
	}
	srv.mu.RUnlock()
	if len(stored) != 1 || stored[0].Provider != "anthropic" || len(stored[0].Limits) != 1 {
		t.Fatalf("reading not stored: %+v", stored)
	}

	// Scrubbed from the PUBLIC registry copy: headroom exposes subscription
	// usage of the operator's accounts.
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/registry", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("registry status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "providerHeadroom") || strings.Contains(rec.Body.String(), "provider_headroom") {
		t.Error("public registry serves providerHeadroom")
	}

	// An older spoke's beat omits the field: the stored reading survives.
	beatFleetHeadroom(t, srv, "fleet-hive-a", "")
	srv.mu.RLock()
	for _, h := range srv.registry.Hives {
		if h.ID == "fleet-hive-a" {
			if h.ProviderHeadroom == nil {
				t.Error("stored reading dropped by an omitting beat")
			}
			break
		}
	}
	srv.mu.RUnlock()

	// A second spoke sharing the credential joins the same pool; the admin
	// endpoint aggregates them by pool key.
	beatFleetHeadroom(t, srv, "fleet-hive-b", reading)
	rec = httptest.NewRecorder()
	// The heartbeat legs above run with an empty secret (open heartbeats), but
	// requireAdmin resolves the caller from the signed session cookie, which
	// only verifies against testHubSecret — serve with it restored (the
	// registry_charter_test.go serveWithSessionKey pattern).
	serveWithSessionKey(srv, rec, reqWithUser(http.MethodGet, "/api/saas/admin/fleet-headroom", "", hubAdminUsername))
	if rec.Code != http.StatusOK {
		t.Fatalf("fleet-headroom status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Pools []FleetHeadroomPool `json:"pools"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode fleet-headroom: %v", err)
	}
	if len(resp.Pools) != 1 {
		t.Fatalf("pools = %d, want 1: %+v", len(resp.Pools), resp.Pools)
	}
	pool := resp.Pools[0]
	if pool.Provider != "anthropic" || pool.PoolKey != "/data/home/.claude/.credentials.json" {
		t.Errorf("pool identity = %+v", pool)
	}
	if len(pool.Spokes) != 2 {
		t.Errorf("pool spokes = %d, want 2 (both hives aggregate into the shared pool)", len(pool.Spokes))
	}
	if pool.BindingPacePctPerHour == nil {
		t.Error("binding pace missing from admin response")
	}

	// The admin gate: a non-admin caller is refused. Served with the session
	// key too, so the refusal comes from the admin gate itself, not from a
	// cookie that fails to verify under the empty heartbeat secret.
	rec = httptest.NewRecorder()
	serveWithSessionKey(srv, rec, reqWithUser(http.MethodGet, "/api/saas/admin/fleet-headroom", "", "somebody"))
	if rec.Code != http.StatusForbidden {
		t.Errorf("non-admin status = %d, want 403", rec.Code)
	}
}
