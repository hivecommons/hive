package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/hub/spoke"
)

func TestSanitizeGitHubAppBudget(t *testing.T) {
	t.Run("nil stays nil", func(t *testing.T) {
		// Old spoke or PAT-authed hive: no signal, so the carry-forward
		// keeps the stored reading.
		if got := sanitizeGitHubAppBudget(nil); got != nil {
			t.Errorf("got %+v, want nil", got)
		}
	})

	t.Run("dropped without app and installation", func(t *testing.T) {
		// The hub aggregates by the App/installation pair; a reading that
		// names neither is not a budget reading.
		if got := sanitizeGitHubAppBudget(&spoke.GitHubAppBudgetReport{Remaining: 10}); got != nil {
			t.Errorf("got %+v, want nil", got)
		}
		if got := sanitizeGitHubAppBudget(&spoke.GitHubAppBudgetReport{AppID: 5, Remaining: 10}); got != nil {
			t.Errorf("got %+v for installation-less report, want nil", got)
		}
	})

	t.Run("dropped for the placeholder app id", func(t *testing.T) {
		// A hive still carrying the placeholder app_id has no real App, so
		// whatever bucket it measured is not an installation budget; kept,
		// several such hives would aggregate into one phantom installation
		// (#26772 review).
		if got := sanitizeGitHubAppBudget(&spoke.GitHubAppBudgetReport{
			AppID: config.PlaceholderAppID, InstallationID: 12345, Remaining: 10,
		}); got != nil {
			t.Errorf("got %+v for placeholder-app report, want nil", got)
		}
	})

	t.Run("counts clamped and strings sanitized", func(t *testing.T) {
		got := sanitizeGitHubAppBudget(&spoke.GitHubAppBudgetReport{
			AppID:          42,
			AppSlug:        "  acme-hive  ",
			InstallationID: 7,
			Remaining:      -3,
			Limit:          999999999999,
			ResetAt:        "not-a-time",
			CapturedAt:     time.Now().UTC().Format(time.RFC3339),
		})
		if got == nil {
			t.Fatal("nil for a well-formed report")
		}
		if got.Remaining < 0 {
			t.Errorf("remaining = %d, want clamped non-negative", got.Remaining)
		}
		if got.Limit > 100_000_000 {
			t.Errorf("limit = %d, want clamped", got.Limit)
		}
		if got.AppSlug != "acme-hive" {
			t.Errorf("app_slug = %q, want trimmed", got.AppSlug)
		}
		if got.ResetAt != "" {
			t.Errorf("reset_at = %q, want empty for an unparseable time", got.ResetAt)
		}
	})
}

