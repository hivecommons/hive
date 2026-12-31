package config

import "strings"

// HoldGatedMinACMMLevel / HoldGatedMaxACMMLevel bracket the ACMM levels whose
// merge policy is "hold-gated" — every agent-opened PR gets the
// ready-for-review gate label (the literal "hold" before hivecommons/hive#18468)
// and no agent merges (see src/pkg/config/packs/level-{3,4,5}.yaml). L1/L2 are
// "manual" (agents open no PRs) and L6 is "auto-merge on green CI, no hold
// label", so both fall outside this range. Used by the F6 hold-label decider.
const (
	HoldGatedMinACMMLevel = 3
	HoldGatedMaxACMMLevel = 5
)

// ShouldHoldAgentPR decides whether a freshly opened agent PR must carry the
// ready-for-review gate label. The general ACMM hold gate applies to every
// role at L3-L5. Outreach adds one level-independent reason: a PR that targets
// a repository OTHER than the ones the outreach agent is working on behalf of
// (ownsRepo false) is public speech into somebody else's project and stays
// human-reviewed even at L6. An outreach PR into the agent's own repo —
// README, ADOPTERS.md, docs, keyword tweaks in a hive-managed repo — is an
// ordinary hive PR and flows through normal review and auto-merge (operator
// decision, 2026-10-16). A nil ownsRepo fails closed to "cross-repo", so a
// wiring mistake can only hold too much, never too little.
//
// The red-team lane (hivecommons/hive#17420) adds a second level-independent
// reason: its PRs change the ioscan red-team corpus and the published block
// rate, and the lane's whole output is adversarial text. Its policy promises
// "hold at every ACMM level, including L6"; alwaysHold is the server-side
// enforcement of that promise, keyed on the authenticated agent's role/base
// name from config (Config.IsRedTeamAgent), so a prompt that forgets the
// label cannot open an auto-merge path. A nil alwaysHold simply adds no
// reason.
//
// The decision lives here, next to the predicates it takes, so the workflow
// conformance scenarios can call it with the same inputs the relay passes
// (hivecommons/hive#28679); cmd/hive keeps a same-named private wrapper.
func ShouldHoldAgentPR(agentName, repo string, level int, ownsRepo func(agent, repo string) bool, alwaysHold func(agent string) bool) bool {
	if alwaysHold != nil && alwaysHold(agentName) {
		return true
	}
	if IsOutreachAgent(agentName) {
		if ownsRepo == nil || !ownsRepo(agentName, repo) {
			return true
		}
	}
	return level >= HoldGatedMinACMMLevel && level <= HoldGatedMaxACMMLevel
}

// IsOutreachAgent reports whether agentName names the outreach lane, the one
// whose cross-repository pull requests stay human-reviewed at every level.
func IsOutreachAgent(agentName string) bool {
	return strings.EqualFold(strings.TrimSpace(agentName), "outreach")
}
