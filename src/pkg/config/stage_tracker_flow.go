package config

import "time"

const (
	defaultStageTrackerFlowWindow    = time.Hour
	maxStageTrackerFlowWindow        = 24 * time.Hour
	defaultStageTrackerFlowSustained = 3
	maxStageTrackerFlowSustained     = 24
)

// StageTrackerFlowWindow is the effective dashboard.stage_tracker.flow_window_m:
// how far back the Produced and Merged gauges count.
func (c *Config) StageTrackerFlowWindow() time.Duration {
	if c == nil || c.Dashboard.StageTracker.FlowWindowM <= 0 {
		return defaultStageTrackerFlowWindow
	}
	return min(time.Duration(c.Dashboard.StageTracker.FlowWindowM)*time.Minute, maxStageTrackerFlowWindow)
}

// StageTrackerFlowSustainedHours is the effective
// dashboard.stage_tracker.flow_sustained_h.
func (c *Config) StageTrackerFlowSustainedHours() int {
	if c == nil || c.Dashboard.StageTracker.FlowSustainedH <= 0 {
		return defaultStageTrackerFlowSustained
	}
	return min(c.Dashboard.StageTracker.FlowSustainedH, maxStageTrackerFlowSustained)
}
