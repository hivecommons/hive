package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
	"github.com/hivecommons/hive/pkg/dashboard/theme"
)

// apiSkinDocument is a small valid skin with a different phone and desktop
// layout, so selection and per-device resolution can be observed end to end.
func apiSkinDocument(id string) skin.Skin {
	return skin.Skin{
		APIVersion: skin.APIVersion,
		Kind:       skin.KindSkin,
		Metadata: skin.Metadata{
			ID:       id,
			Name:     "API skin",
			Version:  "1.0.0",
			License:  "CC-BY-4.0",
			Surfaces: []string{"spoke"},
		},
		Spec: skin.Spec{
			Theme: skin.ThemeSpec{
				Base: "hive",
				Theme: theme.Theme{Dark: true, Tokens: map[string]string{
					"--brand":     "#f4c75f",
					"--surface-0": "#0b0a07",
				}},
			},
			Feel: &skin.Feel{Density: "compact", Corners: "sharp", TypeScale: 1.1},
			Layouts: skin.Layouts{
				"spoke": {
					"base":    {Order: []string{"overview-section", "activity-monitor-section", "agents-section"}},
					"phone":   {Order: []string{"overview-section", "activity-monitor-section"}, Only: true},
					"desktop": {Order: []string{"overview-section", "activity-monitor-section", "agents-section"}},
				},
			},
			Charts: &skin.Charts{Defaults: map[string]string{"series": "bars"}, Palette: []string{"--chart-1"}},
		},
	}
}

func skinRequest(s *Server, method, path, user string, body any) *httptest.ResponseRecorder {
	var b bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&b).Encode(body)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, &b)
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Hive-User", user)
	}
	s.mux.ServeHTTP(rec, req)
	return rec
}

func decodeSkinsResponse(t *testing.T, rec *httptest.ResponseRecorder) skinsResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var got skinsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v\n%s", err, rec.Body.String())
	}
	return got
}

// With no saved documents the API reports the built-in look: no CSS, no
// selection, and no failure (#23000).
func TestSkinsAPI_DefaultWithoutDocuments(t *testing.T) {
	s := govServer(t)
	got := decodeSkinsResponse(t, doGet(s, "/api/skins?device=phone"))
	if got.APIVersion != skin.APIVersion || got.Surface != "spoke" || got.Device != "phone" {
		t.Fatalf("unexpected envelope: %+v", got)
	}
	if got.Selection.ID != "" || got.Selection.Source != "default" || got.Effective.ID != "" {
		t.Fatalf("default look reported as a skin: %+v", got)
	}
	for _, sk := range got.Skins {
		if sk.Selected {
			t.Fatalf("default look marked %q selected", sk.ID)
		}
	}
	if len(got.Skins) == 0 {
		t.Fatal("the merged catalogue must still list the built-in skins")
	}
}

