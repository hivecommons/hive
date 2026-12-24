package config

import "testing"

func TestEvidenceConfig(t *testing.T) {
	tests := []struct {
		name        string
		cfg         EvidenceConfig
		wantEnabled bool
		wantKey     string
	}{
		{name: "unset is on and unsigned", cfg: EvidenceConfig{}, wantEnabled: true},
		{name: "explicit on", cfg: EvidenceConfig{Enabled: boolPtr(true)}, wantEnabled: true},
		{name: "explicit off", cfg: EvidenceConfig{Enabled: boolPtr(false)}},
		{name: "key path trimmed", cfg: EvidenceConfig{SigningKeyFile: "  /etc/hive/evidence.key\n"}, wantEnabled: true, wantKey: "/etc/hive/evidence.key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.IsEnabled(); got != tt.wantEnabled {
				t.Fatalf("IsEnabled() = %v, want %v", got, tt.wantEnabled)
			}
			if got := tt.cfg.SigningKeyPath(); got != tt.wantKey {
				t.Fatalf("SigningKeyPath() = %q, want %q", got, tt.wantKey)
			}
		})
	}
}

func TestRulingAuditConfig(t *testing.T) {
	if !(EvidenceConfig{}).RulingAuditEnabled() {
		t.Fatal("unset must be on")
	}
	if (EvidenceConfig{RulingAudit: boolPtr(false)}).RulingAuditEnabled() {
		t.Fatal("explicit off")
	}
	if !(EvidenceConfig{RulingAudit: boolPtr(true)}).RulingAuditEnabled() {
		t.Fatal("explicit on")
	}
}

func TestComplexityConfig(t *testing.T) {
	if !(ComplexityConfig{}).IsEnabled() || (ComplexityConfig{}).StaticAnalysis {
		t.Fatal("unset must be enabled without static analysis")
	}
	if (ComplexityConfig{Enabled: boolPtr(false)}).IsEnabled() {
		t.Fatal("explicit off")
	}
	if !(ComplexityConfig{Enabled: boolPtr(true), StaticAnalysis: true}).IsEnabled() {
		t.Fatal("explicit on")
	}
	if !(EvidenceConfig{}).Complexity.IsEnabled() {
		t.Fatal("nested default must be on")
	}
}

func TestComplexityRefactorBeadsConfig(t *testing.T) {
	if (ComplexityConfig{}).RefactorBeads {
		t.Error("refactor beads must be off by default")
	}
	if got := (ComplexityConfig{}).RefactorBeadsWeeklyCapOrDefault(); got != 3 {
		t.Errorf("default weekly cap = %d, want 3", got)
	}
	if got := (ComplexityConfig{RefactorBeadsWeeklyCap: -1}).RefactorBeadsWeeklyCapOrDefault(); got != 3 {
		t.Errorf("negative weekly cap = %d, want default 3", got)
	}
	if got := (ComplexityConfig{RefactorBeadsWeeklyCap: 5}).RefactorBeadsWeeklyCapOrDefault(); got != 5 {
		t.Errorf("configured weekly cap = %d, want 5", got)
	}
}
