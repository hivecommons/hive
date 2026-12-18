package dashboard

import (
	"fmt"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// The balancer must test depth against the repo-count-scaled thresholds the
// governor uses, not the raw configured ones (hivecommons/hive#22673).
func TestFlowBalanceInputUsesEffectiveThresholds(t *testing.T) {
	cfg := &config.Config{}
	for i := 0; i < 21; i++ {
		cfg.Project.Repos = append(cfg.Project.Repos, fmt.Sprintf("org/repo%d", i))
	}
	cfg.Governor.Modes = map[string]config.ModeConfig{
		"surge": {Threshold: 10},
		"busy":  {Threshold: 5},
		"quiet": {Threshold: 2},
	}
	cfg.Governor.ThresholdsSource = config.ThresholdSourcePack

	s := &Server{deps: &Dependencies{Config: cfg}}
	status := &StatusPayload{}
	in := s.flowBalanceInput(status)

	if in.SurgeThreshold != 210 || in.BusyThreshold != 105 || in.QuietThreshold != 42 {
		t.Fatalf("thresholds = surge %d busy %d quiet %d, want 210/105/42",
			in.SurgeThreshold, in.BusyThreshold, in.QuietThreshold)
	}
}

// Under cadence_scope per-repo the governor ladders each repo on its own, so
// the balancer must use the unscaled per-repo thresholds.
func TestFlowBalanceInputPerRepoScopeUsesUnscaledThresholds(t *testing.T) {
	cfg := &config.Config{}
	for i := 0; i < 21; i++ {
		cfg.Project.Repos = append(cfg.Project.Repos, fmt.Sprintf("org/repo%d", i))
	}
	cfg.Governor.Modes = map[string]config.ModeConfig{
		"surge": {Threshold: 10},
		"busy":  {Threshold: 5},
		"quiet": {Threshold: 2},
	}
	cfg.Governor.ThresholdsSource = config.ThresholdSourcePack
	cfg.Governor.CadenceScope = config.CadenceScopePerRepo

	s := &Server{deps: &Dependencies{Config: cfg}}
	status := &StatusPayload{}
	in := s.flowBalanceInput(status)

	if in.SurgeThreshold != 10 || in.BusyThreshold != 5 || in.QuietThreshold != 2 {
		t.Fatalf("thresholds = surge %d busy %d quiet %d, want 10/5/2",
			in.SurgeThreshold, in.BusyThreshold, in.QuietThreshold)
	}
}
