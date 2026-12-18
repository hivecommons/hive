package dashboard

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/inbox"
	"github.com/hivecommons/hive/pkg/knowledge"
)

// Public knowledge MCP endpoint (#10615).
//
// A hive owner can flip HIVE_PUBLIC_KNOWLEDGE on to let ANY external agent
// (Goose, Claude, Copilot, a curl loop) read this hive's operational knowledge
// over a Model Context Protocol endpoint with no hub session, dashboard token,
// or contributor registration. The surface is strictly read-only: the only
// JSON-RPC methods served are the MCP handshake plus tools/list and
// tools/call, and the only tools are search/get/export. There is no code path
// from this handler to CreateFact/UpdateFact/DeleteFact or any vault mutation,
// so an anonymous caller can never overwrite a knowledge base.
//
// Default is OFF and the endpoint 404s. isPublicPath and the hub's
// publicExactPaths admit /mcp/knowledge past authentication only so this
// handler can run its own fail-closed check; they do not weaken anything else.

const (
	// publicKnowledgeMCPPath is the spoke endpoint external agents connect to.
	publicKnowledgeMCPPath = "/mcp/knowledge"

	// publicKnowledgeEnabledEnv is the legacy env owner switch. Same spelling
	// as HIVE_METRICS_ENABLED: 1|true|yes|on. It is the fallback when no
	// dashboard setting is saved.
	publicKnowledgeEnabledEnv = "HIVE_PUBLIC_KNOWLEDGE"

	// publicKnowledgeTagsEnv optionally narrows the public projection to facts
	// carrying at least one of the listed (comma-separated) tags. Empty means
	// every fact of a public type is exposed.
	publicKnowledgeTagsEnv = "HIVE_PUBLIC_KNOWLEDGE_TAGS"

	// mcpProtocolVersion is the MCP spec revision this endpoint speaks. The
	// 2025-06-18 revision dropped JSON-RPC batching, which this endpoint does
	// not implement (a batch array is answered with -32600).
	mcpProtocolVersion = "2025-06-18"

	// publicKnowledgeDefaultLimit / MaxLimit bound knowledge_search results so
	// an anonymous caller cannot pull the whole base one query at a time
	// faster than knowledge_export already allows.
	publicKnowledgeDefaultLimit = 10
	publicKnowledgeMaxLimit     = 50

	// publicKnowledgeOverfetch is how many ranked hits are pulled from the
	// stores before the public filter runs. Stores rank across ALL types, so
	// a hive heavy in private decision/idea facts could otherwise fill the
	// window with facts the filter then drops and starve the result set.
	publicKnowledgeOverfetch = publicKnowledgeMaxLimit * 10

	// publicKnowledgeMaxBodyBytes caps a JSON-RPC request body.
	publicKnowledgeMaxBodyBytes = 64 << 10

	// JSON-RPC 2.0 error codes.
	jsonRPCParseError     = -32700
	jsonRPCInvalidRequest = -32600
	jsonRPCMethodNotFound = -32601
	jsonRPCInvalidParams  = -32602
)

// publicKnowledgeTypes is the allow-list of fact types that leave the hive
// through the public endpoint. Operational knowledge only — ideation and
// governance types (idea, vision, constitution, requirement, constraint,
// stakeholder, decision) describe the project's internal direction and stay
// behind authentication.
var publicKnowledgeTypes = map[string]struct{}{
	"pattern":       {},
	"gotcha":        {},
	"regression":    {},
	"test_scaffold": {},
	"integration":   {},
	"coverage_rule": {},
	"general":       {},
	"":              {}, // untyped facts render under "general"
}

// publicKnowledgeTypeOrder fixes section order in knowledge_export output.
var publicKnowledgeTypeOrder = []string{
	"pattern", "gotcha", "regression", "coverage_rule", "test_scaffold", "integration", "general",
}

var publicKnowledgeTypeLabels = map[string]string{
	"pattern":       "Patterns",
	"gotcha":        "Gotchas",
	"regression":    "Regressions",
	"test_scaffold": "Test Scaffolds",
	"integration":   "Integration",
	"coverage_rule": "Coverage Rules",
	"general":       "General",
}

