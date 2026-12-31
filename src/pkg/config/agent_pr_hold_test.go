package config

import "testing"

// ShouldHoldAgentPR (hivecommons/hive#28679) is the server-side enforcement of
// the hold-gated ACMM range and the two level-independent hold reasons:
// outreach speech into a repository the lane does not work on, and the
// red-team lane's adversarial output. The per-package coverage gate scores
// this package in-package only — ShouldHoldAgentPR's other callers (cmd/hive
// and pkg/workflowmodel/conformance) do not count toward pkg/config — so
// without these cases the package sits below its 90% floor
// (hivecommons/hive#29253). Each case also pins one behaviour the F6
// hold-label decider relies on, including the fail-closed nil predicates: a
// wiring mistake may hold too much, never too little.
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
			agent: "scanner", repo: "hivecommons/hive", level: 4,
			ownsRepo: owns, want: true,
		},
		{
			name:  "range edges are inclusive",
			agent: "scanner", repo: "hivecommons/hive", level: HoldGatedMaxACMMLevel,
			ownsRepo: owns, want: true,
		},
		{
			name:  "regular agent below the range merges on green",
			agent: "scanner", repo: "hivecommons/hive", level: 2,
			ownsRepo: owns, want: false,
		},
		{
			name:  "regular agent above the range merges on green",
			agent: "scanner", repo: "hivecommons/hive", level: 6,
			ownsRepo: owns, want: false,
		},
		{
			name:  "alwaysHold holds at L6 where nothing else would",
			agent: "red-team", repo: "hivecommons/ioscan", level: 6,
			ownsRepo:   owns,
			alwaysHold: func(agent string) bool { return agent == "red-team" },
			want:       true,
		},
		{
			name:  "alwaysHold false leaves the level gate to decide",
			agent: "red-team", repo: "hivecommons/hive", level: 6,
			ownsRepo:   owns,
			alwaysHold: func(agent string) bool { return false },
			want:       false,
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
			agent: "scanner", repo: "hivecommons/hive", level: 3,
			ownsRepo: nil, want: true,
		},
		{
			name:  "nil alwaysHold adds no reason",
			agent: "scanner", repo: "hivecommons/hive", level: 6,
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
		in   string
		want bool
	}{
		{"outreach", true},
		{"Outreach", true},
		{"  outreach\t", true},
		{"OUTREACH", true},
		{"scanner", false},
		{"outreach-agent", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsOutreachAgent(tc.in); got != tc.want {
			t.Fatalf("IsOutreachAgent(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}
