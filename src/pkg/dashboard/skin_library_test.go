package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// librarySkin builds a minimal valid skin document for library tests. The
// carried theme keeps its preset id so its compiled CSS is byte-identical to
// the preset's own (the comparisons below rely on that).
func librarySkin(id, version, baseTheme string) skin.Skin {
	th, ok := config.DashboardThemeBuiltin(baseTheme)
	if !ok {
		panic("test theme " + baseTheme + " missing")
	}
	return skin.Skin{
		APIVersion: skin.APIVersion,
		Kind:       skin.KindSkin,
		Metadata: skin.Metadata{
			ID:       id,
			Name:     "Test Skin",
			Version:  version,
			Author:   "alice",
			License:  "CC-BY-4.0",
			Surfaces: []string{"spoke"},
		},
		Spec: skin.Spec{Theme: skin.ThemeSpec{Theme: th}},
	}
}

func libraryServer(t *testing.T) *Server {
	t.Helper()
	t.Setenv(skinLibraryDirEnv, t.TempDir())
	return govServer(t)
}

func postSkin(t *testing.T, s *Server, path string, sk skin.Skin, owner bool) *httptest.ResponseRecorder {
	t.Helper()
	var b strings.Builder
	enc := json.NewEncoder(&b)
	if err := enc.Encode(sk); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(b.String()))
	req.Header.Set("Content-Type", "application/json")
	if owner {
		markOwnerRequest(req)
	}
	s.mux.ServeHTTP(rec, req)
	return rec
}

func deleteSkin(t *testing.T, s *Server, path string, owner bool) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, path, nil)
	if owner {
		markOwnerRequest(req)
	}
	s.mux.ServeHTTP(rec, req)
	return rec
}

func TestSkinLibraryImportListManifestDelete(t *testing.T) {
	s := libraryServer(t)

	// Import is owner-only: an anonymous or viewer request is refused.
	if rec := postSkin(t, s, "/api/skins/import", librarySkin("alice/honey", "1.0.0", "nord"), false); rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous import = %d, want 403", rec.Code)
	}

	rec := postSkin(t, s, "/api/skins/import", librarySkin("alice/honey", "1.0.0", "nord"), true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("import = %d: %s", rec.Code, rec.Body.String())
	}
	var imported struct {
		OK     bool   `json:"ok"`
		Skin   string `json:"skin"`
		Digest string `json:"digest"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &imported); err != nil {
		t.Fatalf("decode import: %v", err)
	}
	if imported.Skin != "alice/honey@1.0.0" || !strings.HasPrefix(imported.Digest, "sha256:") {
		t.Fatalf("import payload %+v", imported)
	}

	// The document is stored immutable per version and the index lists it.
	dir := skinLibraryDir()
	if _, err := os.Stat(filepath.Join(dir, "alice", "honey", "1.0.0"+skinFileSuffix)); err != nil {
		t.Fatalf("skin file missing: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, skinIndexFile)); err != nil || !strings.Contains(string(b), "alice/honey") {
		t.Fatalf("index missing or stale: %v %s", err, string(b))
	}

	// The catalogue lists installed skins beside the built-ins.
	rec = doGet(s, "/api/skins?surface=spoke")
	var list struct {
		Skins []struct {
			ID     string `json:"id"`
			Source string `json:"source"`
		} `json:"skins"`
		ViewerChoice bool `json:"viewer_choice"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode catalogue: %v", err)
	}
	found := false
	for _, sk := range list.Skins {
		if sk.ID == "alice/honey" {
			found = sk.Source == "installed"
		}
	}
	if !found {
		t.Fatalf("alice/honey missing from catalogue: %+v", list.Skins)
	}
	if !list.ViewerChoice {
		t.Error("viewer_choice defaults on")
	}

	// The manifest is public and never carries the spec.
	rec = doGet(s, "/api/skins/alice/honey/1.0.0")
	if rec.Code != http.StatusOK {
		t.Fatalf("manifest = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "spec") {
		t.Fatalf("manifest leaks the spec: %s", rec.Body.String())
	}
	if rec = doGet(s, "/api/skins/alice/honey/9.9.9"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown manifest = %d, want 404", rec.Code)
	}

	// Compiled CSS: byte-identical to the theme the skin carries, immutable
	// when the version is pinned, revalidating when it is not.
	want := doGet(s, "/api/theme.css?theme=nord")
	rec = doGet(s, "/api/skin.css?skin=alice/honey@1.0.0")
	if rec.Code != http.StatusOK || rec.Body.String() != want.Body.String() {
		t.Fatalf("installed skin CSS (%d) differs from the nord preset", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("pinned cache-control = %q, want immutable", cc)
	}
	rec = doGet(s, "/api/skin.css?skin=alice/honey")
	if rec.Code != http.StatusOK || rec.Body.String() != want.Body.String() {
		t.Fatalf("unpinned installed skin CSS (%d) differs", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "must-revalidate") {
		t.Fatalf("unpinned cache-control = %q, want revalidating", cc)
	}
	if rec = doGet(s, "/api/skin.css?skin=alice/missing"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown installed skin = %d, want 404", rec.Code)
	}

	// Delete is owner-only, audited, and removes the skin.
	if rec := deleteSkin(t, s, "/api/skins/alice/honey/1.0.0", false); rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous delete = %d, want 403", rec.Code)
	}
	if rec := deleteSkin(t, s, "/api/skins/alice/honey/1.0.0", true); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doGet(s, "/api/skin.css?skin=alice/honey@1.0.0"); rec.Code != http.StatusNotFound {
		t.Fatalf("deleted skin still serves CSS: %d", rec.Code)
	}
	if rec := deleteSkin(t, s, "/api/skins/alice/honey/1.0.0", true); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete = %d, want 404", rec.Code)
	}

	// Both library actions are audited.
	audit := doOwnerGet(s, "/api/audit?limit=100")
	if body := audit.Body.String(); !strings.Contains(body, "skin_import") || !strings.Contains(body, "skin_delete") {
		t.Fatalf("audit log missing skin library actions: %s", body)
	}
}

