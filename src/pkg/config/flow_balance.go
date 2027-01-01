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
	// Stages says when the panel calls a stage the slowest and an item old.
	Stages FlowStagesConfig `yaml:"stages,omitempty" json:"stages,omitzero"`
	// Mode is the panel's switch beyond on and off (hivecommons/hive#28692,
	// plan step 3): "advise" (the default) or "auto", where the hive applies
	// the advice itself. Auto acts only while every watched repository runs
	// at ACMM level 5 or 6; one held lower keeps the hive on Advise.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// Bounds say what Auto may change. Nothing in them moves a value by
	// itself; they clip the advice Auto applies.
	Bounds FlowAutoBoundsConfig `yaml:"bounds,omitempty" json:"bounds,omitzero"`
}

// The panel's switch values for governor.flow_balance.mode.
const (
	FlowModeAdvise = "advise"
	FlowModeAuto   = "auto"
)

// FlowAutoLevel is the lowest ACMM level at which Auto may act: the level in
// force on every watched repository must be this or higher, because a
// repository held lower keeps its cadence changes a person's click
// (hivecommons/hive#28692: "Auto is allowed at L5 and L6 only").
const FlowAutoLevel = 5

// FlowAutoBoundsConfig is governor.flow_balance.bounds, what Auto may change
// (hivecommons/hive#28692, plan step 3). Every key is optional; 0 means the
// default. The bounds clip the advice before Auto applies it, so a step that
// would leave them is not taken.
type FlowAutoBoundsConfig struct {
	// Producers names the producers Auto may move, by agent name. Empty is
	// every movable one, the same set the advice names.
	Producers []string `yaml:"producers,omitempty" json:"producers,omitempty"`
	// CadenceMinS is the least time between turns Auto leaves in place: a
	// step that would run a producer more often than this is not taken
	// (default DefaultFlowAutoCadenceMinS, the ladder's fastest rung).
	CadenceMinS int `yaml:"cadence_min_s,omitempty" json:"cadence_min_s,omitempty"`
	// CadenceMaxS is the most time between turns Auto leaves in place
	// (default DefaultFlowAutoCadenceMaxS, the ladder's slowest rung).
	CadenceMaxS int `yaml:"cadence_max_s,omitempty" json:"cadence_max_s,omitempty"`
	// WaitAfterChangeS is how long Auto waits after a change before another
	// (default DefaultFlowAutoWaitS, the advice's own cool-down of an hour:
	// autobalance.FlowCooldown).
	WaitAfterChangeS int `yaml:"wait_after_change_s,omitempty" json:"wait_after_change_s,omitempty"`
	// Reviewers lets Auto move reviewer capacity (hivecommons/hive#28692,
	// plan step 3), its own switch and off by default: one more reviewer
	// above the reviewer autoscaler's maximum while review is the limit and
	// every reviewer the lane may run is running with changes still waiting,
	// and one of those back when none wait. It writes
	// review.reviewers.autoscale.flow_added, never the maximum the owner set,
	// and does nothing while the reviewer autoscaler is off.
	Reviewers bool `yaml:"reviewers,omitempty" json:"reviewers,omitempty"`
}

// The Auto bounds' defaults: the cadence ladder's own ends
// (pkg/autobalance's 30m to 8h) and the advice's cool-down, so Auto left
// unbounded moves exactly what the advice says, one rung at a time.
const (
	DefaultFlowAutoCadenceMinS = 30 * 60
	DefaultFlowAutoCadenceMaxS = 8 * 60 * 60
	DefaultFlowAutoWaitS       = 60 * 60
	// FlowAutoCadenceBoundS caps a hand-set cadence bound: the ladder itself
	// runs 30 minutes to 8 hours, and a bound far outside it would only
	// silence Auto where the owner meant to widen it.
	FlowAutoCadenceBoundS = 24 * 60 * 60
)

