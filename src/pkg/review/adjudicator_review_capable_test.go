package review

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#28781: the packs ship the adjudicator with role reviewer so
// its kick routes to reviewer-lane.md. With no review.reviewer_agents list it
// must get no review swarm kicks; naming it in the list still admits it.
func TestAdjudicatorIsNotReviewCapableByRole(t *testing.T) {
	adj := CapabilityFromConfig("adjudicator", config.AgentConfig{Enabled: true, Role: "reviewer"})
	if !adj.Adjudicates {
		t.Fatal("CapabilityFromConfig did not mark the adjudicator as adjudicating")
	}
	if ReviewCapable(adj, nil) {
		t.Fatal("adjudicator judged review-capable with no reviewer_agents list")
	}
	renamed := CapabilityFromConfig("judge", config.AgentConfig{Enabled: true, Role: "reviewer", QueueEffect: "resolves"})
	if ReviewCapable(renamed, nil) {
		t.Fatal("a resolves-effect reviewer-role agent judged review-capable with no reviewer_agents list")
	}
	if !ReviewCapable(adj, ReviewerAgentSet([]string{"adjudicator"})) {
		t.Fatal("adjudicator named in reviewer_agents must be review-capable")
	}
	swarm := CapabilityFromConfig("reviewer", config.AgentConfig{Enabled: true, Role: "reviewer"})
	if swarm.Adjudicates || !ReviewCapable(swarm, nil) {
		t.Fatal("the swarm reviewer must stay review-capable")
	}
}

func TestReviewCapableAgentsSkipsAdjudicatorWithoutList(t *testing.T) {
	adj := CapabilityFromConfig("adjudicator", config.AgentConfig{Enabled: true, Role: "reviewer"})
	adj.UsesKick = true
	swarm := CapabilityFromConfig("reviewer", config.AgentConfig{Enabled: true, Role: "reviewer"})
	swarm.UsesKick = true

	got := reviewCapableAgents(DispatchOptions{Agents: []AgentCapability{adj, swarm}})
	if len(got) != 1 || got[0].Name != "reviewer" {
		t.Fatalf("reviewCapableAgents = %v, want only reviewer", adjudicatorTestNames(got))
	}
	got = reviewCapableAgents(DispatchOptions{Agents: []AgentCapability{adj, swarm}, ReviewerAgents: []string{"adjudicator"}})
	if len(got) != 1 || got[0].Name != "adjudicator" {
		t.Fatalf("reviewCapableAgents with reviewer_agents = %v, want only adjudicator", adjudicatorTestNames(got))
	}
}

func adjudicatorTestNames(caps []AgentCapability) []string {
	out := make([]string, 0, len(caps))
	for _, c := range caps {
		out = append(out, c.Name)
	}
	return out
}
