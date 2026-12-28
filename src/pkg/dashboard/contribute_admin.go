package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// requireContributorWrite enforces owner/read-write authorization on the
// contributor mutation endpoints (trust/revoke/delete) that the Management &
// Operations tab surfaces as admin controls.
//
// These handlers live under the /api/contributors/... path. Each mutation handler
// must enforce the write boundary itself, because these routes are otherwise only
// as protected as the surrounding auth layer — and on a direct OpenShift Route or
// in-cluster (no hub nginx, no NetworkPolicy) there is NO auth layer in front.
//
// SECURITY (C5): FAIL CLOSED. An absent/empty X-Hive-Role is treated as NOT
// authorized (deny), not as owner. The previous code defaulted an absent header to
// "owner" for "local/dev, no hub nginx" convenience — but that same absence is
// exactly what an anonymous caller hitting the pod directly (bypassing the hub
// nginx that would otherwise inject the header) presents. Combined with the
// prefix-match bug that exempted /api/contributors/... from authentication, an
// unauthenticated caller could promote/revoke/delete/requeue contributors. Only an
// explicit owner/read-write role may mutate; everything else (absent, "read", or
// any unrecognized value) is rejected. UI hiding on the ops tab is UX; this is the
// security boundary.
func (s *Server) requireContributorWrite(w http.ResponseWriter, r *http.Request) bool {
	role := r.Header.Get("X-Hive-Role")
	if role != config.RoleOwner && role != config.RoleReadWrite {
		jsonError(w, "your permissions on this hive are read-only, so changes are not allowed. Contact the owner of this hive to ask for write permissions.", http.StatusForbidden)
		return false
	}
	return true
}

// paneTailViewer reports whether this request may see agent pane output —
// the pane_tail on a fleet row or a task-run record (#7317 item 3).
//
// Pane text is what the agent printed: more sensitive than the bounded reason
// string the same endpoints already serve anonymously, since it can carry
// repository paths, partial secrets the redactor did not recognize, or a
// half-typed credential prompt. So it follows the same line the per-clanker
// controls draw: owner and read-write see it, everyone else does not.
//
// The empty-role case mirrors requestRoleAllowsOwner, not requireContributorWrite:
// on a spoke with any auth boundary an absent X-Hive-Role is an anonymous caller
// and gets nothing, while on a genuinely open spoke (no token, no allowlist) the
// whole dashboard is already anonymous and hiding one field from its only
// operator would be theatre. Read-only decision, no side effects.
func (s *Server) paneTailViewer(r *http.Request) bool {
	role := r.Header.Get("X-Hive-Role")
	if role == config.RoleOwner || role == config.RoleReadWrite {
		return true
	}
	if role == "" {
		return s.authToken == "" && !s.directRouteAuthzEnabled()
	}
	return false
}

