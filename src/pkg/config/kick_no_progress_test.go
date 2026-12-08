package config

import (
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/hivecommons/hive/pkg/kickoutcome"
)

func TestKickNoProgressEffective(t *testing.T) {
	off := false
	on := true
	cases := []struct {
		name        string
		cfg         KickNoProgressConfig
		wantEnabled bool
		wantAfter   int
	}{
		{name: "absent block is on with the default threshold", cfg: KickNoProgressConfig{}, wantEnabled: true, wantAfter: kickoutcome.DefaultEscalateAfter},
		{name: "explicitly enabled", cfg: KickNoProgressConfig{Enabled: &on}, wantEnabled: true, wantAfter: kickoutcome.DefaultEscalateAfter},
		{name: "explicitly disabled", cfg: KickNoProgressConfig{Enabled: &off}, wantEnabled: false},
		{name: "custom threshold", cfg: KickNoProgressConfig{EscalateAfter: 5}, wantEnabled: true, wantAfter: 5},
		{name: "negative threshold disables", cfg: KickNoProgressConfig{EscalateAfter: -1}, wantEnabled: false},
		{name: "negative threshold wins over enabled", cfg: KickNoProgressConfig{Enabled: &on, EscalateAfter: -1}, wantEnabled: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			enabled, after := tc.cfg.Effective()
			if enabled != tc.wantEnabled {
				t.Errorf("enabled = %v, want %v", enabled, tc.wantEnabled)
			}
			if after != tc.wantAfter {
				t.Errorf("escalateAfter = %d, want %d", after, tc.wantAfter)
			}
			if got := tc.cfg.KickNoProgressEnabled(); got != tc.wantEnabled {
				t.Errorf("KickNoProgressEnabled = %v, want %v", got, tc.wantEnabled)
			}
		})
	}
}

func TestKickNoProgressYAMLLoads(t *testing.T) {
	var cfg Config
	if err := yaml.Unmarshal([]byte("governor:\n  kick_no_progress:\n    enabled: true\n    escalate_after: 4\n"), &cfg); err != nil {
		t.Fatalf("load: %v", err)
	}
	enabled, after := cfg.Governor.KickNoProgress.Effective()
	if !enabled || after != 4 {
		t.Fatalf("effective = (%v, %d), want (true, 4)", enabled, after)
	}
}
