package dashboard

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/governor"
)

// Budget pace offload roster and read (#24945). The governor's pace offload
// policy hands hive agent roles to eligible contributors; this reports who is
// connected to pick from, and serves the governor's live pace and
// recommendation at GET /api/governor/budget-pace (the admin MCP's
// budget_pace_read).

// PaceOffloadRoster reports every connected contributor relay, one entry per
// GitHub login, for the pace offload policy: Online when any of its
// connections has a fresh heartbeat and is not holding work for its own quota
// or an expired login, ModelAccepted when such a connection runs a model the
// hive accepts and is not held by the Model Filter, and BusyRoles the agent
// roles its connections are acting as. Suspended contributions report nobody.
func (h *ContributeWSHub) PaceOffloadRoster(now time.Time) []governor.PaceContributor {
	if h == nil || h.contributionsSuspended() {
		return nil
	}
	type sample struct {
		login, tier, role, model string
		backend, fusionTier      string
		profile                  *ContributorProfile
		online, modelHeld        bool
	}
	var samples []sample
	h.mu.RLock()
	for _, c := range h.connections {
		if c == nil {
			continue
		}
		c.mu.Lock()
		s := sample{role: normalizeAgentRole(c.role), model: c.model, backend: c.cliBackend, fusionTier: c.fusionTier, profile: c.profile}
		if c.profile != nil {
			s.login = strings.TrimSpace(c.profile.GitHubUsername)
			s.tier = c.profile.TrustTier
		}
		s.online = now.Sub(c.lastPong) <= wsHeartbeatTimeout && !c.quotaHeld && !c.loginHeld
		s.modelHeld = c.modelHold != nil || !c.modelPendingSince.IsZero()
		c.mu.Unlock()
		if s.login != "" {
			samples = append(samples, s)
		}
	}
	h.mu.RUnlock()

	byLogin := make(map[string]*governor.PaceContributor, len(samples))
	for _, s := range samples {
		pc, ok := byLogin[s.login]
		if !ok {
			pc = &governor.PaceContributor{ID: s.login, Tier: s.tier}
			byLogin[s.login] = pc
		}
		if s.online {
			pc.Online = true
			if allowed, _ := h.checkRelayModelAllowed(s.profile, s.backend, s.model, s.fusionTier); allowed && !s.modelHeld {
				pc.ModelAccepted = true
			}
		}
		if s.role != "" && !containsFold(pc.BusyRoles, s.role) {
			pc.BusyRoles = append(pc.BusyRoles, s.role)
		}
	}
	out := make([]governor.PaceContributor, 0, len(byLogin))
	for _, pc := range byLogin {
		sort.Strings(pc.BusyRoles)
		out = append(out, *pc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// PaceOffloadRoster is the hub's roster, or nil without a hub.
func (s *Server) PaceOffloadRoster(now time.Time) []governor.PaceContributor {
	if s == nil || s.contributeHub == nil {
		return nil
	}
	return s.contributeHub.PaceOffloadRoster(now)
}

func (s *Server) registerGovernorBudgetPaceRoutes() {
	s.mux.HandleFunc("GET /api/governor/budget-pace", s.handleGovernorBudgetPace)
}

// handleGovernorBudgetPace reports the governor's live budget pace and the
// pace offload recommendation. Read-only.
func (s *Server) handleGovernorBudgetPace(w http.ResponseWriter, r *http.Request) {
	if s.deps == nil || s.deps.Governor == nil {
		jsonError(w, "governor unavailable", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, s.deps.Governor.PaceOffloadStatus())
}