// Validate refuses an Auto bound outside what the ladder can reach, an
// upside-down cadence range, and a wait shorter than a minute or longer than
// a day. Zero means not set and is always allowed.
func (b FlowAutoBoundsConfig) Validate() error {
	check := func(name string, v, min, max int) error {
		if v != 0 && (v < min || v > max) {
			return fmt.Errorf("bounds.%s must be between %d and %d seconds, or 0 for the default", name, min, max)
		}
		return nil
	}
	if err := check("cadence_min_s", b.CadenceMinS, 60, FlowAutoCadenceBoundS); err != nil {
		return err
	}
	if err := check("cadence_max_s", b.CadenceMaxS, 60, FlowAutoCadenceBoundS); err != nil {
		return err
	}
	if err := check("wait_after_change_s", b.WaitAfterChangeS, 60, 24*60*60); err != nil {
		return err
	}
	if b.CadenceMaxS > 0 && b.CadenceMinS > 0 && b.CadenceMaxS < b.CadenceMinS {
		return fmt.Errorf("bounds.cadence_max_s must not be below bounds.cadence_min_s")
	}
	return nil
}

// sanitised drops what Validate would refuse. A hand-edited hive.yaml with a
// bad bound still loads, and that bound reads as not set.
func (b FlowAutoBoundsConfig) sanitised() FlowAutoBoundsConfig {
	ok := func(v int) int {
		if v < 60 || v > FlowAutoCadenceBoundS {
			return 0
		}
		return v
	}
	out := FlowAutoBoundsConfig{Producers: b.Producers, CadenceMinS: ok(b.CadenceMinS), CadenceMaxS: ok(b.CadenceMaxS), Reviewers: b.Reviewers}
	if b.WaitAfterChangeS >= 60 && b.WaitAfterChangeS <= 24*60*60 {
		out.WaitAfterChangeS = b.WaitAfterChangeS
	}
	if out.CadenceMaxS > 0 && out.CadenceMinS > 0 && out.CadenceMaxS < out.CadenceMinS {
		out.CadenceMaxS = 0
	}
	return out
}

// FlowAutoBounds is the bounds in force: the ones set, and the defaults for
// the rest.
func (g GovernorConfig) FlowAutoBounds() FlowAutoBoundsConfig {
	b := g.FlowBalance.Bounds.sanitised()
	if b.CadenceMinS == 0 {
		b.CadenceMinS = DefaultFlowAutoCadenceMinS
	}
	if b.CadenceMaxS == 0 {
		b.CadenceMaxS = DefaultFlowAutoCadenceMaxS
	}
	if b.WaitAfterChangeS == 0 {
		b.WaitAfterChangeS = DefaultFlowAutoWaitS
	}
	return b
}

// FlowMode is the switch as the owner set it: FlowModeAdvise (also when the
// key holds anything else) or FlowModeAuto. Off is Enabled, not this.
func (g GovernorConfig) FlowMode() string {
	if g.FlowBalance.Mode == FlowModeAuto {
		return FlowModeAuto
	}
	return FlowModeAdvise
}

// FlowStagesConfig is governor.flow_balance.stages (hivecommons/hive#28911).
// Every key is optional; 0 means the default below.
type FlowStagesConfig struct {
	// SlowMinItems is how many items a stage must hold to be called the slowest.
	SlowMinItems int `yaml:"slow_min_items,omitempty" json:"slow_min_items,omitempty"`
	// OldTimesUsual and OldMinMinutes: an item is old when it has stood at a
	// stage this many times the usual time there, and at least this long.
	OldTimesUsual int `yaml:"old_times_usual,omitempty" json:"old_times_usual,omitempty"`
	OldMinMinutes int `yaml:"old_min_minutes,omitempty" json:"old_min_minutes,omitempty"`
	// UsualMinDays is how many days of record "usual" needs.
	UsualMinDays int `yaml:"usual_min_days,omitempty" json:"usual_min_days,omitempty"`
}

// The defaults. The oldest of many is always somewhat older than the median, so
// a small factor would call every busy stage old all the time. The hour keeps
// quiet about a stage that takes two minutes.
const (
	DefaultFlowSlowMinItems  = 3
	DefaultFlowOldTimesUsual = 6
	DefaultFlowOldMinMinutes = 60
	DefaultFlowUsualMinDays  = 7
)

