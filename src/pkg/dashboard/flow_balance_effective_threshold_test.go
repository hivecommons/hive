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
