package config

// adjudicatorAgentName is the shipped adjudicator's base agent name.
const adjudicatorAgentName = "adjudicator"

// adjudicationLaneRole is the role the level 5 and level 6 packs give the
// adjudicator so its kick routes to reviewer-lane.md. It is the scheduler's
// RoleReviewer (scheduler imports config, so it is spelled out here).
const adjudicationLaneRole = "reviewer"

// AgentAdjudicates reports whether the named agent works the adjudication
// lane rather than the review swarm: the shipped adjudicator by (base) name,
// or any agent whose role is the reviewer role and whose queue effect is
// `resolves`. The packs ship the adjudicator with role reviewer only so its
// kick routes to the reviewer lane; it must not also be counted as a
// review-capable agent when review.reviewer_agents is empty, or review swarm
// kicks crowd out its adjudication turns (hivecommons/hive#28781). An agent
// with the reviewer role and the default `gates` effect is the swarm's
// reviewer and is not matched. Naming an adjudicating agent in
// review.reviewer_agents still makes it a reviewer; callers check this only
// for the role-based (no list) rule.
//
// It reads only the agent's own entry: replicas and review heads copy their
// base's queue_effect and role, and carry the base name in ReplicaOf.
//
// It mirrors the dashboard's agentAdjudicates
// (src/pkg/dashboard/clanker_adjudication_lane.go), which admits the same
// agents to the Clanker adjudication lane (hivecommons/hive#26216); keep the
// two in step.
func AgentAdjudicates(name string, ac AgentConfig) bool {
	base := name
	if ac.ReplicaOf != "" {
		base = ac.ReplicaOf
	}
	if NormalizeRole(base) == adjudicatorAgentName {
		return true
	}
	if NormalizeRole(ac.Role) != adjudicationLaneRole {
		return false
	}
	effect := NormalizeQueueEffect(ac.QueueEffect)
	if effect == "" {
		effect = DefaultQueueEffect(base)
	}
	if effect == "" {
		effect = DefaultQueueEffect(NormalizeRole(ac.Role))
	}
	return effect == QueueEffectResolves
}
