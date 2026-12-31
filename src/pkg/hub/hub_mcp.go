package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
)

const hubMCPPageSize = 50

func (s *HubServer) handleHubMCP(w http.ResponseWriter, r *http.Request) {
	actor, tool, outcome := "", "", "unauthenticated"
	// target and operation are set only by the write tools, and only from a
	// hive argument that passed the DNS-label check and an allowlisted
	// operation name, so no free-form argument reaches the audit log.
	var target, operation, writeOutcome, tokenID, scopeHive string
	viaToken := false
	defer func() {
		s.logger.Info("audit: hub mcp", "actor", actor, "tool", tool, "outcome", outcome, "target", target, "operation", operation, "token_id", tokenID)
	}()
	w.Header().Set("Cache-Control", "no-store")

	// Accepted here: a scoped read-only Hub MCP token (bearer, handled first),
	// else a Hub session cookie. A spoke key or a general GitHub bearer is not.
	var user *SaaSUser
	var session string
	if raw, isToken := hubMCPBearer(r); isToken {
		// A scoped read-only token (#23448): one hive, owner-checked on every call.
		rec, ok := s.hubMCPTokens.verify(raw, time.Now())
		if ok {
			if user = loadSaaSUser(rec.Owner); user != nil && s.hubMCPOwnsHive(rec.Owner, user, rec.Hive) {
				actor, tokenID, scopeHive, viaToken = rec.Owner, rec.ID, rec.Hive, true
			} else {
				user = nil
			}
		}
		if user == nil {
			writeJSONError(w, http.StatusUnauthorized, "valid hub MCP token required")
			return
		}
	} else if actor, user, session = s.hubMCPSessionUser(r); user == nil {
		writeJSONError(w, http.StatusUnauthorized, "hub session required")
		return
	}
	outcome = "forbidden"
	if user.Blocked || (!viaToken && !isCSRFSafe(r)) {
		writeJSONError(w, http.StatusForbidden, "hub session not permitted for this request")
		return
	}
	if !viaToken && s.blockIfImpersonatingWrite(w, r) {
		return
	}
	offsetSchema := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"offset": map[string]any{"type": "integer", "minimum": 0, "maximum": math.MaxInt32},
	}}
	tools := []adminmcp.ReadOnlyTool{{
		Name:        "list_hives",
		Description: "List visible hosted and self-hosted hives with online status and heartbeat age. Pass next_offset as offset to continue.",
		Schema:      offsetSchema,
		Read: func(args map[string]any) (any, bool) {
			return hubMCPPage(args, func() []hubMCPHive {
				return slices.DeleteFunc(s.hubMCPHives(actor, user, time.Now()), func(h hubMCPHive) bool { return scopeHive != "" && h.ID != scopeHive })
			})
		},
	}, {
		Name:        "fleet_health",
		Description: "Report heartbeat health (agents running and stopped, quota, disk, backends and models) for hives the caller owns. Pass next_offset as offset to continue.",
		Schema:      offsetSchema,
		Read: func(args map[string]any) (any, bool) {
			return hubMCPPage(args, func() []hubMCPFleetHealth {
				return slices.DeleteFunc(s.hubMCPFleetHealth(actor, user, time.Now()), func(h hubMCPFleetHealth) bool { return scopeHive != "" && h.ID != scopeHive })
			})
		},
	}, {
		Name:        "list_registry",
		Description: "List the public hive registry (hosted and self-hosted): id, name, type, org, repos, version and online status. Being listed grants no access. Pass next_offset as offset to continue.",
		Schema:      offsetSchema,
		Read: func(args map[string]any) (any, bool) {
			return hubMCPPage(args, func() []hubMCPRegistryHive { return s.hubMCPRegistry(time.Now()) })
		},
	}, {
		Name:        "contributor_trust_tiers",
		Description: "Report one contributor's trust tier on each public hive whose public leaderboard lists them. Read-only; grants nothing. Pass next_offset as offset to continue.",
		Schema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"login"}, "properties": map[string]any{
			"login":  map[string]any{"type": "string", "minLength": 1, "maxLength": 100},
			"offset": map[string]any{"type": "integer", "minimum": 0, "maximum": math.MaxInt32},
		}},
		Read: func(args map[string]any) (any, bool) {
			login, ok := args["login"].(string)
			if login = strings.TrimSpace(login); !ok || login == "" || len(login) > 100 {
				return nil, false
			}
			delete(args, "login")
			return hubMCPPage(args, func() []hubMCPTrustTier { return s.hubMCPTrustTiers(login) })
		},
	}, {
		Name:        "write_preview",
		Description: "Preview one write on one hosted hive through that hive's own admin MCP, as the caller: agent.backend, agent.model, agent.nudge (kick), agent.pause or agent.resume. Nothing changes; confirm with write_confirm naming the same hive.",
		Write:       true,
		Schema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"hive", "operation", "args"}, "properties": map[string]any{
			"hive":      map[string]any{"type": "string", "minLength": 1},
			"operation": map[string]any{"type": "string", "enum": hubMCPWriteOps},
			"args":      map[string]any{"type": "object"},
		}},
		Read: func(args map[string]any) (any, bool) {
			hive, ok1 := args["hive"].(string)
			op, ok2 := args["operation"].(string)
			opArgs, ok3 := args["args"].(map[string]any)
			if !ok1 || !ok2 || !ok3 || len(args) != 3 || !slices.Contains(hubMCPWriteOps, op) || !hubMCPHiveIDPattern.MatchString(hive) {
				return nil, false
			}
			operation = op
			data, code := s.hubMCPWrite(r.Context(), actor, user, session, hive, adminmcp.ToolWritePreview, map[string]any{"operation": op, "args": opArgs})
			target, writeOutcome = hive, code
			if code == "ok" {
				s.hubMCPConfirms.issue(actor, hive, op, data, time.Now())
			}
			return data, true
		},
	}, {
		Name:        "write_confirm",
		Description: "Confirm a write_preview on the same hosted hive. Your role on that hive is checked again, and the hive checks its own admin_mcp.writes_enabled switch again before anything changes.",
		Write:       true,
		Schema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"hive", "confirmation_id"}, "properties": map[string]any{
			"hive":            map[string]any{"type": "string", "minLength": 1},
			"confirmation_id": map[string]any{"type": "string", "minLength": 1},
		}},
		Read: func(args map[string]any) (any, bool) {
			hive, ok1 := args["hive"].(string)
			id, ok2 := args["confirmation_id"].(string)
			if !ok1 || !ok2 || id == "" || len(args) != 2 || !hubMCPHiveIDPattern.MatchString(hive) {
				return nil, false
			}
			var data map[string]any
			data, writeOutcome, operation = s.hubMCPConfirm(r.Context(), actor, user, session, hive, id)
			target = hive
			return data, true
		},
	}}
	if viaToken {
		// A scoped token never writes: the write tools are not even listed.
		tools = slices.DeleteFunc(tools, func(t adminmcp.ReadOnlyTool) bool { return t.Write })
	}
	tool, outcome = adminmcp.ServeReadOnlyToolsHTTP(w, r, "hive-hub-mcp", tools)
	if outcome == "ok" && writeOutcome != "" {
		outcome = writeOutcome
	}
}

