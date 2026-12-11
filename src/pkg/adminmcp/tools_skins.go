package adminmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// tools_skins.go — the admin MCP's skin tools (RFC #22969 S-52): read tools
// over the spoke's public skin catalogue and the local library, and write
// operations for the owner-only library import, delete and default-skin
// selection endpoints, all through the two-step confirmed-write contract.
//
// Reads:
//
//	skins_list      GET /api/skins                       the catalogue (public)
//	skins_get       the local library and the built-ins  one full document
//	skins_validate  pure validation, no hive state       coded problems
//
// Writes:
//
//	skins.import   POST   /api/skins/import                skin_import
//	skins.delete   DELETE /api/skins/{owner}/{slug}/{ver}  skin_delete
//	skins.select   PUT    /api/config/dashboard/skin       config_dashboard_skin
//
// skins_get reads the library directly through the provider (there is no
// spoke endpoint that serves a full document), so the stdio binary cannot
// serve it; skins_list and skins_validate work on both transports.

const (
	ToolSkinsList     = "skins_list"
	ToolSkinsGet      = "skins_get"
	ToolSkinsValidate = "skins_validate"

	WriteOpSkinsImport = "skins.import"
	WriteOpSkinsDelete = "skins.delete"
	WriteOpSkinsSelect = "skins.select"

	// skinsImportPath is the owner-only library import endpoint.
	skinsImportPath = "/api/skins/import"
	// skinsSelectPath is the owner-only default-skin selection endpoint.
	skinsSelectPath = "/api/config/dashboard/skin"
	// skinsOverridesRef names the hive's operator palette as a skin ref.
	skinsOverridesRef = "local/overrides"
	// skinRefMaxLen bounds a skin ref before it reaches a path or a query.
	skinRefMaxLen = 128
)

func skinsWriteOps() []WriteOp {
	return []WriteOp{skinsImportOp{}, skinsDeleteOp{}, skinsSelectOp{}}
}

// --- read tools ---

// SkinsListReadPath builds the catalogue GET for skins_list: the spoke's
// public /api/skins, optionally filtered to one surface.
func SkinsListReadPath(args map[string]any) (string, error) {
	values := url.Values{}
	if surface := stringArg(args, "surface"); surface != "" {
		if len(surface) > skinRefMaxLen {
			return "", fmt.Errorf("surface is too long")
		}
		values.Set("surface", surface)
	}
	if encoded := values.Encode(); encoded != "" {
		return "/api/skins?" + encoded, nil
	}
	return "/api/skins", nil
}

// SkinsListReadResult pages the catalogue's skins array with the shared
// limit and offset, keeping the catalogue's other fields (default, safe,
// viewer_choice, allowed_sources) whole.
func SkinsListReadResult(data any, args map[string]any) (any, error) {
	m, ok := data.(map[string]any)
	if !ok {
		return data, nil
	}
	rows, _ := m["skins"].([]any)
	limit := LimitFromArgs(args)
	offset, err := OffsetFromArgs(args)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(m)+2)
	for k, v := range m {
		out[k] = v
	}
	if offset > len(rows) {
		offset = len(rows)
	}
	end := offset + limit
	if end > len(rows) {
		end = len(rows)
	}
	out["skins"] = rows[offset:end]
	out["total"] = len(rows)
	if end < len(rows) {
		out["next_offset"] = end
	}
	return out, nil
}

// SkinsValidateDocument validates one skin document without storing it: the
// same Validate the library import runs, with the coded plain-language
// problems, plus the digest a valid document hashes to. It reads no hive
// state, so it works on every transport.
func SkinsValidateDocument(args map[string]any) (any, error) {
	document, ok := args["document"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("document is required and must be the skin document object")
	}
	raw, err := json.Marshal(document)
	if err != nil {
		return nil, err
	}
	var sk skin.Skin
	if err := json.Unmarshal(raw, &sk); err != nil {
		return nil, fmt.Errorf("document is not a skin document: %w", err)
	}
	if err := skin.Validate(&sk); err != nil {
		var verr *skin.ValidationError
		if !errors.As(err, &verr) {
			return nil, err
		}
		problems := make([]map[string]string, 0, len(verr.Problems))
		for _, p := range verr.Problems {
			problems = append(problems, map[string]string{"code": p.Code, "field": p.Field, "message": p.Message, "fix": p.Fix})
		}
		return map[string]any{
			"ok":                false,
			"valid":             false,
			"error":             verr.Error(),
			"problems":          problems,
			"untrusted_content": true,
		}, nil
	}
	digest, err := skin.Digest(&sk)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":      true,
		"valid":   true,
		"id":      sk.Metadata.ID,
		"version": sk.Metadata.Version,
		"name":    sk.Metadata.Name,
		"digest":  digest,
	}, nil
}

