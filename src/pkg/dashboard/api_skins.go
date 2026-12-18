package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

// Skins look layer (RFC #22969, issues #22993 and #23000-#23003).
//
// The spoke always renders CSS from a validated skin document server side.
// The browser receives finished CSS plus a resolved layout; it never turns a
// stored string into a style rule itself. A selection that names no saved
// document, or a document that no longer validates, resolves to the built-in
// theme instead of failing the page.

const (
	skinsSurface = "spoke"

	skinCodeSelection  = "SKIN-SELECT-001"
	skinCodeViewerOff  = "SKIN-SELECT-003"
	skinCodeNoDocument = "SKIN-DOC-001"
	skinCodeTooLarge   = "SKIN-BUNDLE-002"
)

// maxSkinRequestBytes bounds a preview or save body just above a skin's own
// 1 MiB limit, so a large request is refused before it is decoded.
const maxSkinRequestBytes = skin.MaxBundleBytes + (64 << 10)

type skinCatalogItem struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Version     string         `json:"version"`
	Description string         `json:"description,omitempty"`
	Author      string         `json:"author,omitempty"`
	Digest      string         `json:"digest,omitempty"`
	Valid       bool           `json:"valid"`
	Problems    []skin.Problem `json:"problems,omitempty"`
	Swatches    []string       `json:"swatches,omitempty"`
	Selected    bool           `json:"selected,omitempty"`
}

