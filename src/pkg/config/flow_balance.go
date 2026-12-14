package config

import "time"

// FlowBalanceConfig is governor.flow_balance, the deterministic auto-balancer
// (hivecommons/hive#22459). It suggests cadence changes between governor
// modes so producer, resolver and checker agent classes act at rates the
// operator can absorb. It never applies anything by itself: the dashboard
// surfaces at most one suggestion per Interval, and a person clicks Apply.
type FlowBalanceConfig struct {
	// Enabled turns the balancer off (nil means on).
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// IntervalS is the minimum spacing between suggestions in seconds
	// (default DefaultFlowBalanceIntervalS = 4h).
	IntervalS int `yaml:"interval_s,omitempty" json:"interval_s,omitempty"`
}

// DefaultFlowBalanceIntervalS is one suggestion every four hours at most.
const DefaultFlowBalanceIntervalS = int(4 * time.Hour / time.Second)

// FlowBalanceEnabled reports whether the balancer runs (default on).
func (g GovernorConfig) FlowBalanceEnabled() bool {
	return g.FlowBalance.Enabled == nil || *g.FlowBalance.Enabled
}

// FlowBalanceInterval is the effective suggestion spacing.
func (g GovernorConfig) FlowBalanceInterval() time.Duration {
	if g.FlowBalance.IntervalS > 0 {
		return time.Duration(g.FlowBalance.IntervalS) * time.Second
	}
	return time.Duration(DefaultFlowBalanceIntervalS) * time.Second
}
