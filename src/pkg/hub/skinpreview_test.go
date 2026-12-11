package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// skinPreviewHub returns a hub with the preview and spotlight routes
// registered on a fresh mux, mirroring skinDo in skinmarket_test.go, and
// the POST rate limiter reset so tests never see each other's requests.
func skinPreviewHub(t *testing.T) *HubServer {
	t.Helper()
	hubSkinPreviewRate = skinPreviewRateLimiter{}
	s := skinTestHub(t)
	s.mux = http.NewServeMux()
	s.registerSkinPreviewRoutes()
	s.registerSkinSpotlightRoutes()
	return s
}

// mktPreviewSkin is mktSkin with a minimal theme, so the document both
// validates and compiles (a skin with no theme id cannot render).
func mktPreviewSkin(t *testing.T, version string) *skin.Skin {
	t.Helper()
	sk := mktSkin(t, version)
	sk.Spec.Theme = skin.ThemeSpec{Theme: theme.Theme{
		ID:   "honey-amp",
		Name: "Honey Amp",
		Tokens: map[string]string{
			"--accent":     "#e0a33a",
			"--surface-0":  "#14110b",
			"--surface-2":  "#21190e",
			"--text":       "#fff6df",
			"--text-muted": "#c7a96b",
		},
	}}
	return sk
}

func mktPreviewSkinJSON(t *testing.T, version string) string {
	t.Helper()
	raw, err := json.Marshal(mktPreviewSkin(t, version))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func skinPreviewDo(s *HubServer, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

// The preview serves a built-in skin as a self-contained fixture page:
// compiled skin CSS, fixture-only data, and the sandbox headers that make
// the page safe to iframe from the storefront.
func TestSkinPreviewServesBuiltinSkin(t *testing.T) {
	s := skinPreviewHub(t)
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/skins/preview/hive/nord/1.0.0", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /skins/preview/hive/nord/1.0.0 = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "hive dashboard theme: nord") {
		t.Error("page does not carry the compiled skin CSS")
	}
	if !strings.Contains(body, "fixture preview") {
		t.Error("page does not say it is a fixture preview")
	}
	if strings.Contains(body, "<script") {
		t.Error("preview page must not contain scripts")
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("CSP = %q, want default-src 'none'", csp)
	}
	if !strings.Contains(csp, skinStorefrontOriginDefault) {
		t.Errorf("CSP = %q, want the storefront in frame-ancestors", csp)
	}
	if rec.Header().Get("ETag") == "" {
		t.Error("preview answers no ETag")
	}
	// Built-ins can change with a release, so their preview revalidates.
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "must-revalidate") {
		t.Errorf("Cache-Control = %q, want must-revalidate for a built-in", cc)
	}
	// The ETag is strong per view: a different form factor revalidates.
	req := httptest.NewRequest(http.MethodGet, "/skins/preview/hive/nord/1.0.0?ff=phone", nil)
	req.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	if rec2 := skinPreviewDo(s, req); rec2.Code != http.StatusOK {
		t.Errorf("different ff with the base ETag = %d, want a fresh 200", rec2.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/skins/preview/hive/nord/1.0.0", nil)
	req.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	if rec3 := skinPreviewDo(s, req); rec3.Code != http.StatusNotModified {
		t.Errorf("same view with its ETag = %d, want 304", rec3.Code)
	}
}

// Unknown skins, wrong built-in versions and unknown parameter values get
// 404/400, never a silently wrong render.
func TestSkinPreviewRejections(t *testing.T) {
	s := skinPreviewHub(t)
	cases := []struct {
		target     string
		wantStatus int
	}{
		{"/skins/preview/hive/nope/1.0.0", http.StatusNotFound},
		{"/skins/preview/hive/nord/2.0.0", http.StatusNotFound},
		{"/skins/preview/someone/nothing/1.0.0", http.StatusNotFound},
		{"/skins/preview/hive/nord/1.0.0?ff=bogus", http.StatusBadRequest},
		{"/skins/preview/hive/nord/1.0.0?mode=bogus", http.StatusBadRequest},
		{"/skins/preview/hive/nord/1.0.0?surface=bogus", http.StatusBadRequest},
	}
	for _, tc := range cases {
		if rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, tc.target, nil)); rec.Code != tc.wantStatus {
			t.Errorf("GET %s = %d, want %d (body=%s)", tc.target, rec.Code, tc.wantStatus, rec.Body.String())
		}
	}
}

