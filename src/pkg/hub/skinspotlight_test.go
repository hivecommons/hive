package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// spotlightHub returns a hub with the spotlight routes on a fresh mux and
// its catalogue redirected to a temp marketplace dir (skinTestHub).
func spotlightHub(t *testing.T) *HubServer {
	t.Helper()
	s := skinPreviewHub(t)
	return s
}

func spotlightJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func spotlightPublish(t *testing.T, s *HubServer, version string, now time.Time) {
	t.Helper()
	if _, _, err := s.skinMarketplace().Publish(mktPreviewSkin(t, version), "clubanderson", now, ""); err != nil {
		t.Fatal(err)
	}
}

func spotlightWriteFile(t *testing.T, s *HubServer, name, content string) {
	t.Helper()
	if err := os.MkdirAll(hubSkinMarketplaceDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hubSkinMarketplaceDir(), name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// With no curation and an empty catalogue there is no Skin of the Week.
func TestSkinOfWeekEmptyCatalogue(t *testing.T) {
	s := spotlightHub(t)
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/api/skins/week", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/skins/week = %d: %s", rec.Code, rec.Body.String())
	}
	out := spotlightJSON(t, rec)
	if out["skin"] != nil {
		t.Errorf("skin = %v, want null", out["skin"])
	}
}

// The derived pick is the catalogue's top Bayesian-rated skin, with
// installs breaking ties, and the answer carries the card's links.
func TestSkinOfWeekDerivedFromCatalogue(t *testing.T) {
	s := spotlightHub(t)
	st := s.skinMarketplace()
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	spotlightPublish(t, s, "1.0.0", now)
	// Rate the skin 5 stars; with the catalogue-wide prior of 5.0 (the
	// only rated skin), it is the Bayesian leader.
	if err := st.Rate("clubanderson", "honey-amp", "someuser", 5, "", now); err != nil {
		t.Fatal(err)
	}
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/api/skins/week", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/skins/week = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Skin *skinOfWeekView `json:"skin"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	got := payload.Skin
	if got == nil {
		t.Fatal("skin = null, want the rated catalogue skin")
	}
	if got.ID != "clubanderson/honey-amp" || got.Version != "1.0.0" {
		t.Errorf("skin = %s@%s, want clubanderson/honey-amp@1.0.0", got.ID, got.Version)
	}
	if got.Curated {
		t.Error("derived pick must not claim curated")
	}
	if got.Rating <= 0 {
		t.Errorf("rating = %v, want the Bayesian mean", got.Rating)
	}
	if got.Preview != "/skins/preview/clubanderson/honey-amp/1.0.0?surface=spoke" {
		t.Errorf("preview = %q", got.Preview)
	}
	if got.Detail != hubSkinsGalleryBase()+"/clubanderson/honey-amp" {
		t.Errorf("detail = %q", got.Detail)
	}
	if len(got.Swatches) == 0 {
		t.Error("card should carry swatches from the bundle's theme")
	}
}

// spotlightStamp renders an offset from now as the JSON timestamps the
// curation files carry, so the window tests never depend on the wall
// clock.
func spotlightStamp(offset time.Duration) string {
	return time.Now().UTC().Add(offset).Format(time.RFC3339)
}

