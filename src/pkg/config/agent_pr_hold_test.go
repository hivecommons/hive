package config

import "testing"

// ShouldHoldAgentPR (hivecommons/hive#28679) is the server-side enforcement
// of the hold-gated ACMM range and the two level-independent hold reasons
// (outreach cross-repo speech, red-team adversarial output). These cases pin
// each reason and the fail-closed nil-predicate behaviour: a wiring mistake
// may hold too much, never too little.
func TestShouldHoldAgentPR(t *testing.T) {
	owns := func(agent, repo string) bool { return repo == "hivecommons/hive" }
	cases := []struct {
		name       string
		agent      string
		repo       string
		level      int
		ownsRepo   func(agent, repo string) bool
		alwaysHold func(agent string) bool
		want       bool
	}{
		{
			name:  "regular agent inside the hold-gated range holds",
			agent: "sec-check", repo: "hivecommons/hive", level: 4,
			ownsRepo: owns, want: true,
		},
		{
			name:  "regular agent below the range merges on green",
			agent: "sec-check", repo: "hivecommons/hive", level: 2,
			ownsRepo: owns, want: false,
		},
		{
			name:  "regular agent above the range merges on green",
			agent: "sec-check", repo: "hivecommons/hive", level: 6,
			ownsRepo: owns, want: false,
		},
		{
			name:  "range edges are inclusive",
			agent: "fix", repo: "hivecommons/hive", level: HoldGatedMinACMMLevel,
			ownsRepo: owns, want: true,
		},
		{
			name:  "outreach into another repository holds even at L6",
			agent: "outreach", repo: "someone/else", level: 6,
			ownsRepo: owns, want: true,
		},
		{
			name:  "outreach into its own repository is an ordinary PR",
			agent: "outreach", repo: "hivecommons/hive", level: 6,
			ownsRepo: owns, want: false,
		},
		{
			name:  "nil ownsRepo fails closed to cross-repo for outreach",
			agent: "outreach", repo: "hivecommons/hive", level: 6,
			ownsRepo: nil, want: true,
		},
		{
			name:  "nil ownsRepo changes nothing for a non-outreach agent",
			agent: "sec-check", repo: "hivecommons/hive", level: 3,
			ownsRepo: nil, want: true,
		},
		{
			name:  "alwaysHold holds at every level",
			agent: "red-team", repo: "hivecommons/hive", level: 6,
			ownsRepo:   owns,
			alwaysHold: func(agent string) bool { return agent == "red-team" },
			want:       true,
		},
		{
			name:  "nil alwaysHold adds no reason",
			agent: "sec-check", repo: "hivecommons/hive", level: 6,
			ownsRepo: owns, alwaysHold: nil, want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ShouldHoldAgentPR(tc.agent, tc.repo, tc.level, tc.ownsRepo, tc.alwaysHold)
			if got != tc.want {
				t.Fatalf("ShouldHoldAgentPR(%q, %q, %d, ...) = %v, want %v", tc.agent, tc.repo, tc.level, got, tc.want)
			}
		})
	}
}

// IsOutreachAgent matches the outreach lane by name, case-insensitively and
// ignoring surrounding whitespace, so a config-authored agent name with either
// drift still routes through the cross-repo hold.
func TestIsOutreachAgent(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"exact", "outreach", true},
		{"case-insensitive", "Outreach", true},
		{"surrounding whitespace", "  outreach\t", true},
		{"another lane", "sec-check", false},
		{"empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsOutreachAgent(tc.in); got != tc.want {
				t.Fatalf("IsOutreachAgent(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}