func (s *Server) handleContributorsList(w http.ResponseWriter, r *http.Request) {
	profiles := listContributorProfiles()
	if profiles == nil {
		profiles = []ContributorProfile{}
	}
	var liveStates map[string]ContributorLiveState
	var heartbeats map[string]time.Time
	var pushHolds map[string][]ContributorRepoPushHoldView
	var quotaHolds map[string][]ContributorQuotaHoldView
	var credentialProblems map[string]*ContributorCredentialProblemView
	var relayInstances map[string][]RelayInstanceView
	window := config.DefaultPresenceWindow
	now := time.Now()
	if s.contributeHub != nil {
		liveStates = s.contributeHub.LiveStates()
		heartbeats = s.contributeHub.LastHeartbeats()
		window = s.contributeHub.presenceWindow()
		pushHolds = s.contributeHub.RepoPushHolds(now)
		quotaHolds = s.contributeHub.QuotaHolds(now)
		credentialProblems = s.contributeHub.CredentialProblems(now)
		relayInstances = s.contributeHub.RelayInstances()
	}
	for i := range profiles {
		profiles[i].Online = countOnlineContributors(profiles[i:i+1], heartbeats, window, now) == 1
		policy := s.contributorTokenPolicy()
		if err := policy.migrate(&profiles[i], time.Now().UTC()); err != nil {
			jsonError(w, "Token migration failed; retry", http.StatusConflict)
			return
		}
		profiles[i].TokenRotationDue = policy.rotationDue(&profiles[i], time.Now().UTC())
		profiles[i].TokenPlain = ""
		profiles[i].RegistrationToken = ""
		// Registration client is shown only as a per-client count (#24544).
		profiles[i].RegisteredVia = nil
		profiles[i].EligibleForTrusted = contributorEligibleForTrusted(&profiles[i])
		if ls, ok := liveStates[profiles[i].ContributorID]; ok {
			profiles[i].Active = ls.Active
			profiles[i].CurrentTask = ls.CurrentTask
			profiles[i].ActiveTasks = ls.Tasks
			profiles[i].Sessions = ls.Sessions
			profiles[i].CanUpdateWorkflows = ls.CanUpdateWorkflows
		}
		profiles[i].RepoPushHolds = pushHolds[profiles[i].ContributorID]
		profiles[i].QuotaHolds = quotaHolds[profiles[i].ContributorID]
		profiles[i].CredentialProblem = credentialProblems[profiles[i].ContributorID]
	}
	resp := map[string]any{
		"contributors":    profiles,
		"contributorPool": s.contributorPoolStatus(profiles, window),
		"relay_instances": relayInstances,
		// Per-clanker MTTR / rework with each clanker's recent PRs, keyed
		// by lowercased username (hivecommons/hive#20604).
		"clanker_stats": s.clankerStatsEntries(profiles, now),
	}
	// Owner-only: the data a contributor card needs to grant a Clanker role
	// there. Omitted entirely for any other viewer, so the card has nothing to
	// render and the write path (PUT /api/config/governor/hub, owner-only)
	// stays the server-side boundary.
	if s.requestIsOwner(r) {
		resp["clanker_agent"] = s.clankerAgentCardData(profiles)
	}
	jsonResponse(w, resp)
}

// requestIsOwner reports whether authenticate established a verified owner
// session. It is the read-side twin of requireOwnerRole and never mutates.
func (s *Server) requestIsOwner(r *http.Request) bool {
	if r == nil {
		return false
	}
	return isOwnerRole(r.Header.Get("X-Hive-Role")) && r.Header.Get(ownerRoleVerifiedHeader) == "true"
}

// clankerAgentCardData is the contributor card's Clanker grant payload:
//   - roles_available: every role a Clanker may be offered at all (configured,
//     enabled, supervisor excluded), so a card can name a role that is not
//     permitted and point at the settings panel;
//   - roles_permitted: hub.clanker_agent_roles, the roles grantable today;
//   - role_floors: the trust tier each permitted role needs, so a card can say
//     honestly that a below-floor tick will still be refused at admission;
//   - grants: login -> roles, built once as a map so a contributor with many
//     grants costs a lookup, not a scan of the whole grant list per card.
func (s *Server) clankerAgentCardData(profiles []ContributorProfile) map[string]any {
	var cfg *config.Config
	if s != nil && s.deps != nil {
		cfg = s.deps.Config
	}
	if cfg == nil {
		return map[string]any{
			"roles_available": []string{},
			"roles_permitted": []string{},
			"role_floors":     map[string]string{},
			"grants":          map[string][]string{},
			"grant_limits":    map[string]map[string]int{},
			"runners":         map[string]map[string]int{},
		}
	}
	grants := make(map[string][]string, len(profiles))
	limits := map[string]map[string]int{}
	for _, grant := range cfg.Hub.ClankerAgentGrants {
		login := strings.ToLower(strings.TrimSpace(grant.Login))
		role := strings.ToLower(strings.TrimSpace(grant.Role))
		if login == "" || role == "" {
			continue
		}
		grants[login] = append(grants[login], role)
		if grant.MaxRunners > 0 {
			if limits[login] == nil {
				limits[login] = map[string]int{}
			}
			limits[login][role] = grant.MaxRunners
		}
	}
	for login := range grants {
		sort.Strings(grants[login])
	}
	permitted := normalizeClankerAgentRoles(cfg.Hub.ClankerAgentRoles)
	floors := make(map[string]string, len(permitted))
	for _, role := range permitted {
		floors[role] = config.ClankerAgentRoleFloor(role)
	}
	return map[string]any{
		"roles_available": clankerAgentRoleChoices(cfg),
		// Permitted roles and grants left behind by a removed agent: they
		// admit nobody and are listed so an operator can clear them.
		"orphans":         cfg.ClankerAgentOrphans(),
		"roles_permitted": permitted,
		"role_floors":     floors,
		"grants":          grants,
		// grant_limits is login -> role -> max_runners, present only where an
		// operator set a cap, so "no entry" reads as the default (no cap).
		"grant_limits": limits,
		// runners is login -> role -> live runners right now.
		"runners": s.clankerRunnerCounts(time.Now()),
	}
}

