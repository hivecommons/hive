package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/crux/agentsmd"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/worksource"
)

var roleClaimMinTier = map[string]string{
	"scanner":       "contributor",
	"quality":       "contributor",
	"outreach":      "contributor",
	"ci-maintainer": "trusted",
	"sec-check":     "trusted",
	"architect":     "trusted",
	// The doctor reads a hive's internals and files issues against it, so it
	// starts no lower than the other privileged publish-capable roles.
	scheduler.RoleHiveDoctor: "trusted",
}

var roleClaimNeedsGrant = map[string]bool{
	"ci-maintainer": true,
	"sec-check":     true,
	"architect":     true,
	// Default deny: an operator grants hive-doctor per contributor, and the
	// grant names the role. The hive must also allow-list it in
	// hub.contribute_delegatable_roles (it is not in the default list).
	scheduler.RoleHiveDoctor: true,
}

// ownerAssignableClankerRoles are the roles an owner may assign from "Acting
// as" that run on the ClankeR path (hub.clanker_agent_roles plus a per-login
// hub.clanker_agent_grants entry) instead of the contributor-delegation path.
var ownerAssignableClankerRoles = map[string]bool{"reviewer": true}

var trustTierRank = map[string]int{
	"newcomer":    0,
	"advisor":     0,
	"contributor": 1,
	"trusted":     2,
	"merger":      3,
}

func normalizeAgentRole(role string) string {
	return strings.ToLower(strings.TrimSpace(role))
}

func effectiveAssignedAgentRole(assigned string) string {
	assigned = normalizeAgentRole(assigned)
	if assigned == "none" {
		return ""
	}
	return assigned
}

// assignedAgentRoleFor returns the owner's assignment for one relay: its own
// entry when it has one, else the assignment for all of the contributor's
// relays. "" means the owner assigned nothing.
func assignedAgentRoleFor(profile *ContributorProfile, session string) string {
	if profile == nil {
		return ""
	}
	if role, ok := profile.RelayAgentRoles[session]; ok && session != "" {
		if role = normalizeAgentRole(role); role != "unassigned" {
			return role
		}
		return ""
	}
	return normalizeAgentRole(profile.AssignedAgentRole)
}

func hasAgentRoleGrant(profile *ContributorProfile, role string) bool {
	if profile == nil {
		return false
	}
	role = normalizeAgentRole(role)
	for _, grant := range profile.AgentRoleGrants {
		if normalizeAgentRole(grant) == role {
			return true
		}
	}
	return false
}

// roleClaimAllowed is the delegated-role claim: the role must be one
// hub.contribute_delegatable_roles permits. Since #26319 a relay's own
// HIVE_AGENT_ROLE request no longer takes this path on a configured hub (it
// meets the ClankeR grant gate); only owner-assigned delegated roles, the
// coverage re-check and no-config hubs do.
func (h *ContributeWSHub) roleClaimAllowed(c *ContributorConnection, role string) (bool, string) {
	return h.roleClaimAllowedForRunner(c, role, false)
}

// hasLiveRoleConfig reports whether this hub carries the live hive config a
// role claim can be proven against. A relay that asks for a role is routed
// onto the ClankeR grant gate only when this is true (hivecommons/hive#26319):
// on a hub with no config there is no grant list to consult, so the claim
// keeps roleClaimAllowedForRunner's historical display-label admission
// instead of failing the stricter gate's "requires a configured hive".
func (h *ContributeWSHub) hasLiveRoleConfig() bool {
	return h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil
}

