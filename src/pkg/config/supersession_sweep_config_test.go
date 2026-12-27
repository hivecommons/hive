package config

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// Once a merged PR has closed the issue nothing is left to decide, so a
// config with no `supersession_sweep:` block closes superseded contributor
// PRs after the grace window (hivecommons/hive#27304; the knob was opt-in
// from hivecommons/hive#11418 until then).
func TestSupersessionSweepCloseContributorPRsDefaultsOn(t *testing.T) {
	var cfg Config
	if err := yaml.Unmarshal([]byte("project:\n  org: acme\n"), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !cfg.SupersessionSweep.CloseContributorPRsEnabled() {
		t.Error("supersession_sweep.close_contributor_prs is off when unset; unset must mean on")
	}
	if cfg.SupersessionSweep.GracePeriod != 0 {
		t.Errorf("grace_period = %v, want 0 (sweep default)", cfg.SupersessionSweep.GracePeriod)
	}
}

// An operator who does not want the hive to close contributor PRs says so,
// and the explicit false is honoured.
func TestSupersessionSweepCloseContributorPRsExplicitOff(t *testing.T) {
	var cfg Config
	if err := yaml.Unmarshal([]byte("supersession_sweep:\n  close_contributor_prs: false\n"), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.SupersessionSweep.CloseContributorPRsEnabled() {
		t.Error("close_contributor_prs: false did not turn the close off")
	}
}

func TestSupersessionSweepParsesKnobs(t *testing.T) {
	var cfg Config
	src := "supersession_sweep:\n  close_contributor_prs: true\n  grace_period: 48h\n"
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !cfg.SupersessionSweep.CloseContributorPRsEnabled() {
		t.Error("close_contributor_prs did not parse")
	}
	if cfg.SupersessionSweep.GracePeriod != 48*time.Hour {
		t.Errorf("grace_period = %v, want 48h", cfg.SupersessionSweep.GracePeriod)
	}
}