// clankerRunnerCounts reports the live relay Clanker runners per login and
// role, so an operator can answer "how many is this contributor actually
// running" without reading the contributor's laptop. It counts the relay rows
// of the agent status payload (ClankerAgents: fresh heartbeat and a grant the
// live config still allows), so the number here and the fleet view agree.
//
// External presence rows are excluded on purpose. They are a display
// heartbeat, not a runner: counting them would make the role-trust card and
// the governor's clanker_agent_runners report presence-only workers, and would
// contradict the documented guarantee that presence never counts toward
// max_runners. Admission is unaffected either way, because
// clankerRunnerCapReason counts admitted relay connections only.
func (s *Server) clankerRunnerCounts(now time.Time) map[string]map[string]int {
	out := map[string]map[string]int{}
	if s == nil || s.contributeHub == nil {
		return out
	}
	for _, run := range s.contributeHub.ClankerAgents(now) {
		if run.Transport == "external" {
			continue
		}
		login := strings.ToLower(strings.TrimSpace(run.Login))
		role := normalizeAgentRole(run.Role)
		if login == "" || role == "" {
			continue
		}
		if out[login] == nil {
			out[login] = map[string]int{}
		}
		out[login][role]++
	}
	return out
}

// clankerStatsEntries is the contributors API's clanker_stats block: every
// listed contributor with a resolved PR, its stats and its recent PRs.
func (s *Server) clankerStatsEntries(profiles []ContributorProfile, now time.Time) map[string]ClankerStatsEntry {
	out := map[string]ClankerStatsEntry{}
	all := s.clankerStatsByUser(now)
	if len(all) == 0 {
		return out
	}
	rows := s.clankerLedger().RowsByUser(clankerPRRowsMax)
	for _, p := range profiles {
		st := clankerStatsFor(all, p.GitHubUsername)
		if st == nil {
			continue
		}
		login := strings.ToLower(p.GitHubUsername)
		out[login] = ClankerStatsEntry{ClankerStats: *st, PRs: rows[login]}
	}
	return out
}

func (s *Server) handleContributorGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	p := findContributor(id)
	if p == nil {
		jsonError(w, "Contributor not found", http.StatusNotFound)
		return
	}
	policy := s.contributorTokenPolicy()
	if err := policy.migrate(p, time.Now().UTC()); err != nil {
		jsonError(w, "Token migration failed; retry", http.StatusConflict)
		return
	}
	p.TokenRotationDue = policy.rotationDue(p, time.Now().UTC())
	p.TokenPlain = ""
	p.RegisteredVia = nil
	p.RegistrationToken = ""
	p.EligibleForTrusted = contributorEligibleForTrusted(p)
	jsonResponse(w, p)
}

