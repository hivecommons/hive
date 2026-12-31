package config

import (
	"testing"
	"time"
)

// The effective dashboard.stage_tracker.flow_window_m and flow_sustained_h:
// an unset or non-positive key keeps the default, and an oversized value is
// capped so the gauges never look further back than a day.

func TestStageTrackerFlowWindow(t *testing.T) {
	tests := []struct {
		name string
		cfg  *Config
		want time.Duration
	}{
		{name: "nil config keeps the default", cfg: nil, want: time.Hour},
		{name: "unset key keeps the default", cfg: &Config{}, want: time.Hour},
		{name: "non-positive key keeps the default", cfg: &Config{Dashboard: DashboardConfig{StageTracker: DashboardStageTrackerConfig{FlowWindowM: -5}}}, want: time.Hour},
		{name: "minutes are honoured", cfg: &Config{Dashboard: DashboardConfig{StageTracker: DashboardStageTrackerConfig{FlowWindowM: 30}}}, want: 30 * time.Minute},
		{name: "window is capped at 24h", cfg: &Config{Dashboard: DashboardConfig{StageTracker: DashboardStageTrackerConfig{FlowWindowM: 60 * 24 * 30}}}, want: 24 * time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.StageTrackerFlowWindow(); got != tt.want {
				t.Fatalf("StageTrackerFlowWindow() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStageTrackerFlowSustainedHours(t *testing.T) {
	tests := []struct {
		name string
		cfg  *Config
		want int
	}{
		{name: "nil config keeps the default", cfg: nil, want: 3},
		{name: "unset key keeps the default", cfg: &Config{}, want: 3},
		{name: "non-positive key keeps the default", cfg: &Config{Dashboard: DashboardConfig{StageTracker: DashboardStageTrackerConfig{FlowSustainedH: -1}}}, want: 3},
		{name: "hours are honoured", cfg: &Config{Dashboard: DashboardConfig{StageTracker: DashboardStageTrackerConfig{FlowSustainedH: 7}}}, want: 7},
		{name: "sustained is capped at 24", cfg: &Config{Dashboard: DashboardConfig{StageTracker: DashboardStageTrackerConfig{FlowSustainedH: 100}}}, want: 24},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.StageTrackerFlowSustainedHours(); got != tt.want {
				t.Fatalf("StageTrackerFlowSustainedHours() = %d, want %d", got, tt.want)
			}
		})
	}
}