// publicKnowledgeEnabled reports whether the env fallback opens the read-only
// knowledge endpoint. Server methods layer the dashboard setting above it.
func publicKnowledgeEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(publicKnowledgeEnabledEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func publicKnowledgeEnabledFromEnv() bool {
	return publicKnowledgeEnabled()
}

// publicKnowledgeTags returns the lower-cased env tag allow-list, or nil for "all".
func publicKnowledgeTags() []string {
	return normalizePublicKnowledgeTags(strings.Split(strings.TrimSpace(os.Getenv(publicKnowledgeTagsEnv)), ","))
}

func normalizePublicKnowledgeTags(rawTags []string) []string {
	var tags []string
	seen := map[string]struct{}{}
	for _, t := range rawTags {
		if t = strings.ToLower(strings.TrimSpace(t)); t != "" {
			if _, ok := seen[t]; ok {
				continue
			}
			seen[t] = struct{}{}
			tags = append(tags, t)
		}
	}
	return tags
}

type publicKnowledgeSettingResponse struct {
	Enabled  bool     `json:"enabled"`
	Tags     []string `json:"tags"`
	Source   string   `json:"source"`
	Endpoint string   `json:"endpoint"`
	URL      string   `json:"url,omitempty"`
}

func (s *Server) publicKnowledgeSetting() (enabled bool, tags []string, source string) {
	if s != nil && s.deps != nil && s.deps.Config != nil && s.deps.Config.Knowledge.Public.Enabled != nil {
		return *s.deps.Config.Knowledge.Public.Enabled, normalizePublicKnowledgeTags(s.deps.Config.Knowledge.Public.Tags), "setting"
	}
	return publicKnowledgeEnabledFromEnv(), publicKnowledgeTags(), "env"
}

func (s *Server) publicKnowledgeEnabled() bool {
	enabled, _, _ := s.publicKnowledgeSetting()
	return enabled
}

func (s *Server) publicKnowledgeTags() []string {
	_, tags, _ := s.publicKnowledgeSetting()
	return tags
}

// publicKnowledgeURL is the address the owner copies from Settings to hand
// to readers: dashboard.public_url when the operator set one, else the
// X-Forwarded-Host or Host the request arrived with. A loopback host is used
// only when the browser itself was on it (publicKnowledgeBrowserOnHost): the
// Node proxy forwards with changeOrigin and no forwarded host, so a browser
// that came through it arrives with the Go API's own 127.0.0.1 address as
// Host. When the real address is unknown the URL is empty and the page shows
// the path alone.
func publicKnowledgeURL(publicURL string, r *http.Request) string {
	if v := strings.TrimSpace(publicURL); v != "" {
		return strings.TrimRight(v, "/") + publicKnowledgeMCPPath
	}
	if r == nil {
		return ""
	}
	host := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
	if host == "" {
		host = r.Host
	}
	if host == "" || (publicKnowledgeLoopbackHost(host) && !publicKnowledgeBrowserOnHost(r, host)) {
		return ""
	}
	scheme := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if scheme == "" {
		scheme = strings.TrimSpace(r.Header.Get("X-Forwarded-Protocol"))
	}
	if scheme == "" {
		if r.TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}
	return (&url.URL{Scheme: scheme, Host: host, Path: publicKnowledgeMCPPath}).String()
}

func (s *Server) publicKnowledgeSettingResponse(r *http.Request) publicKnowledgeSettingResponse {
	enabled, tags, source := s.publicKnowledgeSetting()
	if tags == nil {
		tags = []string{}
	}
	publicURL := ""
	if s != nil && s.deps != nil && s.deps.Config != nil {
		publicURL = s.deps.Config.Dashboard.PublicURL
	}
	return publicKnowledgeSettingResponse{
		Enabled:  enabled,
		Tags:     tags,
		Source:   source,
		Endpoint: publicKnowledgeMCPPath,
		URL:      publicKnowledgeURL(publicURL, r),
	}
}

func (s *Server) handlePublicKnowledgeGet(w http.ResponseWriter, r *http.Request) {
	jsonResponse(w, s.publicKnowledgeSettingResponse(r))
}

func (s *Server) handlePublicKnowledgePut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var body struct {
		Enabled bool     `json:"enabled"`
		Tags    []string `json:"tags"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	enabled := body.Enabled
	tags := normalizePublicKnowledgeTags(body.Tags)
	s.deps.Config.Knowledge.Public.Enabled = &enabled
	s.deps.Config.Knowledge.Public.Tags = tags
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after public knowledge toggle", "error", err)
	}
	s.auditFromRequest(r, "public_knowledge_toggle", auditDetail("enabled", fmt.Sprintf("%v", enabled), "tags", strings.Join(tags, ",")), "")
	s.refreshAndPersist()
	jsonResponse(w, s.publicKnowledgeSettingResponse(r))
}

// publicFact is the outward projection of a knowledge.Fact. Sources (PR,
// comment, author), usage counters, confidence reasoning, and lifecycle
// phase are deliberately absent.
type publicFact struct {
	Slug       string   `json:"slug"`
	Title      string   `json:"title"`
	Type       string   `json:"type"`
	Body       string   `json:"body"`
	Confidence float64  `json:"confidence,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Related    []string `json:"related,omitempty"`
}

// toPublicFact projects f. Related is filtered against publicSlugs so a public
// fact cannot disclose the (often descriptive) slug of a private one.
func toPublicFact(f knowledge.Fact, publicSlugs map[string]struct{}) publicFact {
	t := string(f.Type)
	if t == "" {
		t = "general"
	}
	pf := publicFact{Slug: f.Slug, Title: f.Title, Type: t, Body: f.Body, Tags: f.Tags}
	for _, r := range f.Related {
		if _, ok := publicSlugs[r]; ok {
			pf.Related = append(pf.Related, r)
		}
	}
	if f.ConfidenceScored {
		pf.Confidence = f.Confidence
	}
	return pf
}

// publicListing returns every public fact (snippet bodies, as the stores list
// them) plus the set of their slugs. It is the authority for "is this slug
// public" used by every tool.
func (s *Server) publicListing(tags []string) ([]knowledge.Fact, map[string]struct{}) {
	all := publicKnowledgeFilter(s.deps.Knowledge.SearchAllWithVaults(s.deps.Ctx, "", "", 0), tags)
	// The public projection has no dashboard identity, so every Inbox-backed
	// fact is invisible to it: an Inbox item is never public knowledge.
	if len(all) > 0 && s.deps.Inbox != nil {
		// Fail closed: an inbox read error withholds every fact from the
		// public projection rather than guessing which ones are inbox-backed.
		hidden, resolved := s.inboxHiddenFactSlugsForViewer(inbox.Viewer{}, "", s.deps.Ctx)
		all = factsAfterInboxHidden(all, hidden, resolved)
	}
	slugs := make(map[string]struct{}, len(all))
	for _, f := range all {
		slugs[f.Slug] = struct{}{}
	}
	return all, slugs
}

// withFullBody re-reads f by slug so callers get the complete body rather
// than the ~200-rune snippet store listings carry. Slugs are unique only
// inside one store, so the read can return ANOTHER store's copy of the slug:
// what came back must pass the same publicKnowledgeFilter as the listing, and
// be the copy that was listed, before any of it is served. Falls back to f
// unchanged otherwise, or when the read fails.
func (s *Server) withFullBody(f knowledge.Fact, tags []string) knowledge.Fact {
	full, err := s.deps.Knowledge.ReadEntry(s.deps.Ctx, f.Slug)
	if err != nil || full == nil || full.Slug != f.Slug {
		return f
	}
	if len(publicKnowledgeFilter([]knowledge.Fact{*full}, tags)) == 0 {
		return f
	}
	// A public copy from another store is still not this entry's text. File
	// stores stamp listings and reads alike with the page's size and
	// modification time, so a copy that differs in either is not the one the
	// listing carried. Wiki layers stamp neither, so this is a no-op there.
	if full.BodySize != f.BodySize || !full.Updated.Equal(f.Updated) {
		return f
	}
	out := *full
	// Preserve listing-derived fields the page read does not carry.
	if len(out.Related) == 0 {
		out.Related = f.Related
	}
	if len(out.Tags) == 0 {
		out.Tags = f.Tags
	}
	return out
}

// publicKnowledgeFilter keeps only facts of a public type that match the tag
// allow-list (if any). It is the single choke point every tool goes through.
func publicKnowledgeFilter(facts []knowledge.Fact, tags []string) []knowledge.Fact {
	out := make([]knowledge.Fact, 0, len(facts))
	for _, f := range facts {
		if _, ok := publicKnowledgeTypes[string(f.Type)]; !ok {
			continue
		}
		if len(tags) > 0 && !factHasAnyTag(f, tags) {
			continue
		}
		// Only approved (current) knowledge is ever published (#11102).
		if f.EffectiveState() != knowledge.StateApproved {
			continue
		}
		out = append(out, f)
	}
	return out
}

func factHasAnyTag(f knowledge.Fact, tags []string) bool {
	for _, have := range f.Tags {
		have = strings.ToLower(have)
		for _, want := range tags {
			if have == want {
				return true
			}
		}
	}
	return false
}

// renderPublicKnowledgeMarkdown is the knowledge_export body. It mirrors the
// authenticated /api/knowledge/export layout but only over the public
// projection, and sorts deterministically so unchanged knowledge yields an
// identical document.
func renderPublicKnowledgeMarkdown(facts []knowledge.Fact) string {
	grouped := make(map[string][]knowledge.Fact)
	for _, f := range facts {
		t := string(f.Type)
		if t == "" {
			t = "general"
		}
		grouped[t] = append(grouped[t], f)
	}

	var sb strings.Builder
	sb.WriteString("# Hive Public Knowledge\n\n")
	sb.WriteString("This document is auto-generated from a hive knowledge base and served read-only.\n")
	sb.WriteString("It refreshes as the hive learns — do not edit manually.\n\n")

	for _, t := range publicKnowledgeTypeOrder {
		ff := grouped[t]
		if len(ff) == 0 {
			continue
		}
		sortFactsStable(ff)
		label := publicKnowledgeTypeLabels[t]
		if label == "" {
			label = titleCaseWords(t)
		}
		sb.WriteString("## " + label + "\n\n")
		for _, f := range ff {
			sb.WriteString("### " + f.Title + "\n\n")
			if f.Body != "" {
				sb.WriteString(f.Body + "\n\n")
			}
			if len(f.Tags) > 0 {
				sb.WriteString("Tags: " + strings.Join(f.Tags, ", ") + "\n\n")
			}
		}
	}
	return sb.String()
}

// --- JSON-RPC / MCP wire types -------------------------------------------

type jsonRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type jsonRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  interface{}     `json:"result,omitempty"`
	Error   *jsonRPCError   `json:"error,omitempty"`
}