// hubMCPWriteOps are the spoke admin MCP write operations the hub MCP
// forwards (#23472): set an agent's backend or model, kick an agent with a
// prompt, and pause or resume an agent's lane. Each runs on the target hive
// exactly as its own admin MCP runs it.
var hubMCPWriteOps = []string{adminmcp.WriteOpAgentBackend, adminmcp.WriteOpAgentModel, adminmcp.WriteOpAgentNudge, adminmcp.WriteOpAgentPause, adminmcp.WriteOpAgentResume}

// hubMCPHiveIDPattern keeps a write's hive argument to one DNS label, so it
// can only ever name <id>.<spoke domain>.
var hubMCPHiveIDPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// hubMCPSpokeEndpoint is the hosted hive's own admin MCP endpoint. The host
// is derived from the hub-provisioned hive ID, never from the spoke's
// self-reported DashboardURL. A var so tests can point it at a fake spoke.
var hubMCPSpokeEndpoint = func(hiveID string) string {
	return (&url.URL{Scheme: "https", Host: hiveID + "." + hubSpokeDomain(), Path: "/api/admin/mcp"}).String()
}

const (
	hubMCPWriteTimeout  = 30 * time.Second
	hubMCPWriteMaxBytes = 1 << 20
	hubMCPMessageMax    = 300
)