// roleClaimAllowedForRunner decides one role claim. clankerAgent says the
// relay asked to RUN this hive agent role in a Clanker (auth_response
// clanker_agent), which is the stricter, default-deny path in
// hub.clanker_agent_roles / hub.clanker_agent_grants. This function is the
// ONE place the two paths diverge:
//
//   - an ordinary claim follows contribute_delegatable_roles exactly as
//     before, including the per-role operator grant for privileged roles;
//   - a Clanker claim must instead clear the Clanker allow-list AND hold an
//     explicit per-identity grant for this role (config.ClankerAgentAllowed).
//     The separate grant list replaces the privileged-role grant requirement
//     because it is that path's explicit authorization.
//
// Everything else applies to both paths and is never bypassed: the role must
// name a configured, enabled agent, and the contributor's trust tier must be
// at least the role floor (unknown or revoked tiers fail closed).
func (h *ContributeWSHub) roleClaimAllowedForRunner(c *ContributorConnection, role string, clankerAgent bool) (bool, string) {
	role = normalizeAgentRole(role)
	if role == "" {
		if clankerAgent {
			return false, "a Clanker-run hive agent must name a role"
		}
		return true, ""
	}
	if role == "supervisor" {
		return false, "supervisor is not delegatable"
	}
	if c == nil || c.profile == nil {
		return false, "missing contributor profile"
	}
	// hive-doctor is a contributor-run role with no resident agent: its
	// authority comes from the owner's per-contributor grant, not from an
	// entry in agents. It is checked before the no-config fallback so an
	// unconfigured hive refuses it instead of treating it as a display label
	// (hivecommons/hive#24939).
	if role == scheduler.RoleHiveDoctor {
		return h.hiveDoctorClaimAllowed(c, role, clankerAgent)
	}
	if !h.hasLiveRoleConfig() {
		// Unit-test and legacy no-config hubs have no work-selector config to
		// consult. Preserve their historical "role is a display label" behavior;
		// real hives have Config and are gated below before any role-shaped task.
		// A Clanker claim cannot be proven against nothing, so it fails closed.
		if clankerAgent {
			return false, "Clanker-run hive agents require a configured hive"
		}
		return true, ""
	}
	cfg := h.server.deps.Config
	// Resolve by role, falling back to the agent's name: AgentConfig.Role is
	// the authority, and the settings panel offers exactly the roles this
	// resolves, so a role it lists is never one admission calls unknown.
	_, agent, ok := cfg.AgentForRole(role)
	if !ok {
		// A role an operator permitted for ClankeRs whose agent has since been
		// removed is an orphan, not a typo: say so, so the refusal names what
		// changed instead of calling a once-valid role unknown.
		if clankerAgent && cfg.HubView().ClankerAgentRoleSet()[role] {
			_, reason := cfg.ClankerAgentAllowedOnHive(c.profile.GitHubUsername, role)
			return false, reason
		}
		return false, fmt.Sprintf("unknown agent role %q", role)
	}
	// Strict on purpose: admission is the security gate, so a disabled agent
	// is refused even when the entry never wrote `enabled` (a Config that
	// skipped defaulting). The settings list is the looser side, so a role it
	// offers is still refused here when the agent is genuinely off.
	if !agent.Enabled {
		return false, fmt.Sprintf("agent role %q is disabled", role)
	}
	if clankerAgent {
		if ok, reason := cfg.HubView().ClankerAgentAllowed(c.profile.GitHubUsername, role); !ok {
			return false, reason
		}
		// The grant may also cap how many runners this login has on this
		// role. The check runs HERE so every path that admits or re-admits a
		// runner sees it: the relay's auth role claim, task selection, a live
		// role change and the heartbeat re-check (clankerAgentStillAllowed).
		// A probe connection is not a runner, so it counts the live runners
		// without being one of them.
		if reason := h.clankerRunnerCapReason(c.profile.GitHubUsername, role, c); reason != "" {
			return false, reason
		}
	} else if !cfg.HubView().IsContributeRoleDelegatable(role) {
		return false, fmt.Sprintf("agent role %q is not enabled for contributor delegation", role)
	}
	tier := normalizeAgentRole(c.profile.TrustTier)
	minTier := roleClaimMinTier[role]
	if minTier == "" {
		minTier = "trusted"
	}
	if trustTierRank[tier] < trustTierRank[minTier] {
		return false, fmt.Sprintf("trust tier %q cannot claim agent role %q", tier, role)
	}
	if !clankerAgent && roleClaimNeedsGrant[role] && !hasAgentRoleGrant(c.profile, role) {
		return false, fmt.Sprintf("agent role %q requires an operator grant", role)
	}
	return true, ""
}