// FlowStages are the settings in force. A value outside 1..FlowTargetMax reads
// as not set.
func (g GovernorConfig) FlowStages() FlowStagesConfig {
	or := func(v, def int) int {
		if v < 1 || v > FlowTargetMax {
			return def
		}
		return v
	}
	c := g.FlowBalance.Stages
	return FlowStagesConfig{
		SlowMinItems: or(c.SlowMinItems, DefaultFlowSlowMinItems), OldTimesUsual: or(c.OldTimesUsual, DefaultFlowOldTimesUsual),
		OldMinMinutes: or(c.OldMinMinutes, DefaultFlowOldMinMinutes), UsualMinDays: or(c.UsualMinDays, DefaultFlowUsualMinDays),
	}
}

// FlowTargetsConfig is governor.flow_balance.targets. Every target is
// optional; 0 means the default below. The keys sit under one block so a later
// governor.flow_balance.workflows.<name>.targets can carry the same shape for
// one workflow.
type FlowTargetsConfig struct {
	// MergesPerHourMin and MergesPerHourMax are the merge rate to aim for.
	MergesPerHourMin int `yaml:"merges_per_hour_min,omitempty" json:"merges_per_hour_min,omitempty"`
	MergesPerHourMax int `yaml:"merges_per_hour_max,omitempty" json:"merges_per_hour_max,omitempty"`
	// InWorkMax is how many items may be in work, the activity monitor's
	// Moving count, before producers should run less often. Unset it follows
	// the merge target (FlowInWorkHours). It is not a limit on what is open:
	// items on hold or blocked are open on purpose, and slowing the producers
	// does nothing about them (hivecommons/hive#28906).
	InWorkMax int `yaml:"in_work_max,omitempty" json:"in_work_max,omitempty"`
	// WaitingForPersonMax is how many rows may wait for a person.
	WaitingForPersonMax int `yaml:"waiting_for_person_max,omitempty" json:"waiting_for_person_max,omitempty"`
}

// The targets of a hive that sets none, taken from what the hive that works on
// this repository sustained over two days (hivecommons/hive#28692).
const (
	DefaultFlowMergesPerHourMin    = 20
	DefaultFlowMergesPerHourMax    = 30
	DefaultFlowWaitingForPersonMax = 10
)

// FlowInWorkHours is the default in-work limit in hours of merges at the top of
// the merge target. An item in work at that rate merges within this many hours,
// so more than that in work only waits longer. At 20 to 30 merges an hour it is
// 90 items.
const FlowInWorkHours = 3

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
		{"in_work_max", t.InWorkMax}, {"waiting_for_person_max", t.WaitingForPersonMax},
	} {
		if f.v < 0 || f.v > FlowTargetMax {
			return fmt.Errorf("%s must be between 0 (the default) and %d", f.name, FlowTargetMax)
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
		InWorkMax: ok(t.InWorkMax), WaitingForPersonMax: ok(t.WaitingForPersonMax)}
	if t.MergesPerHourMax < t.MergesPerHourMin {
		t.MergesPerHourMax = 0
	}
	return t
}

// FlowTargets is the targets in force: the ones set, and the defaults for the
// rest. A default that contradicts the other end of the merge range the owner
// set gives way, and that end is then open.
func (g GovernorConfig) FlowTargets() FlowTargetsConfig {
	t := g.FlowBalance.Targets.sanitised()
	lowSet, highSet := t.MergesPerHourMin > 0, t.MergesPerHourMax > 0
	if !lowSet && (!highSet || t.MergesPerHourMax >= DefaultFlowMergesPerHourMin) {
		t.MergesPerHourMin = DefaultFlowMergesPerHourMin
	}
	if !highSet && (!lowSet || t.MergesPerHourMin <= DefaultFlowMergesPerHourMax) {
		t.MergesPerHourMax = DefaultFlowMergesPerHourMax
	}
	if t.InWorkMax == 0 {
		t.InWorkMax = min(FlowInWorkHours*max(t.MergesPerHourMin, t.MergesPerHourMax), FlowTargetMax)
	}
	if t.WaitingForPersonMax == 0 {
		t.WaitingForPersonMax = DefaultFlowWaitingForPersonMax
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