// hubMCPWrite forwards one write_preview or write_confirm to one hosted
// hive's admin MCP and returns the result with an audit outcome: "ok", or the
// error code also returned in the result.
//
// The hub's own check comes first, at preview and again at confirm: the
// caller must hold owner or read-write on the hive (the canonical owner, or
// an unexpired grant). A hub session alone is not enough, and hub admin is
// not a role on a hive. The call then goes to https://<id>.<spoke domain>
// carrying only the caller's own hub session cookie, the same request the
// caller's browser makes to that hive. The hive's ingress auth-check
// resolves the caller's role on the hive, and the hive's admin MCP binds the
// confirmation to the caller, re-checks admin_mcp.writes_enabled at confirm,
// and records the write in its own audit log as the caller. The hub never
// reads, sends or stores a per-hive credential here, and copies no response
// header back.
func (s *HubServer) hubMCPWrite(ctx context.Context, actor string, user *SaaSUser, session, hiveID, tool string, arguments map[string]any) (map[string]any, string) {
	refuse := func(code, message string) (map[string]any, string) {
		return hubMCPRefusal(hiveID, code, message)
	}
	if data, code, refused := s.hubMCPWriteRole(actor, user, hiveID); refused {
		return data, code
	}

	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": arguments}})
	if err != nil {
		return refuse("invalid_arguments", "the write arguments could not be encoded")
	}
	ctx, cancel := context.WithTimeout(ctx, hubMCPWriteTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hubMCPSpokeEndpoint(hiveID), bytes.NewReader(body))
	if err != nil {
		return refuse("hive_unreachable", "the hub could not reach this hive")
	}
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: "hive_hub_user", Value: session})
	client := &http.Client{
		// Never follow a redirect away from the hive's own host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     hiveConfigTransport,
	}
	resp, err := client.Do(req)
	if err != nil {
		return refuse("hive_unreachable", "the hub could not reach this hive")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		data, code := refuse("hive_refused", "the hive refused the request")
		data["status"] = resp.StatusCode
		return data, code
	}
	var rpc struct {
		Result *struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, hubMCPWriteMaxBytes)).Decode(&rpc) != nil {
		return refuse("invalid_hive_response", "the hive's answer could not be read")
	}
	if rpc.Error != nil {
		message := rpc.Error.Message
		if len(message) > hubMCPMessageMax {
			message = message[:hubMCPMessageMax]
		}
		return refuse("hive_refused", message)
	}
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	if rpc.Result == nil || len(rpc.Result.Content) != 1 || json.Unmarshal([]byte(rpc.Result.Content[0].Text), &envelope) != nil || envelope.Data == nil {
		return refuse("invalid_hive_response", "the hive's answer could not be read")
	}
	data := envelope.Data
	data["hive"] = hiveID
	if t := data["type"]; t == "refusal" || t == "hive-refusal" {
		return data, "hive_refused"
	}
	return data, "ok"
}

func hubMCPRefusal(hiveID, code, message string) (map[string]any, string) {
	return map[string]any{"hive": hiveID, "error": code, "message": message}, code
}

// hubMCPWriteRole is the hub's own check before any write reaches a hive:
// the hive must be hosted, and the caller must hold owner or read-write on
// it (the canonical owner, or an unexpired grant).
func (s *HubServer) hubMCPWriteRole(actor string, user *SaaSUser, hiveID string) (map[string]any, string, bool) {
	refuse := func(code, message string) (map[string]any, string, bool) {
		data, code := hubMCPRefusal(hiveID, code, message)
		return data, code, true
	}
	if loadSaaSHive(hiveID) == nil {
		if s.hubMCPSelfHosted(hiveID) {
			return refuse("self_hosted_writes_unsupported", "hub MCP writes reach hosted hives only; use this hive's own admin MCP")
		}
		return refuse("no_write_role", "you hold no owner or read-write role on this hive")
	}
	role := user.Hives[hiveID]
	if accessGrantExpired(user.HiveExpiry[hiveID], time.Now()) {
		role = ""
	}
	if s.userOwnsHive(actor, hiveID) {
		role = roleOwner
	}
	if role != roleOwner && role != "read-write" {
		return refuse("no_write_role", "you hold no owner or read-write role on this hive")
	}
	return nil, "", false
}

