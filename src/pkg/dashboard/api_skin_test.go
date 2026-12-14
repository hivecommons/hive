package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSkinsListServesBuiltinsAndDefault(t *testing.T) {
	s := govServer(t)
	s.deps.Config.Dashboard.Theme = "nord"
	rec := doGet(s, "/api/skins?surface=spoke")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/skins = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Skins []struct {
			ID       string   `json:"id"`
			Version  string   `json:"version"`
			Swatches []string `json:"swatches"`
			Digest   string   `json:"digest"`
			Source   string   `json:"source"`
		} `json:"skins"`
		Default string `json:"default"`
		Safe    string `json:"safe"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Default != "hive/nord" || payload.Safe != "hive/hive" {
		t.Fatalf("default=%q safe=%q", payload.Default, payload.Safe)
	}
	found := false
	for _, sk := range payload.Skins {
		if sk.Version == "" || sk.Digest == "" || sk.Source != "built-in" || len(sk.Swatches) == 0 {
			t.Errorf("incomplete entry %+v", sk)
		}
		found = found || sk.ID == "hive/nord"
	}
	if !found || len(payload.Skins) < 10 {
		t.Fatalf("hive/nord missing or too few skins (%d)", len(payload.Skins))
	}

	s.deps.Config.Dashboard.ThemeOverrides.Tokens = map[string]string{"--accent": "#e0a33a"}
	rec = doGet(s, "/api/skins")
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	if payload.Default != localOverridesSkinID {
		t.Fatalf("customised default = %q, want %s", payload.Default, localOverridesSkinID)
	}
}

func TestSkinCSSMatchesThemeCSS(t *testing.T) {
	s := govServer(t)
	s.deps.Config.Dashboard.Theme = "hive"
	s.deps.Config.Dashboard.ThemeOverrides.Tokens = map[string]string{"--accent": "#e0a33a"}

	cur := doGet(s, "/api/skin.css")
	theme := doGet(s, "/api/theme.css")
	if cur.Code != http.StatusOK || cur.Body.String() != theme.Body.String() {
		t.Fatalf("/api/skin.css (%d) is not /api/theme.css", cur.Code)
	}
	if cur.Header().Get("ETag") != theme.Header().Get("ETag") {
		t.Fatal("current-look ETag differs from /api/theme.css")
	}

	for _, ref := range []string{"hive/nord", "hive/nord@1.0.0", "nord"} {
		got := doGet(s, "/api/skin.css?skin="+ref)
		want := doGet(s, "/api/theme.css?theme=nord")
		if got.Code != http.StatusOK || got.Body.String() != want.Body.String() {
			t.Errorf("skin %s (%d) differs from theme nord CSS", ref, got.Code)
		}
	}

	safe := doGet(s, "/api/skin.css?skin=off")
	plain := doGet(s, "/api/theme.css?theme=hive")
	if safe.Code != http.StatusOK || safe.Body.String() != plain.Body.String() {
		t.Fatalf("safe mode (%d) is not the plain hive preset", safe.Code)
	}

	for _, path := range []string{"/api/skin.css?skin=hive/no-such", "/api/skin.css?skin=other/nord", "/api/skin.css?skin=hive/nord&surface=widget"} {
		if rec := doGet(s, path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}

	etag := doGet(s, "/api/skin.css?skin=hive/nord").Header().Get("ETag")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/skin.css?skin=hive/nord", nil)
	req.Header.Set("If-None-Match", etag)
	s.mux.ServeHTTP(rec, req)
	if etag == "" || rec.Code != http.StatusNotModified {
		t.Fatalf("conditional GET = %d (etag %q), want 304", rec.Code, etag)
	}
}

func TestSkinRoutesArePublic(t *testing.T) {
	s := govServer(t)
	for _, p := range []string{"/api/skins", "/api/skin.css"} {
		if !s.isPublicPath(p) {
			t.Errorf("%s is not public", p)
		}
	}
	for _, p := range []string{"/api/skinsx", "/api/skin.cssx"} {
		if s.isPublicPath(p) {
			t.Errorf("%s is public", p)
		}
	}
}