// A skin that does not cover the requested surface is a 404, and its own
// first declared surface is the default view.
func TestSkinPreviewSurfaceRules(t *testing.T) {
	s := skinPreviewHub(t)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	if _, _, err := s.skinMarketplace().Publish(mktPreviewSkin(t, "1.0.0"), "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
	// mktSkin declares surfaces ["spoke"].
	if rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/skins/preview/clubanderson/honey-amp/1.0.0?surface=hub", nil)); rec.Code != http.StatusNotFound {
		t.Errorf("surface=hub = %d, want 404", rec.Code)
	}
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/skins/preview/clubanderson/honey-amp/1.0.0", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("default surface = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `data-surface="spoke"`) {
		t.Error("default surface should be the skin's declared spoke surface")
	}
	if !strings.Contains(rec.Body.String(), "Honey Amp") {
		t.Error("page does not name the skin")
	}
	// A catalogue version is immutable on disk, so its preview caches hard.
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("Cache-Control = %q, want immutable for a catalogue version", cc)
	}
}

// The mode parameter dresses the fixture in the skin's light tokens.
func TestSkinPreviewModeOverride(t *testing.T) {
	s := skinPreviewHub(t)
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/skins/preview/hive/nord/1.0.0?mode=light", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("mode=light = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "light-mode") {
		t.Error("mode=light should set the light-mode body class")
	}
}

// Yanked versions stay previewable only for hub admins, like the bundle
// route.
func TestSkinPreviewHidesYankedVersion(t *testing.T) {
	s := skinPreviewHub(t)
	st := s.skinMarketplace()
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	if _, _, err := st.Publish(mktPreviewSkin(t, "1.0.0"), "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
	if err := st.Moderate("clubanderson", "honey-amp", "1.0.0", "yank", "admin", now); err != nil {
		t.Fatal(err)
	}
	if rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/skins/preview/clubanderson/honey-amp/1.0.0", nil)); rec.Code != http.StatusNotFound {
		t.Errorf("anonymous yank preview = %d, want 404", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/skins/preview/clubanderson/honey-amp/1.0.0", nil)
	req.AddCookie(testAuthCookie(hubAdminUsername))
	if rec := skinPreviewDo(s, req); rec.Code != http.StatusOK {
		t.Errorf("admin yank preview = %d, want 200", rec.Code)
	}
}

// POST renders an unsaved document without storing anything, and refuses
// documents that do not validate.
func TestSkinPreviewPostRendersWithoutStoring(t *testing.T) {
	s := skinPreviewHub(t)
	rec := skinPreviewDo(s, skinReq(http.MethodPost, "/skins/preview", mktPreviewSkinJSON(t, "9.9.9")))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /skins/preview = %d: %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	if !strings.Contains(rec.Body.String(), "unsaved draft") {
		t.Error("unsaved document should be marked as an unsaved draft")
	}
	idx, _, _, err := s.skinMarketplace().Index()
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Entries) != 0 {
		t.Errorf("POST stored %d catalogue entries, want none", len(idx.Entries))
	}

	if rec := skinPreviewDo(s, skinReq(http.MethodPost, "/skins/preview", `{"apiVersion":"nope"}`)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("invalid document = %d, want 422", rec.Code)
	}
	if rec := skinPreviewDo(s, skinReq(http.MethodPost, "/skins/preview", `{not json`)); rec.Code != http.StatusBadRequest {
		t.Errorf("malformed JSON = %d, want 400", rec.Code)
	}
}

// The POST lane is rate limited per viewer; the GET lane is not.
func TestSkinPreviewPostRateLimited(t *testing.T) {
	s := skinPreviewHub(t)
	for i := 0; i < skinPreviewRateMax; i++ {
		rec := skinPreviewDo(s, skinReq(http.MethodPost, "/skins/preview", mktPreviewSkinJSON(t, "1.0.0")))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %d = %d, want 200", i, rec.Code)
		}
	}
	rec := skinPreviewDo(s, skinReq(http.MethodPost, "/skins/preview", mktPreviewSkinJSON(t, "1.0.0")))
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("POST past the limit = %d, want 429", rec.Code)
	}
	// GETs from the same viewer are unaffected.
	if rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/skins/preview/hive/nord/1.0.0", nil)); rec.Code != http.StatusOK {
		t.Errorf("GET after POST limit = %d, want 200", rec.Code)
	}
}