// Saving, validating and one-click selecting a skin persists per person and
// per device, and the effective payload carries the phone layout (#23000).
func TestSkinsAPI_SaveSelectAndPerDevicePersistence(t *testing.T) {
	s := govServer(t)
	doc := apiSkinDocument("alice/api-skin")
	rec := skinRequest(s, http.MethodPost, "/api/skins", "alice", map[string]any{
		"document": doc,
		"select":   true,
		"device":   "phone",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	var saved map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &saved)
	if saved["ok"] != true {
		t.Fatalf("save response = %s", rec.Body.String())
	}

	got := decodeSkinsResponse(t, skinRequest(s, http.MethodGet, "/api/skins?device=phone", "alice", nil))
	if got.Selection.ID != doc.Metadata.ID || got.Selection.Source != "person" {
		t.Fatalf("selection = %+v, want the saved skin chosen by alice", got.Selection)
	}
	if got.Effective.CSS == "" || got.Effective.Digest == "" {
		t.Fatalf("effective payload has no CSS/digest: %+v", got.Effective)
	}
	phone := got.Effective.Layouts["phone"]
	if !phone.Only || len(phone.Order) != 2 {
		t.Fatalf("phone layout = %+v, want the phone-only order", phone)
	}
	desktop := got.Effective.Layouts["desktop"]
	if desktop.Only || len(desktop.Order) != 3 {
		t.Fatalf("desktop layout = %+v, want the shared base order", desktop)
	}
	for _, want := range []string{"--brand:", "--sp-6: 12.8px"} {
		if !strings.Contains(got.Effective.CSS, want) {
			t.Errorf("effective CSS missing %q", want)
		}
	}

	// A per-device choice applies to someone with no personal selection.
	if rec := skinRequest(s, http.MethodPut, "/api/skins/selection", "", map[string]any{
		"skin_id": doc.Metadata.ID,
		"scope":   "device",
		"device":  "tablet",
	}); rec.Code != http.StatusOK {
		t.Fatalf("device selection = %d: %s", rec.Code, rec.Body.String())
	}
	bob := decodeSkinsResponse(t, skinRequest(s, http.MethodGet, "/api/skins?device=tablet", "bob", nil))
	if bob.Selection.Source != "device" || bob.Selection.ID != doc.Metadata.ID {
		t.Fatalf("bob/tablet = %+v, want the device choice", bob.Selection)
	}

	// The write reached hive.yaml, not only memory.
	raw, err := os.ReadFile(s.deps.Config.SourcePath)
	if err != nil {
		t.Fatalf("reading saved config: %v", err)
	}
	for _, want := range []string{"skins:", "by_user:", "by_device:", doc.Metadata.ID} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("saved config missing %q:\n%s", want, raw)
		}
	}
}

// A digest that does not match the document is refused with the package's
// coded problem, and nothing is saved (#23000, #23001).
func TestSkinsAPI_RefusesMismatchedDigest(t *testing.T) {
	s := govServer(t)
	doc := apiSkinDocument("alice/digest-skin")
	doc.Digest = "sha256:" + strings.Repeat("0", 64)
	rec := skinRequest(s, http.MethodPost, "/api/skins/preview", "alice", map[string]any{"document": doc})
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	var preview struct {
		OK       bool           `json:"ok"`
		Problems []skin.Problem `json:"problems"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &preview)
	if preview.OK {
		t.Fatal("preview accepted a mismatched digest")
	}
	if !hasSkinCode(preview.Problems, skin.CodeDigest) {
		t.Fatalf("problems = %+v, want %s", preview.Problems, skin.CodeDigest)
	}
	if rec := skinRequest(s, http.MethodPost, "/api/skins", "alice", map[string]any{"document": doc}); rec.Code == http.StatusOK {
		t.Fatalf("save accepted a mismatched digest: %s", rec.Body.String())
	}
	if _, ok := s.deps.Config.Dashboard.Skins.Document(doc.Metadata.ID); ok {
		t.Fatal("a refused skin was saved")
	}
}

// Validation problems carry stable codes, one plain sentence and a fix
// (#23001, #23002).
func TestSkinsAPI_CodedValidationProblems(t *testing.T) {
	s := govServer(t)
	doc := apiSkinDocument("clubanderson/broken-skin")
	doc.APIVersion = "skins.hivecommons.dev/v0"
	doc.Spec.Theme.Tokens["--not-a-token"] = "red"
	rec := skinRequest(s, http.MethodPost, "/api/skins/preview", "alice", doc)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d: %s", rec.Code, rec.Body.String())
	}
	var preview struct {
		OK       bool           `json:"ok"`
		Problems []skin.Problem `json:"problems"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &preview)
	if preview.OK || len(preview.Problems) < 2 {
		t.Fatalf("preview = %+v, want at least two problems", preview)
	}
	for _, p := range preview.Problems {
		if !strings.HasPrefix(p.Code, "SKIN-") || p.Message == "" || p.Fix == "" {
			t.Fatalf("problem %+v is not a coded plain-language message with a fix", p)
		}
	}
	if !hasSkinCode(preview.Problems, skin.CodeAPIVersion) || !hasSkinCode(preview.Problems, skin.CodeThemeToken) {
		t.Fatalf("problems = %+v, want SKIN-API-001 and SKIN-THEME-001", preview.Problems)
	}
}