type mcpToolDef struct {
	Name        string      `json:"name"`
	Description string      `json:"description"`
	InputSchema interface{} `json:"inputSchema"`
	Annotations interface{} `json:"annotations,omitempty"`
}

type mcpContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpToolResult struct {
	Content []mcpContent `json:"content"`
	IsError bool         `json:"isError,omitempty"`
}

// mcpReadOnlyAnnotations tells MCP clients every tool here is safe to call
// without confirmation: it neither mutates nor reaches outside the hive.
var mcpReadOnlyAnnotations = map[string]interface{}{
	"readOnlyHint":    true,
	"destructiveHint": false,
	"idempotentHint":  true,
	"openWorldHint":   false,
}

func publicKnowledgeToolDefs() []mcpToolDef {
	return []mcpToolDef{
		{
			Name:        "knowledge_search",
			Description: "Search this hive's public operational knowledge (patterns, gotchas, regressions, integrations) by free-text query. Returns matching facts as JSON.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"query": map[string]interface{}{"type": "string", "description": "Free-text search query."},
					"type":  map[string]interface{}{"type": "string", "description": "Optional fact type filter: pattern, gotcha, regression, test_scaffold, integration, coverage_rule, general."},
					"limit": map[string]interface{}{"type": "integer", "description": fmt.Sprintf("Max results (default %d, max %d).", publicKnowledgeDefaultLimit, publicKnowledgeMaxLimit)},
				},
				"required": []string{"query"},
			},
			Annotations: mcpReadOnlyAnnotations,
		},
		{
			Name:        "knowledge_toc",
			Description: fmt.Sprintf("List a compact, capped table of contents of this hive's public knowledge (id, title, type, layer, repo, tags, status, updated, size) without bodies. Pick an id and read it in full with knowledge_get. Default %d entries, max %d.", knowledge.DefaultTOCLimit, knowledge.MaxTOCLimit),
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"type":  map[string]interface{}{"type": "string", "description": "Optional fact type filter."},
					"repo":  map[string]interface{}{"type": "string", "description": "Optional repository (owner/name); org-wide entries are always included."},
					"limit": map[string]interface{}{"type": "integer", "description": fmt.Sprintf("Max entries (default %d, max %d).", knowledge.DefaultTOCLimit, knowledge.MaxTOCLimit)},
				},
			},
			Annotations: mcpReadOnlyAnnotations,
		},
		{
			Name:        "knowledge_get",
			Description: "Fetch a single public knowledge fact by slug (as returned by knowledge_search).",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"slug": map[string]interface{}{"type": "string", "description": "Fact slug."},
				},
				"required": []string{"slug"},
			},
			Annotations: mcpReadOnlyAnnotations,
		},
		{
			Name:        "knowledge_export",
			Description: "Export the entire public knowledge base as a single Markdown document, grouped by fact type.",
			InputSchema: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{},
			},
			Annotations: mcpReadOnlyAnnotations,
		},
	}
}