func TestSkinLibraryImportValidation(t *testing.T) {
	s := libraryServer(t)

	// An invalid document is refused with coded, plain-language problems.
	bad := librarySkin("alice/honey", "not-semver", "nord")
	rec := postSkin(t, s, "/api/skins/import", bad, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid import = %d: %s", rec.Code, rec.Body.String())
	}
	var problems struct {
		Problems []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"problems"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problems); err != nil || len(problems.Problems) == 0 {
		t.Fatalf("decode problems: %v %s", err, rec.Body.String())
	}
	if problems.Problems[0].Code != skin.CodeVersion {
		t.Fatalf("problem code = %q, want %s", problems.Problems[0].Code, skin.CodeVersion)
	}

	// Reserved owners cannot be imported over.
	for _, id := range []string{"hive/honey", "local/honey", "me/honey"} {
		if rec := postSkin(t, s, "/api/skins/import", librarySkin(id, "1.0.0", "nord"), true); rec.Code != http.StatusBadRequest {
			t.Fatalf("reserved import %s = %d, want 400", id, rec.Code)
		}
	}

	// Same id and version with the same bytes is idempotent...
	sk := librarySkin("alice/honey", "1.0.0", "nord")
	if rec := postSkin(t, s, "/api/skins/import", sk, true); rec.Code != http.StatusCreated {
		t.Fatalf("first import = %d", rec.Code)
	}
	if rec := postSkin(t, s, "/api/skins/import", sk, true); rec.Code != http.StatusOK {
		t.Fatalf("idempotent import = %d, want 200", rec.Code)
	}
	// ...and with different bytes is a conflict (versions are immutable).
	other := librarySkin("alice/honey", "1.0.0", "cyberpunk")
	if rec := postSkin(t, s, "/api/skins/import", other, true); rec.Code != http.StatusConflict {
		t.Fatalf("conflicting import = %d, want 409", rec.Code)
	}
	// A new version is a new skin.
	if rec := postSkin(t, s, "/api/skins/import", librarySkin("alice/honey", "1.1.0", "cyberpunk"), true); rec.Code != http.StatusCreated {
		t.Fatalf("new version import = %d", rec.Code)
	}
	// An unpinned ref resolves to the highest version.
	rec = doGet(s, "/api/skin.css?skin=alice/honey")
	want := doGet(s, "/api/theme.css?theme=cyberpunk")
	if rec.Code != http.StatusOK || rec.Body.String() != want.Body.String() {
		t.Fatalf("unpinned ref (%d) did not resolve to the newest version", rec.Code)
	}
}

