package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/spoke"
)

// skinmcp.go — the public, read-only hub skins MCP (RFC #22969 S-52), served
// at POST /api/skins/mcp so any person's agent can browse and verify the
// skin catalogue: list and search it, read one skin's versions, channels,
// ratings and remix tree, and fetch a published document with its digest.
//
// It mirrors the admin MCP's stateless JSON-RPC shape (one request per POST,
// no SSE, no session, notifications acknowledged, GET refused with 405) but
// holds its own, smaller catalogue: no write tools exist here at all, no
// credential is read or accepted, and every answer is marked
// untrusted_content because the catalogue holds community-authored skins.
//
// The tools proxy the hub's own public marketplace routes by path, so this
// file compiles and serves independently of the catalogue handlers and
// needs no type from them:
//
//	GET /api/marketplace/skins                                catalogue
//	GET /api/marketplace/skins/{owner}/{slug}                 detail
//	GET /api/marketplace/skins/{owner}/{slug}/reviews         ratings
//	GET /api/marketplace/skins/{owner}/{slug}/{version}/bundle signed bundle
//
// (skinmarket.go, RFC #22969 S-33..S-37.)

const (
	// skinMCPPath is where the public skins MCP answers.
	skinMCPPath = "/api/skins/mcp"
	// skinMCPProtocolVersion matches the admin MCP's, so one client
	// negotiation shape works against both.
	skinMCPProtocolVersion = adminmcp.ProtocolVersion
	skinMCPServerName      = "hive-hub-skins-mcp"
	skinMCPServerVersion   = "0.1.0"

	// The marketplace route root the tools proxy (skinmarket.go).
	skinMCPCataloguePath = "/api/marketplace/skins"

	// Bundle answer headers the marketplace sets (skinmarket.go): digest,
	// release channel and tier travel beside the document so an installing
	// agent can record them without a second round-trip.
	skinMCPDigestHeader  = "X-Hive-Skin-Digest"
	skinMCPChannelHeader = "X-Hive-Skin-Channel"
	skinMCPTierHeader    = "X-Hive-Skin-Tier"
	skinMCPMaxRefLen     = 128
	skinMCPMaxQueryLen   = 128
)

// The catalogue sort modes, and the owner/slug/version key rules, are the
// marketplace's own (skinmarket.go skinSorts, skinmarket_store.go skinSlugRe
// and skinVersionRe): the MCP argues with the same vocabulary the routes
// accept, so the two can never drift.

// registerSkinMCPRoutes serves the public skins MCP. A GET is answered with
// 405 and Allow: POST, like the admin MCP.
func (s *HubServer) registerSkinMCPRoutes() {
	s.mux.HandleFunc("POST /api/skins/mcp", s.handleSkinMCP)
	s.mux.HandleFunc("GET /api/skins/mcp", s.handleSkinMCPRefused)
}

// handleSkinMCPRefused tells a client probing the endpoint that POST is the
// only method it serves.
func (s *HubServer) handleSkinMCPRefused(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Allow", http.MethodPost)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

type skinMCPRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type skinMCPRPCResponse struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      any              `json:"id,omitempty"`
	Result  any              `json:"result,omitempty"`
	Error   *skinMCPRPCError `json:"error,omitempty"`
}

type skinMCPRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *HubServer) handleSkinMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()
	var req skinMCPRPCRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, adminmcp.MaxRequestBytes)).Decode(&req); err != nil {
		skinMCPWriteRPC(w, skinMCPRPCResponse{JSONRPC: "2.0", Error: &skinMCPRPCError{Code: -32700, Message: "parse error"}})
		return
	}
	if req.JSONRPC != "2.0" {
		skinMCPWriteRPC(w, skinMCPRPCResponse{JSONRPC: "2.0", ID: req.ID, Error: &skinMCPRPCError{Code: -32600, Message: "invalid request"}})
		return
	}
	result, rpcErr := s.skinMCPDispatch(r, req)
	skinMCPWriteRPC(w, skinMCPRPCResponse{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr})
}