// --- shared ref parsing ---

// skinRefParts splits a pinned skin ref into owner, slug and version.
func skinRefParts(ref string) (owner, slug, version string, err error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", "", "", fmt.Errorf("skin is required")
	}
	if len(ref) > skinRefMaxLen {
		return "", "", "", fmt.Errorf("skin ref is too long")
	}
	id, version, hasVersion := strings.Cut(ref, "@")
	if !hasVersion || version == "" {
		return "", "", "", fmt.Errorf("skin ref %q needs a pinned version: owner/slug@version", ref)
	}
	owner, slug, hasOwner := strings.Cut(id, "/")
	if !hasOwner || owner == "" || slug == "" {
		return "", "", "", fmt.Errorf("skin ref %q is not owner/slug@version", ref)
	}
	return owner, slug, version, nil
}

// skinsDeletePath builds the library delete path for a pinned ref.
func skinsDeletePath(ref string) (string, error) {
	owner, slug, version, err := skinRefParts(ref)
	if err != nil {
		return "", err
	}
	return "/api/skins/" + url.PathEscape(owner) + "/" + url.PathEscape(slug) + "/" + url.PathEscape(version), nil
}

// skinsCatalogueRow is one row of the catalogue skins_list returns.
type skinsCatalogueRow struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Digest  string `json:"digest"`
	Source  string `json:"source"`
}

// skinsCatalogue reads the catalogue through the provider and reports
// whether the read is complete (a truncated list cannot prove absence).
func skinsCatalogue(ctx context.Context, provider Provider) ([]skinsCatalogueRow, string, bool) {
	if provider == nil {
		return nil, "", false
	}
	data, err := provider.Read(ctx, ToolSkinsList, map[string]any{"limit": MaxResultLimit})
	if err != nil {
		return nil, "", false
	}
	m, ok := data.(map[string]any)
	if !ok {
		return nil, "", false
	}
	rows, _ := m["skins"].([]any)
	out := make([]skinsCatalogueRow, 0, len(rows))
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			continue
		}
		var parsed skinsCatalogueRow
		if json.Unmarshal(raw, &parsed) == nil && parsed.ID != "" {
			out = append(out, parsed)
		}
	}
	def, _ := m["default"].(string)
	// SkinsListReadResult sets next_offset only when more rows follow, so its
	// absence proves the read saw the whole catalogue; a truncated list
	// cannot prove a ref is absent, and the previews hedge instead.
	_, more := m["next_offset"]
	return out, def, !more
}

// skinsCatalogueFind locates one id (any version) in the catalogue rows.
func skinsCatalogueFind(rows []skinsCatalogueRow, id string) []skinsCatalogueRow {
	var out []skinsCatalogueRow
	for _, row := range rows {
		if row.ID == id {
			out = append(out, row)
		}
	}
	return out
}

// skinsRefNamesDefault reports whether the catalogue's default names the
// given skin id: the default may be pinned (owner/slug@version) or not.
func skinsRefNamesDefault(current, id string) bool {
	return current == id || strings.HasPrefix(current, id+"@")
}

// --- skins.import ---

type skinsImportOp struct{}

func (skinsImportOp) Name() string { return WriteOpSkinsImport }
func (skinsImportOp) Description() string {
	return "Import one skin document into the local library through POST " + skinsImportPath + " (owner only, audited as skin_import). The document is validated first; a stored id and version is immutable (the same digest is an idempotent no-op, a different digest is refused)."
}
func (skinsImportOp) InputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"document": map[string]any{"type": "object", "description": "The skin document to import, as JSON: apiVersion, kind, metadata (id owner/slug, version, name), spec."},
		},
		"required":             []string{"document"},
		"additionalProperties": false,
	}
}

