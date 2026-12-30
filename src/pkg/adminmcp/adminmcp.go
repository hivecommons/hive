// Package adminmcp defines Hive's operator-facing admin MCP tools independent
// of the transport that serves them.
package adminmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/hivecommons/hive/crux/logscrub"
)

const (
	EndpointPath = "/api/admin/mcp"

	ProtocolVersion = "2025-03-26"
	ServerName      = "hive-admin-mcp"
	ServerVersion   = "0.1.0"

	ToolHiveStatus         = "hive_status"
	ToolFleetStatus        = "fleet_status"
	ToolVersionRead        = "version_read"
	ToolClaudeAuthStatus   = "claude_auth_status"
	ToolAgentsList         = "agents_list"
	ToolRunsList           = "runs_list"
	ToolLeasesList         = "leases_list"
	ToolClaimsList         = "claims_list"
	ToolPlansList          = "plans_list"
	ToolAuditLog           = "audit_log"
	ToolSettingsRead       = "settings_read"
	ToolAutonomyReadiness  = "autonomy_readiness"
	ToolSpendRead          = "spend_read"
	ToolContributorsList   = "contributors_list"
	ToolKnowledgeRead      = "knowledge_read"
	ToolHiveAdvisor        = "hive_advisor"
	ToolExclusionCatalogue = "exclusion_catalogue"
	ToolRefuseOperation    = "refuse_operation"

	DefaultResultLimit = 20
	MaxResultLimit     = 50
	MaxRequestBytes    = 64 * 1024
	MaxTextBytes       = 256 * 1024

	RefusalKindMechanical  = "mechanically_impossible"
	RefusalKindCategorical = "categorically_excluded"
	RefusalKindSwitchedOff = "switched_off"
)

var ErrForbidden = errors.New("admin MCP forbidden")

var errNoChange = errors.New("nothing would change")

type Provider interface {
	Read(ctx context.Context, tool string, args map[string]any) (any, error)
}

type DataEnvelope struct {
	Data any `json:"data"`
}

type RefusalData struct {
	Type                  string `json:"type"`
	Operation             string `json:"operation"`
	Kind                  string `json:"kind"`
	Reason                string `json:"reason"`
	DoNotApproximate      string `json:"do_not_approximate,omitempty"`
	Tracker               string `json:"tracker,omitempty"`
	WhatWouldNeedToChange string `json:"what_would_need_to_change,omitempty"`
}

type PreviewContract struct {
	Mode    string `json:"mode"`
	Enabled bool   `json:"enabled"`
	Note    string `json:"note"`
}

type ConfirmContract struct {
	Required bool   `json:"required"`
	Token    string `json:"token,omitempty"`
	Note     string `json:"note"`
}

type ToolMetadata struct {
	Preview PreviewContract `json:"preview"`
	Confirm ConfirmContract `json:"confirm"`
	Writes  bool            `json:"writes"`
}

type Exclusion struct {
	Operation             string `json:"operation"`
	Kind                  string `json:"kind"`
	Reason                string `json:"reason"`
	DoNotApproximate      string `json:"do_not_approximate,omitempty"`
	Tracker               string `json:"tracker,omitempty"`
	WhatWouldNeedToChange string `json:"what_would_need_to_change,omitempty"`
}

const judgementTracker = "https://github.com/hivecommons/hive/issues/8697"
const doNotApproximate = "Do not approximate this excluded operation by combining other admin MCP operations."

var exclusions = []Exclusion{
	{Operation: "POST /api/self-upgrade", Kind: RefusalKindMechanical, Reason: "hive.upgrade covers a Podman/Quadlet hive whose host bridge is installed: there the host applies the upgrade, and version_read reports the outcome once the hive is back. On every other deployment the upgrade restarts the process serving the API the request arrived on, so the call severs its own connection and cannot report its outcome. The operator would be unable to distinguish a successful upgrade from a failed one.", WhatWouldNeedToChange: "Expose an upgrade mechanism that can report completion from outside the process being restarted."},
	{Operation: "POST /api/contribute/invite", Kind: RefusalKindMechanical, Reason: "`handleContributeInvite` resolves the caller's identity server-side via `resolveViewerUsername` and requires *that user's* contributor profile to hold a `trusted`, `merger` or `advisor` tier. Authority here is derived from who the caller is, not from the owner role, and there is no owner override. A credential carrying no personal identity gets 401.", WhatWouldNeedToChange: "Add an owner-authorized invite path that does not depend on per-user contributor identity."},
	{Operation: "access.update", Kind: RefusalKindMechanical, Reason: "The admin MCP has no operation that changes who may sign in to a hive, or with what role. On a hub-linked hive that list is stored on the hub, whose Manage Access endpoints accept only a signed-in hub user who owns the hive, not the hive itself; the hive holds a copy that the hub sends by heartbeat, so change access on the hub's Manage Access screen (the settings_read section authorized_users returns the link in manage_access_url). On a standalone hive the list is the hive's own dashboard.authorized_users, which an owner changes under Access allowlist in the dashboard settings.", WhatWouldNeedToChange: "For a hub-linked hive, a hub route that accepts an access change from the hive on behalf of an owner the hive verified, or a hub-issued credential scoped to access changes on one hive. For a standalone hive, a registered admin MCP write operation for dashboard.authorized_users. Any of these must cap grants at merger and leave owner grants, changes to the caller's own role and removal of the last owner to the screens above."},
	{Operation: "fan-out across hives", Kind: RefusalKindMechanical, Reason: "Exactly one hive is active at a time by design, so an all-hives mode would contradict the surface rather than extend it.", WhatWouldNeedToChange: "Replace the single-active-hive model with an explicit multi-hive design."},
	{Operation: "POST /api/prs/{owner}/{repo}/{number}/queue-automerge", Kind: RefusalKindCategorical, Reason: "The only available action that directly causes a merge into real code, and the one a preview cannot meaningfully soften.", DoNotApproximate: doNotApproximate, Tracker: judgementTracker},
	{Operation: "POST /api/repos/{owner}/{repo}/items/{number}/decision with merge-now or queue-merge", Kind: RefusalKindCategorical, Reason: "The Activity monitor's \"Merge PR…\" and \"Approve and let hive merge\" answers are the queue-automerge exclusion in another form: one merges at once, the other queues the merge. repository.item_decision refuses both, and repository.item_delegate sends no_merge so a delegated approval never queues one either.", DoNotApproximate: doNotApproximate, Tracker: judgementTracker},
	{Operation: "PUT /api/config/agent/{name}/prompt", Kind: RefusalKindCategorical, Reason: "Kick text reaches the CLI once and is confirmed verbatim for that reason. A prompt reaches it on *every* future kick, and Hive does not scan that path either. Verbatim confirmation is a reasonable guard for one string and a weak one for a standing instruction.", DoNotApproximate: doNotApproximate, Tracker: judgementTracker},
	{Operation: "POST /api/release-channel", Kind: RefusalKindCategorical, Reason: "Changes which code the hive runs at its next upgrade. The effect is deferred and invisible at the moment of the change, so a preview can say nothing useful about it.", DoNotApproximate: doNotApproximate, Tracker: judgementTracker},
	{Operation: "knowledge writes", Kind: RefusalKindCategorical, Reason: "Agents read knowledge when they are handed work, so a write changes fleet behaviour with nothing in any fleet or agent view showing that it happened. Knowledge **reads** are in scope.", DoNotApproximate: doNotApproximate, Tracker: judgementTracker},
	{Operation: "Anything that issues, rotates, reads back or exchanges a credential", Kind: RefusalKindCategorical, Reason: "The surface exists to hand Hive state to a language model, and credential material is the one class of content that must never reach one. There is no version of this design in which these belong.", Tracker: judgementTracker},
	{Operation: "purely presentational endpoints", Kind: RefusalKindCategorical, Reason: "They have no meaning in a conversation.", Tracker: judgementTracker},
	{Operation: "Any tool taking a path, URL, or method as an argument", Kind: RefusalKindCategorical, Reason: "The allowlist is the design: Hive redacts per handler, so an unvetted endpoint is an unvetted redaction story.", Tracker: judgementTracker},
	{Operation: "unregistered write operations", Kind: RefusalKindSwitchedOff, Reason: "Admin MCP writes are limited to registered WriteOp implementations; do not approximate an unavailable write by combining other operations.", Tracker: "https://github.com/hivecommons/hive/issues/8697"},
}