type skinSelection struct {
	ID       string `json:"id"`
	Source   string `json:"source"`
	Fallback bool   `json:"fallback,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

type skinEffective struct {
	ID       string                   `json:"id"`
	Source   string                   `json:"source"`
	Fallback bool                     `json:"fallback,omitempty"`
	Reason   string                   `json:"reason,omitempty"`
	Digest   string                   `json:"digest,omitempty"`
	CSS      string                   `json:"css,omitempty"`
	Layouts  skin.LayoutsByFormFactor `json:"layouts,omitempty"`
	Charts   *skin.Charts             `json:"charts,omitempty"`
	Problems []skin.Problem           `json:"problems,omitempty"`
}

type skinsResponse struct {
	APIVersion   string         `json:"api_version"`
	Surface      string         `json:"surface"`
	Device       string         `json:"device"`
	User         string         `json:"user"`
	ViewerChoice bool           `json:"viewer_choice"`
	Selection    skinSelection  `json:"selection"`
	Skins        []skinListItem `json:"skins"`
	Effective    skinEffective  `json:"effective"`
	SchemaURL    string         `json:"schema_url"`
	AuthoringURL string         `json:"authoring_url"`
}

// normalizeSkinDevice maps a client hint to a layout form factor.
func normalizeSkinDevice(device string) string {
	switch strings.ToLower(strings.TrimSpace(device)) {
	case "phone", "tablet", "desktop", "wide", "tv":
		return strings.ToLower(strings.TrimSpace(device))
	default:
		return "desktop"
	}
}

func (s *Server) skinsConfig() (*config.DashboardSkinsConfig, bool) {
	if s.deps == nil || s.deps.Config == nil {
		return nil, false
	}
	return &s.deps.Config.Dashboard.Skins, true
}

// requireSkinSelection applies the two selection trust rules in one place so
// the save-and-select path and PUT /api/skins/selection cannot drift: the
// hive default is owner-only, and a hive with viewer_choice off pins everyone
// to it. It writes the refusal itself and reports whether the caller may go on.
func (s *Server) requireSkinSelection(w http.ResponseWriter, r *http.Request, scope string) bool {
	if scope == "hive" {
		return requireOwnerRole(w, r)
	}
	if cfg, ok := s.skinsConfig(); ok && !cfg.ViewerChoiceEnabled() {
		jsonCodedError(w, http.StatusForbidden, skinCodeViewerOff, "this hive pins every viewer to its default skin")
		return false
	}
	return true
}

// resolveEffective renders the skin selected for one person on one device.
func resolveEffective(cfg *config.DashboardSkinsConfig, user, device string) skinEffective {
	id, source := cfg.Resolve(user, device)
	if id == "" {
		return skinEffective{Source: source}
	}
	doc, ok := cfg.Document(id)
	if !ok {
		// Built-in skins are selectable too; they carry colours and fonts
		// only, so CompileCSS returns an empty layout.
		if builtin, found := skin.Builtin(id); found {
			doc, ok = &builtin, true
		}
	}
	if !ok {
		return skinEffective{Source: "default", Fallback: true, Reason: "The selected skin is not saved or built in."}
	}
	css, layouts, digest, err := skin.CompileCSS(doc, skinsSurface)
	if err != nil {
		return skinEffective{
			Source:   "default",
			Fallback: true,
			Reason:   "The selected skin could not be applied: " + err.Error(),
			Problems: skinProblems(err),
		}
	}
	return skinEffective{
		ID:      id,
		Source:  source,
		Digest:  digest,
		CSS:     css,
		Layouts: layouts,
		Charts:  doc.Spec.Charts,
	}
}

func skinProblems(err error) []skin.Problem {
	var verr *skin.ValidationError
	if errors.As(err, &verr) {
		return verr.Problems
	}
	return nil
}

// skinSwatches picks four colours for a gallery card without shipping the
// whole document in the list response.
func skinSwatches(doc *skin.Skin) []string {
	keys := []string{"--surface-0", "--surface-2", "--brand", "--text"}
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if v := strings.TrimSpace(doc.Spec.Theme.Tokens[k]); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// skinsPayload fills the look-layer half of the GET /api/skins response for
// the caller: the resolved selection and effective CSS, plus the envelope
// fields. items is the merged catalogue handleSkinsList built (built-ins,
// installed library skins, saved documents); the skin the resolution names
// is marked selected on it.
func (s *Server) skinsPayload(r *http.Request, items []skinListItem) skinsResponse {
	device := normalizeSkinDevice(r.URL.Query().Get("device"))
	user := requestUser(r)
	cfg, ok := s.skinsConfig()
	if !ok {
		return skinsResponse{
			APIVersion:   skin.APIVersion,
			Surface:      skinsSurface,
			Device:       device,
			User:         user,
			Skins:        items,
			SchemaURL:    "/api/skins/schema",
			AuthoringURL: "/api/skins/authoring",
		}
	}
	selected, source := cfg.Resolve(user, device)
	effective := resolveEffective(cfg, user, device)
	if effective.Fallback {
		selected, source = "", "default"
	}
	for i := range items {
		items[i].Selected = selected != "" && items[i].ID == selected
	}
	return skinsResponse{
		APIVersion:   skin.APIVersion,
		Surface:      skinsSurface,
		Device:       device,
		User:         user,
		ViewerChoice: cfg.ViewerChoiceEnabled(),
		Selection:    skinSelection{ID: selected, Source: source, Fallback: effective.Fallback, Reason: effective.Reason},
		Skins:        items,
		Effective:    effective,
		SchemaURL:    "/api/skins/schema",
		AuthoringURL: "/api/skins/authoring",
	}
}

// skinOwnerPrefix sanitizes an identity into the owner segment of a skin id,
// matching the Studio's client-side rule.
func skinOwnerPrefix(user string) string {
	user = strings.ToLower(strings.TrimSpace(user))
	var b strings.Builder
	for _, r := range user {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = "local"
	}
	if len(out) > 39 {
		out = out[:39]
	}
	return out
}

func jsonCodedError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": message, "code": code})
}

// jsonProblemsError refuses a document without hiding why: the status is the
// HTTP failure, the body carries every coded problem.
func jsonProblemsError(w http.ResponseWriter, status int, message string, problems []skin.Problem) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": message, "problems": problems})
}

// decodeSkinBody accepts either {"document": {...}} or a bare skin document.
func decodeSkinBody(w http.ResponseWriter, r *http.Request) (*skin.Skin, error) {
	body := http.MaxBytesReader(w, r.Body, maxSkinRequestBytes)
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}
	if len(raw) > maxSkinRequestBytes {
		return nil, fmt.Errorf("the skin is larger than %d bytes", maxSkinRequestBytes)
	}
	var wrapped struct {
		Document *skin.Skin `json:"document"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Document != nil {
		return wrapped.Document, nil
	}
	var doc skin.Skin
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	return &doc, nil
}

func (s *Server) handleSkinsPreview(w http.ResponseWriter, r *http.Request) {
	doc, err := decodeSkinBody(w, r)
	if err != nil {
		jsonCodedError(w, http.StatusBadRequest, skinCodeTooLarge, err.Error())
		return
	}
	resp := map[string]any{"ok": false, "problems": skin.Check(doc)}
	if digest, derr := skin.Digest(doc); derr == nil {
		resp["digest"] = digest
	}
	if canonical, cerr := skin.Canonical(doc); cerr == nil {
		resp["canonical"] = string(canonical)
	}
	if err := skin.Validate(doc); err != nil {
		jsonResponse(w, resp)
		return
	}
	css, layouts, digest, err := skin.CompileCSS(doc, skinsSurface)
	if err != nil {
		resp["compile_error"] = err.Error()
		resp["problems"] = skin.Check(doc)
		jsonResponse(w, resp)
		return
	}
	resp["ok"] = true
	resp["digest"] = digest
	resp["css"] = css
	resp["layouts"] = layouts
	resp["charts"] = doc.Spec.Charts
	jsonResponse(w, resp)
}