func (s *Server) handleContributorTrust(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	id := r.PathValue("id")
	p := findContributor(id)
	if p == nil {
		jsonError(w, "Contributor not found", http.StatusNotFound)
		return
	}
	var req struct {
		Tier   string `json:"tier"`
		Reason string `json:"reason,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "Invalid request", http.StatusBadRequest)
		return
	}
	validTiers := map[string]bool{contributorTierNewcomer: true, contributorTierContributor: true, contributorTierTrusted: true, contributorTierMerger: true, contributorTierAdvisor: true, contributorTierRevoked: true}
	if !validTiers[req.Tier] {
		jsonError(w, "Invalid tier", http.StatusBadRequest)
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if reason == "" {
		reason = "operator set tier"
	}
	change, changed := applyContributorTierChange(p, req.Tier, requestUser(r), reason, tierChangeSourceOperator, time.Now())
	if !changed {
		// Same tier: nothing to persist, no history entry, no audit event.
		jsonResponse(w, map[string]any{"ok": true, "trust_tier": p.TrustTier, "unchanged": true})
		return
	}
	// H2: admin path — adminOverride lets this change a terminal (revoked) tier and
	// wins the CAS reconcile against any concurrent stale WS save. The write is
	// server-authoritative.
	if err := saveContributorProfileCAS(p, true); err != nil {
		jsonError(w, "Failed to save", http.StatusInternalServerError)
		return
	}
	s.auditContributorTierChange(p, change)
	// H2: if this change revokes access, fence any live WebSocket sessions the
	// contributor holds so an in-flight connection cannot keep working (or keep
	// saving a stale "contributor" profile) after the revoke.
	if s.contributeHub != nil {
		s.contributeHub.SetContributorTrustTier(p.ContributorID, req.Tier)
		if req.Tier == "revoked" {
			s.contributeHub.DisconnectContributor(p.ContributorID, "contribution access revoked")
		}
	}
	s.logger.Info("contributor tier changed", "username", p.GitHubUsername, "tier", req.Tier, "prev", change.Prev, "by", change.By, "reason", change.Reason)
	jsonResponse(w, map[string]any{"ok": true, "trust_tier": req.Tier, "tier_change": change})
}

func (s *Server) handleContributorAgentRoleGrants(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	id := r.PathValue("id")
	p := findContributor(id)
	if p == nil {
		jsonError(w, "Contributor not found", http.StatusNotFound)
		return
	}
	var req struct {
		AgentRoleGrants []string `json:"agent_role_grants"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "Invalid request", http.StatusBadRequest)
		return
	}
	grantable := contributorAgentRoleGrantableRoles(nil)
	if s.deps != nil {
		grantable = contributorAgentRoleGrantableRoles(s.deps.Config)
	}
	allowed := make(map[string]bool, len(grantable))
	for _, role := range grantable {
		allowed[role] = true
	}
	grants := make([]string, 0, len(req.AgentRoleGrants))
	for _, role := range req.AgentRoleGrants {
		role = normalizeAgentRole(role)
		if role == "" {
			continue
		}
		if !allowed[role] {
			jsonError(w, fmt.Sprintf("agent role %q is not a grantable delegated privileged role", role), http.StatusBadRequest)
			return
		}
		grants = append(grants, role)
	}
	grants = normalizeUniqueAgentRoles(grants)
	inUse := []string{p.AssignedAgentRole}
	for _, role := range p.RelayAgentRoles {
		inUse = append(inUse, role)
	}
	for _, role := range inUse {
		assigned := effectiveAssignedAgentRole(role)
		if roleClaimNeedsGrant[assigned] && !hasAgentRoleGrant(&ContributorProfile{AgentRoleGrants: grants}, assigned) {
			grants = normalizeUniqueAgentRoles(append(grants, assigned))
		}
	}
	p.AgentRoleGrants = grants
	if err := saveContributorProfile(p); err != nil {
		jsonError(w, "Failed to save", http.StatusInternalServerError)
		return
	}
	if s.contributeHub != nil {
		s.contributeHub.SetContributorAgentRoleGrants(p.ContributorID, grants)
	}
	s.logger.Info("contributor agent-role grants changed", "username", p.GitHubUsername, "grants", strings.Join(grants, ","))
	jsonResponse(w, map[string]any{"ok": true, "agent_role_grants": grants, "grantable_roles": grantable})
}

