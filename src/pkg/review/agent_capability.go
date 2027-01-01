package review

import (
	"github.com/hivecommons/hive/pkg/config"
)

// The dispatcher's view of one configured lane, and how it is built from
// config. These live in their own file because dispatch.go is pinned by the
// file-size ratchet and may not grow (#29117, #28661).

type AgentCapability struct {
	Name string
	// ReplicaOf is the base agent a derived replica was expanded from.
	ReplicaOf      string
	Enabled        bool
	Paused         bool
	OnDemand       bool
	UsesKick       bool
	Role           string
	LaneKeywords   []string
	DetectKeywords []string
	Aliases        []string
	// Backend/Model are the agent's own launch backend and model: what the
	// "pinned" review_models fallback returns, and what a verdict with no
	// review_model of its own is attributed to.
	Backend string
	Model   string
	// ReviewModels is agents.<name>.review_models. The swarm applies it per
	// perspective kick exactly as the cadence kick applies it per PR line.
	ReviewModels config.ReviewModelsConfig
	// ReviewHead is the head key when this agent was derived from a base's
	// review_heads (config.AgentConfig.ReviewHead), and ReviewHeadOf that
	// base. HasReviewHeads marks the base itself and its plain replicas: the
	// agents that declare heads and are kept out of head dispatch
	// (hivecommons/hive#13542).
	ReviewHead     string
	ReviewHeadOf   string
	HasReviewHeads bool
	// Draining marks a reviewer the autoscaler is retiring
	// (hivecommons/hive#14685): it finishes what it has but is handed no
	// new review, exactly as if it were paused.
	Draining bool
	// Adjudicates marks the adjudicator (config.AgentAdjudicates). It
	// carries the reviewer role to reach its own lane, so without a
	// review.reviewer_agents list that role does not make it a reviewer
	// (hivecommons/hive#28781).
	Adjudicates bool
}

// CapabilityFromConfig builds the dispatcher's view of one configured lane
// from its agents.<name> entry. Every site that hands an agent to the review
// package goes through here so a field added to AgentCapability is populated
// everywhere at once. Callers layer runtime state (an agent-manager pause) on
// top of the result.
func CapabilityFromConfig(name string, ac config.AgentConfig) AgentCapability {
	return AgentCapability{
		Name:           name,
		ReplicaOf:      ac.ReplicaOf,
		Enabled:        ac.Enabled,
		Paused:         ac.Paused,
		OnDemand:       ac.OnDemand,
		UsesKick:       ac.UsesGovernorKick(),
		Role:           ac.Role,
		LaneKeywords:   ac.LaneKeywords,
		DetectKeywords: ac.DetectKeywords,
		Aliases:        ac.Aliases,
		Backend:        ac.Backend,
		Model:          ac.Model,
		ReviewModels:   ac.ReviewModels,
		ReviewHead:     ac.ReviewHead,
		ReviewHeadOf:   reviewHeadBase(ac),
		HasReviewHeads: len(ac.ReviewHeads) > 0 && !ac.IsReviewHead(),
		Adjudicates:    config.AgentAdjudicates(name, ac),
	}
}

// reviewHeadBase is the base agent a review head was derived from, so that
// review.reviewer_agents naming the base admits its heads
// (hivecommons/hive#13542). Empty for every other agent.
func reviewHeadBase(ac config.AgentConfig) string {
	if ac.IsReviewHead() {
		return ac.ReplicaOf
	}
	return ""
}

// baseOf is the lane an agent's reviewer identity resolves to: the base agent
// for a replica, otherwise the agent itself (config.AgentConfig.BaseName).
func baseOf(a AgentCapability) string {
	if a.ReplicaOf != "" {
		return a.ReplicaOf
	}
	return a.Name
}
