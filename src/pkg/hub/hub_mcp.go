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
	tool, outcome = adminmcp.ServeReadOnlyHTTP(w, r, "hive-hub-mcp", "list_hives",
		"List visible hosted and self-hosted hives with online status and heartbeat age. Pass next_offset as offset to continue.",
		map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"offset": map[string]any{"type": "integer", "minimum": 0, "maximum": math.MaxInt32},
		}}, func(args map[string]any) (any, bool) {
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
			hives := s.hubMCPHives(actor, user, time.Now())
			start := min(offset, len(hives))
			end := start + min(hubMCPPageSize, len(hives)-start)
			data := map[string]any{"hives": hives[start:end]}
			if end < len(hives) {
				data["next_offset"] = end
			}
			return data, true
		})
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