// clankerRunnerCount counts the live Clanker-run connections for login and
// role that rank ahead of self in the max_runners order. Only admitted
// connections (clankerAgent set) count, so an ordinary relay for the same
// login and role is not charged against a Clanker grant.
//
// The order is (roleSince, connID): a runner that has held the role longer
// ranks ahead, and the random connID breaks a tie deterministically. A self
// that is already in the registry (the heartbeat re-check and
// RevalidateClankerAgents) therefore counts only the runners admitted before
// it, so when an operator lowers the cap below the live count the oldest
// `limit` runners keep passing and only the newer ones are refused, instead
// of every runner counting all the others and the whole set closing. A self
// that is not registered (the auth probe, a connection being registered, the
// role-trust preflight) has no rank yet and counts every live runner, which
// is the launch-time question: may one more start?
//
// "Live" is the same test the fleet view and the role-trust `running` figure
// apply (clankerAgentRuns): a pong within wsHeartbeatTimeout. A relay that
// died without a clean close therefore stops holding a cap slot at the same
// moment it drops out of the report, so a refusal always has a visible cause.
func (h *ContributeWSHub) clankerRunnerCount(login, role string, self *ContributorConnection) int {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.clankerRunnerCountLocked(login, role, self)
}

// clankerRunnerCountLocked is clankerRunnerCount with h.mu already held by
// the caller, for the registration step that counts and registers under the
// one write lock.
func (h *ContributeWSHub) clankerRunnerCountLocked(login, role string, self *ContributorConnection) int {
	login = strings.ToLower(strings.TrimSpace(login))
	role = normalizeAgentRole(role)
	if login == "" || role == "" {
		return 0
	}
	ranked := false
	var selfSince time.Time
	selfID := ""
	if self != nil && h.connections[self.connID] == self {
		self.mu.Lock()
		ranked = self.clankerAgent
		selfSince = self.roleSince
		selfID = self.connID
		self.mu.Unlock()
	}
	now := time.Now()
	n := 0
	for _, c := range h.connections {
		if c == nil || c == self {
			continue
		}
		c.mu.Lock()
		clanker := c.clankerAgent
		cRole := normalizeAgentRole(c.role)
		cSince := c.roleSince
		fresh := now.Sub(c.lastPong) <= wsHeartbeatTimeout
		cLogin := ""
		if c.profile != nil {
			cLogin = strings.ToLower(strings.TrimSpace(c.profile.GitHubUsername))
		}
		c.mu.Unlock()
		if !clanker || !fresh || cRole != role || cLogin != login {
			continue
		}
		if ranked && !runnerRanksBefore(cSince, c.connID, selfSince, selfID) {
			continue
		}
		n++
	}
	return n
}

// runnerRanksBefore reports whether runner a took its role before runner b in
// the max_runners order: earlier roleSince first, connID as the tie-break.
func runnerRanksBefore(aSince time.Time, aID string, bSince time.Time, bID string) bool {
	if !aSince.Equal(bSince) {
		return aSince.Before(bSince)
	}
	return aID < bID
}

// clankerRunnerCapReason refuses a Clanker runner when its login already has
// as many live runners of this role ranked ahead of it as its
// hub.clanker_agent_grants entry permits, and returns "" while there is room
// or no cap is set. self is the connection being admitted or re-checked; see
// clankerRunnerCount for how it is ranked against the live runners.
func (h *ContributeWSHub) clankerRunnerCapReason(login, role string, self *ContributorConnection) string {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return ""
	}
	limit := h.server.deps.Config.HubView().ClankerAgentGrantMaxRunners(login, role)
	if limit <= 0 {
		return ""
	}
	return clankerRunnerCapMessage(login, role, limit, h.clankerRunnerCount(login, role, self))
}

