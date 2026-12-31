package config

import "time"

const (
	defaultStageTrackerFlowWindow    = time.Hour
	maxStageTrackerFlowWindow        = 24 * time.Hour
	defaultStageTrackerFlowSustained = 3
	maxStageTrackerFlowSustained     = 24
	// The Flow card's slow-step and old-item rules (hivecommons/hive#28911).
	defaultFlowSlowMinItems = 3
	defaultFlowOldFactor    = 6
	minFlowOldFactor        = 2
	defaultFlowOldMinM      = 60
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

// StageTrackerFlowSlowMinItems is the effective
// dashboard.stage_tracker.flow_slow_min_items: how many items a stage must
// hold before it can be the Flow card's slow one (hivecommons/hive#28911).
func (c *Config) StageTrackerFlowSlowMinItems() int {
	if c == nil || c.Dashboard.StageTracker.FlowSlowMinItems <= 0 {
		return defaultFlowSlowMinItems
	}
	return c.Dashboard.StageTracker.FlowSlowMinItems
}

// StageTrackerFlowOldFactor is the effective
// dashboard.stage_tracker.flow_old_factor: how many times the usual time an
// item must have stood in a stage before it is an old one.
func (c *Config) StageTrackerFlowOldFactor() int {
	if c == nil || c.Dashboard.StageTracker.FlowOldFactor < minFlowOldFactor {
		return defaultFlowOldFactor
	}
	return c.Dashboard.StageTracker.FlowOldFactor
}

// StageTrackerFlowOldMin is the effective dashboard.stage_tracker.flow_old_min_m:
// the least time over the usual before an item is an old one.
func (c *Config) StageTrackerFlowOldMin() time.Duration {
	if c == nil || c.Dashboard.StageTracker.FlowOldMinM <= 0 {
		return defaultFlowOldMinM * time.Minute
	}
	return time.Duration(c.Dashboard.StageTracker.FlowOldMinM) * time.Minute
}
