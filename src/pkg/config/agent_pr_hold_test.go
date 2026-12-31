package config

import "testing"

// ShouldHoldAgentPR brackets the general hold gate to ACMM L3-L5, keeps the
// red-team lane held at every level via alwaysHold, and keeps outreach PRs
// into repositories the agent does not own held at every level. A nil
// ownsRepo fails closed (cross-repo) so a wiring mistake can only hold too
// much, never too little.
func TestShouldHoldAgentPR(t *testing.T) {
	owns := func(agent, repo string) bool { return repo == "hivecommons/hive" }
	alwaysHolds := func(agent string) bool { return agent == "red-team" }
	neverHolds := func(agent string) bool { return false }
	cases := []struct {
		name       string
		agent      string
		repo       string
		level      int
		ownsRepo   func(agent, repo string) bool
		alwaysHold func(agent string) bool
		want       bool
	}{
		{"L3 in range holds", "scanner", "hivecommons/hive", 3, owns, nil, true},
		{"L5 in range holds", "scanner", "hivecommons/hive", 5, owns, nil, true},
		{"L2 below range manual", "scanner", "hivecommons/hive", 2, owns, nil, false},
		{"L6 above range auto-merges", "scanner", "hivecommons/hive", 6, owns, nil, false},
		{"red team held at L6", "red-team", "hivecommons/hive", 6, owns, alwaysHolds, true},
		{"red team held at L2", "red-team", "hivecommons/hive", 2, owns, alwaysHolds, true},
		{"alwaysHold false falls through", "red-team", "hivecommons/hive", 4, owns, neverHolds, true},
		{"outreach cross-repo held at L6", "outreach", "other/project", 6, owns, nil, true},
		{"outreach nil ownsRepo fails closed", "outreach", "hivecommons/hive", 6, nil, nil, true},
		{"outreach own repo at L6 auto-merges", "outreach", "hivecommons/hive", 6, owns, nil, false},
		{"outreach own repo below range manual", "outreach", "hivecommons/hive", 2, owns, nil, false},
		{"outreach own repo in range holds", "outreach", "hivecommons/hive", 5, owns, nil, true},
	}
	for _, tc := range cases {
		got := ShouldHoldAgentPR(tc.agent, tc.repo, tc.level, tc.ownsRepo, tc.alwaysHold)
		if got != tc.want {
			t.Errorf("%s: ShouldHoldAgentPR(%q, %q, %d) = %v, want %v",
				tc.name, tc.agent, tc.repo, tc.level, got, tc.want)
		}
	}
}

// IsOutreachAgent matches the outreach lane name case-insensitively and
// ignores surrounding whitespace; nothing else matches.
func TestIsOutreachAgent(t *testing.T) {
	for _, name := range []string{"outreach", "Outreach", "OUTREACH", " outreach "} {
		if !IsOutreachAgent(name) {
			t.Errorf("IsOutreachAgent(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"scanner", "outreach-2", "", "outreachy"} {
		if IsOutreachAgent(name) {
			t.Errorf("IsOutreachAgent(%q) = true, want false", name)
		}
	}
}