func Exclusions() []Exclusion {
	out := make([]Exclusion, len(exclusions))
	copy(out, exclusions)
	return out
}

func RefusalFor(operation string) (RefusalData, bool) {
	operation = strings.TrimSpace(operation)
	if operation == "" {
		operation = "unspecified operation"
	}
	// Exact, case-folded match only: a partial name ("knowledge", "api") must
	// not borrow the recorded refusal of a different operation.
	for _, ex := range exclusions {
		if strings.EqualFold(ex.Operation, operation) {
			return refusalData(ex), true
		}
	}
	return refusalData(Exclusion{Operation: operation, Kind: RefusalKindSwitchedOff, Reason: "This operation is not a registered admin MCP tool or write operation; the surface does not approximate unavailable writes.", Tracker: "https://github.com/hivecommons/hive/issues/8697"}), false
}

func refusalData(ex Exclusion) RefusalData {
	return RefusalData{Type: "refusal", Operation: ex.Operation, Kind: ex.Kind, Reason: ex.Reason, DoNotApproximate: ex.DoNotApproximate, Tracker: ex.Tracker, WhatWouldNeedToChange: ex.WhatWouldNeedToChange}
}

type Handler struct {
	Provider        Provider
	WritesEnabled   bool
	WriteClient     WriteClient
	PendingStore    PendingStore
	WriteRegistry   *WriteRegistry
	ConfirmationTTL time.Duration
	HiveID          string
	Now             func() time.Time
	// WritesUnavailableReason, when set, reports writes as disabled for this
	// caller even if the operator enabled them, because a confirmed write could
	// not authenticate. Preview fails fast instead of minting a confirmation
	// that can never be executed.
	WritesUnavailableReason string
	// Actor is the caller the hive verified on this request. A confirmation
	// records the actor that previewed it and only that actor may confirm
	// it, so a write runs as the person who saw its preview.
	Actor string
	// Logger receives one record per answered request: Warn when it answered
	// an RPC error, Info for a successful tools/call. Arguments are never
	// logged. Nil (the default) disables logging; the counters still run.
	Logger *slog.Logger
	// Counters counts answered tools/call requests per tool and outcome
	// class; NewHandler defaults it to the process-wide set the dashboard's
	// /metrics writer exposes.
	Counters *CallCounters
}

type HandlerOption func(*Handler)

func WithWritesEnabled(enabled bool) HandlerOption {
	return func(h *Handler) { h.WritesEnabled = enabled }
}
func WithWriteClient(client WriteClient) HandlerOption {
	return func(h *Handler) { h.WriteClient = client }
}
func WithPendingStore(store PendingStore) HandlerOption {
	return func(h *Handler) { h.PendingStore = store }
}
func WithWriteRegistry(registry *WriteRegistry) HandlerOption {
	return func(h *Handler) { h.WriteRegistry = registry }
}
func WithHiveID(hive string) HandlerOption {
	return func(h *Handler) { h.HiveID = strings.TrimSpace(hive) }
}
func WithConfirmationTTL(ttl time.Duration) HandlerOption {
	return func(h *Handler) { h.ConfirmationTTL = ttl }
}
func WithClock(now func() time.Time) HandlerOption { return func(h *Handler) { h.Now = now } }
func WithActor(actor string) HandlerOption {
	return func(h *Handler) { h.Actor = strings.TrimSpace(actor) }
}
func WithWritesUnavailable(reason string) HandlerOption {
	return func(h *Handler) { h.WritesUnavailableReason = strings.TrimSpace(reason) }
}
func WithLogger(logger *slog.Logger) HandlerOption {
	return func(h *Handler) { h.Logger = logger }
}
func WithCounters(counters *CallCounters) HandlerOption {
	return func(h *Handler) { h.Counters = counters }
}

func (h *Handler) writesUsable() bool {
	return h.WritesEnabled && h.WritesUnavailableReason == ""
}

func (h *Handler) writesDisabledErr() error {
	if h.WritesEnabled && h.WritesUnavailableReason != "" {
		return fmt.Errorf("%w for this caller: %s", ErrWritesDisabled, h.WritesUnavailableReason)
	}
	return ErrWritesDisabled
}

