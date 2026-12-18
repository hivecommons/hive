package config

import "testing"

// TestCopilotLaunchEffort pins hivecommons/hive#23087: a copilot agent is
// launched with a reasoning effort only for a concrete model and a level the
// CLI parses; Copilot Fusion (Auto), no model, unset, and unknown values all
// leave the model at its own default. ResolveReasoningEffort reports the same
// value for the attribution trail.
func TestCopilotLaunchEffort(t *testing.T) {
	cases := []struct {
		model, configured, want string
	}{
		{"claude-sonnet-5.5", "high", "high"},
		{"gpt-5.6-sol", "xhigh", "xhigh"},
		{"gpt-5.6-sol", "none", "none"},
		{"claude-sonnet-5.5", "", ""},
		{"auto", "high", ""},
		{"AUTO", "high", ""},
		{"", "high", ""},
		{"claude-sonnet-5.5", "turbo", ""},
	}
	for _, c := range cases {
		if got := CopilotLaunchEffort(c.model, c.configured); got != c.want {
			t.Errorf("CopilotLaunchEffort(%q, %q) = %q, want %q", c.model, c.configured, got, c.want)
		}
		if got := ResolveReasoningEffort(CopilotBackend, c.model, c.configured); got != c.want {
			t.Errorf("ResolveReasoningEffort(copilot, %q, %q) = %q, want %q", c.model, c.configured, got, c.want)
		}
	}
}
