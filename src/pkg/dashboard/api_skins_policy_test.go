package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Settings → Skins, Policy section (RFC #22969 S-11, issue #23021): the
// owner-facing dashboard.skins policy fields round-trip through
// GET/PUT /api/config/dashboard, an invalid value is refused without touching
// the config, and a non-owner cannot change them.

func TestDashboardSkinsPolicyRoundTrip(t *testing.T) {
	s := govServer(t)
	rec := doOwnerGet(s, "/api/config/dashboard")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", rec.Code, rec.Body.String())
	}
	var got struct {
		SkinsPolicy struct {
			ViewerChoice   *bool    `json:"viewer_choice"`
			AllowedSources []string `json:"allowed_sources"`
			MinTier        string   `json:"min_tier"`
			Channel        string   `json:"channel"`
			AutoUpdate     string   `json:"auto_update"`
		} `json:"skins_policy"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, rec.Body.String())
	}
	if got.SkinsPolicy.ViewerChoice != nil || got.SkinsPolicy.MinTier != "" || got.SkinsPolicy.Channel != "" || got.SkinsPolicy.AutoUpdate != "" {
		t.Fatalf("an untouched hive must report the default policy, got %+v", got.SkinsPolicy)
	}

	put := doPut(s, "/api/config/dashboard", map[string]any{
		"skins_policy": map[string]any{
			"viewer_choice":   false,
			"allowed_sources": []string{"built-in", "installed"},
			"min_tier":        "curated",
			"channel":         "candidate",
			"auto_update":     "patch",
		},
	})
	if put.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", put.Code, put.Body.String())
	}
	skins := s.deps.Config.Dashboard.Skins
	if skins.ViewerChoice == nil || *skins.ViewerChoice {
		t.Fatal("viewer_choice false was not saved")
	}
	if skins.ViewerChoiceEnabled() {
		t.Fatal("ViewerChoiceEnabled must report false after the save")
	}
	if len(skins.AllowedSources) != 2 || skins.AllowedSources[0] != "built-in" || skins.AllowedSources[1] != "installed" {
		t.Fatalf("allowed_sources not saved: %v", skins.AllowedSources)
	}
	if skins.MinTier != "curated" || skins.Channel != "candidate" || skins.AutoUpdate != "patch" {
		t.Fatalf("policy scalars not saved: %+v", skins)
	}
	if skins.MinTierOrDefault() != "curated" || skins.ChannelOrDefault() != "candidate" || skins.AutoUpdateOrDefault() != "patch" {
		t.Fatal("the ...OrDefault accessors must echo the saved policy")
	}

	// The response the tab re-renders from carries the saved policy back.
	var echoed struct {
		SkinsPolicy struct {
			ViewerChoice *bool  `json:"viewer_choice"`
			MinTier      string `json:"min_tier"`
		} `json:"skins_policy"`
	}
	if err := json.Unmarshal(put.Body.Bytes(), &echoed); err != nil {
		t.Fatalf("decode PUT response: %v", err)
	}
	if echoed.SkinsPolicy.ViewerChoice == nil || *echoed.SkinsPolicy.ViewerChoice || echoed.SkinsPolicy.MinTier != "curated" {
		t.Fatalf("PUT response does not echo the saved policy: %+v", echoed.SkinsPolicy)
	}
}

func TestDashboardSkinsPolicyRejectsInvalidValues(t *testing.T) {
	s := govServer(t)
	put := doPut(s, "/api/config/dashboard", map[string]any{
		"skins_policy": map[string]any{"min_tier": "platinum"},
	})
	if put.Code != http.StatusBadRequest {
		t.Fatalf("invalid min_tier PUT = %d, want 400: %s", put.Code, put.Body.String())
	}
	if s.deps.Config.Dashboard.Skins.MinTier != "" {
		t.Fatal("a refused policy save must not change the config")
	}
	put = doPut(s, "/api/config/dashboard", map[string]any{
		"skins_policy": map[string]any{"channel": "nightly"},
	})
	if put.Code != http.StatusBadRequest {
		t.Fatalf("invalid channel PUT = %d, want 400: %s", put.Code, put.Body.String())
	}
	put = doPut(s, "/api/config/dashboard", map[string]any{
		"skins_policy": map[string]any{"auto_update": "major"},
	})
	if put.Code != http.StatusBadRequest {
		t.Fatalf("invalid auto_update PUT = %d, want 400: %s", put.Code, put.Body.String())
	}
	put = doPut(s, "/api/config/dashboard", map[string]any{
		"skins_policy": map[string]any{"allowed_sources": []string{"side-street"}},
	})
	if put.Code != http.StatusBadRequest {
		t.Fatalf("invalid allowed_sources PUT = %d, want 400: %s", put.Code, put.Body.String())
	}
}

func TestDashboardSkinsPolicyRejectsNonOwner(t *testing.T) {
	s := govServer(t)
	var b bytes.Buffer
	_ = json.NewEncoder(&b).Encode(map[string]any{"skins_policy": map[string]any{"viewer_choice": false}})
	req := httptest.NewRequest(http.MethodPut, "/api/config/dashboard", &b)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hive-Role", "read-write")
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner PUT status = %d, want 403", rec.Code)
	}
	if s.deps.Config.Dashboard.Skins.ViewerChoice != nil {
		t.Fatal("non-owner PUT changed dashboard.skins.viewer_choice")
	}
}

// The Layouts section reads the per-form-factor picks from GET /api/skins,
// so a device selection the API writes must be visible in the catalogue
// response (S-11).
func TestSkinsAPIExposesByDeviceSelections(t *testing.T) {
	s := govServer(t)
	doc := apiSkinDocument("alice/api-skin")
	if rec := skinRequest(s, http.MethodPost, "/api/skins", "alice", map[string]any{
		"document": doc, "select": true, "scope": "device", "device": "phone",
	}); rec.Code != http.StatusOK {
		t.Fatalf("save-and-select device scope = %d: %s", rec.Code, rec.Body.String())
	}
	var got struct {
		ByDevice   map[string]string `json:"by_device"`
		LockLayout bool              `json:"lock_layout"`
	}
	rec := doGet(s, "/api/skins?device=desktop")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/skins = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, rec.Body.String())
	}
	if got.ByDevice["phone"] != "alice/api-skin" {
		t.Fatalf("by_device must expose the phone pick, got %v", got.ByDevice)
	}
}