// hubMCPConfirm forwards one write_confirm and returns the result, the audit
// outcome and the audit operation. Only a confirmation this hub issued, from
// a successful write_preview of an allowlisted operation by the same caller
// on the same hive and not yet expired, is sent to the hive: the hive's own
// admin MCP would otherwise run any write pending for the caller, including
// one previewed outside the hub's allowlist. The operation recorded at
// preview is audited whatever the outcome.
func (s *HubServer) hubMCPConfirm(ctx context.Context, actor string, user *SaaSUser, session, hiveID, id string) (map[string]any, string, string) {
	op, issued := s.hubMCPConfirms.lookup(actor, hiveID, id, time.Now())
	if data, code, refused := s.hubMCPWriteRole(actor, user, hiveID); refused {
		return data, code, op
	}
	if !issued {
		data, code := hubMCPRefusal(hiveID, "unknown_confirmation", "this hub issued no unexpired confirmation with that id to you for this hive; preview the write again")
		return data, code, ""
	}
	data, code := s.hubMCPWrite(ctx, actor, user, session, hiveID, adminmcp.ToolWriteConfirm, map[string]any{"confirmation_id": id})
	if code == "ok" {
		s.hubMCPConfirms.remove(id)
	}
	return data, code, op
}

// hubMCPConfirmStore remembers each confirmation a hive returned to a hub
// MCP write_preview, with the caller, the hive and the allowlisted operation
// it was issued for. Memory only: after a restart a pending write is
// previewed again. The zero value is ready to use.
type hubMCPConfirmStore struct {
	mu      sync.Mutex
	pending map[string]hubMCPConfirmEntry
}

type hubMCPConfirmEntry struct {
	actor, hive, operation string
	expires                time.Time
}

// hubMCPConfirmMaxTTL caps how long the hub honours a confirmation whatever
// expiry the hive reports.
const hubMCPConfirmMaxTTL = 24 * time.Hour