type skinSaveRequest struct {
	Document *skin.Skin `json:"document"`
	Select   bool       `json:"select"`
	Scope    string     `json:"scope"`
	Device   string     `json:"device"`
}

func (s *Server) handleSkinSave(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSkinRequestBytes)
	var req skinSaveRequest
	if err := decodeBody(r, &req); err != nil {
		jsonCodedError(w, http.StatusBadRequest, skinCodeTooLarge, "invalid JSON: "+err.Error())
		return
	}
	if req.Document == nil {
		jsonCodedError(w, http.StatusBadRequest, skinCodeNoDocument, "the request has no skin document")
		return
	}
	doc := req.Document
	if strings.HasPrefix(doc.Metadata.ID, skin.BuiltinOwner+"/") {
		jsonCodedError(w, http.StatusBadRequest, skinCodeSelection, "the "+skin.BuiltinOwner+"/ id space is reserved for built-in skins; duplicate the skin under your own name")
		return
	}
	// A document's owner segment is its author namespace. Only an owner may
	// save outside their own prefix, so one viewer cannot overwrite another
	// person's saved skin by id.
	if !requestIsOwner(r) {
		prefix, _, ok := strings.Cut(doc.Metadata.ID, "/")
		if !ok || prefix != skinOwnerPrefix(requestUser(r)) {
			jsonCodedError(w, http.StatusForbidden, skinCodeSelection, "save the skin under your own login prefix ("+skinOwnerPrefix(requestUser(r))+"/...) or ask the hive owner")
			return
		}
	}
	if err := skin.Validate(doc); err != nil {
		jsonProblemsError(w, http.StatusBadRequest, "the skin did not validate", skinProblems(err))
		return
	}
	digest, err := skin.Digest(doc)
	if err != nil {
		jsonCodedError(w, http.StatusBadRequest, skinCodeNoDocument, err.Error())
		return
	}
	if _, _, _, err := skin.CompileCSS(doc, skinsSurface); err != nil {
		jsonProblemsError(w, http.StatusBadRequest, "the skin could not be rendered", skinProblems(err))
		return
	}
	doc.Digest = digest
	scope := strings.TrimSpace(req.Scope)
	if scope == "" {
		scope = "person"
	}
	if req.Select && !s.requireSkinSelection(w, r, scope) {
		// Saving and selecting must not be a side door around the guards on
		// PUT /api/skins/selection.
		return
	}
	cfg, ok := s.skinsConfig()
	if !ok {
		jsonCodedError(w, http.StatusInternalServerError, skinCodeNoDocument, "config unavailable")
		return
	}
	before := cloneSkinsConfig(cfg)
	cfg.Upsert(*doc)
	device := normalizeSkinDevice(req.Device)
	if req.Select {
		if err := cfg.SetSelection(scope, requestUser(r), device, doc.Metadata.ID); err != nil {
			*cfg = before
			jsonCodedError(w, http.StatusBadRequest, skinCodeSelection, err.Error())
			return
		}
	}
	if err := cfg.Validate(); err != nil {
		*cfg = before
		jsonCodedError(w, http.StatusBadRequest, skinCodeSelection, err.Error())
		return
	}
	if status, err := s.saveConfigStrict(); err != nil {
		*cfg = before
		jsonCodedError(w, status, skinCodeNoDocument, "failed to save the skin: "+err.Error())
		return
	}
	s.auditFromRequest(r, "skin_saved", auditDetail("skin", doc.Metadata.ID, "version", doc.Metadata.Version), "")
	saved := skinCatalogItem{ID: doc.Metadata.ID, Name: doc.Metadata.Name, Version: doc.Metadata.Version, Digest: digest, Valid: true, Swatches: skinSwatches(doc)}
	jsonResponse(w, map[string]any{
		"ok":        true,
		"skin":      saved,
		"digest":    digest,
		"effective": resolveEffective(cfg, requestUser(r), device),
	})
}