// handlePublicKnowledgeMCP serves POST /mcp/knowledge. It is the ONLY
// anonymous entry point into knowledge and fails closed when the owner setting
// is off, regardless of what the auth middleware admitted.
func (s *Server) handlePublicKnowledgeMCP(w http.ResponseWriter, r *http.Request) {
	if !s.publicKnowledgeEnabled() {
		http.NotFound(w, r)
		return
	}
	// The route takes GET (and so HEAD) as well as POST so that this can
	// refuse it. Left to the mux, a GET matched Start()'s "GET /" and came back
	// 404 from the static file server, where an MCP client that probes for an
	// event stream expects 405. The mux still answers the other verbs 405
	// itself; a method-less pattern is not an option, it conflicts with "GET /".
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, publicKnowledgeMaxBodyBytes+1))
	if err != nil || len(body) > publicKnowledgeMaxBodyBytes {
		writeJSONRPC(w, http.StatusRequestEntityTooLarge, jsonRPCResponse{JSONRPC: "2.0", ID: nullID, Error: &jsonRPCError{Code: jsonRPCInvalidRequest, Message: "request body too large"}})
		return
	}

	if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '[' {
		writeJSONRPC(w, http.StatusBadRequest, jsonRPCResponse{JSONRPC: "2.0", ID: nullID, Error: &jsonRPCError{Code: jsonRPCInvalidRequest, Message: "JSON-RPC batch requests are not supported; send one request per POST"}})
		return
	}

	var req jsonRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSONRPC(w, http.StatusBadRequest, jsonRPCResponse{JSONRPC: "2.0", ID: nullID, Error: &jsonRPCError{Code: jsonRPCParseError, Message: "invalid JSON"}})
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		writeJSONRPC(w, http.StatusBadRequest, jsonRPCResponse{JSONRPC: "2.0", ID: idOrNull(req.ID), Error: &jsonRPCError{Code: jsonRPCInvalidRequest, Message: "expected JSON-RPC 2.0 request with a method"}})
		return
	}

	// Notifications carry no id and get no body (MCP Streamable HTTP: 202).
	if strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	resp := jsonRPCResponse{JSONRPC: "2.0", ID: idOrNull(req.ID)}
	switch req.Method {
	case "initialize":
		resp.Result = map[string]interface{}{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]interface{}{"tools": map[string]interface{}{"listChanged": false}},
			"serverInfo":      map[string]interface{}{"name": "hive-public-knowledge", "version": "1"},
			"instructions":    "Read-only access to this hive's operational knowledge. Use knowledge_search for targeted lookups and knowledge_export for the full Markdown document.",
		}
	case "ping":
		resp.Result = map[string]interface{}{}
	case "tools/list":
		resp.Result = map[string]interface{}{"tools": publicKnowledgeToolDefs()}
	case "tools/call":
		result, rpcErr := s.callPublicKnowledgeTool(r, req.Params)
		if rpcErr != nil {
			resp.Error = rpcErr
		} else {
			resp.Result = result
		}
	default:
		resp.Error = &jsonRPCError{Code: jsonRPCMethodNotFound, Message: "method not found: " + req.Method}
	}
	writeJSONRPC(w, http.StatusOK, resp)
}