func (op skinsImportOp) Preview(ctx context.Context, args map[string]any) (WritePreview, error) {
	return op.PreviewWithProvider(ctx, args, nil)
}

// PreviewWithProvider validates the document (the same Validate the import
// endpoint runs) and discloses whether that id and version is already in the
// library, so a conflicting import is refused at preview time.
func (skinsImportOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	document, ok := args["document"].(map[string]any)
	if !ok {
		return WritePreview{}, fmt.Errorf("document is required and must be the skin document object")
	}
	raw, err := json.Marshal(document)
	if err != nil {
		return WritePreview{}, err
	}
	var sk skin.Skin
	if err := json.Unmarshal(raw, &sk); err != nil {
		return WritePreview{}, fmt.Errorf("document is not a skin document: %w", err)
	}
	if err := skin.Validate(&sk); err != nil {
		var verr *skin.ValidationError
		if errors.As(err, &verr) {
			return WritePreview{}, fmt.Errorf("document is not a valid skin: %w", verr)
		}
		return WritePreview{}, err
	}
	digest, err := skin.Digest(&sk)
	if err != nil {
		return WritePreview{}, err
	}
	ref := sk.Metadata.ID + "@" + sk.Metadata.Version
	effects := []string{
		"The skin is stored immutably in the local library under " + ref + " and appears in the catalogue as an installed skin.",
		"The import is written to the audit log as skin_import with who asked for it.",
		"Nothing changes on screen until the skin is selected (skins.select) or a viewer tries it on.",
	}
	rows, _, _ := skinsCatalogue(ctx, provider)
	for _, row := range skinsCatalogueFind(rows, sk.Metadata.ID) {
		if row.Version != sk.Metadata.Version {
			continue
		}
		if row.Digest == digest {
			effects = append(effects, "This id and version is already imported with the same digest, so the import is an idempotent no-op.")
		} else {
			return WritePreview{}, fmt.Errorf("skin %s is already imported with a different digest; a stored id and version is immutable, so publish a new version instead", ref)
		}
		break
	}
	summary := "Import skin " + ref + " into the local library"
	return WritePreview{
		Operation:           WriteOpSkinsImport,
		Summary:             summary,
		Target:              ref,
		Request:             WriteRequest{Method: http.MethodPost, Path: skinsImportPath, Body: document},
		Effects:             effects,
		WideningDisclosure:  "No widening: a skin changes only how the dashboard looks; it carries no permissions, credentials or data.",
		ConfirmationMessage: "Confirm importing " + summary + ".",
		Details:             map[string]any{"id": sk.Metadata.ID, "version": sk.Metadata.Version, "name": sk.Metadata.Name, "digest": digest},
	}, nil
}

// --- skins.delete ---

type skinsDeleteOp struct{}

func (skinsDeleteOp) Name() string { return WriteOpSkinsDelete }
func (skinsDeleteOp) Description() string {
	return "Delete one pinned version from the local skin library through DELETE /api/skins/{owner}/{slug}/{version} (owner only, audited as skin_delete). The ref must pin the version; built-in skins cannot be deleted."
}
func (skinsDeleteOp) InputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"skin": map[string]any{"type": "string", "minLength": 1, "description": "The pinned skin ref to delete: owner/slug@version."},
		},
		"required":             []string{"skin"},
		"additionalProperties": false,
	}
}

func (op skinsDeleteOp) Preview(ctx context.Context, args map[string]any) (WritePreview, error) {
	return op.PreviewWithProvider(ctx, args, nil)
}