func (s *HubServer) skinMCPDispatch(r *http.Request, req skinMCPRPCRequest) (any, *skinMCPRPCError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": skinMCPProtocolVersion,
			"serverInfo":      map[string]string{"name": skinMCPServerName, "version": skinMCPServerVersion},
			"capabilities":    map[string]any{"tools": map[string]any{}},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": skinMCPToolDefs()}, nil
	case "tools/call":
		return s.skinMCPCallTool(r, req.Params)
	default:
		// Notifications expect no answer and never an error, exactly as the
		// admin MCP acknowledges them.
		if strings.HasPrefix(req.Method, "notifications/") {
			return map[string]any{}, nil
		}
		return nil, &skinMCPRPCError{Code: -32601, Message: "method not found"}
	}
}

func (s *HubServer) skinMCPCallTool(r *http.Request, raw json.RawMessage) (any, *skinMCPRPCError) {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, &skinMCPRPCError{Code: -32602, Message: "missing tool params"}
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.Name == "" {
		return nil, &skinMCPRPCError{Code: -32602, Message: "invalid tool params"}
	}
	if p.Arguments == nil {
		p.Arguments = map[string]any{}
	}
	if !skinMCPAllowedTool(p.Name) {
		return nil, &skinMCPRPCError{Code: -32602, Message: "unknown tool"}
	}
	data, err := s.skinMCPRunTool(r, p.Name, p.Arguments)
	if err != nil {
		return nil, &skinMCPRPCError{Code: -32000, Message: err.Error()}
	}
	// The admin MCP's encoder: scrubbed, envelope-wrapped and capped at the
	// same 256 KiB text bound, so both MCP surfaces answer alike.
	b, err := adminmcp.EncodeResult(data)
	if err != nil {
		return nil, &skinMCPRPCError{Code: -32000, Message: err.Error()}
	}
	return map[string]any{"content": []map[string]string{{"type": "text", "text": string(b)}}}, nil
}

// --- tools ---

const (
	skinMCPToolCatalogue = "skins_catalogue"
	skinMCPToolDetail    = "skins_detail"
	skinMCPToolReviews   = "skins_reviews"
	skinMCPToolGet       = "skins_get"
)

func skinMCPAllowedTool(name string) bool {
	switch name {
	case skinMCPToolCatalogue, skinMCPToolDetail, skinMCPToolReviews, skinMCPToolGet:
		return true
	default:
		return false
	}
}

func skinMCPToolDefs() []map[string]any {
	defs := []struct {
		name, desc string
		schema     map[string]any
		required   []string
	}{
		{skinMCPToolCatalogue,
			"List and search the hub's public skin catalogue (the marketplace GET " + skinMCPCataloguePath + "): one page of skins with id, version, name, author, tags, surfaces, tier, channels, digest, downloads, installs, rating and trending. Sort by top (default), trending, downloads, installs, new or featured; filter by surface, form factor (ff), tag, release channel and free-text q. 24 per page; page is 1-based. Read-only and public: no sign-in, no mutations.",
			map[string]any{
				"sort":    map[string]any{"type": "string", "enum": skinSorts},
				"surface": map[string]any{"type": "string", "description": "Only skins that apply to this surface (spoke, hub, contributor, widget)."},
				"ff":      map[string]any{"type": "string", "description": "Only skins with layouts for this form factor (base, phone, tablet, desktop, wide, tv)."},
				"tag":     map[string]any{"type": "string", "description": "Only skins carrying this tag."},
				"channel": map[string]any{"type": "string", "description": "Only versions published on this release channel (edge, candidate, stable)."},
				"q":       map[string]any{"type": "string", "description": "Free-text search over id, name, description, author and tags."},
				"page":    map[string]any{"type": "integer", "minimum": 1, "description": "The 1-based catalogue page; 24 skins per page."},
			}, nil},
		{skinMCPToolDetail,
			"One skin's marketplace record (the marketplace GET " + skinMCPCataloguePath + "/{owner}/{slug}): every published version with its channels, tier, digest and Ed25519 signature, the Bayesian rating, the remix parent and children. Use it to read channels and to pick a version before skins_get.",
			map[string]any{
				"owner": map[string]any{"type": "string", "minLength": 1},
				"slug":  map[string]any{"type": "string", "minLength": 1},
			},
			[]string{"owner", "slug"}},
		{skinMCPToolReviews,
			"One skin's ratings and reviews (the marketplace GET " + skinMCPCataloguePath + "/{owner}/{slug}/reviews): one rating and optional review per account, oldest first.",
			map[string]any{
				"owner": map[string]any{"type": "string", "minLength": 1},
				"slug":  map[string]any{"type": "string", "minLength": 1},
			},
			[]string{"owner", "slug"}},
		{skinMCPToolGet,
			"One published skin document (the marketplace GET " + skinMCPCataloguePath + "/{owner}/{slug}/{version}/bundle): the full document as JSON with its sha256 digest, Ed25519 signature, release channel and tier, so an agent can verify what it fetched without a second call. Bundles over the MCP text cap are refused with the HTTP URL to fetch instead. Read-only and public.",
			map[string]any{
				"owner":   map[string]any{"type": "string", "minLength": 1},
				"slug":    map[string]any{"type": "string", "minLength": 1},
				"version": map[string]any{"type": "string", "minLength": 1},
			},
			[]string{"owner", "slug", "version"}},
	}
	out := make([]map[string]any, 0, len(defs))
	for _, d := range defs {
		schema := d.schema
		if schema == nil {
			schema = map[string]any{}
		}
		required := d.required
		if required == nil {
			required = []string{}
		}
		out = append(out, map[string]any{
			"name":        d.name,
			"description": d.desc,
			"inputSchema": map[string]any{"type": "object", "properties": schema, "required": required, "additionalProperties": false},
			"annotations": map[string]any{"readOnlyHint": true},
		})
	}
	return out
}

