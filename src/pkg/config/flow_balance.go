package config

import (
	"fmt"
	"time"
)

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
	// Targets are what the Flow panel measures against. With any of them set
	// the panel gives the advice and the depth rules above stay silent, so
	// there is one adviser. See pkg/autobalance/flow.go.
	Targets FlowTargetsConfig `yaml:"targets,omitempty" json:"targets,omitzero"`
	// AverageSince is where the panel's average merge rate starts counting.
	// nil means the last FlowAverageDefaultWindow.
	AverageSince *time.Time `yaml:"average_since,omitempty" json:"average_since,omitempty"`
}

// FlowTargetsConfig is governor.flow_balance.targets. Every target is
// optional; 0 means not set. The keys sit under one block so a later
// governor.flow_balance.workflows.<name>.targets can carry the same shape for
// one workflow.
type FlowTargetsConfig struct {
	// MergesPerHourMin and MergesPerHourMax are the merge rate to aim for.
	MergesPerHourMin int `yaml:"merges_per_hour_min,omitempty" json:"merges_per_hour_min,omitempty"`
	MergesPerHourMax int `yaml:"merges_per_hour_max,omitempty" json:"merges_per_hour_max,omitempty"`
	// OpenItemsMax is how many issues and pull requests may be open before
	// producers should run less often. Unset, and with another target set, it
	// is the governor's own surge threshold.
	OpenItemsMax int `yaml:"open_items_max,omitempty" json:"open_items_max,omitempty"`
	// WaitingForPersonMax is how many rows may wait for a person.
	WaitingForPersonMax int `yaml:"waiting_for_person_max,omitempty" json:"waiting_for_person_max,omitempty"`
}

const (
	// FlowTargetMax bounds every flow target, so a slip of the keyboard is
	// refused rather than stored.
	FlowTargetMax = 10000
	// FlowAverageDefaultWindow is what the average covers with no start set.
	FlowAverageDefaultWindow = 24 * time.Hour
	// FlowAverageMaxAge is how old a chosen start may be: the merged ledger
	// keeps no more.
	FlowAverageMaxAge = 90 * 24 * time.Hour
)

// Any reports whether at least one target is set.
func (t FlowTargetsConfig) Any() bool { return t.sanitised() != FlowTargetsConfig{} }

// Validate refuses a target outside 0..FlowTargetMax and an upside-down range.
func (t FlowTargetsConfig) Validate() error {
	for _, f := range []struct {
		name string
		v    int
	}{
		{"merges_per_hour_min", t.MergesPerHourMin}, {"merges_per_hour_max", t.MergesPerHourMax},
		{"open_items_max", t.OpenItemsMax}, {"waiting_for_person_max", t.WaitingForPersonMax},
	} {
		if f.v < 0 || f.v > FlowTargetMax {
			return fmt.Errorf("%s must be between 0 (not set) and %d", f.name, FlowTargetMax)
		}
	}
	if t.MergesPerHourMax > 0 && t.MergesPerHourMax < t.MergesPerHourMin {
		return fmt.Errorf("merges_per_hour_max must not be below merges_per_hour_min")
	}
	return nil
}

// sanitised drops what Validate would refuse. A hand-edited hive.yaml with a
// bad target still loads, and that target reads as not set.
func (t FlowTargetsConfig) sanitised() FlowTargetsConfig {
	ok := func(v int) int {
		if v < 0 || v > FlowTargetMax {
			return 0
		}
		return v
	}
	t = FlowTargetsConfig{MergesPerHourMin: ok(t.MergesPerHourMin), MergesPerHourMax: ok(t.MergesPerHourMax),
		OpenItemsMax: ok(t.OpenItemsMax), WaitingForPersonMax: ok(t.WaitingForPersonMax)}
	if t.MergesPerHourMax < t.MergesPerHourMin {
		t.MergesPerHourMax = 0
	}
	return t
}

// FlowTargets is the targets in force. surge, the governor's effective surge
// threshold, stands in for an open-items target that is not set while another
// one is.
func (g GovernorConfig) FlowTargets(surge int) FlowTargetsConfig {
	t := g.FlowBalance.Targets.sanitised()
	if t.Any() && t.OpenItemsMax == 0 {
		t.OpenItemsMax = surge
	}
	return t
}

// FlowAverageStart is where the average merge rate starts at now: the chosen
// start when it is in the past and still covered, else the default window.
func (g GovernorConfig) FlowAverageStart(now time.Time) time.Time {
	if at := g.FlowBalance.AverageSince; at != nil && at.Before(now) && now.Sub(*at) <= FlowAverageMaxAge {
		return *at
	}
	return now.Add(-FlowAverageDefaultWindow)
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
