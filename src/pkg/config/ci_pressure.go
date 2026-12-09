package config

import (
	"fmt"
	"time"
)

// CIPressureConfig is governor.ci_pressure (hivecommons/hive#22649): the CI
// pressure signal derives normal | busy | saturated from a repo's queued
// workflow runs. Under enforce, busy or worse parks the speculative CI
// producers for the cycle (#22650); observe only logs what would be parked.
type CIPressureConfig struct {
	// Mode is off | observe | enforce (default observe). off skips the probe;
	// enforce parks the speculative CI producers while the level is busy or
	// worse (see decideCIPressureDeferral).
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// QueuedBusy / QueuedSaturated are queued-run counts at which the level
	// becomes busy / saturated (defaults 5 / 20).
	QueuedBusy      int `yaml:"queued_busy,omitempty" json:"queued_busy,omitempty"`
	QueuedSaturated int `yaml:"queued_saturated,omitempty" json:"queued_saturated,omitempty"`
	// OldestQueuedBusy / OldestQueuedSaturated are oldest-queued-run ages at
	// which the level becomes busy / saturated (defaults 10m / 30m).
	OldestQueuedBusy      time.Duration `yaml:"oldest_queued_busy,omitempty" json:"oldest_queued_busy,omitempty"`
	OldestQueuedSaturated time.Duration `yaml:"oldest_queued_saturated,omitempty" json:"oldest_queued_saturated,omitempty"`
	// Scope is repo (each repo judged on its own queue, the default) or org.
	Scope string `yaml:"scope,omitempty" json:"scope,omitempty"`
}

const (
	CIPressureModeOff     = "off"
	CIPressureModeObserve = "observe"
	CIPressureModeEnforce = "enforce"
	CIPressureScopeRepo   = "repo"
	CIPressureScopeOrg    = "org"

	DefaultCIPressureQueuedBusy            = 5
	DefaultCIPressureQueuedSaturated       = 20
	DefaultCIPressureOldestQueuedBusy      = 10 * time.Minute
	DefaultCIPressureOldestQueuedSaturated = 30 * time.Minute
)

// CIPressure returns governor.ci_pressure with every unset field defaulted.
func (g GovernorConfig) CIPressure() CIPressureConfig {
	c := g.CIPressureSetting
	if c.Mode == "" {
		c.Mode = CIPressureModeObserve
	}
	if c.QueuedBusy <= 0 {
		c.QueuedBusy = DefaultCIPressureQueuedBusy
	}
	if c.QueuedSaturated <= 0 {
		c.QueuedSaturated = DefaultCIPressureQueuedSaturated
	}
	if c.OldestQueuedBusy <= 0 {
		c.OldestQueuedBusy = DefaultCIPressureOldestQueuedBusy
	}
	if c.OldestQueuedSaturated <= 0 {
		c.OldestQueuedSaturated = DefaultCIPressureOldestQueuedSaturated
	}
	if c.Scope == "" {
		c.Scope = CIPressureScopeRepo
	}
	return c
}

func validateCIPressure(c CIPressureConfig) error {
	switch c.Mode {
	case "", CIPressureModeOff, CIPressureModeObserve, CIPressureModeEnforce:
	default:
		return fmt.Errorf("governor.ci_pressure.mode must be off, observe or enforce (got %q)", c.Mode)
	}
	switch c.Scope {
	case "", CIPressureScopeRepo, CIPressureScopeOrg:
	default:
		return fmt.Errorf("governor.ci_pressure.scope must be repo or org (got %q)", c.Scope)
	}
	if c.QueuedBusy < 0 || c.QueuedSaturated < 0 || c.OldestQueuedBusy < 0 || c.OldestQueuedSaturated < 0 {
		return fmt.Errorf("governor.ci_pressure thresholds must be at least 0")
	}
	return nil
}
