package review

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#28781: the adjudicator carries the reviewer role to reach
// its own lane. That does not make it a reviewer of the review swarm unless
// review.reviewer_agents names it, and the relay still takes its comments.
func TestAdjudicatorIsNoReviewer(t *testing.T) {
	cases := []struct {
		name    string
		agent   config.AgentConfig
		listed  []string
		reviews bool
		relayed bool
	}{
		{"adjudicator", config.AgentConfig{Role: "reviewer"}, nil, false, true},
		{"adjudicator-2", config.AgentConfig{Role: "reviewer", ReplicaOf: "adjudicator"}, nil, false, true},
		{"judge", config.AgentConfig{Role: "reviewer", QueueEffect: "resolves"}, nil, false, true},
		{"adjudicator", config.AgentConfig{Role: "reviewer"}, []string{"adjudicator"}, true, true},
		{"adjudicator", config.AgentConfig{Role: "reviewer"}, []string{"reviewer"}, false, false},
		{"reviewer", config.AgentConfig{Role: "reviewer"}, nil, true, true},
		{"code-reviewer", config.AgentConfig{}, nil, true, true},
		{"scanner", config.AgentConfig{Role: "scanner"}, nil, false, false},
	}
	for _, tc := range cases {
		a, set := CapabilityFromConfig(tc.name, tc.agent), ReviewerAgentSet(tc.listed)
		if got := ReviewCapable(a, set); got != tc.reviews {
			t.Errorf("%s (listed %v): review-capable = %v, want %v", tc.name, tc.listed, got, tc.reviews)
		}
		if got := ReviewsOrAdjudicates(a, set); got != tc.relayed {
			t.Errorf("%s (listed %v): relayed as a reviewer = %v, want %v", tc.name, tc.listed, got, tc.relayed)
		}
	}
}

// A hive whose only candidate is the adjudicator has no reviewer, so nothing
// is dispatched to it and the "no review-capable agents" path is taken.
func TestAdjudicatorAloneLeavesNoReviewer(t *testing.T) {
	adj := CapabilityFromConfig("adjudicator", config.AgentConfig{Enabled: true, Role: "reviewer"})
	adj.UsesKick = true
	if got := reviewCapableAgents(DispatchOptions{Agents: []AgentCapability{adj}}); len(got) != 0 {
		t.Fatalf("review kicks would go to %v", got)
	}
}