var nullID = json.RawMessage("null")

func idOrNull(id json.RawMessage) json.RawMessage {
	if len(id) == 0 {
		return nullID
	}
	return id
}

func writeJSONRPC(w http.ResponseWriter, status int, resp jsonRPCResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
}

type mcpToolCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// callPublicKnowledgeTool dispatches tools/call. Unknown tool names are a
// JSON-RPC invalid-params error; tool-level problems (fact not found) come
// back as isError results per the MCP spec so the model can recover.
func (s *Server) callPublicKnowledgeTool(r *http.Request, raw json.RawMessage) (interface{}, *jsonRPCError) {
	var params mcpToolCallParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, &jsonRPCError{Code: jsonRPCInvalidParams, Message: "invalid tools/call params"}
		}
	}
	if !s.ensureKnowledge() {
		return toolText("Knowledge base not available."), nil
	}
	tags := s.publicKnowledgeTags()

	switch params.Name {
	case "knowledge_search":
		var args struct {
			Query string      `json:"query"`
			Type  string      `json:"type"`
			Limit wholeNumber `json:"limit"`
		}
		if len(params.Arguments) > 0 {
			if err := json.Unmarshal(params.Arguments, &args); err != nil {
				return nil, &jsonRPCError{Code: jsonRPCInvalidParams, Message: "invalid knowledge_search arguments"}
			}
		}
		args.Query = strings.TrimSpace(args.Query)
		if args.Query == "" {
			return nil, &jsonRPCError{Code: jsonRPCInvalidParams, Message: "query is required"}
		}
		if _, ok := publicKnowledgeTypes[args.Type]; !ok {
			return toolError(fmt.Sprintf("type %q is not a public fact type", args.Type)), nil
		}
		limit := int(args.Limit)
		if limit <= 0 {
			limit = publicKnowledgeDefaultLimit
		}
		if limit > publicKnowledgeMaxLimit {
			limit = publicKnowledgeMaxLimit
		}
		_, publicSlugs := s.publicListing(tags)
		facts := publicKnowledgeFilter(s.deps.Knowledge.SearchAllWithVaults(s.deps.Ctx, args.Query, args.Type, publicKnowledgeOverfetch), tags)
		out := make([]publicFact, 0, limit)
		for _, f := range facts {
			if len(out) >= limit {
				break
			}
			// Vault/git-source stores ignore the type argument; enforce it here
			// so the advertised filter holds for every source.
			if args.Type != "" && publicTypeName(f.Type) != args.Type {
				continue
			}
			if _, ok := publicSlugs[f.Slug]; !ok {
				continue
			}
			out = append(out, toPublicFact(s.withFullBody(f, tags), publicSlugs))
		}
		return toolJSON(map[string]interface{}{"query": args.Query, "count": len(out), "results": out})

	case "knowledge_toc":
		var args struct {
			Type  string      `json:"type"`
			Repo  string      `json:"repo"`
			Limit wholeNumber `json:"limit"`
		}
		if len(params.Arguments) > 0 {
			if err := json.Unmarshal(params.Arguments, &args); err != nil {
				return nil, &jsonRPCError{Code: jsonRPCInvalidParams, Message: "invalid knowledge_toc arguments"}
			}
		}
		if _, ok := publicKnowledgeTypes[args.Type]; !ok {
			return toolError(fmt.Sprintf("type %q is not a public fact type", args.Type)), nil
		}
		scope := knowledge.TOCScope{Repos: splitCSV(args.Repo)}
		if args.Type != "" {
			scope.Types = []string{args.Type}
		}
		if args.Type == "general" {
			// An untyped fact is listed as "general" (tocEntry), so asking
			// for that type has to match the empty type as well.
			scope.Types = append(scope.Types, "")
		}
		all, _ := s.publicListing(tags)
		toc := knowledge.BuildTOC(all, scope, int(args.Limit))
		// Source URLs are not part of the public projection.
		for i := range toc.Entries {
			toc.Entries[i].Source = ""
		}
		return toolJSON(toc)

	case "knowledge_get":
		var args struct {
			Slug string `json:"slug"`
		}
		if len(params.Arguments) > 0 {
			if err := json.Unmarshal(params.Arguments, &args); err != nil {
				return nil, &jsonRPCError{Code: jsonRPCInvalidParams, Message: "invalid knowledge_get arguments"}
			}
		}
		args.Slug = strings.TrimSpace(args.Slug)
		if args.Slug == "" {
			return nil, &jsonRPCError{Code: jsonRPCInvalidParams, Message: "slug is required"}
		}
		// Resolve through the same filtered listing search uses so a private
		// fact can never be fetched by guessing its slug.
		all, publicSlugs := s.publicListing(tags)
		for _, f := range all {
			if f.Slug == args.Slug {
				return toolJSON(toPublicFact(s.withFullBody(f, tags), publicSlugs))
			}
		}
		return toolError("fact not found: " + args.Slug), nil

	case "knowledge_export":
		all, _ := s.publicListing(tags)
		for i := range all {
			all[i] = s.withFullBody(all[i], tags)
		}
		md := renderPublicKnowledgeMarkdown(all)
		sum := sha256.Sum256([]byte(md))
		return map[string]interface{}{
			"content": []mcpContent{{Type: "text", Text: md}},
			"_meta":   map[string]interface{}{"etag": fmt.Sprintf(`"%x"`, sum), "facts": len(all)},
		}, nil

	case "":
		return nil, &jsonRPCError{Code: jsonRPCInvalidParams, Message: "tool name is required"}
	default:
		return nil, &jsonRPCError{Code: jsonRPCInvalidParams, Message: "unknown tool: " + params.Name}
	}
}