// A fresh admin pin wins over the derived pick and is marked curated.
func TestSkinOfWeekCuratedPinWins(t *testing.T) {
	s := spotlightHub(t)
	spotlightPublish(t, s, "1.0.0", time.Now().UTC())
	pin := `{"id":"clubanderson/honey-amp","setBy":"admin","setAt":"` + spotlightStamp(-24*time.Hour) + `"}`
	spotlightWriteFile(t, s, skinOfWeekFile, pin)
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/api/skins/week", nil))
	var payload struct {
		Skin *skinOfWeekView `json:"skin"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Skin == nil || !payload.Skin.Curated {
		t.Fatalf("skin = %+v, want the curated pin", payload.Skin)
	}
}

// The pin expires after a week; an expired pin falls back to the derived
// pick.
func TestSkinOfWeekCuratedPinExpires(t *testing.T) {
	s := spotlightHub(t)
	spotlightPublish(t, s, "1.0.0", time.Now().UTC())
	pin := `{"id":"clubanderson/honey-amp","setAt":"` + spotlightStamp(-(skinOfWeekDuration + time.Hour)) + `"}`
	spotlightWriteFile(t, s, skinOfWeekFile, pin)
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/api/skins/week", nil))
	var payload struct {
		Skin *skinOfWeekView `json:"skin"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Skin == nil || payload.Skin.Curated {
		t.Fatalf("skin = %+v, want the derived pick after the pin expired", payload.Skin)
	}
}

// A pin for a skin that is not listed answers nothing rather than a card
// that links nowhere.
func TestSkinOfWeekPinForUnknownSkinIgnored(t *testing.T) {
	s := spotlightHub(t)
	pin := `{"id":"someone/other","setAt":"` + spotlightStamp(-24*time.Hour) + `"}`
	spotlightWriteFile(t, s, skinOfWeekFile, pin)
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/api/skins/week", nil))
	out := spotlightJSON(t, rec)
	if out["skin"] != nil {
		t.Errorf("skin = %v, want null for an unresolvable pin", out["skin"])
	}
}

// A malformed pin file fails open to the derived answer.
func TestSkinOfWeekMalformedPinFailsOpen(t *testing.T) {
	s := spotlightHub(t)
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	spotlightPublish(t, s, "1.0.0", now)
	spotlightWriteFile(t, s, skinOfWeekFile, `{not json`)
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/api/skins/week", nil))
	var payload struct {
		Skin *skinOfWeekView `json:"skin"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Skin == nil {
		t.Fatal("skin = null, want the derived pick despite the malformed pin")
	}
}

// With no jam file the banner is inactive.
func TestSkinJamInactiveByDefault(t *testing.T) {
	s := spotlightHub(t)
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/api/skins/jam", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/skins/jam = %d: %s", rec.Code, rec.Body.String())
	}
	out := spotlightJSON(t, rec)
	if out["active"] != false {
		t.Errorf("active = %v, want false", out["active"])
	}
}

// A jam inside its window answers its fields, with defaults backfilling
// what the file left out.
func TestSkinJamActiveInWindow(t *testing.T) {
	s := spotlightHub(t)
	jam := `{"title":"Launch Skin Jam","tagline":"Best retro wins.","categories":["retro","phone"],` +
		`"url":"https://docs.hivecommons.dev/skins/jam","startsAt":"` + spotlightStamp(-240*time.Hour) +
		`","endsAt":"` + spotlightStamp(480*time.Hour) + `"}`
	spotlightWriteFile(t, s, skinJamFile, jam)
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/api/skins/jam", nil))
	out := spotlightJSON(t, rec)
	if out["active"] != true {
		t.Fatalf("active = %v, want true (body=%s)", out["active"], rec.Body.String())
	}
	if out["title"] != "Launch Skin Jam" || out["tagline"] != "Best retro wins." {
		t.Errorf("jam = %v", out)
	}
	if out["url"] != "https://docs.hivecommons.dev/skins/jam" {
		t.Errorf("url = %v", out["url"])
	}
	if out["endsAt"] == "" {
		t.Error("endsAt should be echoed")
	}
}

// Outside the window (before start, after end) the banner is inactive.
func TestSkinJamWindowBoundaries(t *testing.T) {
	s := spotlightHub(t)
	future := `{"startsAt":"` + spotlightStamp(24*time.Hour) + `","endsAt":"` + spotlightStamp(240*time.Hour) + `"}`
	spotlightWriteFile(t, s, skinJamFile, future)
	if rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/api/skins/jam", nil)); spotlightJSON(t, rec)["active"] != false {
		t.Error("jam before its window must be inactive")
	}
	past := `{"startsAt":"` + spotlightStamp(-240*time.Hour) + `","endsAt":"` + spotlightStamp(-24*time.Hour) + `"}`
	spotlightWriteFile(t, s, skinJamFile, past)
	if rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/api/skins/jam", nil)); spotlightJSON(t, rec)["active"] != false {
		t.Error("jam after its window must be inactive")
	}
}

// A minimal file (no title, no tagline, no url) still renders a sane
// banner from the defaults.
func TestSkinJamDefaults(t *testing.T) {
	s := spotlightHub(t)
	spotlightWriteFile(t, s, skinJamFile, `{}`)
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/api/skins/jam", nil))
	out := spotlightJSON(t, rec)
	if out["active"] != true {
		t.Fatalf("active = %v, want true for an unbounded file", out["active"])
	}
	if out["title"] != skinJamDefaultTitle {
		t.Errorf("title = %v, want the default", out["title"])
	}
	if out["url"] != hubSkinsGalleryBase() {
		t.Errorf("url = %v, want the storefront", out["url"])
	}
}

// A malformed jam file fails hidden, not with a 500.
func TestSkinJamMalformedFileFailsHidden(t *testing.T) {
	s := spotlightHub(t)
	spotlightWriteFile(t, s, skinJamFile, `{not json`)
	rec := skinPreviewDo(s, httptest.NewRequest(http.MethodGet, "/api/skins/jam", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/skins/jam = %d, want 200", rec.Code)
	}
	if out := spotlightJSON(t, rec); out["active"] != false {
		t.Errorf("active = %v, want false", out["active"])
	}
}