func TestFleetAppBudgetReadingStates(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-2 * time.Minute).UTC().Format(time.RFC3339)

	cases := []struct {
		name string
		b    *spoke.GitHubAppBudgetReport
		aged bool
		want string
	}{
		{"nil is unknown", nil, false, fleetAppBudgetStateUnknown},
		{"healthy", &spoke.GitHubAppBudgetReport{Remaining: 12000, Limit: 15000, CapturedAt: fresh}, false, fleetAppBudgetStateOK},
		{"low is pressure", &spoke.GitHubAppBudgetReport{Remaining: 2000, Limit: 15000, CapturedAt: fresh}, false, fleetAppBudgetStatePressure},
		{"empty is exhausted", &spoke.GitHubAppBudgetReport{Remaining: 0, Limit: 15000, CapturedAt: fresh}, false, fleetAppBudgetStateExhausted},
		{"no limit with budget left is ok", &spoke.GitHubAppBudgetReport{Remaining: 50, CapturedAt: fresh}, false, fleetAppBudgetStateOK},
		{"aged is stale however healthy", &spoke.GitHubAppBudgetReport{Remaining: 12000, Limit: 15000, CapturedAt: fresh}, true, fleetAppBudgetStateStale},
	}
	for _, tc := range cases {
		if got := fleetAppBudgetReadingState(tc.b, tc.aged); got != tc.want {
			t.Errorf("%s: state = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestFleetAppBudgetReadingAged(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	if fleetAppBudgetReadingAged(nil, now) {
		t.Error("nil report must not age")
	}
	fresh := &spoke.GitHubAppBudgetReport{CapturedAt: now.Add(-5 * time.Minute).UTC().Format(time.RFC3339)}
	if fleetAppBudgetReadingAged(fresh, now) {
		t.Error("5-minute-old reading must not age")
	}
	old := &spoke.GitHubAppBudgetReport{CapturedAt: now.Add(-31 * time.Minute).UTC().Format(time.RFC3339)}
	if !fleetAppBudgetReadingAged(old, now) {
		t.Error("31-minute-old reading must age")
	}
	// The bound itself is the freshest a stale reading can be: exactly
	// fleetAppBudgetFreshBound old is still fresh (the comparison is strict),
	// one second past it is stale — the same boundary pair as
	// TestFleetHeadroomReadingAged, and the boundary gremlins' surviving
	// CONDITIONALS_BOUNDARY mutant at fleet_app_budget.go:63 flipped.
	atBound := &spoke.GitHubAppBudgetReport{CapturedAt: now.Add(-fleetAppBudgetFreshBound).UTC().Format(time.RFC3339)}
	if fleetAppBudgetReadingAged(atBound, now) {
		t.Error("reading exactly at the fresh bound must not age")
	}
	pastBound := &spoke.GitHubAppBudgetReport{CapturedAt: now.Add(-fleetAppBudgetFreshBound - time.Second).UTC().Format(time.RFC3339)}
	if !fleetAppBudgetReadingAged(pastBound, now) {
		t.Error("reading one second past the fresh bound must age")
	}
	if fleetAppBudgetReadingAged(&spoke.GitHubAppBudgetReport{}, now) {
		t.Error("reading without captured_at cannot be age-checked")
	}
}

func TestComputeFleetAppBudget(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	fresh := now.Add(-2 * time.Minute).UTC().Format(time.RFC3339)
	stale := now.Add(-45 * time.Minute).UTC().Format(time.RFC3339)
	reset := now.Add(25 * time.Minute).UTC().Format(time.RFC3339)

	hives := []RegistryEntry{
		{ID: "hive-a", GitHubHost: "github.com", GitHubAppBudget: &spoke.GitHubAppBudgetReport{
			AppID: 100, AppSlug: "acme-hive", InstallationID: 9, Remaining: 2500, Limit: 15000, ResetAt: reset, CapturedAt: fresh,
		}},
		{ID: "hive-b", GitHubHost: "github.com", GitHubAppBudget: &spoke.GitHubAppBudgetReport{
			// Same installation: aggregates with hive-a, the lower
			// remaining wins (both spokes see one bucket).
			AppID: 100, AppSlug: "acme-hive", InstallationID: 9, Remaining: 2100, Limit: 15000, ResetAt: reset, CapturedAt: fresh,
		}},
		{ID: "hive-c", GitHubHost: "github.com", GitHubAppBudget: &spoke.GitHubAppBudgetReport{
			// A different installation of the same App: its own budget.
			AppID: 100, AppSlug: "acme-hive", InstallationID: 10, Remaining: 14000, Limit: 15000, ResetAt: reset, CapturedAt: fresh,
		}},
		{ID: "hive-d", GitHubHost: "github.example.com", GitHubAppBudget: &spoke.GitHubAppBudgetReport{
			// Same numeric installation ID on another forge: a separate
			// budget, because installation IDs are forge-scoped.
			AppID: 100, InstallationID: 9, Remaining: 14000, Limit: 15000, ResetAt: reset, CapturedAt: fresh,
		}},
		{ID: "hive-e", GitHubHost: "github.com", GitHubAppBudget: &spoke.GitHubAppBudgetReport{
			// Shares hive-a's installation but stopped calling GitHub: its
			// reading is stale, visible as such, and does not feed the
			// minimum.
			AppID: 100, InstallationID: 9, Remaining: 100, Limit: 15000, ResetAt: reset, CapturedAt: stale,
		}},
		{ID: "hive-f", GitHubHost: "github.com"}, // old spoke: no signal
	}

	installations := computeFleetAppBudget(hives, now)
	if len(installations) != 3 {
		t.Fatalf("len = %d, want 3: %+v", len(installations), installations)
	}

	shared := installations[0] // sorted: github.com app 100 inst 9 first
	if shared.AppID != 100 || shared.InstallationID != 9 || shared.Host != "github.com" {
		t.Fatalf("first installation = %+v, want github.com/100/9", shared)
	}
	if shared.State != fleetAppBudgetStatePressure {
		t.Errorf("state = %q, want pressure (2500 of 15000 is under a fifth)", shared.State)
	}
	if shared.MinRemaining != 2100 {
		t.Errorf("min_remaining = %d, want 2100 (the lowest FRESH reading)", shared.MinRemaining)
	}
	if shared.ResetAt != reset {
		t.Errorf("reset_at = %q, want the min reading's reset", shared.ResetAt)
	}
	if len(shared.Spokes) != 3 {
		t.Fatalf("spokes = %d, want 3 (a, b, e)", len(shared.Spokes))
	}
	for _, s := range shared.Spokes {
		if s.HiveID == "hive-e" && s.State != fleetAppBudgetStateStale {
			t.Errorf("hive-e state = %q, want stale", s.State)
		}
	}

	second := installations[1] // github.com app 100 inst 10
	if second.InstallationID != 10 || second.State != fleetAppBudgetStateOK {
		t.Errorf("installation 10 = %+v state %q, want ok", second, second.State)
	}
	third := installations[2] // github.example.com app 100 inst 9
	if third.Host != "github.example.com" || third.State != fleetAppBudgetStateOK {
		t.Errorf("forge-scoped installation = %+v state %q, want ok", third, third.State)
	}
}

func TestComputeFleetAppBudgetAgedFirstReading(t *testing.T) {
	// The first spoke of an installation is stale and a later one fresh:
	// the fresh reading must still set the minimum (the minimum is over
	// fresh readings, not "the first one seen").
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	hives := []RegistryEntry{
		{ID: "hive-a", GitHubHost: "github.com", GitHubAppBudget: &spoke.GitHubAppBudgetReport{
			AppID: 1, InstallationID: 1, Remaining: 50, Limit: 15000,
			CapturedAt: now.Add(-45 * time.Minute).UTC().Format(time.RFC3339),
		}},
		{ID: "hive-b", GitHubHost: "github.com", GitHubAppBudget: &spoke.GitHubAppBudgetReport{
			AppID: 1, InstallationID: 1, Remaining: 9000, Limit: 15000,
			CapturedAt: now.Add(-1 * time.Minute).UTC().Format(time.RFC3339),
		}},
	}
	installations := computeFleetAppBudget(hives, now)
	if len(installations) != 1 {
		t.Fatalf("len = %d, want 1", len(installations))
	}
	if installations[0].MinRemaining != 9000 {
		t.Errorf("min_remaining = %d, want 9000", installations[0].MinRemaining)
	}
	if installations[0].State != fleetAppBudgetStateStale {
		t.Errorf("state = %q, want stale (worst across spokes)", installations[0].State)
	}
}

// TestFleetAppBudgetHeartbeatFlow walks the whole slice-3 lane end to end:
// the spoke's heartbeat carries the installation reading, the hub stores it,
// withholds it from the public registry, keeps it across an omitting beat
// (an older spoke), aggregates two spokes that share an installation at the
// admin endpoint, and refuses a non-admin caller.
func TestFleetAppBudgetHeartbeatFlow(t *testing.T) {
	t.Setenv(hubAdminsEnv, "") // default admin set: hubAdminUsername is admin
	origUsers := saasUsersDir
	saasUsersDir = filepath.Join(t.TempDir(), "users")
	t.Cleanup(func() { saasUsersDir = origUsers })
	srv := newHubServerForTest(t)
	srv.setHubSecret("")
	mkUser(t, hubAdminUsername)
	mkUser(t, "somebody")

	now := time.Now().UTC()
	reading := `,"github_app_budget":{"app_id":100,"app_slug":"acme-hive","installation_id":9,` +
		`"installation_rate_limit_remaining":2500,"limit":15000,` +
		`"reset_at":"` + now.Add(25*time.Minute).Format(time.RFC3339) + `",` +
		`"captured_at":"` + now.Format(time.RFC3339) + `"}`
	beat := func(hiveID, wire string) {
		t.Helper()
		body := `{"hive_id":"` + hiveID + `","org":"testorg","primary_repo":"testrepo","is_public":true,"github_host":"github.com"` + wire + `}`
		rec := httptest.NewRecorder()
		srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("heartbeat status = %d, body = %s", rec.Code, rec.Body.String())
		}
	}

	beat("fleet-hive-a", reading)

	// Stored on the registry entry.
	srv.mu.RLock()
	var stored *spoke.GitHubAppBudgetReport
	for _, h := range srv.registry.Hives {
		if h.ID == "fleet-hive-a" {
			stored = h.GitHubAppBudget
		}
	}
	srv.mu.RUnlock()
	if stored == nil || stored.Remaining != 2500 || stored.InstallationID != 9 {
		t.Fatalf("reading not stored: %+v", stored)
	}

	// Scrubbed from the PUBLIC registry copy: the reading exposes the
	// operators' installation usage.
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/registry", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("registry status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "githubAppBudget") || strings.Contains(rec.Body.String(), "github_app_budget") {
		t.Error("public registry serves githubAppBudget")
	}

	// An older spoke's beat omits the field: the stored reading survives.
	beat("fleet-hive-a", "")
	srv.mu.RLock()
	for _, h := range srv.registry.Hives {
		if h.ID == "fleet-hive-a" {
			if h.GitHubAppBudget == nil {
				t.Error("stored reading dropped by an omitting beat")
			}
			break
		}
	}
	srv.mu.RUnlock()

	// A second spoke sharing the installation joins the aggregate; the
	// admin endpoint reports the pressure keyed by App/installation.
	beat("fleet-hive-b", reading)
	rec = httptest.NewRecorder()
	// The heartbeat legs above run with an empty secret (open heartbeats),
	// but requireAdmin resolves the caller from the signed session cookie,
	// which only verifies against testHubSecret — serve with it restored
	// (the fleet_headroom_test.go pattern).
	serveWithSessionKey(srv, rec, reqWithUser(http.MethodGet, "/api/saas/admin/fleet-app-budget", "", hubAdminUsername))
	if rec.Code != http.StatusOK {
		t.Fatalf("fleet-app-budget status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Installations []FleetAppBudgetInstallation `json:"installations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode fleet-app-budget: %v", err)
	}
	if len(resp.Installations) != 1 {
		t.Fatalf("installations = %d, want 1: %+v", len(resp.Installations), resp.Installations)
	}
	inst := resp.Installations[0]
	if inst.AppID != 100 || inst.InstallationID != 9 || inst.Host != "github.com" {
		t.Errorf("installation identity = %+v", inst)
	}
	if inst.State != fleetAppBudgetStatePressure {
		t.Errorf("state = %q, want pressure (2500 of 15000 is under a fifth)", inst.State)
	}
	if len(inst.Spokes) != 2 {
		t.Errorf("spokes = %d, want 2 (both hives share the installation)", len(inst.Spokes))
	}

	// The admin gate: a non-admin caller is refused.
	rec = httptest.NewRecorder()
	serveWithSessionKey(srv, rec, reqWithUser(http.MethodGet, "/api/saas/admin/fleet-app-budget", "", "somebody"))
	if rec.Code != http.StatusForbidden {
		t.Errorf("non-admin status = %d, want 403", rec.Code)
	}
}