// An invalid stored document falls back to the default look with a reason
// instead of breaking the dashboard (#23000).
func TestSkinsAPI_FallsBackOnInvalidStoredDocument(t *testing.T) {
	s := govServer(t)
	doc := apiSkinDocument("clubanderson/stale-skin")
	s.deps.Config.Dashboard.Skins.Documents = []skin.Skin{doc}
	s.deps.Config.Dashboard.Skins.Selection = doc.Metadata.ID
	// Corrupt the stored document after load, as a hand edit could.
	s.deps.Config.Dashboard.Skins.Documents[0].Spec.Theme.Tokens["--brand"] = "<script>"
	got := decodeSkinsResponse(t, doGet(s, "/api/skins?device=desktop"))
	if !got.Effective.Fallback || got.Effective.Source != "default" {
		t.Fatalf("effective = %+v, want a fallback to default", got.Effective)
	}
	if got.Effective.Reason == "" || len(got.Effective.Problems) == 0 {
		t.Fatalf("fallback has no plain reason/problems: %+v", got.Effective)
	}
	if got.Effective.CSS != "" {
		t.Fatal("fallback emitted CSS from an invalid document")
	}
}

// A built-in skin is selectable in one click, and its effective payload is a
// real stylesheet even though it has no saved document (#23000).
func TestSkinsAPI_SelectsBuiltInSkin(t *testing.T) {
	s := govServer(t)
	rec := skinRequest(s, http.MethodPut, "/api/skins/selection", "alice", map[string]any{"skin_id": "hive/nord"})
	if rec.Code != http.StatusOK {
		t.Fatalf("select built-in = %d: %s", rec.Code, rec.Body.String())
	}
	got := decodeSkinsResponse(t, skinRequest(s, http.MethodGet, "/api/skins?device=desktop", "alice", nil))
	if got.Selection.ID != "hive/nord" || got.Selection.Source != "person" {
		t.Fatalf("selection = %+v, want the built-in chosen by alice", got.Selection)
	}
	if got.Effective.ID != "hive/nord" || got.Effective.CSS == "" {
		t.Fatalf("effective = %+v, want built-in CSS", got.Effective)
	}
	// A built-in document can be read (to duplicate it) but its id space is
	// reserved for saves.
	if rec := skinRequest(s, http.MethodGet, "/api/skins/document?id=hive%2Fnord", "alice", nil); rec.Code != http.StatusOK {
		t.Fatalf("read built-in = %d: %s", rec.Code, rec.Body.String())
	}
	doc := apiSkinDocument("hive/nord")
	if rec := skinRequest(s, http.MethodPost, "/api/skins", "alice", map[string]any{"document": doc}); rec.Code != http.StatusBadRequest {
		t.Fatalf("saving into hive/ = %d, want 400", rec.Code)
	}
}