// PreviewWithProvider refuses a ref the complete catalogue does not list,
// and names the fallback when the version being deleted is the hive's
// current default look.
func (skinsDeleteOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	ref := stringArg(args, "skin")
	path, err := skinsDeletePath(ref)
	if err != nil {
		return WritePreview{}, err
	}
	id, version, _ := strings.Cut(strings.TrimSpace(ref), "@")
	effects := []string{
		"The version " + ref + " is removed from the local library and the catalogue stops listing it.",
		"The delete is written to the audit log as skin_delete with who asked for it.",
	}
	rows, current, complete := skinsCatalogue(ctx, provider)
	matches := skinsCatalogueFind(rows, id)
	if len(matches) == 0 {
		if complete && len(rows) > 0 {
			return WritePreview{}, fmt.Errorf("unknown skin %s: the library does not hold it", ref)
		}
		effects = append(effects, "The library could not be read to confirm the ref, so the delete fails with 404 if the version is not imported.")
	} else {
		var matched *skinsCatalogueRow
		for i, row := range matches {
			if row.Version == version {
				matched = &matches[i]
				break
			}
		}
		if matched == nil && complete {
			return WritePreview{}, fmt.Errorf("unknown skin %s: the library holds other versions of %s but not this one", ref, id)
		}
		if matched != nil && matched.Source == "built-in" {
			return WritePreview{}, fmt.Errorf("%s is a built-in skin that ships with the binary; only imported library skins can be deleted", ref)
		}
		if skinsRefNamesDefault(current, id) {
			effects = append(effects, "This skin is the hive's current default look; after the delete the dashboard falls back to the safe built-in skin "+skin.DefaultID+".")
		}
	}
	summary := "Delete skin " + ref + " from the local library"
	return WritePreview{
		Operation:           WriteOpSkinsDelete,
		Summary:             summary,
		Target:              ref,
		Request:             WriteRequest{Method: http.MethodDelete, Path: path},
		Effects:             effects,
		WideningDisclosure:  "No widening: deleting a skin changes only presentation, and a default that no longer resolves falls back to the safe built-in.",
		ConfirmationMessage: "Confirm deleting " + summary + ".",
		Details:             map[string]any{"skin": ref},
	}, nil
}

// --- skins.select ---

type skinsSelectOp struct{}

func (skinsSelectOp) Name() string { return WriteOpSkinsSelect }
func (skinsSelectOp) Description() string {
	return "Set the hive's default skin through PUT " + skinsSelectPath + " (owner only, audited as config_dashboard_skin): empty (derive from the theme keys), local/overrides, a built-in hive/<id> or an installed owner/slug[@version]."
}
func (skinsSelectOp) InputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"skin": map[string]any{"type": "string", "description": "The default skin ref: empty to derive from the theme keys, local/overrides for the operator palette, hive/<id> for a built-in, or owner/slug[@version] for an installed skin."},
		},
		"additionalProperties": false,
	}
}

func (op skinsSelectOp) Preview(ctx context.Context, args map[string]any) (WritePreview, error) {
	return op.PreviewWithProvider(ctx, args, nil)
}

// PreviewWithProvider shows the current default and refuses a ref the
// complete catalogue does not list, so a typo cannot change the hive's look
// to nothing.
func (skinsSelectOp) PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error) {
	ref := stringArg(args, "skin")
	if len(ref) > skinRefMaxLen {
		return WritePreview{}, fmt.Errorf("skin ref is too long")
	}
	rows, current, complete := skinsCatalogue(ctx, provider)
	target := ref
	if target == "" {
		target = "the look derived from the theme keys"
	}
	if ref != "" && ref != skinsOverridesRef {
		id, _, _ := strings.Cut(ref, "@")
		if len(skinsCatalogueFind(rows, id)) == 0 {
			if complete && len(rows) > 0 {
				return WritePreview{}, fmt.Errorf("unknown skin %s: not in the catalogue of built-in and installed skins", ref)
			}
		}
	}
	effects := []string{
		"The hive-wide default skin changes for every viewer who has not picked their own.",
		"A built-in or palette ref also syncs the dashboard.theme alias, so the theme APIs describe the same look.",
		"The change is written to the audit log as config_dashboard_skin with who asked for it.",
	}
	refID, _, _ := strings.Cut(ref, "@")
	if current != "" && skinsRefNamesDefault(current, refID) {
		effects = append(effects, "This is already the default, so the selection does not change the look.")
	}
	summary := "Set the hive's default skin to " + target
	return WritePreview{
		Operation:           WriteOpSkinsSelect,
		Summary:             summary,
		Target:              target,
		Request:             WriteRequest{Method: http.MethodPut, Path: skinsSelectPath, Body: map[string]any{"skin": ref}},
		Effects:             effects,
		WideningDisclosure:  "No widening: the default skin changes only how the dashboard looks, and each viewer's own choice still wins.",
		ConfirmationMessage: "Confirm setting the default skin to " + target + ".",
		Details:             map[string]any{"skin": ref},
	}, nil
}