func TestSkinLibraryRoutesPublicForReadsOnly(t *testing.T) {
	s := libraryServer(t)
	get := func(path string) bool {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		return s.isPublicRequest(req)
	}
	mutate := func(method, path string) bool {
		req := httptest.NewRequest(method, path, nil)
		return s.isPublicRequest(req)
	}
	if !get("/api/skins") || !get("/api/skin.css") || !get("/api/skins/alice/honey/1.0.0") {
		t.Fatal("skin reads must stay public")
	}
	if mutate(http.MethodPost, "/api/skins/import") || mutate(http.MethodDelete, "/api/skins/alice/honey/1.0.0") {
		t.Fatal("skin library mutations must stay behind full authentication")
	}
	// The method gate is scoped to the skins subtree: an unmatched POST to
	// another public path is the router's business, not a behavior change.
	if !mutate(http.MethodPost, "/api/themes") {
		t.Fatal("method gate must not change unrelated public paths")
	}
}

func TestSkinCSSDefaultFallsBackWhenLibrarySkinRemoved(t *testing.T) {
	s := libraryServer(t)
	if rec := postSkin(t, s, "/api/skins/import", librarySkin("alice/honey", "1.0.0", "nord"), true); rec.Code != http.StatusCreated {
		t.Fatalf("import = %d", rec.Code)
	}
	s.deps.Config.Dashboard.Skin = "alice/honey@1.0.0"

	// The configured default drives the catalogue and the CSS.
	rec := doGet(s, "/api/skins")
	var list struct {
		Default string `json:"default"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Default != "alice/honey@1.0.0" {
		t.Fatalf("default = %q", list.Default)
	}
	want := doGet(s, "/api/theme.css?theme=nord")
	if rec = doGet(s, "/api/skin.css"); rec.Code != http.StatusOK || rec.Body.String() != want.Body.String() {
		t.Fatalf("default skin CSS (%d) is not the configured skin", rec.Code)
	}

	// A default that no longer resolves falls back to the safe built-in
	// instead of leaving the page unstyled.
	if err := s.skins().Delete("alice/honey@1.0.0"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	safe := doGet(s, "/api/theme.css?theme=hive")
	if rec = doGet(s, "/api/skin.css"); rec.Code != http.StatusOK || rec.Body.String() != safe.Body.String() {
		t.Fatalf("broken default (%d) did not fall back to the safe skin", rec.Code)
	}
}

// TestSkinLibraryBareRefResolvesNewestPrerelease pins the library to the
// same semver precedence as skin.CompareVersions: with only prereleases
// stored, a bare owner/slug reference resolves to the newest one, and a
// release outranks its own prerelease.
func TestSkinLibraryBareRefResolvesNewestPrerelease(t *testing.T) {
	lib := openSkinLibrary(t.TempDir())
	for _, v := range []string{"2.0.0-rc.1", "2.0.0-rc.2"} {
		if _, _, err := lib.Import(librarySkin("alice/honey", v, "nord"), "alice"); err != nil {
			t.Fatalf("import %s: %v", v, err)
		}
	}
	sk, ok, err := lib.Get("alice/honey")
	if err != nil || !ok {
		t.Fatalf("Get bare ref: ok=%v err=%v", ok, err)
	}
	if got := sk.Metadata.Version; got != "2.0.0-rc.2" {
		t.Fatalf("bare ref resolved %q, want 2.0.0-rc.2", got)
	}
	if _, _, err := lib.Import(librarySkin("alice/honey", "2.0.0", "nord"), "alice"); err != nil {
		t.Fatalf("import 2.0.0: %v", err)
	}
	sk, _, _ = lib.Get("alice/honey")
	if got := sk.Metadata.Version; got != "2.0.0" {
		t.Fatalf("bare ref resolved %q, want 2.0.0 over its prereleases", got)
	}
}