// handleContributorAgentRole assigns a contributor's agent role.
//
// OWNER-ONLY (issue #3011, High). This was gated on requireContributorWrite,
// which admits any caller whose role is not "read" — so a read-write
// contributor could assign privileged agent roles. Its sibling
// handleContributorAgentRoleGrants was moved to requireOwnerRole by F16; this
// half of #3011 was left behind. Role assignment is an operator action.
//
// The handler also used to PRE-POPULATE its probe profile with the very grant
// it was about to check:
//
//	probeProfile := *p
//	if roleClaimNeedsGrant[role] && !hasAgentRoleGrant(&probeProfile, role) {
//	    probeProfile.AgentRoleGrants = append(probeProfile.AgentRoleGrants, role)
//	}
//
// which made roleClaimAllowed's "requires an operator grant" check pass
// trivially, and then wrote that grant to the REAL profile — auto-granting
// sec-check/architect/ci-maintainer as a side effect of assigning them. That
// is removed: the probe is now the unmodified profile, so a role needing a
// grant is REFUSED unless the target already holds it. Grant issuance stays a
// separate explicit owner action (handleContributorAgentRoleGrants).
//
// Assignment is additionally checked against the server-side assignable
// allowlist, so a role outside contributorAgentRoleAssignableRoles cannot be
// assigned even when roleClaimAllowed would tolerate it.
func (s *Server) handleContributorAgentRole(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	id := r.PathValue("id")
	p := findContributor(id)
	if p == nil {
		jsonError(w, "Contributor not found", http.StatusNotFound)
		return
	}
	var req struct {
		AgentRole string `json:"agent_role"`
		Role      string `json:"role"`
		// RelayKey (from the fleet row) or Session names one relay. Without
		// either, the role is for all of the contributor's relays.
		RelayKey string `json:"relay_key"`
		Session  string `json:"session"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "Invalid request", http.StatusBadRequest)
		return
	}
	session := sanitizeSessionLabel(req.Session)
	if req.Session != "" && session != req.Session {
		jsonError(w, "Invalid relay session name", http.StatusBadRequest)
		return
	}
	if req.RelayKey != "" {
		found := false
		if session, found = s.contributeHub.relaySessionByKey(p.ContributorID, req.RelayKey); !found {
			jsonError(w, "That relay reconnected or left. Choose again on its current card.", http.StatusConflict)
			return
		}
		if session == "" {
			jsonError(w, "This relay has no name of its own (HIVE_SESSION), so it can only follow the role for all relays", http.StatusBadRequest)
			return
		}
	}
	role := normalizeAgentRole(req.AgentRole)
	if role == "" {
		role = normalizeAgentRole(req.Role)
	}
	// stored is what is saved: "" for "unassigned", "none", or a checked role.
	stored := role
	if role == "unassigned" {
		// hivecommons/hive#26279: remove the owner assignment. With nothing
		// assigned, each relay's own HIVE_AGENT_ROLE applies again at its
		// next connect. "none" below still forces general work.
		stored = ""
	} else if role == "" || role == "none" {
		stored = "none"
	} else {
		// Server-side allowlist: only roles the hive actually exposes as
		// assignable may be assigned (issue #3011 recommendation 3).
		var allowCfg *config.Config
		if s.deps != nil {
			allowCfg = s.deps.Config
		}
		assignable := false
		for _, candidate := range contributorAgentRoleAssignableRoles(allowCfg) {
			if candidate == role {
				assignable = true
				break
			}
		}
		if !assignable {
			jsonError(w, fmt.Sprintf("agent role %q is not assignable", role), http.StatusBadRequest)
			return
		}
		if ownerAssignableClankerRoles[role] {
			// ClankeR path (hivecommons/hive#25133): the gate is the hive's
			// hub.clanker_agent_roles plus this login's clanker grant.
			if allowCfg == nil {
				jsonError(w, "no hive config loaded; ClankeR roles cannot be assigned", http.StatusBadRequest)
				return
			}
			if ok, reason := allowCfg.Hub.ClankerAgentAllowed(p.GitHubUsername, role); !ok {
				jsonError(w, reason, http.StatusBadRequest)
				return
			}
		} else {
			// Probe with the profile AS IT IS. Pre-seeding the grant here was the
			// #3011 bypass: it made the grant check below tautological.
			probe := &ContributorConnection{profile: p}
			if s.contributeHub == nil {
				s.contributeHub = NewContributeWSHub(s.logger, s)
			}
			if ok, reason := s.contributeHub.roleClaimAllowed(probe, role); !ok {
				jsonError(w, reason, http.StatusBadRequest)
				return
			}
			// Belt and braces: roleClaimAllowed returns early for the no-config
			// hubs used by unit tests and legacy deployments, so re-assert the
			// grant requirement here unconditionally. No grant is ever WRITTEN by
			// this handler; that is handleContributorAgentRoleGrants' job.
			if roleClaimNeedsGrant[role] && !hasAgentRoleGrant(p, role) {
				jsonError(w, fmt.Sprintf("agent role %q requires an operator grant", role), http.StatusBadRequest)
				return
			}
		}
	}
	if session == "" {
		// All relays: the single-relay entries would hide this choice.
		p.AssignedAgentRole = stored
		p.RelayAgentRoles = nil
	} else {
		roles := map[string]string{session: stored}
		if stored == "" {
			roles[session] = "unassigned"
		}
		for name, existing := range p.RelayAgentRoles {
			if name != session {
				roles[name] = existing
			}
		}
		p.RelayAgentRoles = roles
	}
	if err := saveContributorProfile(p); err != nil {
		jsonError(w, "Failed to save", http.StatusInternalServerError)
		return
	}
	if s.contributeHub != nil {
		if session == "" {
			s.contributeHub.SetAssignedAgentRole(p.ContributorID, stored, p.AgentRoleGrants)
		} else {
			s.contributeHub.setRelayAssignedAgentRole(p.ContributorID, session, stored, p.RelayAgentRoles, p.AgentRoleGrants)
		}
	}
	s.logger.Info("contributor assigned agent role changed", "username", p.GitHubUsername, "assigned_role", stored, "session", session)
	var cfg *config.Config
	if s.deps != nil {
		cfg = s.deps.Config
	}
	jsonResponse(w, map[string]any{
		"ok":                  true,
		"assigned_agent_role": stored,
		"effective_role":      effectiveAssignedAgentRole(stored),
		"session":             session,
		"agent_role_grants":   p.AgentRoleGrants,
		"assignable_roles":    contributorAgentRoleAssignableRoles(cfg),
	})
}

func normalizeUniqueAgentRoles(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, role := range in {
		role = normalizeAgentRole(role)
		if role == "" || seen[role] {
			continue
		}
		seen[role] = true
		out = append(out, role)
	}
	sort.Strings(out)
	return out
}

func (s *Server) handleContributorRevoke(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	id := r.PathValue("id")
	p := findContributor(id)
	if p == nil {
		jsonError(w, "Contributor not found", http.StatusNotFound)
		return
	}
	change, changed := applyContributorTierChange(p, contributorTierRevoked, requestUser(r), "operator revoked contribution access", tierChangeSourceOperator, time.Now())
	// H2: admin path — adminOverride wins the CAS reconcile so this revoke cannot be
	// silently clobbered by a concurrent stale WS save, and the tier is now
	// server-authoritative and terminal for any later non-admin write.
	if err := saveContributorProfileCAS(p, true); err != nil {
		jsonError(w, "Failed to save", http.StatusInternalServerError)
		return
	}
	if changed {
		s.auditContributorTierChange(p, change)
	}
	// H2: fence live sessions — close any WebSocket connections this contributor
	// holds so an in-flight session cannot keep working, keep minting credentials, or
	// keep saving a stale non-revoked profile after the revoke lands.
	if s.contributeHub != nil {
		s.contributeHub.DisconnectContributor(p.ContributorID, "contribution access revoked")
	}
	s.logger.Info("contributor revoked", "username", p.GitHubUsername)
	jsonResponse(w, map[string]any{"ok": true})
}

// handleContributorRequeue is the operator YANK action — the manual release of a
// wedged clanker's in-flight task, repurposed (kubestellar/hive#2568 + the yank
// follow-up) to ALSO immediately reassign that clanker its next-priority item so it
// keeps working instead of idling. It is a CONTROL, so it is owner/read-write ONLY,
// enforced server-side by requireContributorWrite (a read/anon caller gets 403),
// exactly like trust/revoke/remove.
//
// It still reuses the SAME release+cooldown machinery the automatic disconnect-release
// (#2356/#2435) and ready-abandon (#2545) paths use — see
// ContributeWSHub.RequeueContributorTask — so the release can NOT recreate the
// duplicate-assignment race #2492/#2557 closed: the released issue books the same short
// failure cooldown and is therefore not instantly re-handed to a stale worker, and the
// connection's assignment generation is BUMPED so a stale worker's later completion is
// fenced out (the Gate).
//
// The YANK addition: after that release, the hub immediately calls selectTask for the
// SAME clanker and hands it its next-priority item (honouring the operator-pinned → own
// work → label-affinity → fewer-failures → rest order), and the just-released issue is
// briefly self-excluded from THIS clanker (yankSelfExcludeSeconds) so it moves to
// genuinely DIFFERENT work — while the released issue is immediately offerable to every
// OTHER contributor. When nothing else is admissible the clanker is simply released +
// idle (the old requeue-only outcome, now the fallback). The operator may pass a REASON
// (JSON body {"reason":...} or ?reason=), recorded in the audit + activity log and
// pushed to the still-connected worker on task_revoke. A contributor with no in-flight
// task is a 404 (nothing to release/reassign).
func (s *Server) handleContributorRequeue(w http.ResponseWriter, r *http.Request) {
	if !s.requireContributorWrite(w, r) {
		return
	}
	id := r.PathValue("id")
	p := findContributor(id)
	if p == nil {
		jsonError(w, "Contributor not found", http.StatusNotFound)
		return
	}
	if s.contributeHub == nil {
		jsonError(w, "Contributor relay is not available", http.StatusServiceUnavailable)
		return
	}
	// #2568: accept an optional operator reason from a JSON body or query param. Both
	// are optional — an empty reason falls back to the hub's default recovery label —
	// so existing callers that POST no body keep working unchanged.
	reason := strings.TrimSpace(r.URL.Query().Get("reason"))
	if reason == "" && r.Body != nil {
		var body struct {
			Reason string `json:"reason"`
		}
		if json.NewDecoder(r.Body).Decode(&body) == nil {
			reason = strings.TrimSpace(body.Reason)
		}
	}
	// Key the live release+reassign by the registered ContributorID (what the ops tab
	// passes), matching how the hub tracks connections. GitHubUsername is only for logs.
	released, assigned := s.contributeHub.RequeueContributorTask(p.ContributorID, reason)
	if released == 0 {
		jsonError(w, "That contributor has no in-flight task to yank.", http.StatusNotFound)
		return
	}
	s.auditFromRequest(r, "contributor_requeue", auditDetail("username", p.GitHubUsername, "reason", reason), "")
	// Report whether the clanker was reassigned (and to what) so the ops tab can show
	// the clanker was moved to different work. reassigned==false means it was released
	// but nothing else was admissible right now — a legitimate "released, now idle" state.
	resp := map[string]any{"ok": true, "released": released, "reassigned": false}
	if assigned != nil && assigned.Type == "task_assign" {
		resp["reassigned"] = true
		resp["assigned_repo"] = assigned.Repo
		resp["assigned_number"] = assigned.Number
		resp["assigned_title"] = assigned.Title
	}
	s.logger.Info("contributor task yanked by operator", "username", p.GitHubUsername, "sessions_released", released, "reassigned", resp["reassigned"], "reason", reason)
	jsonResponse(w, resp)
}

func (s *Server) handleContributorDelete(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	id := r.PathValue("id")
	p := findContributor(id)
	if p == nil {
		jsonError(w, "Contributor not found", http.StatusNotFound)
		return
	}
	path := filepath.Join(getContributorsDir(), p.GitHubUsername+".json")
	if err := os.Remove(path); err != nil {
		jsonError(w, "Failed to delete", http.StatusInternalServerError)
		return
	}
	s.logger.Info("contributor deleted", "username", p.GitHubUsername)
	jsonResponse(w, map[string]any{"ok": true, "deleted": p.GitHubUsername})
}

// auditContributorTierChange writes the audit.jsonl event that pairs with a
// TierHistory entry: user = who moved the tier (operator login or the hive
// writer), agent = the contributor id, detail = the same fields as the entry.
func (s *Server) auditContributorTierChange(p *ContributorProfile, change ContributorTierChange) {
	if s == nil || s.audit == nil || p == nil {
		return
	}
	s.audit.Log(change.By, auditActionContributorTierChanged, tierChangeAuditDetail(p.GitHubUsername, change), p.ContributorID)
}
