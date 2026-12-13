package hub

import (
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
)

const hubMCPPageSize = 50

func (s *HubServer) handleHubMCP(w http.ResponseWriter, r *http.Request) {
	actor, tool, outcome := "", "", "unauthenticated"
	defer func() { s.logger.Info("audit: hub mcp", "actor", actor, "tool", tool, "outcome", outcome) }()
	w.Header().Set("Cache-Control", "no-store")

	// Only Hub sessions are accepted here, not a spoke key or a general
	// GitHub bearer. A scoped agent credential is a separate auth lane.
	var user *SaaSUser
	for _, value := range hubSessionCookieValues(r) {
		if login, ok := s.verifyHubUserCookie(value); ok {
			if user = loadSaaSUser(login); user != nil {
				actor = login
				break
			}
		}
	}
	if user == nil {
		writeJSONError(w, http.StatusUnauthorized, "hub session required")
		return
	}
	outcome = "forbidden"
	if user.Blocked || !isCSRFSafe(r) {
		writeJSONError(w, http.StatusForbidden, "hub session not permitted for this request")
		return
	}
	if s.blockIfImpersonatingWrite(w, r) {
		return
	}
	offsetSchema := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"offset": map[string]any{"type": "integer", "minimum": 0, "maximum": math.MaxInt32},
	}}
	tool, outcome = adminmcp.ServeReadOnlyToolsHTTP(w, r, "hive-hub-mcp", []adminmcp.ReadOnlyTool{{
		Name:        "list_hives",
		Description: "List visible hosted and self-hosted hives with online status and heartbeat age. Pass next_offset as offset to continue.",
		Schema:      offsetSchema,
		Read: func(args map[string]any) (any, bool) {
			return hubMCPPage(args, func() []hubMCPHive { return s.hubMCPHives(actor, user, time.Now()) })
		},
	}, {
		Name:        "fleet_health",
		Description: "Report heartbeat health (agents running and stopped, quota, disk, backends) for hives the caller owns. Pass next_offset as offset to continue.",
		Schema:      offsetSchema,
		Read: func(args map[string]any) (any, bool) {
			return hubMCPPage(args, func() []hubMCPFleetHealth { return s.hubMCPFleetHealth(actor, user, time.Now()) })
		},
	}})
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
	privateHosted := make(map[string]bool)
	for _, h := range listSaaSHives() {
		privateHosted[h.ID] = !h.IsPublic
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
				seconds := int64(max(0, now.Sub(h.LastAcceptedHeartbeatAt)) / time.Second)
				row.HeartbeatAgeSeconds = &seconds
			}
			visible[h.ID] = row
		}
	}

	// Match the public registry's stale-row and duplicate rules without
	// mutating it. Private rows require an existing owner authorization;
	// a legacy spoke's self-reported Owner is not proof of ownership.
	s.mu.RLock()
	publicHostedNames := make(map[string]bool)
	for _, h := range s.registry.Hives {
		if h.HiveType == "hosted" && h.IsPublic && !privateHosted[h.ID] {
			if age, ok := heartbeatAge(h.LastHeartbeat, now); !ok || age <= staleRemoveAge {
				publicHostedNames[h.Name] = true
			}
		}
	}
	for _, h := range s.registry.Hives {
		age, known := heartbeatAge(h.LastHeartbeat, now)
		online := known && age <= maxHeartbeatAge
		public := h.IsPublic && !privateHosted[h.ID] && (!known || age <= staleRemoveAge) &&
			(h.HiveType == "hosted" || online || !publicHostedNames[h.Name])
		row, authorized := visible[h.ID]
		if !public && !authorized && !admin && !grantedOwner(h.ID) {
			continue
		}
		if !authorized {
			row = hubMCPHive{ID: h.ID, Name: h.Name, Type: h.HiveType}
		} else if row.Type != "hosted" && h.Name != "" {
			row.Name = h.Name
		}
		row.Online = online
		if known {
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
				Name: a.Name, State: a.State, Backend: a.Backend, Enabled: a.Enabled,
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