func cloneSkinsConfig(in *config.DashboardSkinsConfig) config.DashboardSkinsConfig {
	out := *in
	if in.ByUser != nil {
		out.ByUser = make(map[string]string, len(in.ByUser))
		for k, v := range in.ByUser {
			out.ByUser[k] = v
		}
	}
	if in.ByDevice != nil {
		out.ByDevice = make(map[string]string, len(in.ByDevice))
		for k, v := range in.ByDevice {
			out.ByDevice[k] = v
		}
	}
	out.Documents = append([]skin.Skin(nil), in.Documents...)
	return out
}

type skinSelectionRequest struct {
	SkinID string `json:"skin_id"`
	Scope  string `json:"scope"`
	Device string `json:"device"`
}

func (s *Server) handleSkinSelectionPut(w http.ResponseWriter, r *http.Request) {
	var req skinSelectionRequest
	if err := decodeBody(r, &req); err != nil {
		jsonCodedError(w, http.StatusBadRequest, skinCodeSelection, "invalid JSON: "+err.Error())
		return
	}
	cfg, ok := s.skinsConfig()
	if !ok {
		jsonCodedError(w, http.StatusInternalServerError, skinCodeSelection, "config unavailable")
		return
	}
	scope := strings.TrimSpace(req.Scope)
	if scope == "" {
		scope = "person"
	}
	if !s.requireSkinSelection(w, r, scope) {
		return
	}
	device := normalizeSkinDevice(req.Device)
	before := cloneSkinsConfig(cfg)
	if err := cfg.SetSelection(scope, requestUser(r), device, req.SkinID); err != nil {
		*cfg = before
		jsonCodedError(w, http.StatusBadRequest, skinCodeSelection, err.Error())
		return
	}
	if status, err := s.saveConfigStrict(); err != nil {
		*cfg = before
		jsonCodedError(w, status, skinCodeSelection, "failed to save the selection: "+err.Error())
		return
	}
	s.auditFromRequest(r, "skin_selected", auditDetail("skin", req.SkinID, "scope", scope, "device", device), "")
	jsonResponse(w, map[string]any{"ok": true, "effective": resolveEffective(cfg, requestUser(r), device)})
}

