package adminmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// skinsDocMap builds a minimal valid skin document as the MCP arguments
// carry it (decoded JSON).
func skinsDocMap(id, version string) map[string]any {
	return map[string]any{
		"apiVersion": skin.APIVersion,
		"kind":       skin.KindSkin,
		"metadata": map[string]any{
			"id":       id,
			"name":     "Test Skin",
			"version":  version,
			"author":   "alice",
			"license":  "CC-BY-4.0",
			"surfaces": []any{"spoke"},
		},
		"spec": map[string]any{"theme": map[string]any{}},
	}
}

// skinsDigestOf hashes a document map the way the library does.
func skinsDigestOf(t *testing.T, document map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	var sk skin.Skin
	if err := json.Unmarshal(raw, &sk); err != nil {
		t.Fatal(err)
	}
	digest, err := skin.Digest(&sk)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// skinsCatalogueProvider answers skins_list with a fixed catalogue.
type skinsCatalogueProvider struct {
	rows    []any
	current string
}

func (p skinsCatalogueProvider) Read(_ context.Context, tool string, args map[string]any) (any, error) {
	if tool != ToolSkinsList {
		return nil, fmt.Errorf("unsupported tool %s", tool)
	}
	out := map[string]any{"skins": p.rows, "default": p.current, "total": len(p.rows)}
	if data, err := SkinsListReadResult(out, args); err == nil {
		return data, nil
	}
	return out, nil
}

func TestSkinsWriteOpsRegistered(t *testing.T) {
	registry := DefaultWriteRegistry()
	for _, name := range []string{WriteOpSkinsImport, WriteOpSkinsDelete, WriteOpSkinsSelect} {
		if _, ok := registry.Get(name); !ok {
			t.Fatalf("%s is not registered", name)
		}
	}
}

// The three read tools are listed read-only with their schemas, and the
// write operations appear in the exclusion catalogue's operation list.
func TestSkinsToolsAreListedReadOnly(t *testing.T) {
	want := map[string]string{
		ToolSkinsList:     "surface",
		ToolSkinsGet:      "skin",
		ToolSkinsValidate: "document",
	}
	for _, tool := range Tools() {
		name, _ := tool["name"].(string)
		arg, ok := want[name]
		if !ok {
			continue
		}
		delete(want, name)
		if !AllowedTool(name) {
			t.Errorf("%s is listed but not allowed", name)
		}
		annotations, _ := tool["annotations"].(map[string]any)
		if annotations["readOnlyHint"] != true {
			t.Errorf("%s annotations = %#v, want read-only", name, annotations)
		}
		schema, _ := tool["inputSchema"].(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		if _, ok := props[arg]; !ok {
			t.Errorf("%s schema has no %q: %#v", name, arg, props)
		}
	}
	if len(want) > 0 {
		t.Fatalf("skins tools missing from tools/list: %v", want)
	}
	ops := WriteOperationDescriptions(nil)
	found := map[string]bool{}
	for _, op := range ops {
		found[op["name"].(string)] = true
	}
	for _, name := range []string{WriteOpSkinsImport, WriteOpSkinsDelete, WriteOpSkinsSelect} {
		if !found[name] {
			t.Errorf("%s missing from the write operation list", name)
		}
	}
}

func TestSkinsListReadPathAndResult(t *testing.T) {
	path, err := SkinsListReadPath(nil)
	if err != nil || path != "/api/skins" {
		t.Fatalf("path = %q, %v", path, err)
	}
	path, err = SkinsListReadPath(map[string]any{"surface": "spoke"})
	if err != nil || path != "/api/skins?surface=spoke" {
		t.Fatalf("path = %q, %v", path, err)
	}

	rows := make([]any, 30)
	for i := range rows {
		rows[i] = map[string]any{"id": "hive/x", "version": "1.0.0"}
	}
	data, err := SkinsListReadResult(map[string]any{"skins": rows, "default": "hive/x", "viewer_choice": true}, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	m, ok := data.(map[string]any)
	if !ok {
		t.Fatalf("result = %#v", data)
	}
	if kept, _ := m["skins"].([]any); len(kept) != DefaultResultLimit {
		t.Fatalf("skins = %d rows, want the default limit %d", len(kept), DefaultResultLimit)
	}
	if m["total"] != 30 || m["next_offset"] != DefaultResultLimit {
		t.Fatalf("total = %v, next_offset = %v", m["total"], m["next_offset"])
	}
	if m["default"] != "hive/x" || m["viewer_choice"] != true {
		t.Fatalf("catalogue fields dropped: %#v", m)
	}
	data, err = SkinsListReadResult(map[string]any{"skins": rows}, map[string]any{"limit": float64(10), "offset": float64(25)})
	if err != nil {
		t.Fatal(err)
	}
	m = data.(map[string]any)
	if kept, _ := m["skins"].([]any); len(kept) != 5 {
		t.Fatalf("last page = %d rows, want 5", len(kept))
	}
	if _, has := m["next_offset"]; has {
		t.Fatalf("next_offset set on the last page: %#v", m)
	}
	if _, err := SkinsListReadResult(map[string]any{"skins": rows}, map[string]any{"offset": float64(-1)}); err == nil {
		t.Fatal("negative offset accepted")
	}
}

func TestSkinsValidateDocument(t *testing.T) {
	document := skinsDocMap("alice/honey", "1.0.0")
	data, err := SkinsValidateDocument(map[string]any{"document": document})
	if err != nil {
		t.Fatal(err)
	}
	m := data.(map[string]any)
	if m["ok"] != true || m["valid"] != true || m["id"] != "alice/honey" {
		t.Fatalf("valid answer = %#v", m)
	}
	if digest, _ := m["digest"].(string); !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("digest = %v", m["digest"])
	}

	invalid := skinsDocMap("alice/honey", "not-semver")
	data, err = SkinsValidateDocument(map[string]any{"document": invalid})
	if err != nil {
		t.Fatal(err)
	}
	m = data.(map[string]any)
	if m["ok"] != false || m["valid"] != false {
		t.Fatalf("invalid answer = %#v", m)
	}
	problems, _ := m["problems"].([]any)
	if len(problems) == 0 {
		t.Fatalf("no problems: %#v", m)
	}
	first, _ := problems[0].(map[string]any)
	if first["code"] == "" || first["fix"] == "" {
		t.Fatalf("problem carries no code or fix: %#v", first)
	}

	if _, err := SkinsValidateDocument(map[string]any{}); err == nil || !strings.Contains(err.Error(), "document is required") {
		t.Fatalf("missing document err = %v", err)
	}
}

func TestSkinsImportPreview(t *testing.T) {
	document := skinsDocMap("alice/honey", "1.0.0")
	preview, err := (skinsImportOp{}).Preview(context.Background(), map[string]any{"document": document})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Request.Method != http.MethodPost || preview.Request.Path != "/api/skins/import" {
		t.Fatalf("request = %#v", preview.Request)
	}
	if body, ok := preview.Request.Body.(map[string]any); !ok || body["metadata"] == nil {
		t.Fatalf("body = %#v", preview.Request.Body)
	}
	if preview.Target != "alice/honey@1.0.0" {
		t.Fatalf("target = %q", preview.Target)
	}
	if !strings.Contains(preview.WideningDisclosure, "No widening") {
		t.Fatalf("disclosure = %q", preview.WideningDisclosure)
	}

	// An invalid document is refused at preview with its coded problems.
	invalid := skinsDocMap("Not A Slug", "1.0.0")
	if _, err := (skinsImportOp{}).Preview(context.Background(), map[string]any{"document": invalid}); err == nil ||
		!strings.Contains(err.Error(), "not a valid skin") {
		t.Fatalf("invalid document err = %v", err)
	}
	if _, err := (skinsImportOp{}).Preview(context.Background(), map[string]any{}); err == nil ||
		!strings.Contains(err.Error(), "document is required") {
		t.Fatalf("missing document err = %v", err)
	}
}

func TestSkinsImportPreviewDisclosesLibraryState(t *testing.T) {
	document := skinsDocMap("alice/honey", "1.0.0")
	digest := skinsDigestOf(t, document)
	ctx := context.Background()

	// Same id, version and digest: the import is disclosed as idempotent.
	provider := skinsCatalogueProvider{rows: []any{map[string]any{"id": "alice/honey", "version": "1.0.0", "digest": digest, "source": "installed"}}}
	preview, err := (skinsImportOp{}).PreviewWithProvider(ctx, map[string]any{"document": document}, provider)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, effect := range preview.Effects {
		if strings.Contains(effect, "idempotent no-op") {
			found = true
		}
	}
	if !found {
		t.Fatalf("effects do not disclose the idempotent import: %#v", preview.Effects)
	}

	// Same id and version, different digest: the immutable-version refusal.
	provider.rows = []any{map[string]any{"id": "alice/honey", "version": "1.0.0", "digest": "sha256:" + strings.Repeat("0", 64), "source": "installed"}}
	if _, err := (skinsImportOp{}).PreviewWithProvider(ctx, map[string]any{"document": document}, provider); err == nil ||
		!strings.Contains(err.Error(), "immutable") {
		t.Fatalf("conflicting import err = %v", err)
	}

	// A provider that cannot read the catalogue (the stdio binary) still
	// previews: nothing is claimed about the library.
	if _, err := (skinsImportOp{}).PreviewWithProvider(ctx, map[string]any{"document": document}, nil); err != nil {
		t.Fatalf("provider-less preview err = %v", err)
	}
}

func TestSkinsDeletePreview(t *testing.T) {
	// The ref must pin a version.
	for _, ref := range []string{"", "alice/honey", "alice/honey@"} {
		if _, err := (skinsDeleteOp{}).Preview(context.Background(), map[string]any{"skin": ref}); err == nil {
			t.Fatalf("ref %q accepted", ref)
		}
	}
	preview, err := (skinsDeleteOp{}).Preview(context.Background(), map[string]any{"skin": "alice/honey@1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Request.Method != http.MethodDelete || preview.Request.Path != "/api/skins/alice/honey/1.0.0" {
		t.Fatalf("request = %#v", preview.Request)
	}

	// A ref the complete catalogue does not list is refused.
	provider := skinsCatalogueProvider{rows: []any{map[string]any{"id": "bob/other", "version": "2.0.0", "digest": "sha256:x", "source": "installed"}}}
	if _, err := (skinsDeleteOp{}).PreviewWithProvider(context.Background(), map[string]any{"skin": "alice/honey@1.0.0"}, provider); err == nil ||
		!strings.Contains(err.Error(), "unknown skin") {
		t.Fatalf("unknown skin err = %v", err)
	}

	// Deleting the current default names the safe fallback.
	provider.rows = []any{map[string]any{"id": "alice/honey", "version": "1.0.0", "digest": "sha256:x", "source": "installed"}}
	provider.current = "alice/honey"
	preview, err = skinsDeleteOp{}.PreviewWithProvider(context.Background(), map[string]any{"skin": "alice/honey@1.0.0"}, provider)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, effect := range preview.Effects {
		if strings.Contains(effect, skin.DefaultID) {
			found = true
		}
	}
	if !found {
		t.Fatalf("effects do not name the safe fallback: %#v", preview.Effects)
	}

	// A built-in skin cannot be deleted.
	provider.rows = []any{map[string]any{"id": "hive/nord", "version": "1.0.0", "digest": "sha256:x", "source": "built-in"}}
	if _, err := (skinsDeleteOp{}).PreviewWithProvider(context.Background(), map[string]any{"skin": "hive/nord@1.0.0"}, provider); err == nil ||
		!strings.Contains(err.Error(), "built-in") {
		t.Fatalf("built-in delete err = %v", err)
	}

	// A truncated catalogue cannot prove a ref absent, so the preview hedges
	// instead of refusing.
	preview, err = (skinsDeleteOp{}).PreviewWithProvider(context.Background(), map[string]any{"skin": "alice/honey@1.0.0"}, truncatedCatalogueProvider{})
	if err != nil {
		t.Fatalf("truncated catalogue refused the preview: %v", err)
	}
	found = false
	for _, effect := range preview.Effects {
		if strings.Contains(effect, "could not be read") {
			found = true
		}
	}
	if !found {
		t.Fatalf("effects do not hedge on a truncated catalogue: %#v", preview.Effects)
	}
}

// truncatedCatalogueProvider answers a paged catalogue with more rows to
// follow, which cannot prove a ref absent.
type truncatedCatalogueProvider struct{}

func (truncatedCatalogueProvider) Read(_ context.Context, tool string, _ map[string]any) (any, error) {
	if tool != ToolSkinsList {
		return nil, fmt.Errorf("unsupported tool %s", tool)
	}
	return map[string]any{
		"skins":       []any{map[string]any{"id": "bob/other", "version": "2.0.0", "digest": "sha256:x", "source": "installed"}},
		"default":     "",
		"next_offset": float64(50),
	}, nil
}

func TestSkinsSelectPreview(t *testing.T) {
	preview, err := (skinsSelectOp{}).Preview(context.Background(), map[string]any{"skin": "alice/honey@1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Request.Method != http.MethodPut || preview.Request.Path != "/api/config/dashboard/skin" {
		t.Fatalf("request = %#v", preview.Request)
	}
	body, ok := preview.Request.Body.(map[string]any)
	if !ok || body["skin"] != "alice/honey@1.0.0" {
		t.Fatalf("body = %#v", preview.Request.Body)
	}

	// Empty (derive from the theme keys) and the operator palette are valid.
	for _, ref := range []string{"", "local/overrides"} {
		if _, err := (skinsSelectOp{}).Preview(context.Background(), map[string]any{"skin": ref}); err != nil {
			t.Fatalf("ref %q refused: %v", ref, err)
		}
	}

	// A ref the complete catalogue does not list is refused.
	provider := skinsCatalogueProvider{rows: []any{map[string]any{"id": "bob/other", "version": "2.0.0", "digest": "sha256:x", "source": "installed"}}}
	if _, err := (skinsSelectOp{}).PreviewWithProvider(context.Background(), map[string]any{"skin": "alice/honey@1.0.0"}, provider); err == nil ||
		!strings.Contains(err.Error(), "unknown skin") {
		t.Fatalf("unknown skin err = %v", err)
	}

	// Selecting the current default says so.
	provider.rows = []any{map[string]any{"id": "alice/honey", "version": "1.0.0", "digest": "sha256:x", "source": "installed"}}
	provider.current = "alice/honey"
	preview, err = skinsSelectOp{}.PreviewWithProvider(context.Background(), map[string]any{"skin": "alice/honey"}, provider)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, effect := range preview.Effects {
		if strings.Contains(effect, "already the default") {
			found = true
		}
	}
	if !found {
		t.Fatalf("effects do not disclose the unchanged default: %#v", preview.Effects)
	}
}

// The confirmed import runs the two-step contract end to end: preview
// stores a pending confirmation, confirm executes the POST as the caller.
func TestSkinsImportConfirmRunsTwoStepWrite(t *testing.T) {
	document := skinsDocMap("alice/honey", "1.0.0")
	var executed []WriteRequest
	client := &recordingWriteClient{requests: &executed}
	h := NewHandler(skinsCatalogueProvider{},
		WithWritesEnabled(true),
		WithWriteClient(client),
		WithActor("alice"),
	)

	preview, err := h.PreviewWrite(context.Background(), map[string]any{
		"operation": WriteOpSkinsImport,
		"args":      map[string]any{"document": document},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(executed) != 0 {
		t.Fatalf("preview executed a write: %#v", executed)
	}
	id, _ := preview.(map[string]any)["confirmation_id"].(string)
	if id == "" {
		t.Fatalf("preview = %#v", preview)
	}

	result, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
	if err != nil {
		t.Fatal(err)
	}
	if len(executed) != 1 {
		t.Fatalf("confirm executed %d writes", len(executed))
	}
	if executed[0].Method != http.MethodPost || executed[0].Path != "/api/skins/import" {
		t.Fatalf("request = %#v", executed[0])
	}
	// The document round-trips through the pending store unchanged.
	body, ok := executed[0].Body.(map[string]any)
	if !ok {
		t.Fatalf("body = %#v", executed[0].Body)
	}
	metadata, _ := body["metadata"].(map[string]any)
	if metadata["id"] != "alice/honey" || metadata["version"] != "1.0.0" {
		t.Fatalf("body metadata = %#v", metadata)
	}
	if theme, _ := body["spec"].(map[string]any); theme == nil {
		t.Fatalf("body spec = %#v", body["spec"])
	}
	if out, _ := result.(map[string]any)["operation"].(string); out != WriteOpSkinsImport {
		t.Fatalf("result = %#v", result)
	}

	// A confirmation is single-use.
	if _, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id}); err == nil {
		t.Fatal("confirmation reused")
	}
}

type recordingWriteClient struct {
	requests *[]WriteRequest
}

func (c *recordingWriteClient) ExecuteWrite(_ context.Context, req WriteRequest) (any, error) {
	*c.requests = append(*c.requests, req)
	return map[string]any{"ok": true, "skin": "alice/honey@1.0.0"}, nil
}
