package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func doSkinPut(t *testing.T, s *Server, body map[string]any, owner bool) *httptest.ResponseRecorder {
	t.Helper()
	var b strings.Builder
	if err := json.NewEncoder(&b).Encode(body); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/config/dashboard/skin", strings.NewReader(b.String()))
	req.Header.Set("Content-Type", "application/json")
	if owner {
		markOwnerRequest(req)
	}
	s.mux.ServeHTTP(rec, req)
	return rec
}

func TestDashboardSkinConfigGet(t *testing.T) {
	s := libraryServer(t)

	if rec := doGet(s, "/api/config/dashboard/skin"); rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous GET = %d, want 403", rec.Code)
	}
	rec := doOwnerGet(s, "/api/config/dashboard/skin")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Skin  string `json:"skin"`
		Theme string `json:"theme"`
		Skins struct {
			ViewerChoice   *bool    `json:"viewer_choice"`
			AllowedSources []string `json:"allowed_sources"`
		} `json:"skins"`
		Onboarding struct {
			Gate          *bool    `json:"gate"`
			RequiredSteps []string `json:"required_steps"`
		} `json:"onboarding"`
		Catalog []string `json:"catalog"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Skin != "hive/hive" || payload.Theme != "hive" {
		t.Fatalf("default skin/theme = %q/%q", payload.Skin, payload.Theme)
	}
	if payload.Skins.ViewerChoice != nil || len(payload.Skins.AllowedSources) != 0 {
		t.Fatalf("unset policy must serialize empty: %+v", payload.Skins)
	}
	if payload.Onboarding.Gate != nil || len(payload.Onboarding.RequiredSteps) != 0 {
		t.Fatalf("unset onboarding must serialize empty: %+v", payload.Onboarding)
	}
	if len(payload.Catalog) < 10 {
		t.Fatalf("catalog lists %d ids", len(payload.Catalog))
	}
}

func TestDashboardSkinConfigPutRoundTrip(t *testing.T) {
	s := libraryServer(t)

	if rec := doSkinPut(t, s, map[string]any{"skin": "hive/nord"}, false); rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous PUT = %d, want 403", rec.Code)
	}

	// A built-in default syncs the theme alias so the old keys describe the
	// same look.
	rec := doSkinPut(t, s, map[string]any{
		"skin": "hive/nord",
		"skins": map[string]any{
			"viewer_choice":   false,
			"allowed_sources": []string{"built-in", "installed"},
			"min_tier":        "curated",
		},
		"onboarding": map[string]any{"gate": false, "required_steps": []string{"logins"}},
	}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.Dashboard.Skin; got != "hive/nord" {
		t.Fatalf("dashboard.skin = %q", got)
	}
	if got := s.deps.Config.Dashboard.Theme; got != "nord" {
		t.Fatalf("theme alias = %q, want nord", got)
	}
	if s.deps.Config.Dashboard.Skins.ViewerChoiceEnabled() {
		t.Fatal("viewer_choice off not stored")
	}
	if !s.deps.Config.Dashboard.Onboarding.GateEnabled() {
		t.Fatal("gate off not stored")
	}
	// The policy reaches the catalogue the switcher reads.
	list := doGet(s, "/api/skins")
	if !strings.Contains(list.Body.String(), `"viewer_choice":false`) {
		t.Fatalf("catalogue viewer_choice not served: %s", list.Body.String())
	}
	// The default look follows the skin, not the stale theme.
	if css := doGet(s, "/api/skin.css"); css.Code != http.StatusOK || !strings.Contains(css.Body.String(), "nord") {
		t.Fatalf("default CSS does not follow the skin: %d", css.Code)
	}

	// Setting the theme through the old API hands the default back to the
	// theme keys (the alias clears the skin).
	themePut := doPut(s, "/api/config/dashboard/theme", map[string]any{"theme": "cyberpunk"})
	if themePut.Code != http.StatusOK {
		t.Fatalf("theme PUT = %d: %s", themePut.Code, themePut.Body.String())
	}
	if s.deps.Config.Dashboard.Skin != "" {
		t.Fatalf("dashboard.skin = %q after theme PUT, want cleared", s.deps.Config.Dashboard.Skin)
	}
	if got := doGet(s, "/api/skins"); !strings.Contains(got.Body.String(), `"default":"hive/cyberpunk"`) {
		t.Fatalf("default not derived from theme: %s", got.Body.String())
	}

	// Clearing the skin derives the default again.
	if rec := doSkinPut(t, s, map[string]any{"skin": ""}, true); rec.Code != http.StatusOK {
		t.Fatalf("clear PUT = %d: %s", rec.Code, rec.Body.String())
	}
	if s.deps.Config.Dashboard.Skin != "" {
		t.Fatalf("dashboard.skin = %q, want empty", s.deps.Config.Dashboard.Skin)
	}

	// The change is audited.
	audit := doOwnerGet(s, "/api/audit?limit=100")
	if !strings.Contains(audit.Body.String(), "config_dashboard_skin") {
		t.Fatalf("audit log missing config_dashboard_skin: %s", audit.Body.String())
	}
}

func TestDashboardSkinConfigPutAcceptsLibrarySkin(t *testing.T) {
	s := libraryServer(t)
	if rec := postSkin(t, s, "/api/skins/import", librarySkin("alice/honey", "1.0.0", "nord"), true); rec.Code != http.StatusCreated {
		t.Fatalf("import = %d", rec.Code)
	}
	if rec := doSkinPut(t, s, map[string]any{"skin": "alice/honey@1.0.0"}, true); rec.Code != http.StatusOK {
		t.Fatalf("PUT library skin = %d: %s", rec.Code, rec.Body.String())
	}
	want := doGet(s, "/api/theme.css?theme=nord")
	if got := doGet(s, "/api/skin.css"); got.Code != http.StatusOK || got.Body.String() != want.Body.String() {
		t.Fatalf("default CSS (%d) is not the library skin", got.Code)
	}
	// The theme selection stays a valid description of the fallback look.
	if s.deps.Config.Dashboard.Theme == "" {
		t.Fatal("theme alias clobbered by an installed skin")
	}
}

func TestDashboardSkinConfigPutValidation(t *testing.T) {
	s := libraryServer(t)
	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{"unknown built-in", map[string]any{"skin": "hive/no-such"}, "dashboard.skin"},
		{"unknown library skin", map[string]any{"skin": "alice/missing"}, "unknown skin"},
		{"malformed", map[string]any{"skin": "not a ref"}, "dashboard.skin"},
		{"reserved owner", map[string]any{"skin": "local/mine"}, "reserved"},
		{"bad channel", map[string]any{"skin": "", "skins": map[string]any{"channel": "beta"}}, "channel"},
		{"bad source", map[string]any{"skin": "", "skins": map[string]any{"allowed_sources": []string{"friends"}}}, "allowed_sources"},
		{"bad step", map[string]any{"skin": "", "onboarding": map[string]any{"required_steps": []string{"make-coffee"}}}, "required_steps"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doSkinPut(t, s, tc.body, true)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT = %d: %s, want 400", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("error %q does not mention %q", rec.Body.String(), tc.want)
			}
		})
	}
	// A failed PUT leaves the config untouched.
	if s.deps.Config.Dashboard.Skin != "" {
		t.Fatalf("dashboard.skin = %q after refused PUTs", s.deps.Config.Dashboard.Skin)
	}
}

// The config-level view of the alias: what the API accepts is what
// config.DashboardSkinRef derives.
func TestDashboardSkinConfigAliasAgreesWithConfig(t *testing.T) {
	s := libraryServer(t)
	if rec := doSkinPut(t, s, map[string]any{"skin": "hive/solarized-dark"}, true); rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d", rec.Code)
	}
	if got := config.DashboardSkinRef(s.deps.Config.Dashboard); got != "hive/solarized-dark" {
		t.Fatalf("DashboardSkinRef = %q", got)
	}
	if _, err := config.DashboardThemeEffective(s.deps.Config.Dashboard); err != nil {
		t.Fatalf("effective theme: %v", err)
	}
}
