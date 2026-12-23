package main

import (
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// auto_merge.ci_awareness reaches every sweep engine through the shared
// stage-driver options, on by default, and follows a config reload.
func TestCIAwarenessPolicyFuncReadsConfig(t *testing.T) {
	if ciAwarenessPolicyFunc(nil)().Enabled {
		t.Fatal("nil config must leave the gate off")
	}
	cfg := &config.Config{}
	p := ciAwarenessPolicyFunc(cfg)()
	if !p.Enabled || !p.BlockOnFailedRuns || p.LookbackRuns != 50 || p.Percentile != 90 || p.Margin != 10*time.Minute || p.MaxSoak != 6*time.Hour {
		t.Fatalf("default policy = %+v", p)
	}
	if p.MaxAdvisoryHold != 30*time.Minute {
		t.Fatalf("default max advisory hold = %v, want 30m", p.MaxAdvisoryHold)
	}
	if !slices.Equal(p.HoldLabels, []string{"needs-e2e"}) || !slices.Contains(p.HoldTitleMarkers, "do not merge") {
		t.Fatalf("default holds = %v / %v", p.HoldLabels, p.HoldTitleMarkers)
	}
	off, margin := false, 0
	cfg.AutoMerge.CIAwareness = config.CIAwarenessConfig{Enabled: &off, MarginMinutes: &margin, MaxSoakMinutes: 90, MaxAdvisoryHoldMinutes: 45, IgnoreWorkflows: []string{"Labeler"}}
	p = ciAwarenessPolicyFunc(cfg)()
	if p.Enabled || p.Margin != 0 || p.MaxSoak != 90*time.Minute || p.MaxAdvisoryHold != 45*time.Minute || !slices.Equal(p.IgnoreWorkflows, []string{"labeler"}) {
		t.Fatalf("explicit policy = %+v", p)
	}

	var opts automerge.Options
	applyStageDriverOptions(&opts, &config.Config{}, nil, nil)
	if opts.CIAwareness == nil || !opts.CIAwareness().Enabled {
		t.Fatal("applyStageDriverOptions must install the ci_awareness policy (on by default)")
	}
}
