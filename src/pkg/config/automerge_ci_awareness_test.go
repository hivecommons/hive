package config

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// An unset auto_merge.ci_awareness is the safe default: on, failed runs
// block, needs-e2e and "do not merge" hold, and the adaptive soak reads the
// last 50 runs at p90 with a 10-minute margin, capped at 6 hours.
func TestCIAwarenessDefaultsAreSafe(t *testing.T) {
	var c CIAwarenessConfig
	if !c.IsEnabled() || !c.BlocksOnFailedRuns() {
		t.Fatalf("unset: enabled=%v block_on_failed_runs=%v, want both on", c.IsEnabled(), c.BlocksOnFailedRuns())
	}
	if c.EffectiveLookbackRuns() != 50 || c.EffectivePercentile() != 90 || c.EffectiveMarginMinutes() != 10 || c.EffectiveMaxSoakMinutes() != 360 {
		t.Fatalf("unset defaults = %d runs p%d +%dm max %dm", c.EffectiveLookbackRuns(), c.EffectivePercentile(), c.EffectiveMarginMinutes(), c.EffectiveMaxSoakMinutes())
	}
	if got := c.EffectiveMaxAdvisoryHoldMinutes(); got != DefaultCIAwarenessMaxAdvisoryHoldMinutes {
		t.Fatalf("unset max_advisory_hold_minutes = %d, want %d", got, DefaultCIAwarenessMaxAdvisoryHoldMinutes)
	}
	if got := c.EffectiveHoldLabels(); !slices.Equal(got, []string{"needs-e2e"}) {
		t.Fatalf("hold labels = %v", got)
	}
	if got := c.EffectiveHoldTitleMarkers(); !slices.Contains(got, "do not merge") {
		t.Fatalf("hold title markers = %v, want \"do not merge\"", got)
	}
	if len(c.EffectiveIgnoreWorkflows()) != 0 {
		t.Fatal("no workflow is ignored by default")
	}
	for name, set := range map[string][]string{"contributor_lane": DefaultContributorLaneExcludeLabels, "trusted_authors": DefaultTrustedAuthorExcludeLabels} {
		if !slices.Contains(set, "needs-e2e") {
			t.Errorf("%s default exclude labels %v lack needs-e2e", name, set)
		}
	}
}

func TestCIAwarenessYAMLAndExplicitValues(t *testing.T) {
	src := `
auto_merge:
  ci_awareness:
    enabled: false
    lookback_runs: 500
    percentile: 75
    margin_minutes: 0
    max_soak_minutes: 120
    max_advisory_hold_minutes: 45
    block_on_failed_runs: false
    ignore_workflows: [" Labeler ", "stale.yml"]
    hold_labels: []
    hold_title_markers: ["WIP"]
`
	var cfg struct {
		AutoMerge AutoMergeConfig `yaml:"auto_merge"`
	}
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatal(err)
	}
	c := cfg.AutoMerge.CIAwareness
	if c.IsEnabled() || c.BlocksOnFailedRuns() {
		t.Fatal("explicit false must turn the gate and the failed-run block off")
	}
	if c.EffectiveLookbackRuns() != 100 {
		t.Fatalf("lookback = %d, want capped at GitHub's 100", c.EffectiveLookbackRuns())
	}
	if c.EffectivePercentile() != 75 || c.EffectiveMarginMinutes() != 0 || c.EffectiveMaxSoakMinutes() != 120 {
		t.Fatalf("explicit = p%d +%dm max %dm", c.EffectivePercentile(), c.EffectiveMarginMinutes(), c.EffectiveMaxSoakMinutes())
	}
	if c.EffectiveMaxAdvisoryHoldMinutes() != 45 {
		t.Fatalf("max_advisory_hold_minutes = %d, want 45", c.EffectiveMaxAdvisoryHoldMinutes())
	}
	if got := c.EffectiveIgnoreWorkflows(); !slices.Equal(got, []string{"labeler", "stale.yml"}) {
		t.Fatalf("ignore = %v", got)
	}
	if got := c.EffectiveHoldLabels(); len(got) != 0 {
		t.Fatalf("explicit empty hold_labels = %v, want none", got)
	}
	if got := c.EffectiveHoldTitleMarkers(); !slices.Equal(got, []string{"wip"}) {
		t.Fatalf("title markers = %v", got)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("valid config refused: %v", err)
	}
}

func TestCIAwarenessValidate(t *testing.T) {
	neg := -1
	for _, tc := range []struct {
		c    CIAwarenessConfig
		want string
	}{
		{CIAwarenessConfig{LookbackRuns: -1}, "lookback_runs"},
		{CIAwarenessConfig{Percentile: 101}, "percentile"},
		{CIAwarenessConfig{Percentile: -5}, "percentile"},
		{CIAwarenessConfig{MarginMinutes: &neg}, "margin_minutes"},
		{CIAwarenessConfig{MaxSoakMinutes: -10}, "max_soak_minutes"},
		{CIAwarenessConfig{MaxAdvisoryHoldMinutes: -1}, "max_advisory_hold_minutes"},
	} {
		if err := tc.c.Validate(); err == nil || !strings.Contains(err.Error(), "auto_merge.ci_awareness."+tc.want) {
			t.Errorf("%+v: err = %v, want one naming %s", tc.c, err, tc.want)
		}
	}
}
