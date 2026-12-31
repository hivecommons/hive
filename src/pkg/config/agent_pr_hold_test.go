package config

import "testing"

// TestShouldHoldAgentPR pins the hold-label contract of ShouldHoldAgentPR: the
// coverage floor gate measures this file in-package only (its other callers,
// cmd/hive and pkg/workflowmodel/conformance, do not count toward pkg/config),
// so without these cases the package sits below its 90% floor
// (hivecommons/hive#29253). Each subtest also names one behaviour the F6
// hold-label decider and the red-team enforcement rely on: alwaysHold wins at
// every level, outreach into somebody else's repo stays human-reviewed even at
// L6, outreach into the agent's own repo flows through normal review, and the
// plain L3-L5 gate applies to every other agent.
func TestShouldHoldAgentPR(t *testing.T) {
	cases := []struct {
		name       string
		agentName  string
		repo       string
		level      int
		ownsRepo   func(agent, repo string) bool
		alwaysHold func(agent string) bool
		want       bool
	}{
		{
			name:       "nil hooks hold a plain L4 agent",
			agentName:  "scanner",
			repo:       "hivecommons/hive",
			level:      4,
			ownsRepo:   nil,
			alwaysHold: nil,
			want:       true,
		},
		{
			name:      "alwaysHold holds at L2, below the ACMM gate",
			agentName: "redteam",
			repo:      "hivecommons/ioscan",
			level:     2,
			ownsRepo:  nil,
			alwaysHold: func(agent string) bool {
				return agent == "redteam"
			},
			want: true,
		},
		{
			name:      "alwaysHold holds at L6 where nothing else would",
			agentName: "redteam",
			repo:      "hivecommons/ioscan",
			level:     6,
			ownsRepo:  func(agent, repo string) bool { return true },
			alwaysHold: func(agent string) bool {
				return agent == "redteam"
			},
			want: true,
		},
		{
			name:       "outreach with nil ownsRepo fails closed to hold at L6",
			agentName:  "outreach",
			repo:       "someone/else",
			level:      6,
			ownsRepo:   nil,
			alwaysHold: nil,
			want:       true,
		},
		{
			name:      "outreach into a repo it does not own holds at L6",
			agentName: "outreach",
			repo:      "someone/else",
			level:     6,
			ownsRepo:  func(agent, repo string) bool { return false },
			want:      true,
		},
		{
			name:      "outreach into its own repo merges on green at L6",
			agentName: "outreach",
			repo:      "hivecommons/hive",
			level:     6,
			ownsRepo:  func(agent, repo string) bool { return true },
			want:      false,
		},
		{
			name:      "plain agent below the gate does not hold",
			agentName: "scanner",
			repo:      "hivecommons/hive",
			level:     2,
			ownsRepo:  nil,
			alwaysHold: func(agent string) bool {
				return false
			},
			want: false,
		},
		{
			name:      "plain agent above the gate does not hold at L6",
			agentName: "scanner",
			repo:      "hivecommons/hive",
			level:     6,
			ownsRepo:  nil,
			alwaysHold: func(agent string) bool {
				return false
			},
			want: false,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := ShouldHoldAgentPR(tc.agentName, tc.repo, tc.level, tc.ownsRepo, tc.alwaysHold)
			if got != tc.want {
				t.Fatalf("ShouldHoldAgentPR(%q, %q, %d, ...): got %v, want %v", tc.agentName, tc.repo, tc.level, got, tc.want)
			}
		})
	}
}

// TestIsOutreachAgent pins the name matching: the outreach lane is identified
// by its role name alone, tolerating case and surrounding whitespace, and
// nothing else matches.
func TestIsOutreachAgent(t *testing.T) {
	for name, want := range map[string]bool{
		"outreach":   true,
		"Outreach":   true,
		" OUTREACH ": true,
		" outreach":  true,
		"scanner":    false,
		"outreaches": false,
		"":           false,
	} {
		if got := IsOutreachAgent(name); got != want {
			t.Fatalf("IsOutreachAgent(%q): got %v, want %v", name, got, want)
		}
	}
}
