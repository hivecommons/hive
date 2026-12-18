package config

import (
	"strings"
	"testing"
)

// TestEffectiveSandboxTimeoutS covers the resolution order an operator
// depends on: per-agent override, then hive-wide value, then the env default,
// then the built-in 45 minutes.
func TestEffectiveSandboxTimeoutS(t *testing.T) {
	none := func(string) string { return "" }
	envTwoHours := func(k string) string {
		if k == AgentSandboxTimeoutEnv {
			return "7200"
		}
		return ""
	}
	agentWith := func(seconds int) *AgentConfig {
		return &AgentConfig{Sandbox: &AgentSandboxOverride{TimeoutS: seconds}}
	}
	cases := []struct {
		name   string
		agent  *AgentConfig
		global AgentSandboxConfig
		getenv func(string) string
		want   int
	}{
		{"built-in default", nil, AgentSandboxConfig{}, none, DefaultSandboxTimeoutS},
		{"env default", nil, AgentSandboxConfig{}, envTwoHours, 7200},
		{"global beats env", nil, AgentSandboxConfig{TimeoutS: 3600}, envTwoHours, 3600},
		{"agent beats global", agentWith(5400), AgentSandboxConfig{TimeoutS: 3600}, envTwoHours, 5400},
		{"agent zero inherits global", agentWith(0), AgentSandboxConfig{TimeoutS: 3600}, none, 3600},
		{"clamped below minimum", nil, AgentSandboxConfig{}, func(string) string { return "5" }, MinSandboxTimeoutS},
		{"clamped above maximum", agentWith(MaxSandboxTimeoutS + 1), AgentSandboxConfig{}, none, MaxSandboxTimeoutS},
		{"invalid env falls back", nil, AgentSandboxConfig{}, func(string) string { return "not-a-number" }, DefaultSandboxTimeoutS},
		{"zero env falls back", nil, AgentSandboxConfig{}, func(string) string { return "0" }, DefaultSandboxTimeoutS},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.agent.effectiveSandboxTimeoutS(tc.global, tc.getenv); got != tc.want {
				t.Fatalf("effective timeout = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestValidateSandboxTimeoutS pins the bounds the Settings UI and config load
// both enforce.
func TestValidateSandboxTimeoutS(t *testing.T) {
	ok := []int{0, MinSandboxTimeoutS, DefaultSandboxTimeoutS, MaxSandboxTimeoutS}
	for _, v := range ok {
		if err := ValidateSandboxTimeoutS(v); err != nil {
			t.Errorf("ValidateSandboxTimeoutS(%d) = %v, want nil", v, err)
		}
	}
	for _, v := range []int{-1, 1, MinSandboxTimeoutS - 1, MaxSandboxTimeoutS + 1} {
		if err := ValidateSandboxTimeoutS(v); err == nil {
			t.Errorf("ValidateSandboxTimeoutS(%d) = nil, want an error", v)
		}
	}
	if err := ValidateSandboxTimeoutS(MaxSandboxTimeoutS + 1); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Errorf("upper-bound error should name the bound, got %v", err)
	}
}