// The screens route serves the job's webp files from the catalogue tree
// and refuses anything that is not a <ff>-<mode>.webp name.
func TestSkinPreviewScreenServed(t *testing.T) {
	s := skinPreviewHub(t)
	st := s.skinMarketplace()
	dir := filepath.Join(st.root, "clubanderson", "honey-amp", "screens", "1.0.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "phone-dark.webp"), []byte("fake-webp-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/skins/preview/clubanderson/honey-amp/1.0.0/screen/phone-dark.webp", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("screen = %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/webp" {
		t.Errorf("Content-Type = %q", ct)
	}
	if rec.Body.String() != "fake-webp-bytes" {
		t.Error("screen bytes were not served verbatim")
	}
	for _, name := range []string{"phone-dark.png", "..%2Fphone-dark.webp", "notes.txt"} {
		if rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/skins/preview/clubanderson/honey-amp/1.0.0/screen/"+name, nil)); rec.Code != http.StatusNotFound {
			t.Errorf("screen %s = %d, want 404", name, rec.Code)
		}
	}
}

// The rendered page is a full HTML document even for a skin with a
// description and author, and the fixture only shows the requested
// surface's block.
func TestSkinPreviewPageShape(t *testing.T) {
	s := skinPreviewHub(t)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	sk := mktPreviewSkin(t, "1.0.1")
	sk.Metadata.Description = "Amp it up."
	sk.Metadata.Surfaces = []string{"hub", "spoke"}
	if _, _, err := s.skinMarketplace().Publish(sk, "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/skins/preview/clubanderson/honey-amp/1.0.1?surface=hub", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `data-surface="hub"`) {
		t.Error("surface=hub did not render the hub fixture block")
	}
	if !strings.HasPrefix(strings.TrimSpace(body), "<!doctype html>") {
		t.Error("preview should answer a full HTML document")
	}
}

// A hand-edited stored bundle that no longer validates never reaches a
// browser through the preview.
func TestSkinPreviewRefusesTamperedBundle(t *testing.T) {
	s := skinPreviewHub(t)
	st := s.skinMarketplace()
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	if _, _, err := st.Publish(mktSkin(t, "1.0.0"), "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
	// Tamper: an id the document's own digest no longer matches.
	raw, _, err := st.Get("clubanderson", "honey-amp", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	var sk skin.Skin
	if err := json.Unmarshal(raw, &sk); err != nil {
		t.Fatal(err)
	}
	sk.Digest = "sha256:" + strings.Repeat("0", 64)
	tampered, err := json.Marshal(&sk)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.root, "clubanderson", "honey-amp", "1.0.0.hiveskin.json"), tampered, 0o644); err != nil {
		t.Fatal(err)
	}
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/skins/preview/clubanderson/honey-amp/1.0.0", nil))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("tampered bundle preview = %d, want 422 (body=%s)", rec.Code, rec.Body.String())
	}
}
