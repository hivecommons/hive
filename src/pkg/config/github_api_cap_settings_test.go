package config

import "testing"

// The fleet-side helpers for agents.github_api_hourly_cap (#17379's fleet
// key): the dashboard and the admin MCP write through the setter, the proxy
// reads through the getter, and both must treat an absent key, an explicit
// zero and a set value differently.

func TestFleetAgentGitHubAPIHourlyCap(t *testing.T) {
	tests := []struct {
		name string
		cfg  *Config
		want int
	}{
		{name: "nil config fails open to the default", cfg: nil, want: DefaultAgentsGitHubAPIHourlyCap},
		{name: "absent key applies the default", cfg: &Config{}, want: DefaultAgentsGitHubAPIHourlyCap},
		{name: "set value is returned as given", cfg: &Config{AgentRuntimeConfig: AgentRuntimeConfig{AgentsGitHubAPIHourlyCap: 250, AgentsGitHubAPIHourlyCapSet: true}}, want: 250},
		{name: "explicit zero means no cap", cfg: &Config{AgentRuntimeConfig: AgentRuntimeConfig{AgentsGitHubAPIHourlyCap: 0, AgentsGitHubAPIHourlyCapSet: true}}, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.FleetAgentGitHubAPIHourlyCap(); got != tt.want {
				t.Fatalf("FleetAgentGitHubAPIHourlyCap() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestSetFleetAgentGitHubAPIHourlyCap(t *testing.T) {
	t.Run("nil config is a no-op", func(t *testing.T) {
		var cfg *Config
		limit := 500
		cfg.SetFleetAgentGitHubAPIHourlyCap(&limit) // must not panic
	})
	t.Run("nil cap removes the key", func(t *testing.T) {
		cfg := &Config{AgentRuntimeConfig: AgentRuntimeConfig{AgentsGitHubAPIHourlyCap: 250, AgentsGitHubAPIHourlyCapSet: true}}
		cfg.SetFleetAgentGitHubAPIHourlyCap(nil)
		if cfg.AgentsGitHubAPIHourlyCap != DefaultAgentsGitHubAPIHourlyCap || cfg.AgentsGitHubAPIHourlyCapSet {
			t.Fatalf("nil cap left cap=%d set=%v, want the default with the set mark cleared", cfg.AgentsGitHubAPIHourlyCap, cfg.AgentsGitHubAPIHourlyCapSet)
		}
		if got := cfg.FleetAgentGitHubAPIHourlyCap(); got != DefaultAgentsGitHubAPIHourlyCap {
			t.Fatalf("after removing the key, cap = %d, want %d", got, DefaultAgentsGitHubAPIHourlyCap)
		}
	})
	t.Run("non-nil cap is written as given, zero included", func(t *testing.T) {
		cfg := &Config{}
		zero := 0
		cfg.SetFleetAgentGitHubAPIHourlyCap(&zero)
		if cfg.AgentsGitHubAPIHourlyCap != 0 || !cfg.AgentsGitHubAPIHourlyCapSet {
			t.Fatalf("explicit zero left cap=%d set=%v, want 0 with the set mark raised", cfg.AgentsGitHubAPIHourlyCap, cfg.AgentsGitHubAPIHourlyCapSet)
		}
		if got := cfg.FleetAgentGitHubAPIHourlyCap(); got != 0 {
			t.Fatalf("explicit zero cap = %d, want 0", got)
		}
		fiveHundred := 500
		cfg.SetFleetAgentGitHubAPIHourlyCap(&fiveHundred)
		if got := cfg.FleetAgentGitHubAPIHourlyCap(); got != 500 {
			t.Fatalf("cap = %d, want 500", got)
		}
	})
}
