package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GET /api/widget/export (RFC #22969 S-51): the ready widget file with the
// hive origin, a widget token and the skin choice baked in.

func widgetExportGet(s *Server, query string, owner bool) (*httptest.ResponseRecorder, map[string]any) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/widget/export"+query, nil)
	if owner {
		markOwnerRequest(req)
	}
	s.handleWidgetExport(rec, req)
	var body map[string]any
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			return rec, nil
		}
	}
	return rec, body
}

func TestWidgetExportRequiresOwner(t *testing.T) {
	s := serverWithWidgetToken(t)
	for _, role := range []string{"", "read", "readwrite"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/widget/export", nil)
		if role != "" {
			req.Header.Set("X-Hive-Role", role)
		}
		s.handleWidgetExport(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("role %q export = %d, want 403", role, rec.Code)
		}
	}
}

func TestWidgetExportBakesTokenSkinAndPanels(t *testing.T) {
	s := serverWithWidgetToken(t)
	rec, body := widgetExportGet(s, "?skin=hive/nord&panels=agents,governor", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner export = %d: %s", rec.Code, rec.Body.String())
	}
	token, _ := body["token"].(string)
	if !strings.HasPrefix(token, widgetTokenPrefix) {
		t.Fatalf("export token = %q", token)
	}
	if !validWidgetToken(token) {
		t.Fatal("export token does not validate")
	}
	if body["skin"] != "hive/nord" {
		t.Fatalf("skin = %v", body["skin"])
	}
	files, _ := body["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("files = %v, want one combined widget", body["files"])
	}
	file := files[0].(map[string]any)
	if file["name"] != "hive-status.widget/hive-status.widget.jsx" {
		t.Fatalf("file name = %v", file["name"])
	}
	contents, _ := file["contents"].(string)
	for _, want := range []string{
		`const SKIN_MODE = "hive/nord";`,
		`const PANELS = ["agents","governor"];`,
		token,
	} {
		if !strings.Contains(contents, want) {
			t.Errorf("exported widget missing %q", want)
		}
	}
	if !strings.Contains(contents, "hiveWidgetPalette") {
		t.Error("exported widget lost the palette resolver")
	}
}

func TestWidgetExportPerPanel(t *testing.T) {
	s := serverWithWidgetToken(t)
	rec, body := widgetExportGet(s, "?per_panel=1", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner per-panel export = %d: %s", rec.Code, rec.Body.String())
	}
	files, _ := body["files"].([]any)
	if len(files) != len(widgetPanels) {
		t.Fatalf("files = %d, want one per panel (%d)", len(files), len(widgetPanels))
	}
	seen := map[string]bool{}
	for _, f := range files {
		file := f.(map[string]any)
		name, _ := file["name"].(string)
		contents, _ := file["contents"].(string)
		if !strings.Contains(contents, "hive-status.widget.jsx") && !strings.HasSuffix(name, ".widget.jsx") {
			t.Errorf("unexpected file %q", name)
		}
		seen[name] = true
		// Every per-panel widget renders exactly one panel.
		panel := strings.TrimSuffix(strings.TrimPrefix(strings.Split(name, "/")[0], "hive-"), ".widget")
		if !strings.Contains(contents, `const PANELS = ["`+panel+`"];`) {
			t.Errorf("per-panel widget %s does not pin its panel", name)
		}
	}
	if len(seen) != len(widgetPanels) {
		t.Fatalf("per-panel export produced duplicate names: %v", seen)
	}
}

func TestWidgetExportRotatesTheToken(t *testing.T) {
	s := serverWithWidgetToken(t)
	first := mintWidgetTokenAsOwner(t, s)["token"].(string)
	rec, body := widgetExportGet(s, "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner export = %d: %s", rec.Code, rec.Body.String())
	}
	if body["rotated"] != true {
		t.Fatalf("rotated = %v, want true when a token already existed", body["rotated"])
	}
	second, _ := body["token"].(string)
	if second == first {
		t.Fatal("export reused the existing token plaintext, which is never stored")
	}
	if validWidgetToken(first) {
		t.Error("the previous token still validates after an export rotated it")
	}
	if !validWidgetToken(second) {
		t.Error("the exported token does not validate")
	}
}

func TestWidgetExportRejectsUnknownPanels(t *testing.T) {
	s := serverWithWidgetToken(t)
	rec, _ := widgetExportGet(s, "?panels=bogus", true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown panel = %d, want 400", rec.Code)
	}
}

// The export dialog sends a POST (#28844): minting rotates the hive's single
// widget token, so the request is a write, not a read. The route must accept
// it through the mux, not just via the handler.
func TestWidgetExportPostRoute(t *testing.T) {
	s := serverWithWidgetToken(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/widget/export", nil)
	markOwnerRequest(req)
	s.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner POST export = %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode POST export: %v", err)
	}
	token, _ := body["token"].(string)
	if !validWidgetToken(token) {
		t.Fatalf("POST export token = %q, want a freshly minted valid token", token)
	}
	files, _ := body["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("POST export files = %v, want the combined widget", body["files"])
	}
}
