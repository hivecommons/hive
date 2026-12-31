package config

import "testing"

// In-package tests for the hold decision #29196 moved next to its predicates
// (cmd/hive keeps a same-shaped wrapper whose tests stay there); the workflow
// conformance scenarios of #28679 call this function with the same inputs the
// relay passes.

func TestShouldHoldAgentPR(t *testing.T) {
	// ownsRepo models config.AgentOwnsRepo: the hive manages "hive" and
	// "console"; anything else is another project's repository.
	ownsRepo := func(_ string, repo string) bool {
		return repo == "hive" || repo == "console" || repo == "hivecommons/hive"
	}
	tests := []struct {
		name     string
		agent    string
		repo     string
		level    int
		ownsRepo func(agent, repo string) bool
		want     bool
	}{
		{name: "cross-repo outreach is held at L6", agent: "outreach", repo: "someone-else/awesome-list", level: 6, ownsRepo: ownsRepo, want: true},
		{name: "same-repo outreach is not held at L6", agent: "outreach", repo: "hive", level: 6, ownsRepo: ownsRepo, want: false},
		{name: "same-repo outreach accepts an org-qualified target", agent: "outreach", repo: "hivecommons/hive", level: 6, ownsRepo: ownsRepo, want: false},
		{name: "same-repo outreach still follows the level gate", agent: "outreach", repo: "console", level: 4, ownsRepo: ownsRepo, want: true},
		{name: "outreach identity is normalized", agent: " Outreach ", repo: "other/repo", level: 6, ownsRepo: ownsRepo, want: true},
		{name: "nil ownership predicate fails closed to hold", agent: "outreach", repo: "hive", level: 6, ownsRepo: nil, want: true},
		{name: "other agents remain autonomous at level 6", agent: "scanner", repo: "hive", level: 6, ownsRepo: ownsRepo, want: false},
		{name: "other agents are not held for cross-repo at level 6", agent: "scanner", repo: "other/repo", level: 6, ownsRepo: ownsRepo, want: false},
		{name: "all agents are held at level 3", agent: "scanner", repo: "hive", level: 3, ownsRepo: ownsRepo, want: true},
		{name: "all agents are held at level 5", agent: "quality", repo: "hive", level: 5, ownsRepo: ownsRepo, want: true},
		{name: "manual level does not add a hold", agent: "scanner", repo: "hive", level: 2, ownsRepo: ownsRepo, want: false},
		{name: "hold-gated levels bracket at L5", agent: "quality", repo: "hive", level: HoldGatedMaxACMMLevel, ownsRepo: ownsRepo, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ShouldHoldAgentPR(tt.agent, tt.repo, tt.level, tt.ownsRepo, nil); got != tt.want {
				t.Fatalf("ShouldHoldAgentPR(%q, %q, %d) = %v, want %v", tt.agent, tt.repo, tt.level, got, tt.want)
			}
		})
	}
}

// The red-team lane (hivecommons/hive#17420) is held at every level, including
// L6, by the alwaysHold predicate the relay wires to Config.IsRedTeamAgent.
func TestShouldHoldAgentPRHoldsRedTeamAtEveryLevel(t *testing.T) {
	alwaysHold := func(agent string) bool { return agent == "redteam" }
	tests := []struct {
		agent string
		level int
		want  bool
	}{
		{agent: "redteam", level: 6, want: true},
		{agent: "redteam", level: 2, want: true},
		{agent: "scanner", level: 6, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.agent, func(t *testing.T) {
			if got := ShouldHoldAgentPR(tt.agent, "hive", tt.level, func(_, _ string) bool { return true }, alwaysHold); got != tt.want {
				t.Fatalf("ShouldHoldAgentPR(%q, L%d) = %v, want %v", tt.agent, tt.level, got, tt.want)
			}
		})
	}
	if ShouldHoldAgentPR("redteam", "hive", 6, func(_, _ string) bool { return true }, nil) {
		t.Fatal("nil alwaysHold must add no reason to hold")
	}
}

func TestIsOutreachAgent(t *testing.T) {
	tests := []struct {
		agent string
		want  bool
	}{
		{agent: "outreach", want: true},
		{agent: " Outreach ", want: true},
		{agent: "OUTREACH", want: true},
		{agent: "scanner", want: false},
		{agent: "", want: false},
		{agent: "outreach-2", want: false},
	}
	for _, tt := range tests {
		if got := IsOutreachAgent(tt.agent); got != tt.want {
			t.Fatalf("IsOutreachAgent(%q) = %v, want %v", tt.agent, got, tt.want)
		}
	}
}