// wholeNumber is an integer tool argument. It also accepts the same value
// written as a float (5.0, 1e1): the tool schemas declare limit an integer,
// to JSON Schema 5.0 is one, and a client whose stack makes every number a
// float sends that form. Decoding straight into an int refused it as invalid
// arguments. A fractional or non-numeric value is still refused, and so is
// one outside the 64-bit integer range, which an int never took either.
type wholeNumber int

// wholeNumberMax is what a larger whole value is stored as. Every limit is
// clamped far below it, so the value keeps its meaning and the conversion
// from float64 stays exact and in range on every platform.
const wholeNumberMax = 1 << 30

func (n *wholeNumber) UnmarshalJSON(b []byte) error {
	var f float64
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	if f != math.Trunc(f) || math.Abs(f) >= 1<<63 {
		return fmt.Errorf("%s is not a whole number", b)
	}
	*n = wholeNumber(math.Max(-wholeNumberMax, math.Min(wholeNumberMax, f)))
	return nil
}

// publicTypeName normalises the empty type to "general" for comparisons.
func publicTypeName(t knowledge.FactType) string {
	if t == "" {
		return "general"
	}
	return string(t)
}

func toolText(text string) mcpToolResult {
	return mcpToolResult{Content: []mcpContent{{Type: "text", Text: text}}}
}

func toolError(text string) mcpToolResult {
	return mcpToolResult{Content: []mcpContent{{Type: "text", Text: text}}, IsError: true}
}

func toolJSON(v interface{}) (interface{}, *jsonRPCError) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return toolError("failed to encode result"), nil
	}
	return toolText(string(b)), nil
}

// publicKnowledgeTypeList is exported for docs/tests: the sorted public types.
func publicKnowledgeTypeList() []string {
	out := make([]string, 0, len(publicKnowledgeTypes))
	for t := range publicKnowledgeTypes {
		if t != "" {
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}