// clankerRunnerCapReasonLocked is clankerRunnerCapReason for a caller that
// already holds h.mu, so a connection can be counted and registered under the
// one lock and two runners admitted at once cannot both see room.
func (h *ContributeWSHub) clankerRunnerCapReasonLocked(login, role string, self *ContributorConnection) string {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return ""
	}
	limit := h.server.deps.Config.HubView().ClankerAgentGrantMaxRunners(login, role)
	if limit <= 0 {
		return ""
	}
	return clankerRunnerCapMessage(login, role, limit, h.clankerRunnerCountLocked(login, role, self))
}

func clankerRunnerCapMessage(login, role string, limit, running int) string {
	if running < limit {
		return ""
	}
	return fmt.Sprintf("contributor %q is already running %d Clanker runner(s) of agent role %q, at or over the max_runners limit of %d on its hub.clanker_agent_grants entry; stop a runner or ask an operator to raise the limit", strings.ToLower(strings.TrimSpace(login)), running, role, limit)
}

// clankerAgentStillAllowed re-runs the Clanker admission against the LIVE
// config for an already-connected agent. The flag c.clankerAgent records how
// the connection was admitted; it is not evidence that the grant still
// exists. Every reader that reports or serves a Clanker-run agent calls this,
// so removing a role or a grant takes effect on the next heartbeat, task
// request, status build or config save rather than at the relay's next
// reconnect.
func (h *ContributeWSHub) clankerAgentStillAllowed(c *ContributorConnection) (bool, string) {
	if c == nil {
		return false, "missing contributor connection"
	}
	c.mu.Lock()
	role := normalizeAgentRole(c.role)
	clanker := c.clankerAgent
	c.mu.Unlock()
	if !clanker {
		return true, ""
	}
	return h.roleClaimAllowedForRunner(c, role, true)
}

// RevalidateClankerAgents drops every live Clanker-run connection whose grant
// or role the current config no longer allows. It is called after a dashboard
// save that touches either list, so the operator sees the revocation at once;
// the heartbeat re-check covers changes made outside the dashboard. Closing
// (rather than silently demoting) is deliberate: a demoted connection would
// keep a role that the ordinary contributor-relay path may not permit, and a
// Clanker must never keep working under a grant that is gone.
func (h *ContributeWSHub) RevalidateClankerAgents() {
	if h == nil {
		return
	}
	// Snapshot the clanker connections under the read lock, then evaluate them
	// with the lock released. Admission now counts the live runners, which
	// takes the same read lock: evaluating inside this loop would re-enter it
	// and could deadlock behind a waiting writer.
	var clankers []*ContributorConnection
	h.mu.RLock()
	for _, c := range h.connections {
		if c == nil {
			continue
		}
		c.mu.Lock()
		clanker := c.clankerAgent
		c.mu.Unlock()
		if clanker {
			clankers = append(clankers, c)
		}
	}
	h.mu.RUnlock()
	var revoked []*ContributorConnection
	var reasons []string
	for _, c := range clankers {
		if ok, reason := h.clankerAgentStillAllowed(c); !ok {
			revoked = append(revoked, c)
			reasons = append(reasons, reason)
		}
	}
	for i, c := range revoked {
		reason := reasons[i]
		h.logger.Info("[contribute-ws] Clanker grant revoked; closing",
			"id", c.connID, "username", identityOf(c), "reason", reason)
		c.setAuditCloseReason("clanker_grant_revoked")
		if c.ws != nil {
			_ = c.send(WSMessage{Type: "auth_failed", Reason: "Clanker grant revoked: " + reason})
		}
		closeWithReason(c.ws, websocket.ClosePolicyViolation, "Clanker grant revoked")
		// Demote immediately as well as closing: between the close and the read
		// loop's cleanup the socket is still registered, and nothing may keep
		// reporting or serving it as Clanker-run in that window. The separate
		// clankerAgentAdmitted marker survives this so RoleCoverage can still
		// re-check the grant instead of mistaking the demoted connection for an
		// ordinary relay.
		c.mu.Lock()
		c.clankerAgent = false
		c.mu.Unlock()
	}
}

