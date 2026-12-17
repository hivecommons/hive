package dashboard

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/crux/agentsmd"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hivedoctor"
	"github.com/hivecommons/hive/pkg/worksource"
)

var roleClaimMinTier = map[string]string{
	"scanner":       "contributor",
	"quality":       "contributor",
	"outreach":      "contributor",
	"ci-maintainer": "trusted",
	"sec-check":     "trusted",
	"architect":     "trusted",
	// The hive doctor watches this hive's health and files issues about it
	// (hivecommons/hive#24939). Health data names providers and contributors,
	// and the role acts on the owner's behalf, so it sits with the other
	// trusted, grant-gated roles.
	"hive-doctor": "trusted",
}

var roleClaimNeedsGrant = map[string]bool{
	"ci-maintainer": true,
	"sec-check":     true,
	"architect":     true,
	// Per-contributor explicit grant, default deny: no contributor may run
	// the hive doctor until an operator both lists the role in
	// hub.contribute_delegatable_roles and grants it on the profile.
	"hive-doctor": true,
}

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

func hasOwnerAgentRoleAssignment(profile *ContributorProfile) bool {
	return profile != nil && normalizeAgentRole(profile.AssignedAgentRole) != ""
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

func (h *ContributeWSHub) roleClaimAllowed(c *ContributorConnection, role string) (bool, string) {
	role = normalizeAgentRole(role)
	if role == "" {
		return true, ""
	}
	if role == "supervisor" {
		return false, "supervisor is not delegatable"
	}
	if c == nil || c.profile == nil {
		return false, "missing contributor profile"
	}
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		// Unit-test and legacy no-config hubs have no work-selector config to
		// consult. Preserve their historical "role is a display label" behavior;
		// real hives have Config and are gated below before any role-shaped task.
		return true, ""
	}
	cfg := h.server.deps.Config
	agent, ok := cfg.Agents[role]
	if !ok {
		return false, fmt.Sprintf("unknown agent role %q", role)
	}
	if !agent.Enabled {
		return false, fmt.Sprintf("agent role %q is disabled", role)
	}
	if !cfg.Hub.IsContributeRoleDelegatable(role) {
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
	if roleClaimNeedsGrant[role] && !hasAgentRoleGrant(c.profile, role) {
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
	return buildRoleTaskPromptForContributorWithHints(ref, title, role, agentPrompt, canPush, guide, taskPromptRepoHints{})
}

func buildRoleTaskPromptForContributorWithHints(ref worksource.Ref, title, role, agentPrompt string, canPush bool, guide string, hints taskPromptRepoHints) string {
	return wrapRoleTaskPrompt(buildTaskPromptForContributorWithHints(ref, title, canPush, guide, hints), role, agentPrompt)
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

func (h *ContributeWSHub) issueMatchesAgentRole(role, title string, labels []string, lane string) bool {
	role = normalizeAgentRole(role)
	if role == "" || role == "scanner" {
		return true
	}
	// The hive doctor is never handed ordinary queue work: its tasks are
	// hub-dispatched diagnosis assignments (pkg/dashboard/hive_doctor.go),
	// so a relay in the role waits for a dispatch instead of matching
	// issues by keyword accident.
	if role == hivedoctor.RoleHiveDoctor {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(lane), role) {
		return true
	}
	var keywords []string
	if h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		if agent, ok := h.server.deps.Config.Agents[role]; ok {
			keywords = append(keywords, agent.LaneKeywords...)
			keywords = append(keywords, agent.DetectKeywords...)
		}
	}
	if len(keywords) == 0 {
		keywords = append(keywords, role)
	}
	hay := strings.ToLower(title + " " + strings.Join(labels, " "))
	for _, kw := range keywords {
		kw = strings.ToLower(strings.TrimSpace(kw))
		if kw != "" && strings.Contains(hay, kw) {
			return true
		}
	}
	return false
}
