package config

import "testing"

// The adjudicator works the adjudication lane, not the review swarm, even
// though the packs give it role reviewer (hivecommons/hive#28781).
func TestAgentAdjudicates(t *testing.T) {
	tests := []struct {
		name  string
		agent string
		ac    AgentConfig
		want  bool
	}{
		{"shipped adjudicator", "adjudicator", AgentConfig{Role: "reviewer"}, true},
		{"adjudicator replica", "adjudicator-2", AgentConfig{Role: "reviewer", ReplicaOf: "adjudicator"}, true},
		{"renamed adjudicator by queue effect", "judge", AgentConfig{Role: "reviewer", QueueEffect: "resolves"}, true},
		{"swarm reviewer", "reviewer", AgentConfig{Role: "reviewer"}, false},
		{"reviewer role with gates effect", "gatekeeper", AgentConfig{Role: "reviewer", QueueEffect: "gates"}, false},
		{"resolver that is not a reviewer", "fixer", AgentConfig{Role: "worker", QueueEffect: "resolves"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := AgentAdjudicates(tt.agent, tt.ac); got != tt.want {
				t.Fatalf("AgentAdjudicates(%q) = %t, want %t", tt.agent, got, tt.want)
			}
		})
	}
}

func TestAdjudicatorNotReviewerByRoleInConfigMirrors(t *testing.T) {
	adj := AgentConfig{Enabled: true, Role: "reviewer"}
	only := &Config{AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{"adjudicator": adj}}}
	if only.reviewerAdmitted("adjudicator", adj) {
		t.Fatal("reviewerAdmitted: adjudicator admitted as a reviewer with no reviewer_agents list")
	}
	if only.reviewerAgentConfigured() {
		t.Fatal("reviewerAgentConfigured: a hive whose only role-reviewer is the adjudicator must have no reviewer")
	}
	listed := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{"adjudicator": adj}},
		Review:             ReviewConfig{ReviewerAgents: []string{"adjudicator"}},
	}
	if !listed.reviewerAdmitted("adjudicator", adj) {
		t.Fatal("reviewerAdmitted: naming the adjudicator in reviewer_agents must make it a reviewer")
	}
	if !listed.reviewerAgentConfigured() {
		t.Fatal("reviewerAgentConfigured: naming the adjudicator in reviewer_agents must count it")
	}
}

func TestReviewerAgentConfiguredDoesNotLetReviewAliasOverrideRole(t *testing.T) {
	ac := AgentConfig{
		Enabled:      true,
		Role:         "ci-maintainer",
		Aliases:      []string{"review-maintainer"},
		LaneKeywords: []string{"review"},
	}
	cfg := &Config{AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{"ci-maintainer": ac}}}
	if cfg.reviewerAdmitted("ci-maintainer", ac) {
		t.Fatal("a review alias overrode the configured ci-maintainer role")
	}
	if cfg.reviewerAgentConfigured() {
		t.Fatal("reviewerAgentConfigured admitted an agent the dispatcher cannot review with")
	}
}