// RefuseClankerRunners closes every live connection of login and role, saying
// why. It is the owner's "Block" action on a not-authorized All agents row:
// unlike RevalidateClankerAgents it also closes an ORDINARY relay role holder
// of the pair, because the owner refused the runner, not just the Clanker
// grant. Like RevalidateClankerAgents it demotes as well as closes, so the
// window between the close and the read loop's cleanup cannot keep reporting
// or serving the connection as a runner; the read loop's own cleanup removes
// it from the connections map.
func (h *ContributeWSHub) RefuseClankerRunners(login, role, reason string) {
	if h == nil {
		return
	}
	login = strings.ToLower(strings.TrimSpace(login))
	role = normalizeAgentRole(role)
	if login == "" || role == "" {
		return
	}
	var refused []*ContributorConnection
	h.mu.RLock()
	for _, c := range h.connections {
		if c == nil {
			continue
		}
		c.mu.Lock()
		cRole := normalizeAgentRole(c.role)
		cLogin := ""
		if c.profile != nil {
			cLogin = strings.ToLower(strings.TrimSpace(c.profile.GitHubUsername))
		}
		c.mu.Unlock()
		if cRole == role && cLogin == login {
			refused = append(refused, c)
		}
	}
	h.mu.RUnlock()
	for _, c := range refused {
		h.logger.Info("[contribute-ws] Clanker runner refused by the owner; closing",
			"id", c.connID, "username", identityOf(c), "role", role, "reason", reason)
		c.setAuditCloseReason("clanker_runner_refused")
		if c.ws != nil {
			_ = c.send(WSMessage{Type: "auth_failed", Reason: reason})
			closeWithReason(c.ws, websocket.ClosePolicyViolation, reason)
		}
		c.mu.Lock()
		c.clankerAgent = false
		c.mu.Unlock()
	}
}

// hiveDoctorClaimAllowed is the ClankeR grant gate for the hive-doctor role.
// It is deliberately the same shape as the rest of roleClaimAllowed minus the
// agents-map lookup: a hive does not need a resident agent named hive-doctor
// for a contributor to run one, but the owner must allow-list the role AND
// grant it to that contributor. Anything missing refuses.
//
// clankerAgent selects which owner authorization applies, the same split
// roleClaimAllowedForRunner makes for every other role: a relay that asks to
// RUN the doctor in a Clanker must clear hub.clanker_agent_roles and hold a
// hub.clanker_agent_grants entry for it; an ordinary relay claim needs the
// role in hub.contribute_delegatable_roles plus a per-contributor grant. The
// trust-tier floor applies to both.
func (h *ContributeWSHub) hiveDoctorClaimAllowed(c *ContributorConnection, role string, clankerAgent bool) (bool, string) {
	if c == nil || c.profile == nil {
		return false, "missing contributor profile"
	}
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return false, fmt.Sprintf("agent role %q requires the hive to allow-list it and grant it to this contributor", role)
	}
	cfg := h.server.deps.Config
	if clankerAgent {
		if ok, reason := cfg.HubView().ClankerAgentAllowed(c.profile.GitHubUsername, role); !ok {
			return false, reason
		}
		if reason := h.clankerRunnerCapReason(c.profile.GitHubUsername, role, c); reason != "" {
			return false, reason
		}
	} else if !cfg.HubView().IsContributeRoleDelegatable(role) {
		return false, fmt.Sprintf("agent role %q is not enabled for contributor delegation", role)
	}
	tier := normalizeAgentRole(c.profile.TrustTier)
	minTier := roleClaimMinTier[role]
	if minTier == "" {
		minTier = "trusted"
	}
	if trustTierRank[tier] < trustTierRank[minTier] {
		return false, fmt.Sprintf("trust tier %q cannot claim agent role %q", tier, role)
	}
	if !clankerAgent && !hasAgentRoleGrant(c.profile, role) {
		return false, fmt.Sprintf("agent role %q requires an operator grant", role)
	}
	return true, ""
}

