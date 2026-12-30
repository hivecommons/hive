package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/config"
)

type dashboardAdminMCPProvider struct {
	server        *Server
	user          string
	role          string
	authorization string
	// ownerVerified is true only when this hive's own authentication marked
	// the outer request as a verified owner (dashboard token or verified
	// owner session); see adminMCPOwnerVerified.
	ownerVerified bool
	userAgent     string
}

// stdioBuildMaxLen caps the recorded build string so a hostile User-Agent
// cannot park a header-sized blob in /api/version (#12318).
const stdioBuildMaxLen = 64

// stdioBuildPattern is the shape hive-admin-mcp sends: <version>+<short sha>,
// where <short> is a 7-40 hex short SHA or the literal "unknown" (see
// cmd/hive-admin-mcp serverVersion).
var stdioBuildPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]*\+(?:[0-9a-fA-F]{7,40}|unknown)$`)

// parseStdioBuildFromUserAgent extracts the stdio client build from an incoming
// User-Agent header (#12318). Only `hive-admin-mcp/<version>+<short>` is
// recognised; anything else (including hivectl's default `hivectl/0.1`, which
// the regular CLI also sends to /api/status and /api/version) returns "" so it
// never overwrites a genuine sighting. The build must match stdioBuildPattern
// and fit in stdioBuildMaxLen bytes, or it is dropped.
func parseStdioBuildFromUserAgent(ua string) string {
	ua = strings.TrimSpace(ua)
	if !strings.HasPrefix(ua, "hive-admin-mcp/") {
		return ""
	}
	build := strings.TrimPrefix(ua, "hive-admin-mcp/")
	if i := strings.IndexAny(build, " \t"); i >= 0 {
		build = build[:i]
	}
	if build == "" || len(build) > stdioBuildMaxLen || !stdioBuildPattern.MatchString(build) {
		return ""
	}
	return build
}

func (s *Server) handleAdminMCP(w http.ResponseWriter, r *http.Request) {
	provider := dashboardAdminMCPProvider{
		server:        s,
		user:          r.Header.Get("X-Hive-User"),
		role:          r.Header.Get("X-Hive-Role"),
		authorization: r.Header.Get("Authorization"),
		ownerVerified: adminMCPOwnerVerified(r),
		userAgent:     r.Header.Get("User-Agent"),
	}
	adminmcp.NewHandler(provider,
		// Read per request, so the Settings → Channels switch takes effect on
		// the next call (write_confirm included) with no restart.
		adminmcp.WithLogger(s.logger),
		adminmcp.WithWritesEnabled(s.adminMCPWritesEnabled()),
		adminmcp.WithWritesUnavailable(s.adminMCPWritesUnavailableReason(provider)),
		adminmcp.WithActor(provider.user),
		adminmcp.WithPendingStore(adminmcp.NewFilePendingStore(adminMCPPendingPath())),
		adminmcp.WithHiveID("dashboard"),
	).ServeHTTP(w, r)
}

// adminMCPWritesUnavailableReason reports why a confirmed write could not
// succeed for this caller. A confirmed write runs as the identity this hive
// verified on the request (adminMCPWriteRequest), so it needs one, with a role
// that may change things; a read-only caller is told so up front instead of
// previewing a write every endpoint would refuse.
func (s *Server) adminMCPWritesUnavailableReason(p dashboardAdminMCPProvider) string {
	if strings.TrimSpace(p.user) == "" || strings.TrimSpace(p.role) == "" {
		if s.authToken == "" && !s.directRouteAuthzEnabled() {
			return ""
		}
		return "this request carries no identity the hive verified, so a confirmed write would have no one to run as"
	}
	if !config.RoleAtLeast(p.role, config.RoleReadWrite) {
		return "your role on this hive (" + p.role + ") is read-only, so changes are not allowed"
	}
	return ""
}

func (p dashboardAdminMCPProvider) Read(_ context.Context, tool string, args map[string]any) (any, error) {
	if p.server == nil {
		return nil, fmt.Errorf("%w: dashboard server unavailable", adminmcp.ErrForbidden)
	}
	if p.userAgent != "" {
		if build := parseStdioBuildFromUserAgent(p.userAgent); build != "" {
			p.server.RecordStdioBuild(build, time.Now().UTC())
		}
	}
	if path, matched, err := adminmcp.ACMMReadPath(tool, args); matched {
		if err != nil {
			return nil, err
		}
		return p.getVerified(tool, path, p.ownerVerified)
	}
	if tool == adminmcp.ToolReviewQueue {
		return adminmcp.ReadReviewQueue(func(path string) (any, error) { return p.get(tool, path) }, args)
	}
	if adminmcp.LogTool(tool) {
		// Log reads bound themselves (lines, bytes, scan work) and page with
		// next_cursor, so CapResult and the shared limit do not apply.
		path, err := adminmcp.LogReadPath(tool, args)
		if err != nil {
			return nil, err
		}
		return p.get(tool, path)
	}
	if adminmcp.DiagTool(tool) {
		return p.readDiag(tool, args)
	}
	if tool == adminmcp.ContributorModelExceptionStateRead || tool == adminmcp.ContributorModelExceptionRunsRead {
		path, err := adminmcp.ContributorModelExceptionReadPath(tool, args)
		if err != nil {
			return nil, err
		}
		return p.getVerified(tool, path, p.ownerVerified)
	}
	if tool == adminmcp.ToolContributorQueue || tool == adminmcp.ContributorQueueStateRead {
		// The Operations card's own GET, as the caller: its controls view
		// (the write previews' state read) answers owner/read-write only.
		path, err := adminmcp.ContributorQueueReadPath(tool, args)
		if err != nil {
			return nil, err
		}
		data, err := p.get(tool, path)
		if err != nil {
			return nil, err
		}
		return adminmcp.ContributorQueueReadResult(tool, data, args)
	}
	if tool == adminmcp.ToolLaunchCostRead {
		// The Cost card's "cost by work item" endpoint, as the caller. offset
		// and ref are checked first, and the tool asks for only the rows up
		// to the page it returns.
		path, err := adminmcp.LaunchCostReadPath(args)
		if err != nil {
			return nil, err
		}
		data, err := p.get(tool, path)
		if err != nil {
			return nil, err
		}
		return adminmcp.LaunchCostResult(data, args)
	}
	if tool == adminmcp.ToolSpendRead {
		// The Cost card's endpoints, as the caller: GET /api/cost, or with a
		// window GET /api/cost/agents. The window is checked first.
		path, err := adminmcp.SpendReadPath(args)
		if err != nil {
			return nil, err
		}
		data, err := p.get(tool, path)
		if err != nil {
			return nil, err
		}
		return adminmcp.CapResult(data, adminmcp.LimitFromArgs(args)), nil
	}
	if tool == adminmcp.ToolMergedPRsRead {
		// The Activity monitor's Merged list endpoint, as the caller. The
		// arguments are checked first; the endpoint filters and pages.
		path, err := adminmcp.MergedPRsReadPath(args)
		if err != nil {
			return nil, err
		}
		return p.get(tool, path)
	}
	if tool == adminmcp.ToolGitHubAPIUsage {
		// The GitHub API card's own endpoint, as the caller, with the
		// per-caller view. It makes one free GET /rate_limit and no other
		// GitHub call.
		data, err := p.get(tool, adminmcp.GitHubAPIUsageReadPath(args))
		if err != nil {
			return nil, err
		}
		return adminmcp.GitHubAPIUsageResult(data, args)
	}
	if tool == adminmcp.EffectiveModelsImpactRead {
		path, err := adminmcp.EffectiveModelsImpactReadPath(args)
		if err != nil {
			return nil, err
		}
		return p.getVerified(tool, path, p.ownerVerified)
	}
	if adminmcp.ModelEffectivenessTool(tool) {
		// The endpoint the dashboard reads, as the caller. window or days is
		// checked first: the endpoint answers an unknown one with its default.
		path, err := adminmcp.ModelEffectivenessReadPath(tool, args)
		if err != nil {
			return nil, err
		}
		data, err := p.get(tool, path)
		if err != nil {
			return nil, err
		}
		return adminmcp.ModelEffectivenessResult(tool, data, args)
	}
	if tool == adminmcp.ToolAuditLog {
		// GET /api/audit as the caller (read-write role); with filters the
		// endpoint searches every retained audit file and filters before
		// its own cap (audit_query.go), then the tool's limit applies.
		path, err := adminmcp.AuditLogReadPath(args)
		if err != nil {
			return nil, err
		}
		data, err := p.get(tool, path)
		if err != nil {
			return nil, err
		}
		return adminmcp.CapResult(data, adminmcp.LimitFromArgs(args)), nil
	}
	if tool == adminmcp.ToolItemHistoryRead {
		// GET /api/audit/item as the caller: one item's audit rows, ledger
		// entry and Activity monitor row. Not a list to page; the text cap
		// still bounds the answer.
		path, err := adminmcp.ItemHistoryReadPath(args)
		if err != nil {
			return nil, err
		}
		return p.get(tool, path)
	}
	if tool == adminmcp.ToolStageTrackerRead {
		data, err := p.get(tool, adminmcp.StageTrackerReadPath())
		if err != nil {
			return nil, err
		}
		if path, ok := adminmcp.StageTrackerStarsPath(args); ok {
			stars, err := p.get(tool, path)
			if err != nil {
				return nil, err
			}
			data = adminmcp.StageTrackerWithStars(data, stars)
		}
		return adminmcp.StageTrackerReadResult(data, args)
	}
	if tool == adminmcp.ToolDelegatedDecisionStatus {
		path, err := adminmcp.DelegatedDecisionStatusPath(args)
		if err != nil {
			return nil, err
		}
		return p.get(tool, path)
	}
	if tool == adminmcp.ToolClaimsList {
		// One issue's claim with owner, repo and number; the list without.
		path, err := adminmcp.ClaimsListReadPath(args)
		if err != nil {
			return nil, err
		}
		data, err := p.get(tool, path)
		if err != nil {
			return nil, err
		}
		return adminmcp.CapResult(data, adminmcp.LimitFromArgs(args)), nil
	}
	if tool == adminmcp.ToolFeedbackReportPrepare {
		// The form's prepare path, as the caller: POST /api/feedback/prepare
		// stores nothing, so this stays a read whatever the writes switch says.
		return p.readFeedbackPrepare(args)
	}
	if tool == adminmcp.ToolSkinsList {
		// The public catalogue, as the caller: built-in and installed skins
		// with the default look and the viewer-choice policy.
		path, err := adminmcp.SkinsListReadPath(args)
		if err != nil {
			return nil, err
		}
		data, err := p.get(tool, path)
		if err != nil {
			return nil, err
		}
		return adminmcp.SkinsListReadResult(data, args)
	}
	if tool == adminmcp.ToolSkinsGet {
		// The full document: no spoke endpoint serves one, so this reads the
		// built-ins and the local library directly. Stdio cannot serve it.
		return p.readSkinsGet(args)
	}
	if tool == adminmcp.ToolSkinsValidate {
		// Pure validation with no hive state; shared with the stdio binary.
		return adminmcp.SkinsValidateDocument(args)
	}
	if tool == adminmcp.ToolSettingsRead {
		// An unknown section or a missing agent is refused with its reason.
		// A section may span several Settings blocks (PR notifications): each
		// endpoint is read as the caller and a block this caller's role cannot
		// read is omitted with a note, as the dashboard shows only the blocks
		// the role may see.
		reqs, err := adminmcp.SettingsReadRequests(args)
		if err != nil {
			return nil, err
		}
		return adminmcp.ReadSettingsSection(reqs, func(path string) (any, error) {
			// Most Settings endpoints answer a verified owner only, as they do
			// for the Settings page. The marker is copied onto the inner
			// request only when this hive verified the outer one (as readDiag
			// does), so a role claimed in a header still reads only what that
			// role may.
			data, status, err := p.getVerifiedStatus(tool, path, p.ownerVerified)
			if err != nil {
				if status == http.StatusForbidden {
					return nil, adminmcp.SettingsPartForbidden(err)
				}
				return nil, err
			}
			return data, nil
		})
	}
	path, ok := adminMCPReadPath(tool, args)
	if !ok {
		return nil, fmt.Errorf("%w: unsupported admin MCP read tool", adminmcp.ErrForbidden)
	}
	data, err := p.get(tool, path)
	if err != nil {
		return nil, err
	}
	if tool == adminmcp.ToolIssuesByBand || tool == adminmcp.ToolPrsByBand {
		return adminmcp.BandReadResult(tool, data, args)
	}
	if tool == adminmcp.ToolGovernorSetup {
		return adminmcp.GovernorSetupProposal(data)
	}
	if tool == adminmcp.ToolVersionRead {
		if m, ok := data.(map[string]any); ok {
			if build, at := p.server.LastSeenStdio(); build != "" {
				m["last_seen_stdio_build"] = build
				if !at.IsZero() {
					m["last_seen_stdio_at"] = at.Format(time.RFC3339)
				}
			}
			if _, ok := m["hub_build"]; !ok {
				m["hub_build"] = versionShort
			}
		}
	}
	return adminmcp.CapResult(data, adminmcp.LimitFromArgs(args)), nil
}

// get serves one admin MCP read through the dashboard mux as the caller and
// decodes the JSON answer.
func (p dashboardAdminMCPProvider) get(tool, path string) (any, error) {
	return p.getVerified(tool, path, false)
}

// getVerified is get with the verified-owner marker set on the inner request
// when ownerVerified is true; callers pass p.ownerVerified, never a constant.
func (p dashboardAdminMCPProvider) getVerified(tool, path string, ownerVerified bool) (any, error) {
	data, _, err := p.getVerifiedStatus(tool, path, ownerVerified)
	return data, err
}

// getVerifiedStatus is getVerified with the endpoint's HTTP status, so a
// caller that spans several endpoints (settings_read) can tell a role refusal
// (403) from a failure.
func (p dashboardAdminMCPProvider) getVerifiedStatus(tool, path string, ownerVerified bool) (any, int, error) {
	if err := adminmcp.CheckRequestPath(path); err != nil {
		return nil, 0, err
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if p.user != "" {
		req.Header.Set("X-Hive-User", p.user)
	}
	if p.role != "" {
		req.Header.Set("X-Hive-Role", p.role)
	}
	if ownerVerified && isOwnerRole(p.role) {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	p.server.mux.ServeHTTP(rec, req)
	if rec.Code < http.StatusOK || rec.Code >= http.StatusMultipleChoices {
		// Same wording as the standalone client's APIError so both transports
		// give the caller the hive's reason; toolErr scrubs the text outbound.
		if reason := adminMCPRefusalReason(rec.Body.Bytes()); reason != "" {
			return nil, rec.Code, fmt.Errorf("Hive API returned HTTP %d: %s", rec.Code, reason)
		}
		return nil, rec.Code, fmt.Errorf("Hive API returned HTTP %d", rec.Code)
	}
	data, err := decodeAdminMCPJSON(rec.Body.Bytes())
	return data, rec.Code, err
}

// readFeedbackPrepare serves feedback_report_prepare: the arguments are
// validated by the shared adminmcp helper, then the request goes to the
// form's prepare endpoint as the caller, so the attribution, redaction and
// prefill are exactly the dashboard's.
func (p dashboardAdminMCPProvider) readFeedbackPrepare(args map[string]any) (any, error) {
	body, err := adminmcp.FeedbackPrepareRequestBody(args)
	if err != nil {
		return nil, err
	}
	data, err := p.post(adminmcp.ToolFeedbackReportPrepare, adminmcp.FeedbackPreparePath, body)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// post serves one admin MCP read that needs a JSON body through the
// dashboard mux as the caller and decodes the JSON answer. Only endpoints
// that store nothing may be reached this way; a write goes through
// ExecuteWrite and the preview-and-confirm contract instead.
func (p dashboardAdminMCPProvider) post(tool, path string, body map[string]any) (any, error) {
	if err := adminmcp.CheckRequestPath(path); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	if p.user != "" {
		req.Header.Set("X-Hive-User", p.user)
	}
	if p.role != "" {
		req.Header.Set("X-Hive-Role", p.role)
	}
	if p.ownerVerified && isOwnerRole(p.role) {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	p.server.mux.ServeHTTP(rec, req)
	if rec.Code < http.StatusOK || rec.Code >= http.StatusMultipleChoices {
		if reason := adminMCPRefusalReason(rec.Body.Bytes()); reason != "" {
			return nil, fmt.Errorf("Hive API returned HTTP %d: %s", rec.Code, reason)
		}
		return nil, fmt.Errorf("Hive API returned HTTP %d", rec.Code)
	}
	return decodeAdminMCPJSON(rec.Body.Bytes())
}

func adminMCPRefusalReason(body []byte) string {
	reason := strings.TrimSpace(string(body))
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil && payload.Error != "" {
		reason = payload.Error
	}
	return reason
}

func adminMCPReadPath(tool string, args map[string]any) (string, bool) {
	if tool == adminmcp.ToolSettingsRead {
		path, err := adminmcp.SettingsReadPath(args)
		return path, err == nil
	}
	if tool == adminmcp.ToolAgentNudgeStatus {
		agent := strings.TrimSpace(adminMCPStringArg(args, "agent"))
		if agent == "" {
			return "", false
		}
		return "/api/kick/" + url.PathEscape(agent) + "/status", true
	}
	if tool == adminmcp.ToolIssuesByBand || tool == adminmcp.ToolPrsByBand {
		return adminmcp.BandReadPath(tool, args), true
	}
	if tool == adminmcp.ToolAdvisorRecords {
		return adminmcp.AdvisorRecordsReadPath(args), true
	}
	return adminmcp.ReadPath(tool, adminmcp.LimitFromArgs(args))
}

func decodeAdminMCPJSON(data []byte) (any, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return map[string]any{}, nil
	}
	var out any
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (p dashboardAdminMCPProvider) ExecuteWrite(ctx context.Context, req adminmcp.WriteRequest) (any, error) {
	if p.server == nil {
		return nil, fmt.Errorf("%w: dashboard server unavailable", adminmcp.ErrForbidden)
	}
	var rec writeRecorder = responseRecorderAdapter{ResponseRecorder: httptest.NewRecorder()}
	if req.Path == "/api/backup" {
		rec = newDiscardingWriteRecorder()
	}
	var body io.Reader
	if req.Body != nil {
		data, err := json.Marshal(req.Body)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(data)
	}
	httpReq := httptest.NewRequest(req.Method, req.Path, body)
	if req.Path == adminmcp.ACMMIssuesPath {
		httpReq = httpReq.WithContext(ctx)
	}
	if req.Body != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	if req.IfMatch != "" {
		httpReq.Header.Set("If-Match", req.IfMatch)
	}
	p.adminMCPWriteRequest(httpReq).ServeHTTP(rec, httpReq)
	status := rec.statusCode()
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		body := rec.bodyBytes()
		return nil, &adminmcp.HiveRefusalError{StatusCode: status, Message: strings.TrimSpace(string(body)), Body: body}
	}
	if req.Path == "/api/backup" {
		return map[string]any{
			"ok":          true,
			"contentType": rec.Header().Get("Content-Type"),
			"bytes":       rec.bytesWritten(),
			"encrypted":   rec.Header().Get("X-Hive-Backup-Encrypted"),
			"files":       rec.Header().Get("X-Hive-Backup-Files"),
			"bead_dirs":   rec.Header().Get("X-Hive-Backup-Bead-Dirs"),
			"archive":     "[not exposed through admin MCP]",
		}, nil
	}
	data, err := decodeAdminMCPJSON(rec.bodyBytes())
	if err != nil {
		return nil, err
	}
	return data, nil
}

// adminMCPWriteRequest prepares a confirmed write to run as the caller and
// returns the handler chain to serve it. With no verified identity on the
// outer request (an open spoke, or a hand-built provider in a test) the write
// re-enters authenticate with the caller's Authorization header, as before.
// Otherwise it runs as the identity authenticate verified on the outer
// /api/admin/mcp request — the same user, role and verified-owner marker the
// read tools already carry — so a hub-proxied or session caller can write,
// every role check sees that caller, and the write is attributed to them
// rather than to the configured owner. authenticate is not re-entered:
// it strips identity headers by design, and the identity here is the one it
// already verified, never one the client asserted (inbound copies were
// stripped before the outer request reached this handler).
func (p dashboardAdminMCPProvider) adminMCPWriteRequest(req *http.Request) http.Handler {
	inner := p.server.roleEnforcement(p.server.securityHeaders(p.server.mux))
	if strings.TrimSpace(p.user) == "" || strings.TrimSpace(p.role) == "" {
		if strings.TrimSpace(p.authorization) != "" {
			req.Header.Set("Authorization", p.authorization)
		}
		return p.server.authenticate(inner)
	}
	req.Header.Set("X-Hive-User", p.user)
	req.Header.Set("X-Hive-Role", p.role)
	if p.ownerVerified && isOwnerRole(p.role) {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	return inner
}

type writeRecorder interface {
	http.ResponseWriter
	statusCode() int
	bodyBytes() []byte
	bytesWritten() int
}

type responseRecorderAdapter struct {
	*httptest.ResponseRecorder
}

func (r responseRecorderAdapter) statusCode() int {
	if r.Code == 0 {
		return http.StatusOK
	}
	return r.Code
}
func (r responseRecorderAdapter) bodyBytes() []byte { return r.Body.Bytes() }
func (r responseRecorderAdapter) bytesWritten() int { return r.Body.Len() }

type discardingWriteRecorder struct {
	header http.Header
	code   int
	bytes  int
	body   bytes.Buffer
}

func newDiscardingWriteRecorder() *discardingWriteRecorder {
	return &discardingWriteRecorder{header: http.Header{}}
}

func (r *discardingWriteRecorder) Header() http.Header { return r.header }
func (r *discardingWriteRecorder) WriteHeader(code int) {
	if r.code == 0 {
		r.code = code
	}
}
func (r *discardingWriteRecorder) Write(p []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	r.bytes += len(p)
	if r.code < http.StatusOK || r.code >= http.StatusMultipleChoices {
		_, _ = r.body.Write(p)
	}
	return len(p), nil
}
func (r *discardingWriteRecorder) statusCode() int {
	if r.code == 0 {
		return http.StatusOK
	}
	return r.code
}
func (r *discardingWriteRecorder) bodyBytes() []byte { return r.body.Bytes() }
func (r *discardingWriteRecorder) bytesWritten() int { return r.bytes }

// adminMCPEndpointPath and adminMCPWritesEnvName are surfaced on the
// Settings → Channels tab next to the admin_mcp.writes_enabled switch.
const (
	adminMCPEndpointPath  = "/api/admin/mcp"
	adminMCPWritesEnvName = "HIVE_ADMIN_MCP_ENABLE_WRITES" // #nosec G101 -- env var name of an on/off switch, not a secret
)

// Where the HTTP endpoint's writes setting comes from, as reported in the
// Settings → Channels payload (adminMcp.writesSource).
const (
	adminMCPWritesSourceConfig  = "config"  // the owner set admin_mcp.writes_enabled
	adminMCPWritesSourceEnv     = "env"     // HIVE_ADMIN_MCP_ENABLE_WRITES is set
	adminMCPWritesSourceDefault = "default" // neither: writes are off
)

// adminMCPWritesEnabled reports whether the HTTP admin MCP endpoint's write
// tools are on for this request; see adminMCPWritesState.
func (s *Server) adminMCPWritesEnabled() bool {
	on, _ := s.adminMCPWritesState()
	return on
}

// adminMCPWritesState resolves the HTTP endpoint's writes setting and where
// it came from. The owner's admin_mcp.writes_enabled, once set from
// Settings → Channels, decides in both directions. While it is nil (never
// set), HIVE_ADMIN_MCP_ENABLE_WRITES decides exactly as before, so a hive
// keeps its current behaviour until someone uses the switch. Unset
// everywhere is off. Who may write is still decided per caller by
// adminMCPWritesUnavailableReason.
func (s *Server) adminMCPWritesState() (bool, string) {
	if s != nil && s.deps != nil && s.deps.Config != nil {
		if v := s.deps.Config.AdminMCP.WritesEnabled; v != nil {
			return *v, adminMCPWritesSourceConfig
		}
	}
	if strings.TrimSpace(os.Getenv(adminMCPWritesEnvName)) != "" {
		return adminMCPWritesEnabledFromEnv(), adminMCPWritesSourceEnv
	}
	return false, adminMCPWritesSourceDefault
}

// adminMCPWritesEnabledFromEnv is the environment default for the HTTP
// endpoint: 1/true/yes/on turns writes on, anything else leaves them off.
func adminMCPWritesEnabledFromEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(adminMCPWritesEnvName))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func adminMCPPendingPath() string {
	if path := strings.TrimSpace(os.Getenv("HIVE_ADMIN_MCP_PENDING_FILE")); path != "" {
		return path
	}
	return "/data/admin-mcp-pending-confirmations.json"
}

func adminMCPStringArg(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return strings.TrimSpace(value)
}
