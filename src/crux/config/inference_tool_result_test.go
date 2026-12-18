package config

import "testing"

// TestInferenceToolResultMaxBytesResolve pins the tool-result cap knob: absent
// means the proxy default (0), an env var wins over the yaml value, and either
// is held to the readable-to-bounded range (hivecommons/hive#22342).
func TestInferenceToolResultMaxBytesResolve(t *testing.T) {
	env := func(v string) func(string) string {
		return func(string) string { return v }
	}

	if got, _ := (*InferenceResilienceConfig)(nil).Resolve(env("")); got.ToolResultMaxBytes != 0 {
		t.Errorf("absent config = %d, want 0 (proxy default)", got.ToolResultMaxBytes)
	}

	cfg := &InferenceResilienceConfig{ToolResultMaxBytes: 16 * 1024}
	if got, _ := cfg.Resolve(env("")); got.ToolResultMaxBytes != 16*1024 {
		t.Errorf("yaml value = %d, want 16384", got.ToolResultMaxBytes)
	}
	if got, _ := cfg.Resolve(env("8192")); got.ToolResultMaxBytes != 8192 {
		t.Errorf("env override = %d, want 8192", got.ToolResultMaxBytes)
	}
	if got, _ := cfg.Resolve(env("1")); got.ToolResultMaxBytes != MinInferenceToolResultMaxBytes {
		t.Errorf("undersized value = %d, want %d", got.ToolResultMaxBytes, MinInferenceToolResultMaxBytes)
	}
	if got, _ := cfg.Resolve(env("999999999")); got.ToolResultMaxBytes != MaxInferenceToolResultMaxBytes {
		t.Errorf("oversized value = %d, want %d", got.ToolResultMaxBytes, MaxInferenceToolResultMaxBytes)
	}
	if got, _ := cfg.Resolve(env("not-a-number")); got.ToolResultMaxBytes != 16*1024 {
		t.Errorf("invalid env = %d, want the yaml value 16384", got.ToolResultMaxBytes)
	}
}