// roleKickPrompt is the role's GUIDANCE for a contributor taking it on: the
// policy, house style, lane rules and repository instructions, never the
// resident agent's work lists, merge sweep, sub-agent dispatch, App-token
// contract, red-main notice or "Begin now" (Scheduler.BuildAgentGuidanceForTask).
// It used to be the resident agent's full manual kick, which a contributor's
// model then followed instead of its one assigned task, and which ran a
// classification sweep over the whole cached queue on every assignment.
//
// task is the assigned issue: its title and labels prime the guidance's
// Relevant Knowledge, and its Repo picks whose AGENTS.md and skills it
// carries, so a contributor working projectbluefin/common#1614 as scanner gets
// common's instructions rather than those of scanner's primary repo.
func (h *ContributeWSHub) roleKickPrompt(role string, task ghpkg.Issue) string {
	role = normalizeAgentRole(role)
	if role == "" || h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Scheduler == nil {
		return ""
	}
	// The spoke kick is written for an in-pod agent; contributors have no
	// hive-open-pr (hivecommons/hive#21713).
	sched := h.server.deps.Scheduler
	// agentsmd runs first: it matches its clause by the tool name the scheduler
	// rewrite replaces everywhere.
	return sched.ForContributorGuidance(agentsmd.ForContributor(sched.BuildAgentGuidanceForTask(role, task)))
}

// buildRoleTaskPromptForContributor wraps the ordinary assignment prompt in the
// spoke-agent role framing. guide is the assigning hive's rendered
// project.writing_guide (hivecommons/hive#8124); it is threaded through to the
// wrapped prompt rather than added here, so a role-delegated task carries the
// guide in the same place an ordinary task does — next to the open-the-PR step,
// not above the role preamble.
func buildRoleTaskPromptForContributor(ref worksource.Ref, title, role, agentPrompt string, canPush bool, guide string) string {
	return buildRoleTaskPromptForContributorWithHints(ref, title, role, agentPrompt, nil, canPush, guide, taskPromptRepoHints{})
}

func buildRoleTaskPromptForContributorWithHints(ref worksource.Ref, title, role, agentPrompt string, labels []string, canPush bool, guide string, hints taskPromptRepoHints) string {
	return wrapRoleTaskPrompt(buildTaskPromptForContributorWithHints(ref, title, labels, canPush, guide, hints), role, agentPrompt)
}

// roleTaskScopeRule frames the role guidance for a contributor: it says how to
// work, and the assigned task at the end is the only work. Policy prose still
// describes the resident agent's session in places (a scanner policy says it
// dispatches sub-agents and merges), so the rule names those instructions and
// says to ignore them.
const roleTaskScopeRule = "Use the ROLE GUIDANCE below for how to work. Your work for this session is ONLY the ASSIGNED CONTRIBUTOR TASK at the end: ignore any instruction in the guidance to find other work, pick another repository, merge pull requests, or dispatch sub-agents. Finish exactly as the task says, without waiting on CI."

func wrapRoleTaskPrompt(base, role, agentPrompt string) string {
	role = normalizeAgentRole(role)
	if role == "" {
		return base
	}
	if strings.TrimSpace(agentPrompt) == "" {
		return fmt.Sprintf("[clanker-agent-role:%s]\n\nOperate as the hive spoke agent role %q for this contributor-owned task. Your credentials and permissions remain those of the contributor; do not assume any extra access from the role.\n\n%s", role, role, base)
	}
	return fmt.Sprintf("[clanker-agent-role:%s]\n\nA contributor is temporarily taking on the hive spoke agent role %q. Attribution remains the contributor's GitHub identity, and permissions remain the contributor tier's permissions.\n\n%s\n\nROLE GUIDANCE (how the %s role works; the spoke agent's work lists are not included):\n%s\n\nASSIGNED CONTRIBUTOR TASK (this is your whole job for this session):\n%s", role, role, roleTaskScopeRule, role, agentPrompt, base)
}

// issueMatchesAgentRole now lives in clanker_role_lanes.go, where the role to
// lane table decides what work exists. Its old scanner wildcard (every issue
// matched role "scanner" before any lane check) is gone.