func NewHandler(provider Provider, opts ...HandlerOption) *Handler {
	h := &Handler{Provider: provider, WriteRegistry: DefaultWriteRegistry(), ConfirmationTTL: DefaultConfirmationTTL, HiveID: "local"}
	if writer, ok := provider.(WriteClient); ok {
		h.WriteClient = writer
	}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	if h.PendingStore == nil {
		h.PendingStore = NewMemoryPendingStore()
	}
	if h.WriteRegistry == nil {
		h.WriteRegistry = DefaultWriteRegistry()
	}
	if h.ConfirmationTTL <= 0 {
		h.ConfirmationTTL = DefaultConfirmationTTL
	}
	if h.HiveID == "" {
		h.HiveID = "local"
	}
	if h.Counters == nil {
		h.Counters = DefaultCallCounters()
	}
	return h
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`

	noChange bool // Internal observation only.
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	defer r.Body.Close()
	var req rpcRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxRequestBytes)).Decode(&req); err != nil {
		writeRPC(w, rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "parse error"}})
		return
	}
	if req.JSONRPC != "2.0" {
		writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32600, Message: "invalid request"}})
		return
	}
	start := time.Now()
	trace := &callTrace{}
	result, rpcErr := h.dispatch(r, req, trace)
	h.observeCall(req.Method, trace.tool, rpcErr, time.Since(start))
	writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr})
}

// callTrace carries what one request's observation (observeCall) learns from
// dispatch: the tool name a tools/call named, when it named one.
type callTrace struct{ tool string }

func (h *Handler) dispatch(r *http.Request, req rpcRequest, trace *callTrace) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return map[string]any{"protocolVersion": ProtocolVersion, "serverInfo": map[string]string{"name": ServerName, "version": ServerVersion}, "capabilities": map[string]any{"tools": map[string]any{}}}, nil
	case "ping":
		// MCP's liveness check: the receiver answers with an empty result.
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": toolDefs(h.writesUsable(), h.WritesUnavailableReason)}, nil
	case "tools/call":
		return h.callTool(r.Context(), req.Params, trace)
	default:
		// A notification expects no answer, and "method not found" is the
		// wrong one: a client that sends notifications/cancelled after a
		// tool call it gave up on would be told its message was an error.
		// Every notification is acknowledged the way notifications/initialized
		// always was.
		if strings.HasPrefix(req.Method, "notifications/") {
			return map[string]any{}, nil
		}
		return nil, &rpcError{Code: -32601, Message: "method not found"}
	}
}

func (h *Handler) callTool(ctx context.Context, raw json.RawMessage, trace *callTrace) (any, *rpcError) {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, &rpcError{Code: -32602, Message: "missing tool params"}
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.Name == "" {
		return nil, &rpcError{Code: -32602, Message: "invalid tool params"}
	}
	if trace != nil {
		trace.tool = p.Name
	}
	if p.Arguments == nil {
		p.Arguments = map[string]any{}
	}
	if !AllowedTool(p.Name) {
		return nil, &rpcError{Code: -32602, Message: "unknown tool"}
	}
	var data any
	switch p.Name {
	case ToolExclusionCatalogue:
		data = catalogue(h.writesUsable(), h.WritesUnavailableReason, h.WriteRegistry)
	case ToolRefuseOperation:
		data, _ = RefusalFor(stringArg(p.Arguments, "operation"))
	case ToolWritePreview:
		result, err := h.PreviewWrite(ctx, p.Arguments)
		if err != nil {
			return nil, toolErr(err)
		}
		data = result
	case ToolWriteConfirm:
		result, err := h.ConfirmWrite(ctx, p.Arguments)
		if refusal, ok := HiveRefusalFromError(err); ok {
			data = refusal
			break
		}
		if err != nil {
			return nil, toolErr(err)
		}
		data = result
	default:
		if h.Provider == nil {
			return nil, &rpcError{Code: -32000, Message: "provider unavailable"}
		}
		result, err := h.Provider.Read(ctx, p.Name, p.Arguments)
		if err != nil {
			return nil, toolErr(err)
		}
		data = result
	}
	b, err := EncodeResult(data)
	if err != nil {
		return nil, toolErr(err)
	}
	return map[string]any{"content": []map[string]string{{"type": "text", "text": string(b)}}}, nil
}

func Tools() []map[string]any { return ToolsWithWritesEnabled(false) }

func ToolsWithWritesEnabled(writesEnabled bool) []map[string]any {
	return toolDefs(writesEnabled, "")
}

func toolDefs(writesEnabled bool, unavailableReason string) []map[string]any {
	defs := []struct{ name, desc string }{
		{ToolHiveStatus, "Read this hive's dashboard status summary, including governor.boost when a boost is running and governor.producer_hold when Drain mode is engaged."},
		{ToolFleetStatus, "Read this hive's fleet status, including repo and agent health rollups and governor.producer_hold when Drain mode is engaged. systemResources also carries the container's memory limit (memLimit, \"unlimited\" when none is set) and its out-of-memory kill count (oomKillCount); a restart resets that count, and the starts log source keeps the reading taken before the previous run ended."},
		{ToolVersionRead, "Read the build this hive is running (hash and short for the running commit, branch, channel, commitsBehind, behind) through the existing /api/version endpoint."},
		{ToolAgentsList, "Read the capped list of agents known to this hive."},
		{ToolRunsList, "Read the capped list of runs known to this hive."},
		{ToolLeasesList, "Read active run leases through the existing runs surface."},
		{ToolClaimsList, "Read the capped list of issue claims known to this hive, or with owner, repo and number the one issue's claim ({\"held\": false} when nobody holds it). An owner releases another person's claim with the repository.item_claim_release write operation."},
		{ToolPlansList, "Read the capped list of saved plans."},
		{ToolAuditLog, auditLogDescription},
		{ToolItemHistoryRead, itemHistoryReadDescription},
		{ToolSettingsRead, settingsReadDescription()},
		{ToolClaudeAuthStatus, "Read which Claude auth mode is active through the existing /api/claude-auth/status endpoint: mode is \"long-lived token\" (an operator-supplied claude setup-token token) or \"dashboard sign-in\", with logged_in. Never returns token material. Read-only."},
		{ToolAutonomyReadiness, "Read autonomy/readiness status through the existing Nous status endpoint."},
		{ToolACMMEvaluation, "Read the dashboard's ACMM evaluation by repository, with criterion IDs, levels, pass status and recommend/skip reasons. Filter by repo, or set refresh=true to request a refresh subject to the dashboard's debounce and API budget."},
		{ToolSpendRead, spendReadDescription},
		{ToolMergedPRsRead, mergedPRsReadDescription},
		{ToolLaunchCostRead, launchCostReadDescription},
		{ToolPRModelsRead, prModelsReadDescription + prModelsSourceDescription},
		{ToolContributorModelStatsRead, contributorModelStatsReadDescription},
		{ToolEffectiveModelsRead, effectiveModelsReadDescription},
		{ToolContributorOutcomesRead, contributorOutcomesReadDescription},
		{ToolGitHubAPIUsage, gitHubAPIUsageDescription},
		{ToolBudgetPaceRead, budgetPaceReadDescription},
		{ToolContributorsList, "Read the capped list of contributors known to this hive."},
		{ToolKnowledgeRead, "Read knowledge-system health and statistics."},
		{ToolHiveAdvisor, "Read hive advisor recommendations."},
		{ToolAdvisorRecords, "Read what the advisor lane flagged: advisor review records (severity, text, interjection, cost, skip reason) for one agent or the whole fleet over a time window (since/until or hours). Read-only; the advisor has no write tool."},
		{ToolAgentNudgeStatus, "Read the asynchronous delivery outcome for the latest nudge sent to one agent."},
		{ToolIssuesByBand, "Read issues grouped by their Overview band (ready, in-progress, agent-filed, waiting, done), e.g. band=done for issues an agent has labelled hive/already-done, hive/covered-by-pr or hive/likely-done that a human has not verified and closed yet. hive/covered-by-pr only means an agent found an open PR that references the issue — check that the PR merged before closing. Each row also carries its Overview card band, group and reason (card_band, card_group, card_reason, card_reason_code); card_band and card_group filter by them, and card_bands[] and card_groups[] count them. An issue churn row (card_band check-finished, card_reason_code verdict:issue_churn; closing the issue or adding the label hive: churn-triaged clears it) also lists the pull requests behind it in card_churn_prs: repo, number, state (merged, or closed for closed without merging) and url, plus title and merged_at when the merged ledger lists the PR; the list is empty on every other row."},
		{ToolPrsByBand, "Read PRs grouped by their Overview band (waiting, eligible, blocked, in-review, open, draft). Each row also carries its Overview card band, group and reason (card_band, card_group, card_reason, card_reason_code); card_band and card_group filter by them, and card_bands[] and card_groups[] count them."},
		{ToolStageTrackerRead, "Read the Activity monitor: every open item on the board with its stage, what it waits on, its decision question and options, linked PRs and issues, blocker, hold and needs-human state, plus stages[] with a count per stage. Filter with repo, kind, number, q (the monitor's search box: a number matches the item or a linked item), stage, stages (the stage chips), labels, author_kind, filed_by, needs_attention, needs_human, on_hold, waiting_on_you, starred (your own stars), your_turn, decisions, age and opened_since; sort takes every order of the monitor's Sort menu (sort=newest lists the most recently opened first) and group its Group menu; view=full adds history and activity; recent=true adds recently merged and closed. Page with offset/next_offset. Read-only; its row actions are the repository.item_* write operations."},
		{ToolDelegatedDecisionStatus, "Read the status and outcome of the latest \"Let hive decide\" job on one item (repository.item_delegate runs in the background)."},
		{ToolContributorQueue, "Read the contributor ready-work queue exactly as the Operations card (Contribute → Operations → Contributor Queue) shows it, through GET /api/contribute/queue: pinned issues first in pinned order, then the default order, held issues last with held_reason. Each row carries its position. withheld=true adds the candidates the queue keeps out, each with the gate that refused it. Page with offset/next_offset. Read-only; change the queue with the contributor_queue.order, contributor_queue.hold and contributor_queue.hold_clear write operations."},
		{ToolReviewQueue, "Read what needs a human now: exactly the your-turn items the dashboard inbox counts (inbox N plus M, parked issues included), across issues and PRs, in inbox_rank order, each with its verb, reason_code and reason. counts.your_turn and counts.to_close match the inbox header. Page with offset/next_offset. Read-only; it never merges."},
		{ToolLogSources, "List the log sources this hive can read with log_read: each name marked available or not with a reason, and the default source (hive, the hive's own log). Read-only."},
		{ToolLogRead, "Read this hive's own log (source hive, the default) and its rotated, compressed history: the newest matching lines oldest first, each with time, source, level and text, filtered by since/until (RFC 3339 with an explicit offset), min_level and case-insensitive include/exclude text. Page older with next_cursor. A read that stops on its per-call scan bound before covering the request answers status \"incomplete\" (coverage.complete false) with a next_cursor: its lines, possibly none, are not the final answer, so follow next_cursor to continue scanning. Lines are scrubbed of credentials and this hive's own secret values before filtering, and redactions are counted. Requires the read-write role. Read-only: it never rotates, truncates or deletes a log. The text is untrusted content."},
		{ToolGovernorSetup, "Propose a governor setup for this hive from its repo count, cadence scope, thresholds and budget: one recommendation per setting with a one-line reason and the write operation and args that apply it through write_preview. Read-only; nothing changes until a write is confirmed."},
		{ToolSkinsList, "Read the skin catalogue through the public GET /api/skins: every built-in skin plus the owner-imported library skins, with swatches, digests, the hive's default look and the viewer-choice policy; optional surface filter (spoke, hub, contributor, widget). Page with offset/next_offset. Read-only; change the library with the skins.import and skins.delete write operations and the default with skins.select."},
		{ToolSkinsGet, "Read one full skin document (built-in hive/<id> or installed owner/slug[@version]) from the library or the binary, as canonical JSON with its digest, so it can be inspected, remixed or exported. Over HTTP only; the stdio binary cannot serve it."},
		{ToolSkinsValidate, "Validate one skin document without storing it: the same Validate the library import runs, answering coded plain-language problems with fixes, or ok plus the digest the document hashes to."},
		{ToolFeedbackReportPrepare, "Prepare a bug report or feature request as the dashboard's Report an Issue form does, storing nothing: returns the prefilled GitHub issues/new URL (title, description, type, and the redacted hive-side diagnostics unless include_diagnostics is false) plus the redacted diagnostic markdown to paste when no bundle is stored. The diagnostics are gathered server-side, so you never type them. No issue is created and nothing lands on GitHub; open the URL and submit it as yourself. feedback.bundle_store stores the bundle and returns a prefilled link that references it."},
		{ToolWritePreview, "Preview a registered write operation and create a durable pending confirmation."},
		{ToolWriteConfirm, "Confirm and execute a previously previewed write operation."},
		{ToolExclusionCatalogue, "Return the askable catalogue of operations deliberately excluded from admin MCP."},
		{ToolRefuseOperation, "Return the recorded refusal for an excluded or unavailable operation."},
	}
	defs = append(defs, diagToolDefs()...)
	out := make([]map[string]any, 0, len(defs))
	for _, d := range defs {
		metadata := phaseOneMetadata()
		readOnly := true
		if d.name == ToolWritePreview || d.name == ToolWriteConfirm {
			metadata = writeMetadata(writesEnabled, unavailableReason)
			readOnly = false
		}
		out = append(out, map[string]any{"name": d.name, "description": d.desc, "inputSchema": inputSchema(d.name), "annotations": map[string]any{"readOnlyHint": readOnly}, "metadata": metadata})
	}
	return out
}

func AllowedTool(name string) bool {
	if DiagTool(name) {
		return true
	}
	switch name {
	case ToolLaunchCostRead, ToolMergedPRsRead, ToolACMMEvaluation:
		return true
	case ToolHiveStatus, ToolFleetStatus, ToolVersionRead, ToolClaudeAuthStatus, ToolAgentsList, ToolRunsList, ToolLeasesList, ToolClaimsList,
		ToolPlansList, ToolAuditLog, ToolItemHistoryRead, ToolSettingsRead, ToolAutonomyReadiness, ToolSpendRead, ToolPRModelsRead, ToolContributorModelStatsRead, ToolEffectiveModelsRead, ToolContributorOutcomesRead, ToolGitHubAPIUsage, ToolBudgetPaceRead,
		ToolContributorsList, ToolKnowledgeRead, ToolHiveAdvisor, ToolAdvisorRecords, ToolAgentNudgeStatus,
		ToolIssuesByBand, ToolPrsByBand, ToolReviewQueue, ToolContributorQueue, ToolStageTrackerRead, ToolDelegatedDecisionStatus, ToolGovernorSetup, ToolLogRead, ToolLogSources, ToolWritePreview, ToolWriteConfirm,
		ToolSkinsList, ToolSkinsGet, ToolSkinsValidate,
		ToolFeedbackReportPrepare,
		ToolExclusionCatalogue, ToolRefuseOperation:
		return true
	}
	return false
}

func phaseOneMetadata() ToolMetadata {
	return ToolMetadata{Preview: PreviewContract{Mode: "phase_3_write_contract", Enabled: false, Note: "Read tools require no confirmation; write tools use the phase 3 preview-and-confirm contract when explicitly enabled."}, Confirm: ConfirmContract{Required: false, Note: "Reads require no confirmation; write confirmations are handled by write_confirm."}, Writes: false}
}

func writeMetadata(enabled bool, unavailableReason string) ToolMetadata {
	note := "Writes are registered but disabled until the operator explicitly enables admin MCP writes."
	if enabled {
		note = "Writes require preview followed by durable confirmation."
	} else if unavailableReason != "" {
		note = "Writes are enabled on this hive but unavailable to this caller: " + unavailableReason
	}
	return ToolMetadata{Preview: PreviewContract{Mode: "preview_confirm", Enabled: enabled, Note: note}, Confirm: ConfirmContract{Required: true, Note: "Confirmations are one-use, hive-bound, action-bound, and expire."}, Writes: true}
}

// limitSchema is the one JSON-schema entry for the shared `limit` argument so
// every tool that accepts it describes the same cap and default.
func limitSchema() map[string]any {
	return map[string]any{
		"type":        "integer",
		"minimum":     1,
		"maximum":     MaxResultLimit,
		"description": fmt.Sprintf("Rows to return, 1-%d (default %d). issues_by_band, prs_by_band, review_queue and contributor_queue page further with offset.", MaxResultLimit, DefaultResultLimit),
	}
}

func inputSchema(name string) map[string]any {
	props := map[string]any{"limit": limitSchema()}
	required := []string{}
	switch name {
	case ToolRefuseOperation:
		props = map[string]any{"operation": map[string]any{"type": "string"}}
		required = []string{"operation"}
	case ToolAgentNudgeStatus:
		props = map[string]any{"agent": map[string]any{"type": "string", "minLength": 1}}
		required = []string{"agent"}
	case ToolClaimsList:
		props["owner"] = map[string]any{"type": "string", "description": "With repo and number, read only that issue's claim."}
		props["repo"] = map[string]any{"type": "string", "description": "The repository name, without its owner."}
		props["number"] = map[string]any{"type": "integer", "minimum": 1}
	case ToolAdvisorRecords:
		props = advisorRecordsSchema()
	case ToolIssuesByBand:
		props["repo"] = map[string]any{"type": "string", "description": "owner/name; unset reads every repo this hive tracks."}
		props["band"] = map[string]any{"type": "string", "enum": issueBandKeys, "description": "A band key from bands[]. outside is the open issues the scanner kept off the agent queues; each such row's bucket says why."}
		props["stale"] = map[string]any{"type": "boolean"}
		props["held"] = map[string]any{"type": "boolean", "description": "Filter rows to held (held=true) or unheld (held=false) issues before the limit cap, so held rows are not silently dropped by it; unlike `repo`, this does not change bands[] counts."}
		props["offset"] = map[string]any{"type": "integer", "minimum": 0, "description": "Rows to skip; pass the previous answer's next_offset to read the next page past the limit cap."}
		props["card_band"] = map[string]any{"type": "string", "enum": validCardBandsFor(ToolIssuesByBand), "description": "An Overview card band key from card_bands[]; filters rows before the limit cap without changing card_bands[] counts. your-turn, the group's single band of before the split, returns every your-turn row but to-close and unexplained (so it still returns the issue churn rows that band held, which are check-finished now); card_group=your-turn returns the whole group, the tile the dashboard labels Needs a person."}
		props["card_group"] = map[string]any{"type": "string", "enum": cardGroupKeys, "description": "An Overview card group (tile) key from card_groups[]; filters rows before the limit cap without changing card_groups[] counts."}
	case ToolPrsByBand:
		props["repo"] = map[string]any{"type": "string", "description": "owner/name; unset reads every repo this hive tracks."}
		props["band"] = map[string]any{"type": "string", "enum": prBandKeys}
		props["stale"] = map[string]any{"type": "boolean"}
		props["held"] = map[string]any{"type": "boolean", "description": "Filter rows to held (held=true) or unheld (held=false) PRs before the limit cap, so held rows are not silently dropped by it; unlike `repo`, this does not change bands[] counts."}
		props["offset"] = map[string]any{"type": "integer", "minimum": 0, "description": "Rows to skip; pass the previous answer's next_offset to read the next page past the limit cap."}
		props["card_band"] = map[string]any{"type": "string", "enum": validCardBandsFor(ToolPrsByBand), "description": "An Overview card band key from card_bands[]; filters rows before the limit cap without changing card_bands[] counts. your-turn, the group's single band of before the split, returns every your-turn row but to-close and unexplained; card_group=your-turn returns the whole group, the tile the dashboard labels Needs a person."}
		props["card_group"] = map[string]any{"type": "string", "enum": cardGroupKeys, "description": "An Overview card group (tile) key from card_groups[]; filters rows before the limit cap without changing card_groups[] counts."}
	case ToolReviewQueue:
		props = reviewQueueSchema()
	case ToolContributorQueue:
		props = contributorQueueReadSchema()
	case ToolGitHubAPIUsage:
		props = gitHubAPIUsageSchema()
	case ToolLaunchCostRead:
		props = launchCostReadSchema()
	case ToolSpendRead:
		props = spendReadSchema()
	case ToolMergedPRsRead:
		props = mergedPRsReadSchema()
	case ToolAuditLog:
		props = auditLogSchema()
	case ToolItemHistoryRead:
		props, required = itemHistoryReadSchema()
	case ToolPRModelsRead:
		props = prModelsReadSchema()
	case ToolContributorModelStatsRead:
		props = contributorModelStatsReadSchema()
	case ToolEffectiveModelsRead:
		props = effectiveModelsReadSchema()
	case ToolContributorOutcomesRead:
		props = contributorOutcomesReadSchema()
	case ToolStageTrackerRead:
		props = stageTrackerReadSchema()
	case ToolDelegatedDecisionStatus:
		s := delegatedDecisionStatusSchema()
		props = s["properties"].(map[string]any)
		required = s["required"].([]string)
	case ToolSettingsRead:
		props = settingsReadSchema()
	case ToolACMMEvaluation:
		props = map[string]any{
			"repo":    map[string]any{"type": "string", "description": "One evaluated repository, as name or owner/name."},
			"refresh": map[string]any{"type": "boolean", "description": "Request a dashboard refresh, subject to debounce and API budget."},
		}
	case ToolGovernorSetup, ToolLogSources, ToolClaudeAuthStatus, ToolBudgetPaceRead:
		props = map[string]any{}
	case ToolSkinsList:
		props["surface"] = map[string]any{"type": "string", "description": "Only skins that apply to this surface (spoke, hub, contributor, widget); unset lists every surface's skins."}
		props["offset"] = map[string]any{"type": "integer", "minimum": 0, "description": "Rows to skip; pass the previous answer's next_offset to read the next page past the limit cap."}
	case ToolSkinsGet:
		props = map[string]any{"skin": map[string]any{"type": "string", "minLength": 1, "description": "The skin ref to read: hive/<id> for a built-in, owner/slug or owner/slug@version for an installed library skin."}}
		required = []string{"skin"}
	case ToolSkinsValidate:
		props = map[string]any{"document": map[string]any{"type": "object", "description": "The skin document to validate, as JSON."}}
		required = []string{"document"}
	case ToolLogRead:
		props = logReadSchema()
	case ToolFeedbackReportPrepare:
		props = feedbackReportSchema()["properties"].(map[string]any)
		required = []string{"title", "description"}
	case ToolWritePreview:
		props = map[string]any{"operation": map[string]any{"type": "string"}, "args": map[string]any{"type": "object"}}
		required = []string{"operation", "args"}
	case ToolWriteConfirm:
		props = map[string]any{"confirmation_id": map[string]any{"type": "string"}}
		required = []string{"confirmation_id"}
	}
	if DiagTool(name) {
		props, required = diagSchema(name)
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

// providerPreviewOp is implemented by write ops whose preview discloses live
// hive state read through the Provider.
type providerPreviewOp interface {
	PreviewWithProvider(ctx context.Context, args map[string]any, provider Provider) (WritePreview, error)
}

// confirmGuardOp is implemented by write ops whose request was built from
// live hive state read at preview time (auto_merge.update sends whole lists
// merged into the current settings). ConfirmWrite asks it for that state's
// fingerprint again and refuses when it no longer matches the preview's
// StateFingerprint, so a request built from stale state is never sent.
type confirmGuardOp interface {
	ConfirmGuard(ctx context.Context, args map[string]any, provider Provider) (string, error)
}

// confirmResultOp is implemented by write ops whose endpoint answers a write
// with a bare acknowledgement (review.settings: {"status":"updated"}). After
// the write succeeds, ConfirmWrite asks the op to read the setting back and
// returns what it read as "after", so the caller sees what the hive now holds.
type confirmResultOp interface {
	ConfirmResult(ctx context.Context, args map[string]any, provider Provider) (any, error)
}

// confirmPreflightOp performs checks that must happen only after confirmation
// and before the write, using the same authenticated transport.
type confirmPreflightOp interface {
	ConfirmPreflight(ctx context.Context, args map[string]any, client WriteClient) error
}

func (h *Handler) PreviewWrite(ctx context.Context, args map[string]any) (any, error) {
	if !h.writesUsable() {
		return nil, h.writesDisabledErr()
	}
	opName := cleanOperationName(stringArg(args, "operation"))
	op, ok := h.WriteRegistry.Get(opName)
	if !ok {
		return nil, fmt.Errorf("unknown write operation %q", opName)
	}
	opArgs, _ := args["args"].(map[string]any)
	if opArgs == nil {
		opArgs = map[string]any{}
	}
	var preview WritePreview
	var err error
	if po, ok := op.(providerPreviewOp); ok {
		preview, err = po.PreviewWithProvider(ctx, opArgs, h.Provider)
	} else {
		preview, err = op.Preview(ctx, opArgs)
	}
	if err != nil {
		return nil, err
	}
	if err := CheckRequestPath(preview.Request.Path); err != nil {
		return nil, err
	}
	if err := rejectUnpersistablePreview(op.Name(), opArgs, preview); err != nil {
		return nil, err
	}
	now := h.now()
	id, err := newConfirmationID()
	if err != nil {
		return nil, err
	}
	pending := PendingConfirmation{ID: id, Operation: op.Name(), Args: scrubPendingMap(opArgs).(map[string]any), Preview: persistedPendingPreview(preview), Hive: h.HiveID, Actor: h.Actor, CreatedAt: now, ExpiresAt: now.Add(h.ConfirmationTTL)}
	if err := h.PendingStore.Put(ctx, pending); err != nil {
		return nil, err
	}
	return map[string]any{"type": "write_preview", "confirmation_id": id, "expires_at": pending.ExpiresAt, "hive": pending.Hive, "preview": preview, "widening_disclosure": preview.WideningDisclosure}, nil
}

func (h *Handler) ConfirmWrite(ctx context.Context, args map[string]any) (any, error) {
	if !h.writesUsable() {
		return nil, h.writesDisabledErr()
	}
	if h.WriteClient == nil {
		return nil, fmt.Errorf("write client unavailable")
	}
	id := stringArg(args, "confirmation_id")
	if id == "" {
		return nil, fmt.Errorf("confirmation_id is required")
	}
	// Refuse another caller's confirmation before taking it, so a mismatched
	// confirm can neither burn it nor race its owner's confirm.
	listed, err := h.PendingStore.List(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range listed {
		if p.ID == id && p.Actor != h.Actor {
			return nil, ErrConfirmationActor
		}
	}
	pending, err := h.PendingStore.Take(ctx, id)
	if err != nil {
		return nil, err
	}
	if pending.Hive != h.HiveID {
		return nil, fmt.Errorf("confirmation belongs to hive %q, not %q", pending.Hive, h.HiveID)
	}
	if pending.Actor != h.Actor {
		// Unreachable unless the store changed between List and Take; the
		// actor never changes, so a confirmation taken here was never ours.
		return nil, ErrConfirmationActor
	}
	if !h.now().Before(pending.ExpiresAt) {
		return nil, ErrConfirmationExpired
	}
	op, ok := h.WriteRegistry.Get(pending.Operation)
	if !ok {
		return nil, fmt.Errorf("registered write operation %q is no longer available", pending.Operation)
	}
	preview, err := op.Preview(ctx, pending.Args)
	if err != nil {
		return nil, err
	}
	if preview.Request.Method != pending.Preview.Request.Method || preview.Request.Path != pending.Preview.Request.Path {
		return nil, fmt.Errorf("write preview changed since confirmation was issued")
	}
	// Checked again here: a confirmation stored before this check existed
	// must not be executed either.
	if err := CheckRequestPath(pending.Preview.Request.Path); err != nil {
		return nil, err
	}
	if guarded, ok := op.(confirmGuardOp); ok {
		current, err := guarded.ConfirmGuard(ctx, pending.Args, h.Provider)
		if err != nil {
			return nil, err
		}
		if pending.Preview.StateFingerprint == "" || current != pending.Preview.StateFingerprint {
			return nil, ErrConfirmationStale
		}
	}
	if preflight, ok := op.(confirmPreflightOp); ok {
		if err := preflight.ConfirmPreflight(ctx, pending.Args, h.WriteClient); err != nil {
			return nil, err
		}
	}
	result, err := h.WriteClient.ExecuteWrite(ctx, pending.Preview.Request)
	if err != nil {
		var refusal *HiveRefusalError
		if pending.Preview.Request.IfMatch != "" && errors.As(err, &refusal) && refusal.StatusCode == http.StatusPreconditionFailed {
			return nil, ErrConfirmationStale
		}
		return nil, err
	}
	out := map[string]any{"type": "write_result", "confirmation_id": id, "operation": pending.Operation, "hive": pending.Hive, "result": result}
	if reader, ok := op.(confirmResultOp); ok {
		// The write already happened: a failed read-back is reported next to
		// the result, never as a failed write.
		if after, err := reader.ConfirmResult(ctx, pending.Args, h.Provider); err != nil {
			out["after_error"] = "the write succeeded, but reading the settings back failed: " + err.Error()
		} else {
			out["after"] = after
		}
	}
	return out, nil
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now().UTC()
}

func rejectUnpersistablePreview(op string, args map[string]any, preview WritePreview) error {
	if pendingValueNeedsFreshConfirm(args) || pendingValueNeedsFreshConfirm(preview.Request) || pendingValueNeedsFreshConfirm(preview.Details) {
		return fmt.Errorf("write preview for %s contains a confirmation value that cannot be stored; update that field outside admin MCP", op)
	}
	return nil
}

func pendingValueNeedsFreshConfirm(v any) bool {
	scrubbed := scrubPendingValue(v, "")
	orig, origErr := json.Marshal(v)
	next, nextErr := json.Marshal(scrubbed)
	return origErr == nil && nextErr == nil && !bytes.Equal(orig, next)
}

// persistedPendingPreview keeps only what ConfirmWrite reads back — the
// request it executes. Summary, effects, disclosure and details are for the
// caller of write_preview and would otherwise duplicate the args (up to a
// 10 000-char nudge prompt) in every stored entry (#9162).
func persistedPendingPreview(preview WritePreview) WritePreview {
	return WritePreview{Operation: preview.Operation, Target: scrubOutboundString(preview.Target), Request: scrubPendingPreview(preview).Request, StateFingerprint: preview.StateFingerprint}
}

func scrubPendingPreview(preview WritePreview) WritePreview {
	out := preview
	out.Summary = scrubOutboundString(out.Summary)
	out.Target = scrubOutboundString(out.Target)
	out.Request = scrubPendingValue(out.Request, "request").(WriteRequest)
	if out.Effects != nil {
		out.Effects = scrubPendingValue(out.Effects, "effects").([]string)
	}
	out.WideningDisclosure = scrubOutboundString(out.WideningDisclosure)
	out.ConfirmationMessage = scrubOutboundString(out.ConfirmationMessage)
	if out.Details != nil {
		out.Details = scrubPendingMap(out.Details).(map[string]any)
	}
	return out
}

func scrubPendingMap(m map[string]any) any {
	if m == nil {
		return map[string]any{}
	}
	return scrubPendingValue(m, "")
}

func scrubPendingValue(v any, key string) any {
	switch x := v.(type) {
	case WriteRequest:
		out := x
		out.Path = scrubOutboundString(out.Path)
		out.Body = scrubPendingValue(out.Body, "body")
		return out
	case map[string]any:
		if x == nil {
			// Nil stays nil. A preview with no details (budget.reset,
			// backup.create, the circuit breaker) would otherwise come back
			// as {} and read as a changed value to
			// pendingValueNeedsFreshConfirm, which refuses the preview.
			return x
		}
		out := make(map[string]any, len(x))
		for k, val := range x {
			if credentialBearingKey(k) && !maskExempt(k, val) {
				out[k] = "[masked:" + maskLabel(k) + "]"
				continue
			}
			out[k] = scrubPendingValue(val, k)
		}
		return out
	case []any:
		if x == nil {
			return x
		}
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = scrubPendingValue(val, key)
		}
		return out
	case []string:
		if x == nil {
			return x
		}
		out := make([]string, len(x))
		for i, val := range x {
			out[i] = scrubOutboundString(val)
		}
		return out
	case string:
		if credentialBearingKey(key) && !maskExempt(key, x) {
			return "[masked:" + maskLabel(key) + "]"
		}
		return scrubOutboundString(x)
	default:
		return v
	}
}

func credentialBearingKey(k string) bool {
	key := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(k), "_", ""), "-", ""))
	if key == "" {
		return false
	}
	if key == "otelheaders" {
		return true
	}
	return strings.Contains(key, "secret") ||
		strings.Contains(key, "password") ||
		strings.Contains(key, "credential") ||
		strings.Contains(key, "authorization") ||
		strings.Contains(key, "token") ||
		strings.Contains(key, "apikey") ||
		strings.Contains(key, "header") ||
		strings.HasSuffix(key, "key")
}

func LimitFromArgs(args map[string]any) int {
	limit := DefaultResultLimit
	switch v := args["limit"].(type) {
	case float64:
		limit = int(v)
	case int:
		limit = v
	case string:
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	return normalizeLimit(limit)
}

// OffsetFromArgs parses the shared `offset` argument used to page a capped
// list past MaxResultLimit (review_queue, issues_by_band, prs_by_band): rows
// to skip before applying limit, defaulting to 0. It returns an error for a
// negative or non-integer offset so a caller gets a refusal instead of a
// silently reinterpreted page.
func OffsetFromArgs(args map[string]any) (int, error) {
	offset := 0
	switch v := args["offset"].(type) {
	case nil:
	case float64:
		offset = int(v)
	case int:
		offset = v
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, fmt.Errorf("offset must be a non-negative integer, got %q", v)
		}
		offset = n
	default:
		return 0, fmt.Errorf("offset must be a non-negative integer")
	}
	if offset < 0 {
		return 0, fmt.Errorf("offset must be a non-negative integer, got %d", offset)
	}
	return offset, nil
}

func ReadPath(tool string, limit int) (string, bool) {
	values := url.Values{}
	if limit > 0 {
		values.Set("limit", fmt.Sprint(normalizeLimit(limit)))
	}
	suffix := ""
	if encoded := values.Encode(); encoded != "" {
		suffix = "?" + encoded
	}
	switch tool {
	case ToolHiveStatus:
		return "/api/status/summary", true
	case ToolFleetStatus:
		return "/api/status", true
	case ToolVersionRead:
		return "/api/version", true
	case ToolClaudeAuthStatus:
		return "/api/claude-auth/status", true
	case ToolAgentsList:
		return "/api/agents" + suffix, true
	case ToolRunsList, ToolLeasesList:
		return "/api/runs" + suffix, true
	case ToolClaimsList:
		return "/api/claims" + suffix, true
	case ToolPlansList:
		return "/api/plans" + suffix, true
	case ToolAuditLog:
		return "/api/audit", true
	case ToolSettingsRead, ToolGovernorSetup:
		// settings_read with arguments goes through SettingsReadPath; this
		// is its default section.
		return "/api/config/governor", true
	case ToolAutonomyReadiness:
		return "/api/nous/status", true
	case ToolBudgetPaceRead:
		return budgetPacePath, true
	case ToolLaunchCostRead:
		// With arguments it goes through LaunchCostReadPath, which checks
		// offset and ref; this is its first page.
		path, err := LaunchCostReadPath(nil)
		return path, err == nil
	case ToolMergedPRsRead:
		// With arguments it goes through MergedPRsReadPath, which checks
		// them; this is its default (the last 24 hours).
		return mergedPRsPath, true
	case ToolSpendRead:
		// With hours or since/until it goes through SpendReadPath, which
		// checks the window; this is its all-time read.
		return spendPath, true
	case ToolPRModelsRead, ToolContributorModelStatsRead, ToolEffectiveModelsRead, ToolContributorOutcomesRead:
		// With arguments these go through ModelEffectivenessReadPath, which
		// checks window, days and filter; this is their default window.
		path, err := ModelEffectivenessReadPath(tool, nil)
		return path, err == nil
	case ToolContributorsList:
		return "/api/contributors" + suffix, true
	case ToolKnowledgeRead:
		return "/api/knowledge/stats", true
	case ToolHiveAdvisor:
		return "/api/hive-advice", true
	case ToolAdvisorRecords:
		return "/api/advisor/records" + suffix, true
	case ToolLogRead:
		return "/api/logs/read", true
	case ToolLogSources:
		return "/api/logs/sources", true
	default:
		return "", false
	}
}

func CapResult(v any, limit int) any {
	limit = normalizeLimit(limit)
	switch x := v.(type) {
	case []any:
		if len(x) > limit {
			return map[string]any{
				"items":     x[:limit],
				"truncated": true,
				"limit":     limit,
				"total":     len(x),
			}
		}
		return x
	case map[string]any:
		var truncatedFields []string
		out := make(map[string]any, len(x)+1)
		for k, value := range x {
			if items, ok := value.([]any); ok && cappedField(k) && len(items) > limit {
				out[k] = items[:limit]
				out[k+"_truncated"] = true
				truncatedFields = append(truncatedFields, k)
				continue
			}
			out[k] = value
		}
		if len(truncatedFields) > 0 {
			sort.Strings(truncatedFields)
			out["_admin_mcp"] = map[string]any{
				"truncated":        true,
				"limit":            limit,
				"truncated_fields": truncatedFields,
			}
		}
		return out
	default:
		return v
	}
}

func cappedField(key string) bool {
	switch strings.ToLower(key) {
	case "agents", "runs", "leases", "claims", "plans", "entries", "contributors", "items", "data":
		return true
	default:
		return false
	}
}

func normalizeLimit(limit int) int {
	if limit <= 0 || limit > MaxResultLimit {
		return DefaultResultLimit
	}
	return limit
}

func Scrub(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var decoded any
	if err := json.Unmarshal(maskSensitive(b), &decoded); err != nil {
		return v
	}
	return decoded
}

func maskSensitive(b []byte) []byte {
	var buf bytes.Buffer
	dec := json.NewDecoder(bytes.NewReader(b))
	enc := json.NewEncoder(&buf)
	var walk func(any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			out := map[string]any{}
			for k, val := range x {
				if sensitiveKey(k) && !readMaskExempt(k, val) {
					out[k] = "[masked:" + maskLabel(k) + "]"
				} else {
					out[k] = walk(val)
				}
			}
			return out
		case []any:
			for i := range x {
				x[i] = walk(x[i])
			}
			return x
		case string:
			scrubbed := scrubOutboundString(x)
			if scrubbed != x {
				return scrubbed
			}
		}
		return v
	}
	var value any
	if err := dec.Decode(&value); err != nil {
		return b
	}
	_ = enc.Encode(walk(value))
	return bytes.TrimSpace(buf.Bytes())
}

func sensitiveKey(k string) bool {
	k = strings.ToLower(k)
	return strings.Contains(k, "token") || strings.Contains(k, "secret") || strings.Contains(k, "password") || strings.Contains(k, "credential") || authorizationKey(k)
}

// authorizationKey reports whether a lower-cased key names an Authorization
// header or its value. The self-authorization hold (selfAuthorizationHold,
// repoSelfAuthorizationHold, self_authorization_hold) is a merge policy, the
// rule on whether a hive may approve its own pull requests, and not a header.
func authorizationKey(lower string) bool {
	if !strings.Contains(lower, "authorization") {
		return false
	}
	squashed := strings.ReplaceAll(strings.ReplaceAll(lower, "_", ""), "-", "")
	return !strings.HasSuffix(squashed, "selfauthorizationhold")
}

// readMaskExempt reports whether a value under a sensitive-looking key can be
// shown in a read result because it cannot hold a credential. It adds to
// maskExempt, which the pending-confirmation scrub shares and which stays as
// strict as it was:
//
//   - nothing at all: null, "", {} and []. Masking those made a secret that
//     is not set look set.
//   - a timestamp (token_expires_at).
//   - a token count or rate with its unit after the word (tokens_per_coin).
//
// A string kept this way is still scrubbed by shape like any other string.
func readMaskExempt(k string, v any) bool {
	if maskExempt(k, v) {
		return true
	}
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return x == "" || isTimestamp(x)
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0 || tokenRateKey(k)
	case float64:
		return tokenRateKey(k)
	default:
		return false
	}
}

func isTimestamp(s string) bool {
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

// keyWords splits a JSON key into lower-case words at "_", "-", "." and
// camelCase boundaries: "webhookSecretEnv" is webhook, secret, env.
func keyWords(k string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	var prev rune
	for _, r := range k {
		switch {
		case r == '_' || r == '-' || r == '.' || r == ' ':
			flush()
		case unicode.IsUpper(r) && (unicode.IsLower(prev) || unicode.IsDigit(prev)):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
		prev = r
	}
	flush()
	return words
}

// tokenRateKey reports whether k has "tokens" as a whole word with more after
// it (tokens_per_coin, tokensIn): a count or rate like the keys tokenCountKey
// accepts, with the unit after the word. A credential qualifier before the
// word (access_tokens_revoked) or another sensitive word in the key rules it
// out.
func tokenRateKey(k string) bool {
	lower := strings.ToLower(k)
	for _, word := range []string{"secret", "password", "credential", "authorization"} {
		if strings.Contains(lower, word) {
			return false
		}
	}
	words := keyWords(k)
	for i, word := range words {
		if word != "tokens" {
			continue
		}
		stem := strings.Join(words[:i], "")
		for _, q := range credentialTokenQualifiers {
			if strings.HasSuffix(stem, q) {
				return false
			}
		}
		return true
	}
	return false
}

// credentialTokenQualifiers mark a plural "*tokens" key as a collection of
// credentials (refresh_tokens, access_tokens) rather than a usage count.
var credentialTokenQualifiers = []string{
	"access", "refresh", "id", "bearer", "auth", "api", "registration",
	"session", "lease", "oauth", "bot", "webhook", "github", "csrf", "jwt", "device",
}

// tokenCountKey reports whether k names a token count or usage block
// (tokens, totalTokens, input_tokens, max_tokens) rather than a credential.
func tokenCountKey(k string) bool {
	key := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(k, "_", ""), "-", ""))
	stem, ok := strings.CutSuffix(key, "tokens")
	if !ok {
		return false
	}
	for _, q := range credentialTokenQualifiers {
		if strings.HasSuffix(stem, q) {
			return false
		}
	}
	return true
}

// maskExempt reports whether a value under a sensitive-looking key cannot be
// a credential and must stay visible (#9161). Booleans carry no secret; a
// token count is numeric, and a token usage block is an object that the
// caller keeps walking, so its fields are still scrubbed by key and shape.
// An issue key (owner/repo#number) under a field named exactly "key" is the
// contributor queue's hold argument and request body, not a key in the
// credential sense; it is still scrubbed by shape like any other string.
func maskExempt(k string, v any) bool {
	switch x := v.(type) {
	case bool:
		return true
	case string:
		return strings.EqualFold(strings.TrimSpace(k), "key") && contributorQueueKeyPattern.MatchString(x)
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number, map[string]any:
		return tokenCountKey(k)
	default:
		return false
	}
}
func maskLabel(k string) string {
	k = strings.ToLower(k)
	if strings.Contains(k, "token") {
		return "token"
	}
	if strings.Contains(k, "authorization") {
		return "authorization"
	}
	return "secret"
}

// looksSecret matches credential prefixes. The only hive-issued prefixed
// token is the task MCP lease (taskmcp.LeaseTokenPrefix); a bare "hive_"
// prefix would also mask identifiers such as hive_id or tool names.
func looksSecret(s string) bool {
	return strings.HasPrefix(s, "Bearer ") || strings.HasPrefix(s, "ghp_") || strings.HasPrefix(s, "github_pat_") || strings.HasPrefix(s, "hive_mcp_v1.")
}
func scrubOutboundString(s string) string {
	out := logscrub.ScrubString(s, logscrub.WithMarkers())
	if out != s {
		return out
	}
	if looksSecret(s) {
		return "[masked:secret-like]"
	}
	return s
}
func stringArg(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return strings.TrimSpace(v)
}
func toolErr(err error) *rpcError {
	if errors.Is(err, ErrForbidden) {
		return &rpcError{Code: -32003, Message: scrubOutboundString(err.Error())}
	}
	return &rpcError{Code: -32000, Message: scrubOutboundString(err.Error()), noChange: errors.Is(err, errNoChange)}
}
func writeRPC(w http.ResponseWriter, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func SortKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
func Errorf(format string, args ...any) error { return fmt.Errorf(format, args...) }

func Catalogue(writesEnabled bool, registry *WriteRegistry) map[string]any {
	return catalogue(writesEnabled, "", registry)
}

func catalogue(writesEnabled bool, unavailableReason string, registry *WriteRegistry) map[string]any {
	meta := writeMetadata(writesEnabled, unavailableReason)
	out := map[string]any{"exclusions": Exclusions(), "writes_enabled": writesEnabled, "write_operations": WriteOperationDescriptions(registry), "preview": meta.Preview, "confirm": meta.Confirm}
	if unavailableReason != "" {
		out["writes_unavailable_reason"] = unavailableReason
	}
	return out
}

func WriteOperationDescriptions(registry *WriteRegistry) []map[string]any {
	if registry == nil {
		registry = DefaultWriteRegistry()
	}
	ops := registry.Ops()
	out := make([]map[string]any, 0, len(ops))
	for _, op := range ops {
		out = append(out, map[string]any{"name": op.Name(), "description": op.Description(), "input_schema": op.InputSchema()})
	}
	return out
}
