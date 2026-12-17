package config

import "testing"

// #(reviewer role): an agent may carry role reviewer under any key. The
// overlay gate must accept it, and a derived replica must inherit the role so
// it stays in the reviewer lane too.
func TestRoleReviewerAcceptedByOverlayAndReplicaPaths(t *testing.T) {
	cfg := &Config{AgentRuntimeConfig: AgentRuntimeConfig{
		Agents: map[string]AgentConfig{
			"gatekeeper": {ID: "gatekeeper", Backend: "copilot", Model: "auto", Enabled: true, Role: RoleReviewer, Replicas: 2},
		},
	}}
	if err := cfg.validateAgentOverlay("gatekeeper", cfg.Agents["gatekeeper"]); err != nil {
		t.Fatalf("overlay with role reviewer rejected: %v", err)
	}
	if err := cfg.ExpandAgentReplicas(); err != nil {
		t.Fatalf("ExpandAgentReplicas() error = %v", err)
	}
	for _, name := range []string{"gatekeeper", "gatekeeper-2"} {
		ac, ok := cfg.Agents[name]
		if !ok {
			t.Fatalf("missing agent %s after replica expansion", name)
		}
		if ac.Role != RoleReviewer {
			t.Fatalf("%s role = %q, want %q", name, ac.Role, RoleReviewer)
		}
	}
}

// The review swarm's config-time admission mirrors the dispatcher: role
// reviewer is admitted, a non-reviewer role with a neutral name is not.
func TestReviewerAdmittedByRoleWithArbitraryName(t *testing.T) {
	cfg := &Config{}
	if !cfg.reviewerAdmitted("gatekeeper", AgentConfig{Role: RoleReviewer}) {
		t.Fatal("role reviewer with an unrelated name was not admitted")
	}
	if !cfg.reviewerAdmitted("gatekeeper", AgentConfig{Role: " Reviewer "}) {
		t.Fatal("the role must be normalized before it is compared")
	}
	if cfg.reviewerAdmitted("fixer", AgentConfig{Role: "worker"}) {
		t.Fatal("a non-reviewer role with a neutral name was admitted")
	}
	// The role decides: a review-shaped name or alias cannot override it.
	if cfg.reviewerAdmitted("reviewer", AgentConfig{Role: "worker"}) {
		t.Fatal("a name carrying review admitted a configured non-review role")
	}
	if cfg.reviewerAdmitted("reviewer", AgentConfig{Role: "worker", Aliases: []string{"code review"}}) {
		t.Fatal("an alias carrying review admitted a configured non-review role")
	}
}