func TestSkinsAPI_SchemaAndAuthoringContract(t *testing.T) {
	s := govServer(t)
	rec := doGet(s, "/api/skins/schema")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "schema+json") {
		t.Fatalf("schema = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var schemaDoc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &schemaDoc); err != nil {
		t.Fatalf("schema is not JSON: %v", err)
	}
	if schemaDoc["title"] != "Hive skin" {
		t.Fatalf("schema title = %v", schemaDoc["title"])
	}
	rec = doGet(s, "/api/skins/authoring")
	if rec.Code != http.StatusOK {
		t.Fatalf("authoring = %d: %s", rec.Code, rec.Body.String())
	}
	var authoring struct {
		Prompt string `json:"prompt"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &authoring)
	if authoring.Prompt == "" || len(authoring.Prompt) > maxAuthoringPromptBytes {
		t.Fatalf("prompt is empty or over the bound: %d bytes", len(authoring.Prompt))
	}
	if !strings.Contains(authoring.Prompt, skin.APIVersion) || !strings.Contains(authoring.Prompt, "Return only the JSON object") {
		t.Fatalf("prompt does not state the contract:\n%s", authoring.Prompt)
	}
}

func TestSkinsAPI_SelectionRefusesUnknownSkin(t *testing.T) {
	s := govServer(t)
	rec := skinRequest(s, http.MethodPut, "/api/skins/selection", "alice", map[string]any{"skin_id": "alice/not-saved"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("selection = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["code"] != skinCodeSelection {
		t.Fatalf("code = %v, want %s", body["code"], skinCodeSelection)
	}
	if len(s.deps.Config.Dashboard.Skins.ByUser) != 0 {
		t.Fatal("a refused selection was stored")
	}
}

// A saved document can be read back for editing, and only an owner may
// delete it; deletion clears the selections that named it.
func TestSkinsAPI_GetAndDeleteDocument(t *testing.T) {
	s := govServer(t)
	doc := apiSkinDocument("alice/editable-skin")
	if rec := skinRequest(s, http.MethodPost, "/api/skins", "alice", map[string]any{"document": doc, "select": true}); rec.Code != http.StatusOK {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	rec := skinRequest(s, http.MethodGet, "/api/skins/document?id=alice%2Feditable-skin", "alice", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get = %d: %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Document *skin.Skin `json:"document"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.Document == nil || got.Document.Metadata.ID != doc.Metadata.ID {
		t.Fatalf("document = %+v, want the saved skin", got.Document)
	}
	// No owner marker: the delete route refuses.
	if rec := skinRequest(s, http.MethodDelete, "/api/skins/document?id=alice%2Feditable-skin", "alice", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner delete = %d, want 403", rec.Code)
	}
	del := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/skins/document?id=alice%2Feditable-skin", nil)
	markOwnerRequest(req)
	s.mux.ServeHTTP(del, req)
	if del.Code != http.StatusOK {
		t.Fatalf("owner delete = %d: %s", del.Code, del.Body.String())
	}
	if _, ok := s.deps.Config.Dashboard.Skins.Document(doc.Metadata.ID); ok {
		t.Fatal("deleted skin is still saved")
	}
	if len(s.deps.Config.Dashboard.Skins.ByUser) != 0 {
		t.Fatalf("delete left selections behind: %+v", s.deps.Config.Dashboard.Skins.ByUser)
	}
}

// viewer_choice:false pins everyone to the hive default and refuses personal
// choices with a coded error.
func TestSkinsAPI_ViewerChoiceOffRefusesPersonalChoice(t *testing.T) {
	s := govServer(t)
	off := false
	s.deps.Config.Dashboard.Skins.ViewerChoice = &off
	rec := skinRequest(s, http.MethodPut, "/api/skins/selection", "alice", map[string]any{"skin_id": ""})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("selection = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["code"] != skinCodeViewerOff {
		t.Fatalf("code = %v, want %s", body["code"], skinCodeViewerOff)
	}
}

// Every refusal path answers with a status and a code instead of a silent
// success, and a hive with no writable config source refuses rather than
// pretending the change will survive a restart.
func TestSkinsAPI_RefusalPaths(t *testing.T) {
	s := govServer(t)
	// Invalid JSON.
	rec := doPostRaw(s, "/api/skins/preview", "{not json")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid preview JSON = %d: %s", rec.Code, rec.Body.String())
	}
	// Save with no document.
	rec = skinRequest(s, http.MethodPost, "/api/skins", "alice", map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("save without document = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["code"] != skinCodeNoDocument {
		t.Fatalf("code = %v, want %s", body["code"], skinCodeNoDocument)
	}
	// A body larger than the bounded request is refused before decoding.
	huge := doPostRaw(s, "/api/skins/preview", strings.Repeat("x", maxSkinRequestBytes+1))
	if huge.Code != http.StatusBadRequest {
		t.Fatalf("oversized preview = %d, want 400", huge.Code)
	}
	// Missing document reads and deletes are 404s.
	if rec := skinRequest(s, http.MethodGet, "/api/skins/document?id=me%2Fnope", "alice", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("missing get = %d, want 404", rec.Code)
	}
	del := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/skins/document?id=me%2Fnope", nil)
	markOwnerRequest(req)
	s.mux.ServeHTTP(del, req)
	if del.Code != http.StatusNotFound {
		t.Fatalf("missing delete = %d, want 404", del.Code)
	}
	// An unknown device key and an unknown scope are coded 400s.
	// An unknown device is normalized to desktop rather than refused; an
	// unknown scope is refused, and the hive default needs the owner.
	if rec := skinRequest(s, http.MethodPut, "/api/skins/selection", "alice", map[string]any{"skin_id": "", "scope": "device", "device": "watch"}); rec.Code != http.StatusOK {
		t.Fatalf("normalized device selection = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := skinRequest(s, http.MethodPut, "/api/skins/selection", "alice", map[string]any{"skin_id": "", "scope": "team"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown scope = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := skinRequest(s, http.MethodPut, "/api/skins/selection", "alice", map[string]any{"skin_id": "", "scope": "hive"}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-owner hive default = %d, want 403", rec.Code)
	}
	// Saving with select:true must not bypass the selection guards: the hive
	// default needs the owner, and viewer_choice:off refuses a personal pick.
	hivePick := skinRequest(s, http.MethodPost, "/api/skins", "alice", map[string]any{
		"document": apiSkinDocument("alice/hive-pick"),
		"select":   true,
		"scope":    "hive",
	})
	if hivePick.Code != http.StatusForbidden {
		t.Fatalf("non-owner hive selection on save = %d, want 403", hivePick.Code)
	}
	if _, ok := s.deps.Config.Dashboard.Skins.Document("alice/hive-pick"); ok {
		t.Fatal("a refused save stored its document")
	}
	impersonate := skinRequest(s, http.MethodPost, "/api/skins", "alice", map[string]any{
		"document": apiSkinDocument("clubanderson/someone-else"),
	})
	if impersonate.Code != http.StatusForbidden {
		t.Fatalf("saving under another login = %d, want 403", impersonate.Code)
	}
	if _, ok := s.deps.Config.Dashboard.Skins.Document("clubanderson/someone-else"); ok {
		t.Fatal("an impersonated document was stored")
	}
	off := false
	pinned := govServer(t)
	pinned.deps.Config.Dashboard.Skins.ViewerChoice = &off
	pick := skinRequest(pinned, http.MethodPost, "/api/skins", "alice", map[string]any{
		"document": apiSkinDocument("alice/pinned-pick"),
		"select":   true,
	})
	if pick.Code != http.StatusForbidden {
		t.Fatalf("personal selection with viewer_choice off = %d, want 403", pick.Code)
	}
	if _, ok := pinned.deps.Config.Dashboard.Skins.Document("alice/pinned-pick"); ok {
		t.Fatal("a refused save stored its document while viewer_choice was off")
	}
	// No writable config source: saving is a 409 and the document is rolled
	// back out of memory.
	noSource := govServer(t)
	noSource.deps.Config.SourcePath = ""
	rec = skinRequest(noSource, http.MethodPost, "/api/skins", "alice", map[string]any{"document": apiSkinDocument("alice/no-source")})
	if rec.Code != http.StatusConflict {
		t.Fatalf("save without a config source = %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := noSource.deps.Config.Dashboard.Skins.Document("alice/no-source"); ok {
		t.Fatal("a refused save stayed in memory")
	}
}

func hasSkinCode(problems []skin.Problem, code string) bool {
	for _, p := range problems {
		if p.Code == code {
			return true
		}
	}
	return false
}
