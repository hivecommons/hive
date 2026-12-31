package config

import "testing"

func TestFleetAgentGitHubAPIHourlyCap(t *testing.T) {
	var nilCfg *Config
	if got := nilCfg.FleetAgentGitHubAPIHourlyCap(); got != DefaultAgentsGitHubAPIHourlyCap {
		t.Fatalf("nil Config: got %d, want %d", got, DefaultAgentsGitHubAPIHourlyCap)
	}

	// Unset (Set=false, Cap=0) falls back to the default.
	cfg := &Config{}
	if got := cfg.FleetAgentGitHubAPIHourlyCap(); got != DefaultAgentsGitHubAPIHourlyCap {
		t.Fatalf("unset Config: got %d, want %d", got, DefaultAgentsGitHubAPIHourlyCap)
	}

	// Explicit 0 means no cap when Set=true.
	zero := 0
	cfg.SetFleetAgentGitHubAPIHourlyCap(&zero)
	if !cfg.AgentsGitHubAPIHourlyCapSet {
		t.Fatal("expected AgentsGitHubAPIHourlyCapSet=true after setting 0")
	}
	if got := cfg.FleetAgentGitHubAPIHourlyCap(); got != 0 {
		t.Fatalf("explicit 0: got %d, want 0", got)
	}

	// Explicit positive cap is returned verbatim.
	custom := 250
	cfg.SetFleetAgentGitHubAPIHourlyCap(&custom)
	if got := cfg.FleetAgentGitHubAPIHourlyCap(); got != 250 {
		t.Fatalf("explicit 250: got %d, want 250", got)
	}

	// Passing nil clears the override and restores the default.
	cfg.SetFleetAgentGitHubAPIHourlyCap(nil)
	if cfg.AgentsGitHubAPIHourlyCapSet {
		t.Fatal("expected AgentsGitHubAPIHourlyCapSet=false after nil")
	}
	if got := cfg.FleetAgentGitHubAPIHourlyCap(); got != DefaultAgentsGitHubAPIHourlyCap {
		t.Fatalf("after reset: got %d, want %d", got, DefaultAgentsGitHubAPIHourlyCap)
	}

	// Nil receiver is a no-op.
	nilCfg.SetFleetAgentGitHubAPIHourlyCap(&custom)
}
