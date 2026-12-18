package config

import "testing"

func TestAgentPushBlocked(t *testing.T) {
	level4, level5 := 4, 5
	for _, tc := range []struct {
		name   string
		level  *int
		agents map[string]AgentConfig
		agent  string
		want   bool
	}{
		{"L4 scanner default is ISSUES_ONLY", &level4, nil, "scanner", true},
		{"L4 quality default can push", &level4, nil, "quality", false},
		{"L5 default can push", &level5, nil, "scanner", false},
		{"explicit ISSUES_ONLY at L5", &level5, map[string]AgentConfig{"scanner": {Mode: "ISSUES_ONLY"}}, "scanner", true},
		{"explicit ADVISORY", &level5, map[string]AgentConfig{"scanner": {Mode: "ADVISORY"}}, "scanner", true},
		{"explicit ISSUES_AND_PRS at L4", &level4, map[string]AgentConfig{"scanner": {Mode: "ISSUES_AND_PRS"}}, "scanner", false},
		{"explicit mode with no level", nil, map[string]AgentConfig{"scanner": {Mode: "ISSUES_ONLY"}}, "scanner", true},
		{"no level and no mode is unknown", nil, nil, "scanner", false},
		{"replica takes base mode", &level5, map[string]AgentConfig{"scanner": {Mode: "ISSUES_ONLY"}, "scanner-2": {ReplicaOf: "scanner"}}, "scanner-2", true},
		{"replica own mode wins", &level5, map[string]AgentConfig{"scanner": {Mode: "ISSUES_ONLY"}, "scanner-2": {ReplicaOf: "scanner", Mode: "ISSUES_AND_PRS"}}, "scanner-2", false},
		{"empty name", &level4, nil, " ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Config{ACMMLevel: tc.level}
			c.Agents = tc.agents
			if got := c.AgentPushBlocked(tc.agent); got != tc.want {
				t.Fatalf("AgentPushBlocked(%q) = %v, want %v", tc.agent, got, tc.want)
			}
		})
	}
	var nilCfg *Config
	if nilCfg.AgentPushBlocked("scanner") {
		t.Fatal("nil config must not report a push block")
	}
}