func (s *Server) handleSkinGet(w http.ResponseWriter, r *http.Request) {
	cfg, ok := s.skinsConfig()
	if !ok {
		jsonCodedError(w, http.StatusNotFound, skinCodeNoDocument, "config unavailable")
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	doc, found := cfg.Document(id)
	if !found {
		if builtin, ok := skin.Builtin(id); ok {
			doc, found = &builtin, true
		}
	}
	if !found {
		jsonCodedError(w, http.StatusNotFound, skinCodeNoDocument, "no saved or built-in skin has the id "+id)
		return
	}
	resp := map[string]any{"ok": true, "document": doc}
	if digest, err := skin.Digest(doc); err == nil {
		resp["digest"] = digest
	}
	if err := skin.Validate(doc); err != nil {
		resp["problems"] = skinProblems(err)
	}
	jsonResponse(w, resp)
}

func (s *Server) handleSkinDocumentDelete(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	cfg, ok := s.skinsConfig()
	if !ok {
		jsonCodedError(w, http.StatusInternalServerError, skinCodeNoDocument, "config unavailable")
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	before := cloneSkinsConfig(cfg)
	if !cfg.Remove(id) {
		jsonCodedError(w, http.StatusNotFound, skinCodeNoDocument, "no saved skin has the id "+id)
		return
	}
	if status, err := s.saveConfigStrict(); err != nil {
		*cfg = before
		jsonCodedError(w, status, skinCodeNoDocument, "failed to delete the skin: "+err.Error())
		return
	}
	s.auditFromRequest(r, "skin_deleted", auditDetail("skin", id), "")
	jsonResponse(w, map[string]any{"ok": true, "deleted": id})
}

func (s *Server) handleSkinSchema(w http.ResponseWriter, r *http.Request) {
	schemaJSON, err := skin.SchemaJSON()
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/schema+json; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=300")
	_, _ = w.Write(schemaJSON)
}

// maxAuthoringPromptBytes bounds the prompt contract a person copies into
// their own agent. The contract is fixed text; this is a test-visible guard.
const maxAuthoringPromptBytes = 4096

// skinAuthoringPrompt is the bounded contract people hand their own agent
// (Bob, Claude, Copilot, Antigravity). It names the schema, the limits and
// the exact output shape, and asks for nothing else.
func skinAuthoringPrompt() string {
	return fmt.Sprintf(`Draft one Hive skin document as JSON. Return only the JSON object, with no prose and no code fence.

apiVersion: %s
kind: Skin
metadata: id "<github-login>/<slug>", name, version "1.0.0", license "CC-BY-4.0", surfaces ["spoke"]
spec.theme: base is a built-in theme id such as hive, nord or cyberpunk; tokens is an object of allowed CSS custom properties such as --brand, --surface-0 or --text; fonts.ui and fonts.mono are font stacks.
spec.feel: density compact|cozy|roomy, corners sharp|soft|round, shadows flat|soft|deep, motion none|subtle|full, type_scale 0.85 to 1.4.
spec.layouts.spoke: one block each for base, phone, tablet and desktop. Each block may set order (dashboard section ids), hide, collapse, only, spans, regions and widgets. Colours and fonts are shared by every device; only layout differs.
spec.layouts.spoke.<device>.widgets: keys such as "overview.kpis" with tiles, chart sparkline|bars|line|donut|table and range 24h|7d|14d|30d.
spec.charts: defaults slots series|share|gauge|distribution, a palette of --chart-1..--chart-8, gridlines none|subtle|strong, curve linear|monotone|step.
Limits: at most 1 MiB total, 32 KiB custom CSS, 16 assets, selectors at most 4 levels deep. Never hide overview-section, notices, security prompts, help or work waiting on the viewer. Never include scripts.

The full JSON Schema is served at /api/skins/schema. The person pastes your JSON into Hive's Skin Studio, which validates it and shows the coded problems before anything is applied.`, skin.APIVersion)
}

func (s *Server) handleSkinAuthoring(w http.ResponseWriter, r *http.Request) {
	prompt := skinAuthoringPrompt()
	if len(prompt) > maxAuthoringPromptBytes {
		prompt = prompt[:maxAuthoringPromptBytes]
	}
	schemaJSON, err := skin.SchemaJSON()
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var schemaDoc any
	_ = json.Unmarshal(schemaJSON, &schemaDoc)
	jsonResponse(w, map[string]any{
		"api_version": skin.APIVersion,
		"prompt":      prompt,
		"schema":      schemaDoc,
		"limits": map[string]any{
			"bundle_bytes":       skin.MaxBundleBytes,
			"custom_css_bytes":   skin.MaxCustomCSSBytes,
			"assets":             skin.MaxAssets,
			"asset_bytes":        skin.MaxAssetBytes,
			"selector_depth":     skin.MaxSelectorDepth,
			"type_scale_min":     skin.MinTypeScale,
			"type_scale_max":     skin.MaxTypeScale,
			"widgets_per_layout": skin.MaxWidgetsPerLayout,
		},
	})
}

// savedSkinItems is the saved-document half of the GET /api/skins catalogue
// (api_skin.go owns the route and the built-in half).
func (s *Server) savedSkinItems(surface string) []skinListItem {
	cfg, ok := s.skinsConfig()
	if !ok {
		return nil
	}
	out := make([]skinListItem, 0, len(cfg.Documents))
	for i := range cfg.Documents {
		doc := &cfg.Documents[i]
		if !doc.HasSurface(surface) {
			continue
		}
		item := skinListItem{
			ID:          doc.Metadata.ID,
			Version:     doc.Metadata.Version,
			Name:        doc.Metadata.Name,
			Description: doc.Metadata.Description,
			Author:      doc.Metadata.Author,
			License:     doc.Metadata.License,
			Swatches:    skinSwatches(doc),
			Surfaces:    doc.Metadata.Surfaces,
			Digest:      doc.Digest,
			Source:      "saved",
		}
		if err := skin.Validate(doc); err != nil {
			item.Valid = false
			item.Problems = skinProblems(err)
		} else {
			item.Valid = true
			if item.Digest == "" {
				item.Digest, _ = skin.Digest(doc)
			}
		}
		out = append(out, item)
	}
	return out
}

func (s *Server) registerSkinRoutes() {
	s.mux.HandleFunc("GET /api/skins/schema", s.handleSkinSchema)
	s.mux.HandleFunc("GET /api/skins/authoring", s.handleSkinAuthoring)
	s.mux.HandleFunc("GET /api/skins/document", s.handleSkinGet)
	s.mux.HandleFunc("POST /api/skins/preview", s.handleSkinsPreview)
	s.mux.HandleFunc("POST /api/skins", s.handleSkinSave)
	s.mux.HandleFunc("PUT /api/skins/selection", s.handleSkinSelectionPut)
	s.mux.HandleFunc("POST /api/skins/palette", s.handleSkinPaletteImport)
	s.mux.HandleFunc("POST /api/skins/dtcg", s.handleSkinDTCGImport)
	s.mux.HandleFunc("DELETE /api/skins/document", s.handleSkinDocumentDelete)
}
