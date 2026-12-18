package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// adminMCPSkinsProvider is the dashboard admin MCP provider as a verified
// owner, the role the skins write operations need.
func adminMCPSkinsProvider(s *Server) dashboardAdminMCPProvider {
	return dashboardAdminMCPProvider{server: s, user: "skin-owner", role: config.RoleOwner, ownerVerified: true}
}

func adminMCPSkinsHandler(s *Server) *adminmcp.Handler {
	return adminmcp.NewHandler(adminMCPSkinsProvider(s),
		adminmcp.WithWritesEnabled(true),
		adminmcp.WithActor("skin-owner"),
		adminmcp.WithPendingStore(adminmcp.NewMemoryPendingStore()),
	)
}

// skinsDocumentArgs is one valid skin document as MCP arguments carry it.
func skinsDocumentArgs(id, version, baseTheme string) map[string]any {
	sk := librarySkin(id, version, baseTheme)
	raw, err := json.Marshal(sk)
	if err != nil {
		panic(err)
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		panic(err)
	}
	return document
}

func TestDashboardAdminMCPSkinsListServesCatalogue(t *testing.T) {
	s := libraryServer(t)
	if rec := postSkin(t, s, "/api/skins/import", librarySkin("alice/honey", "1.0.0", "nord"), true); rec.Code != http.StatusCreated {
		t.Fatalf("import = %d: %s", rec.Code, rec.Body.String())
	}

	// Read the whole catalogue page by page: the built-in roster grows with
	// the hive's releases, so the default row cap cannot be assumed to hold
	// every skin.
	p := adminMCPSkinsProvider(s)
	var rows []any
	offset := 0.0
	for {
		data, err := p.Read(context.Background(), adminmcp.ToolSkinsList, map[string]any{"surface": "spoke", "limit": float64(adminmcp.MaxResultLimit), "offset": offset})
		if err != nil {
			t.Fatal(err)
		}
		m, ok := data.(map[string]any)
		if !ok {
			t.Fatalf("result = %#v", data)
		}
		page, _ := m["skins"].([]any)
		rows = append(rows, page...)
		if _, has := m["default"]; !has {
			t.Fatalf("catalogue carries no default: %#v", m)
		}
		next, has := m["next_offset"]
		if !has {
			break
		}
		switch v := next.(type) {
		case float64:
			offset = v
		case int:
			offset = float64(v)
		default:
			t.Fatalf("next_offset = %#v", next)
		}
	}
	if len(rows) == 0 {
		t.Fatal("catalogue is empty")
	}
	builtin, installed := false, false
	for _, row := range rows {
		entry, _ := row.(map[string]any)
		if entry["id"] == "hive/nord" && entry["source"] == "built-in" {
			builtin = true
		}
		if entry["id"] == "alice/honey" && entry["source"] == "installed" {
			installed = true
		}
	}
	if !builtin || !installed {
		t.Fatalf("catalogue misses built-in or installed skins: %v %v of %d rows", builtin, installed, len(rows))
	}

	// The surface filter reaches the endpoint.
	data, err := p.Read(context.Background(), adminmcp.ToolSkinsList, map[string]any{"surface": "hub"})
	if err != nil {
		t.Fatal(err)
	}
	m := data.(map[string]any)
	hubRows, _ := m["skins"].([]any)
	for _, row := range hubRows {
		entry, _ := row.(map[string]any)
		if entry["id"] == "alice/honey" {
			t.Fatalf("spoke-only skin listed on the hub surface: %#v", entry)
		}
	}
}