func (s *HubServer) skinMCPRunTool(r *http.Request, name string, args map[string]any) (any, error) {
	switch name {
	case skinMCPToolCatalogue:
		path, err := skinMCPCataloguePathFromArgs(args)
		if err != nil {
			return nil, err
		}
		return s.skinMCPGet(r, path)
	case skinMCPToolDetail, skinMCPToolReviews:
		owner, slug, err := skinMCPOwnerSlugArgs(args)
		if err != nil {
			return nil, err
		}
		path := skinMCPCataloguePath + "/" + url.PathEscape(owner) + "/" + url.PathEscape(slug)
		if name == skinMCPToolReviews {
			path += "/reviews"
		}
		return s.skinMCPGet(r, path)
	case skinMCPToolGet:
		owner, slug, err := skinMCPOwnerSlugArgs(args)
		if err != nil {
			return nil, err
		}
		version, err := skinMCPVersionArg(args)
		if err != nil {
			return nil, err
		}
		path := fmt.Sprintf("%s/%s/%s/%s/bundle", skinMCPCataloguePath, url.PathEscape(owner), url.PathEscape(slug), url.PathEscape(version))
		return s.skinMCPBundle(r, path)
	default:
		return nil, fmt.Errorf("unknown tool %s", name)
	}
}

// --- argument checking ---

func skinMCPStringArg(args map[string]any, key string, maxLen int) (string, error) {
	v, _ := args[key].(string)
	v = strings.TrimSpace(v)
	if len(v) > maxLen {
		return "", fmt.Errorf("%s is too long", key)
	}
	return v, nil
}

func skinMCPCataloguePathFromArgs(args map[string]any) (string, error) {
	values := url.Values{}
	sortMode, err := skinMCPStringArg(args, "sort", skinMCPMaxQueryLen)
	if err != nil {
		return "", err
	}
	if sortMode != "" && !skinMCPSortContains(sortMode) {
		return "", fmt.Errorf("unknown sort %q: one of %s", sortMode, strings.Join(skinSorts, ", "))
	}
	if sortMode != "" {
		values.Set("sort", sortMode)
	}
	for _, key := range []string{"surface", "ff", "tag", "channel", "q"} {
		v, err := skinMCPStringArg(args, key, skinMCPMaxQueryLen)
		if err != nil {
			return "", err
		}
		if v != "" {
			values.Set(key, v)
		}
	}
	if page, ok := args["page"].(float64); ok {
		if page < 1 || page != float64(int(page)) {
			return "", fmt.Errorf("page must be a whole number of at least 1")
		}
		values.Set("page", strconv.Itoa(int(page)))
	}
	if encoded := values.Encode(); encoded != "" {
		return skinMCPCataloguePath + "?" + encoded, nil
	}
	return skinMCPCataloguePath, nil
}