// issue records the confirmation_id of a successful preview. The expiry is
// the hive's expires_at, or the admin MCP default when it is missing or out
// of range.
func (c *hubMCPConfirmStore) issue(actor, hive, op string, data map[string]any, now time.Time) {
	id, _ := data["confirmation_id"].(string)
	if id == "" || !slices.Contains(hubMCPWriteOps, op) {
		return
	}
	expires := now.Add(adminmcp.DefaultConfirmationTTL)
	if raw, ok := data["expires_at"].(string); ok {
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil && t.After(now) && t.Before(now.Add(hubMCPConfirmMaxTTL)) {
			expires = t
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending == nil {
		c.pending = map[string]hubMCPConfirmEntry{}
	}
	for k, e := range c.pending {
		if !now.Before(e.expires) {
			delete(c.pending, k)
		}
	}
	c.pending[id] = hubMCPConfirmEntry{actor: actor, hive: hive, operation: op, expires: expires}
}

// lookup returns the operation of id if this hub issued it to actor for
// hive and it has not expired.
func (c *hubMCPConfirmStore) lookup(actor, hive, id string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.pending[id]
	if !ok || e.actor != actor || e.hive != hive || !now.Before(e.expires) {
		return "", false
	}
	return e.operation, true
}

func (c *hubMCPConfirmStore) remove(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pending, id)
}

// hubMCPSelfHosted reports whether hiveID names a self-hosted hive the hub
// knows: a BYO registration or a non-hosted registry row.
func (s *HubServer) hubMCPSelfHosted(hiveID string) bool {
	for _, h := range s.selfService.list() {
		if h.ID == hiveID {
			return true
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, h := range s.registry.Hives {
		if h.ID == hiveID && h.HiveType != "hosted" {
			return true
		}
	}
	return false
}

// hubMCPRegistryHive is one public registry row with only descriptive
// fields: no URL, credential, health or diagnostic field is copied.
type hubMCPRegistryHive struct {
	ID                  string   `json:"id"`
	Name                string   `json:"name"`
	Type                string   `json:"hive_type"`
	Org                 string   `json:"org"`
	Repos               []string `json:"repos"`
	Version             string   `json:"version"`
	Online              bool     `json:"online"`
	HeartbeatAgeSeconds *int64   `json:"heartbeat_age_seconds"`
}

// livePrivateSaaSHiveIDs returns the IDs of the hosted hives whose SaaS
// record is private now. A registry row carries the SaaS visibility only as
// of its last heartbeat; the public rule takes the stricter of the two, so a
// hive made private is hidden at once on every surface (#23626). hives comes
// from listSaaSHives, which reads the SaaS store: call it without s.mu.
// Moved out of server.go so that file keeps shrinking (go-file-size-ratchet);
// three of its four callers are the hub MCP readers below.
func livePrivateSaaSHiveIDs(hives []SaaSHive) map[string]bool {
	private := make(map[string]bool)
	for _, h := range hives {
		if !h.IsPublic {
			private[h.ID] = true
		}
	}
	return private
}

// hubMCPRegistry lists the rows GET /api/registry already serves to anyone
// (publicRegistryHivesLocked), hosted and self-hosted alike, ordered by ID.
// The caller's own private hives are not added: listing is not access.
func (s *HubServer) hubMCPRegistry(now time.Time) []hubMCPRegistryHive {
	livePrivate := livePrivateSaaSHiveIDs(listSaaSHives())
	s.sweepStaleHives()
	s.mu.RLock()
	defer s.mu.RUnlock()
	public := s.publicRegistryHivesLocked(livePrivate)
	out := make([]hubMCPRegistryHive, 0, len(public))
	for _, h := range public {
		row := hubMCPRegistryHive{ID: h.ID, Name: h.Name, Type: h.HiveType, Org: h.Org, Repos: append([]string{}, h.Repos...), Version: h.Version, Online: h.Online}
		if age, known := heartbeatAge(h.LastHeartbeat, now); known {
			seconds := int64(age / time.Second)
			row.HeartbeatAgeSeconds = &seconds
		}
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b hubMCPRegistryHive) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// hubMCPTrustTier is one contributor's trust tier on one public hive.
type hubMCPTrustTier struct {
	HiveID    string `json:"hive_id"`
	HiveName  string `json:"hive_name"`
	TrustTier string `json:"trust_tier"`
}

// hubMCPTrustTiers returns login's trust tier on each public hive whose
// public leaderboard lists it: the same rows and tiers GET /api/registry
// already publishes. A tier on one hive grants nothing on another.
func (s *HubServer) hubMCPTrustTiers(login string) []hubMCPTrustTier {
	livePrivate := livePrivateSaaSHiveIDs(listSaaSHives())
	s.sweepStaleHives()
	s.mu.RLock()
	defer s.mu.RUnlock()
	public := s.publicRegistryHivesLocked(livePrivate)
	out := []hubMCPTrustTier{}
	for _, h := range public {
		for _, lb := range h.Leaderboard {
			if lb.GitHubUsername != "" && strings.EqualFold(lb.GitHubUsername, login) {
				out = append(out, hubMCPTrustTier{HiveID: h.ID, HiveName: h.Name, TrustTier: lb.TrustTier})
				break
			}
		}
	}
	slices.SortFunc(out, func(a, b hubMCPTrustTier) int { return strings.Compare(a.HiveID, b.HiveID) })
	return out
}

// hubMCPPage validates the optional offset argument and returns one page of
// rows under "hives", with next_offset when more remain.
func hubMCPPage[T any](args map[string]any, rows func() []T) (any, bool) {
	var offset int
	if raw, present := args["offset"]; present {
		n, ok := raw.(float64)
		if !ok || n < 0 || n > math.MaxInt32 || math.Trunc(n) != n {
			return nil, false
		}
		offset = int(n)
		delete(args, "offset")
	}
	if len(args) != 0 {
		return nil, false
	}
	hives := rows()
	start := min(offset, len(hives))
	end := start + min(hubMCPPageSize, len(hives)-start)
	data := map[string]any{"hives": hives[start:end]}
	if end < len(hives) {
		data["next_offset"] = end
	}
	return data, true
}

type hubMCPHive struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Type                string `json:"hive_type"`
	Online              bool   `json:"online"`
	HeartbeatAgeSeconds *int64 `json:"heartbeat_age_seconds"`
}

func (s *HubServer) hubMCPHives(actor string, user *SaaSUser, now time.Time) []hubMCPHive {
	admin := isHubAdmin(actor)
	grantedOwner := func(id string) bool {
		return user.Hives[id] == roleOwner && !accessGrantExpired(user.HiveExpiry[id], now)
	}
	visible := make(map[string]hubMCPHive)
	saasHives := listSaaSHives()
	for _, h := range saasHives {
		if admin || grantedOwner(h.ID) || canonicalEqual(h.Owner, actor) {
			name := h.ProjectName
			if name == "" {
				name = h.ID
			}
			visible[h.ID] = hubMCPHive{ID: h.ID, Name: name, Type: "hosted"}
		}
	}
	for _, h := range s.selfService.list() {
		if selfServiceOwns(h, actor) {
			row := hubMCPHive{ID: h.ID, Name: h.ID, Type: SelfServiceHiveType}
			if !h.LastAcceptedHeartbeatAt.IsZero() {
				age := now.Sub(h.LastAcceptedHeartbeatAt)
				if age < 0 {
					age = 0
				}
				seconds := int64(age / time.Second)
				row.HeartbeatAgeSeconds = &seconds
			}
			visible[h.ID] = row
		}
	}

	// Public rows are exactly the public registry's (publicRegistryHivesLocked);
	// other rows need an existing owner authorization: a legacy spoke's
	// self-reported Owner is not proof of ownership.
	livePrivate := livePrivateSaaSHiveIDs(saasHives)
	s.sweepStaleHives()
	s.mu.RLock()
	publicIDs := make(map[string]bool)
	for _, h := range s.publicRegistryHivesLocked(livePrivate) {
		publicIDs[h.ID] = true
	}
	for _, h := range s.registry.Hives {
		row, authorized := visible[h.ID]
		if !publicIDs[h.ID] && !authorized && !admin && !grantedOwner(h.ID) {
			continue
		}
		if !authorized {
			row = hubMCPHive{ID: h.ID, Name: h.Name, Type: h.HiveType}
		} else if row.Type != "hosted" && h.Name != "" {
			row.Name = h.Name
		}
		row.Online = h.Online
		if age, known := heartbeatAge(h.LastHeartbeat, now); known {
			seconds := int64(age / time.Second)
			row.HeartbeatAgeSeconds = &seconds
		}
		visible[h.ID] = row
	}
	s.mu.RUnlock()

	out := make([]hubMCPHive, 0, len(visible))
	for _, row := range visible {
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b hubMCPHive) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// hubMCPFleetHealth is one owned hive's heartbeat-reported health. Every
// field is a count, enum, name or size the spoke already reports; free-text
// diagnostics, URLs and credential-bearing fields are never copied.
type hubMCPFleetHealth struct {
	ID                  string              `json:"id"`
	Name                string              `json:"name"`
	Type                string              `json:"hive_type"`
	Online              bool                `json:"online"`
	HeartbeatAgeSeconds *int64              `json:"heartbeat_age_seconds"`
	Version             string              `json:"version,omitempty"`
	Agents              hubMCPAgentCounts   `json:"agents"`
	AgentDetails        []hubMCPAgentHealth `json:"agent_details"`
	Providers           []hubMCPProvider    `json:"providers"`
	Quota               hubMCPQuota         `json:"quota"`
	Disk                *hubMCPDisk         `json:"disk"`
}

type hubMCPAgentCounts struct {
	Running        int `json:"running"`
	Stopped        int `json:"stopped"`
	Paused         int `json:"paused"`
	QuotaExhausted int `json:"quota_exhausted"`
	NeedsLogin     int `json:"needs_login"`
}

type hubMCPAgentHealth struct {
	Name           string `json:"name"`
	State          string `json:"state"`
	Backend        string `json:"backend,omitempty"`
	Model          string `json:"model,omitempty"`
	Enabled        bool   `json:"enabled"`
	Paused         bool   `json:"paused"`
	QuotaExhausted bool   `json:"quota_exhausted"`
	NeedsLogin     bool   `json:"needs_login"`
}

type hubMCPProvider struct {
	Provider          string `json:"provider"`
	AuthState         string `json:"auth_state"`
	AvailabilityState string `json:"availability_state"`
}

type hubMCPQuota struct {
	BudgetCurrentSpend    *int64 `json:"budget_current_spend"`
	BudgetLimit           *int64 `json:"budget_limit"`
	BudgetExhausted       *bool  `json:"budget_exhausted"`
	ProviderLimitHiveWide bool   `json:"provider_limit_hive_wide"`
	ProviderLimitAgents   int    `json:"provider_limit_agents"`
}

type hubMCPDisk struct {
	Bytes         int64   `json:"bytes"`
	CapacityBytes int64   `json:"capacity_bytes"`
	Percent       float64 `json:"percent"`
	GuardTripped  bool    `json:"guard_tripped"`
}

// hubMCPFleetHealth returns health for the hives whose full operational
// status the caller may already read: the same owner-only boundary as
// handleHiveStatus (creator, unexpired granted owner, hub admin) for hosted
// hives, and the registering owner for BYO hives. Public visibility and
// read grants are not enough; other hives are omitted.
func (s *HubServer) hubMCPFleetHealth(actor string, user *SaaSUser, now time.Time) []hubMCPFleetHealth {
	admin := isHubAdmin(actor)
	owned := make(map[string]hubMCPFleetHealth)
	for _, h := range listSaaSHives() {
		grantedOwner := user.Hives[h.ID] == roleOwner && !accessGrantExpired(user.HiveExpiry[h.ID], now)
		if admin || grantedOwner || canonicalEqual(h.Owner, actor) {
			name := h.ProjectName
			if name == "" {
				name = h.ID
			}
			owned[h.ID] = hubMCPFleetHealth{ID: h.ID, Name: name, Type: "hosted"}
		}
	}
	for _, h := range s.selfService.list() {
		if _, hosted := owned[h.ID]; !hosted && selfServiceOwns(h, actor) {
			owned[h.ID] = hubMCPFleetHealth{ID: h.ID, Name: h.ID, Type: SelfServiceHiveType}
		}
	}

	s.mu.RLock()
	for i := range s.registry.Hives {
		h := &s.registry.Hives[i]
		row, ok := owned[h.ID]
		if !ok {
			continue
		}
		if row.Type != "hosted" && h.Name != "" {
			row.Name = h.Name
		}
		age, known := heartbeatAge(h.LastHeartbeat, now)
		row.Online = known && age <= maxHeartbeatAge
		if known {
			seconds := int64(age / time.Second)
			row.HeartbeatAgeSeconds = &seconds
		}
		row.Version = h.Version
		for _, a := range h.Agents {
			if a.State == "running" {
				row.Agents.Running++
			} else {
				row.Agents.Stopped++
			}
			if a.Paused {
				row.Agents.Paused++
			}
			if a.QuotaExhausted {
				row.Agents.QuotaExhausted++
			}
			if a.NeedsLogin {
				row.Agents.NeedsLogin++
			}
			row.AgentDetails = append(row.AgentDetails, hubMCPAgentHealth{
				Name: a.Name, State: a.State, Backend: a.Backend, Model: a.Model, Enabled: a.Enabled,
				Paused: a.Paused, QuotaExhausted: a.QuotaExhausted, NeedsLogin: a.NeedsLogin,
			})
		}
		for _, p := range h.Providers {
			row.Providers = append(row.Providers, hubMCPProvider{Provider: p.Provider, AuthState: p.AuthState, AvailabilityState: p.AvailabilityState})
		}
		row.Quota = hubMCPQuota{
			BudgetCurrentSpend:    h.BudgetCurrentSpend,
			BudgetLimit:           h.BudgetLimit,
			BudgetExhausted:       h.BudgetExhausted,
			ProviderLimitHiveWide: h.ProviderLimitHiveWide,
			ProviderLimitAgents:   len(h.ProviderLimitAgents),
		}
		if dv := h.DataVolume; dv != nil {
			row.Disk = &hubMCPDisk{Bytes: dv.Bytes, CapacityBytes: dv.CapacityBytes, Percent: dv.Percent, GuardTripped: dv.GuardTripped}
		}
		owned[h.ID] = row
	}
	s.mu.RUnlock()

	out := make([]hubMCPFleetHealth, 0, len(owned))
	for _, row := range owned {
		if row.AgentDetails == nil {
			row.AgentDetails = []hubMCPAgentHealth{}
		}
		if row.Providers == nil {
			row.Providers = []hubMCPProvider{}
		}
		out = append(out, row)
	}
	slices.SortFunc(out, func(a, b hubMCPFleetHealth) int { return strings.Compare(a.ID, b.ID) })
	return out
}