func TestDashboardAdminMCPSkinsGetReturnsDocument(t *testing.T) {
	s := libraryServer(t)
	if rec := postSkin(t, s, "/api/skins/import", librarySkin("alice/honey", "1.0.0", "nord"), true); rec.Code != http.StatusCreated {
		t.Fatalf("import = %d: %s", rec.Code, rec.Body.String())
	}
	p := adminMCPSkinsProvider(s)

	// An installed skin: the full document plus its digest.
	data, err := p.Read(context.Background(), adminmcp.ToolSkinsGet, map[string]any{"skin": "alice/honey@1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	m := data.(map[string]any)
	if m["source"] != "installed" || m["id"] != "alice/honey" || m["version"] != "1.0.0" {
		t.Fatalf("answer = %#v", m)
	}
	var sk skin.Skin
	if err := json.Unmarshal(m["document"].(json.RawMessage), &sk); err != nil {
		t.Fatalf("document is not JSON: %v", err)
	}
	digest, err := skin.Digest(&sk)
	if err != nil {
		t.Fatal(err)
	}
	if digest != m["digest"] {
		t.Fatalf("document hashes to %s, answer says %s", digest, m["digest"])
	}

	// A built-in skin, by ref and by bare theme id.
	for _, ref := range []string{"hive/nord", "nord"} {
		data, err = p.Read(context.Background(), adminmcp.ToolSkinsGet, map[string]any{"skin": ref})
		if err != nil {
			t.Fatalf("built-in %s: %v", ref, err)
		}
		if m = data.(map[string]any); m["source"] != "built-in" || m["id"] != "hive/nord" {
			t.Fatalf("built-in %s answer = %#v", ref, m)
		}
	}

	// An unpinned installed ref resolves to the highest stored version.
	if rec := postSkin(t, s, "/api/skins/import", librarySkin("alice/honey", "1.1.0", "nord"), true); rec.Code != http.StatusCreated {
		t.Fatalf("import 1.1.0 = %d: %s", rec.Code, rec.Body.String())
	}
	data, err = p.Read(context.Background(), adminmcp.ToolSkinsGet, map[string]any{"skin": "alice/honey"})
	if err != nil {
		t.Fatal(err)
	}
	if m = data.(map[string]any); m["version"] != "1.1.0" {
		t.Fatalf("unpinned ref resolved to %#v", m)
	}

	// Unknown skins and a missing ref are refused.
	if _, err := p.Read(context.Background(), adminmcp.ToolSkinsGet, map[string]any{"skin": "alice/missing@1.0.0"}); err == nil || !strings.Contains(err.Error(), "unknown skin") {
		t.Fatalf("unknown skin err = %v", err)
	}
	if _, err := p.Read(context.Background(), adminmcp.ToolSkinsGet, map[string]any{}); err == nil || !strings.Contains(err.Error(), "skin is required") {
		t.Fatalf("missing ref err = %v", err)
	}
}

func TestDashboardAdminMCPSkinsValidateAnswersProblems(t *testing.T) {
	s := libraryServer(t)
	p := adminMCPSkinsProvider(s)

	data, err := p.Read(context.Background(), adminmcp.ToolSkinsValidate, map[string]any{"document": skinsDocumentArgs("alice/honey", "1.0.0", "nord")})
	if err != nil {
		t.Fatal(err)
	}
	if m := data.(map[string]any); m["valid"] != true || m["id"] != "alice/honey" {
		t.Fatalf("valid answer = %#v", m)
	}

	data, err = p.Read(context.Background(), adminmcp.ToolSkinsValidate, map[string]any{"document": skinsDocumentArgs("alice/honey", "nope", "nord")})
	if err != nil {
		t.Fatal(err)
	}
	m := data.(map[string]any)
	if m["valid"] != false {
		t.Fatalf("invalid answer = %#v", m)
	}
	if problems, _ := m["problems"].([]map[string]string); len(problems) == 0 {
		t.Fatalf("no problems: %#v", m)
	}
}

// The skins write operations run the two-step confirmed-write contract
// against the real endpoints: import stores the document, select makes it
// the default, delete removes it.
func TestDashboardAdminMCPSkinsWritesRunTwoStepContract(t *testing.T) {
	s := libraryServer(t)
	h := adminMCPSkinsHandler(s)
	ctx := context.Background()

	// Import: preview changes nothing, confirm stores the document.
	preview, err := h.PreviewWrite(ctx, map[string]any{
		"operation": adminmcp.WriteOpSkinsImport,
		"args":      map[string]any{"document": skinsDocumentArgs("alice/honey", "1.0.0", "nord")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(skinLibraryDir(), "alice", "honey", "1.0.0"+skinFileSuffix)); !os.IsNotExist(err) {
		t.Fatalf("preview stored the skin: %v", err)
	}
	id := preview.(map[string]any)["confirmation_id"].(string)
	if _, err := h.ConfirmWrite(ctx, map[string]any{"confirmation_id": id}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(skinLibraryDir(), "alice", "honey", "1.0.0"+skinFileSuffix)); err != nil {
		t.Fatalf("confirm did not store the skin: %v", err)
	}

	// Select: the hive-wide default becomes the imported skin.
	preview, err = h.PreviewWrite(ctx, map[string]any{
		"operation": adminmcp.WriteOpSkinsSelect,
		"args":      map[string]any{"skin": "alice/honey@1.0.0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	id = preview.(map[string]any)["confirmation_id"].(string)
	if _, err := h.ConfirmWrite(ctx, map[string]any{"confirmation_id": id}); err != nil {
		t.Fatal(err)
	}
	if got := config.DashboardSkinRef(s.deps.Config.Dashboard); got != "alice/honey@1.0.0" {
		t.Fatalf("default skin = %q", got)
	}

	// Delete: the preview names the safe fallback (the skin is the default),
	// confirm removes the version and the config falls back at resolve time.
	preview, err = h.PreviewWrite(ctx, map[string]any{
		"operation": adminmcp.WriteOpSkinsDelete,
		"args":      map[string]any{"skin": "alice/honey@1.0.0"},
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, effect := range preview.(map[string]any)["preview"].(adminmcp.WritePreview).Effects {
		if strings.Contains(effect, skin.DefaultID) {
			found = true
		}
	}
	if !found {
		t.Fatalf("delete preview does not name the safe fallback: %#v", preview)
	}
	id = preview.(map[string]any)["confirmation_id"].(string)
	if _, err := h.ConfirmWrite(ctx, map[string]any{"confirmation_id": id}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(skinLibraryDir(), "alice", "honey", "1.0.0"+skinFileSuffix)); !os.IsNotExist(err) {
		t.Fatalf("skin still stored after delete: %v", err)
	}
}