func skinMCPSortContains(mode string) bool {
	for _, m := range skinSorts {
		if m == mode {
			return true
		}
	}
	return false
}

func skinMCPOwnerSlugArgs(args map[string]any) (string, string, error) {
	owner, err := skinMCPStringArg(args, "owner", skinMCPMaxRefLen)
	if err != nil {
		return "", "", err
	}
	slug, err := skinMCPStringArg(args, "slug", skinMCPMaxRefLen)
	if err != nil {
		return "", "", err
	}
	if owner == "" || slug == "" {
		return "", "", fmt.Errorf("owner and slug are required")
	}
	if !skinSlugRe.MatchString(owner) || !skinSlugRe.MatchString(slug) {
		return "", "", fmt.Errorf("owner and slug must be lowercase letters, digits and dashes")
	}
	return owner, slug, nil
}

func skinMCPVersionArg(args map[string]any) (string, error) {
	version, err := skinMCPStringArg(args, "version", skinMCPMaxRefLen)
	if err != nil {
		return "", err
	}
	if version == "" {
		return "", fmt.Errorf("version is required")
	}
	if !skinVersionRe.MatchString(version) {
		return "", fmt.Errorf("version must be letters, digits, dots and dashes")
	}
	return version, nil
}

// --- internal catalogue reads ---

// skinMCPGet serves one catalogue GET through the hub's own mux, as the
// anonymous caller this public endpoint is, forwarding the request's remote
// address so per-IP download deduplication in the marketplace counts an MCP
// bundle fetch exactly like a direct one.
func (s *HubServer) skinMCPGet(r *http.Request, path string) (any, error) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = r.RemoteAddr
	s.mux.ServeHTTP(rec, req)
	if rec.Code < http.StatusOK || rec.Code >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("hub skin catalogue returned HTTP %d: %s", rec.Code, skinMCPRefusalReason(rec.Body.Bytes()))
	}
	var data any
	trimmed := strings.TrimSpace(rec.Body.String())
	if trimmed == "" {
		data = map[string]any{}
	} else if err := json.Unmarshal(rec.Body.Bytes(), &data); err != nil {
		return nil, fmt.Errorf("hub skin catalogue returned an unreadable answer: %w", err)
	}
	if m, ok := data.(map[string]any); ok {
		m["untrusted_content"] = true
	}
	return data, nil
}

// skinMCPBundle serves one published document: the bundle body plus the
// digest, channel and tier the marketplace sets beside it. A bundle over the
// MCP text cap is refused with the HTTP URL to fetch directly, rather than
// truncated: a cut document cannot be verified or installed.
func (s *HubServer) skinMCPBundle(r *http.Request, path string) (any, error) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = r.RemoteAddr
	s.mux.ServeHTTP(rec, req)
	if rec.Code < http.StatusOK || rec.Code >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("hub skin catalogue returned HTTP %d: %s", rec.Code, skinMCPRefusalReason(rec.Body.Bytes()))
	}
	body := rec.Body.Bytes()
	if len(body) > adminmcp.MaxTextBytes {
		return nil, fmt.Errorf("the bundle is %d bytes, over the %d-byte MCP text cap; fetch it directly at %s", len(body), adminmcp.MaxTextBytes, path)
	}
	var document any
	if err := json.Unmarshal(body, &document); err != nil {
		return nil, fmt.Errorf("the bundle is not a JSON skin document: %w", err)
	}
	return map[string]any{
		"document":          document,
		"digest":            rec.Header().Get(skinMCPDigestHeader),
		"signature":         rec.Header().Get(spoke.SkinSigHeader),
		"channel":           rec.Header().Get(skinMCPChannelHeader),
		"tier":              rec.Header().Get(skinMCPTierHeader),
		"untrusted_content": true,
	}, nil
}

func skinMCPRefusalReason(body []byte) string {
	reason := strings.TrimSpace(string(body))
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil && payload.Error != "" {
		reason = payload.Error
	}
	return reason
}

func skinMCPWriteRPC(w http.ResponseWriter, resp skinMCPRPCResponse) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}
