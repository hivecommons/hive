package workflowmodel

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// This file holds the agent cadences a workflow declares
// (hivecommons/hive#28663), mirroring the governor's own mode table: per
// governor mode (surge, busy, quiet, idle), the cadence each agent runs on.
// A workflow that declares none of them keeps the hive's governor.modes
// settings, so hive-default's file and every workflow that leaves the
// section out are unchanged, and each field falls back to the hive's
// setting when a bundle leaves it out.

// Governor modes, the queue-pressure ladder the governor picks one rung of.
// A cadence declared under a mode the ladder does not have never fires, so
// compile refuses it rather than let a typo silently pause an agent.
const (
	GovernorModeSurge = "surge"
	GovernorModeBusy  = "busy"
	GovernorModeQuiet = "quiet"
	GovernorModeIdle  = "idle"
)

// GovernorModes lists the governor mode keys a cadence may be declared
// under.
var GovernorModes = []string{GovernorModeSurge, GovernorModeBusy, GovernorModeQuiet, GovernorModeIdle}

// CadenceSpec is a workflow's agent cadences. Zero on a workflow that
// declares none, so the hash of an existing model does not change.
type CadenceSpec struct {
	// Modes maps a governor mode to the cadence each agent runs on in it.
	Modes map[string]map[string]CadenceValue `json:"modes,omitempty"`
}

// CadenceValue is one declared cadence: either the string form — an
// interval ("15m"), "pause", "off" or "continuous" — or an object with
// times of day, days, a time zone or a cron expression, mirroring the
// lexical forms the governor's own cadence setting takes
// (config.Cadence).
type CadenceValue struct {
	// Interval is the string form: a Go duration ("15m"), "pause",
	// "paused", "off", "0", "on demand" or "continuous".
	Interval string   `json:"interval,omitempty"`
	Times    []string `json:"times,omitempty"`
	Days     []string `json:"days,omitempty"`
	TZ       string   `json:"tz,omitempty"`
	Cron     string   `json:"cron,omitempty"`
}

// UnmarshalJSON accepts the string form or the object form.
func (v *CadenceValue) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*v = CadenceValue{Interval: s}
		return nil
	}
	type cadenceValue CadenceValue
	var a cadenceValue
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*v = CadenceValue(a)
	return nil
}

// IsObject reports whether the value was declared in the object form (a
// bare interval, including "pause" and "continuous", was not).
func (v CadenceValue) IsObject() bool {
	return len(v.Times) > 0 || len(v.Days) > 0 || v.TZ != "" || v.Cron != ""
}

// cadenceParser matches config's: five-field cron with a minute field.
var cadenceParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// CompileCadences checks and compiles a CadenceSpec. It returns every
// problem it finds, so an editor can show them at once. The checks mirror
// config.Cadence.Validate; the governor runs that validator again on the
// resolved value, so a form accepted here but refused there falls back to
// the hive's cadence for the agent.
func CompileCadences(cs CadenceSpec) (map[string]map[string]CadenceValue, []string) {
	if len(cs.Modes) == 0 {
		return nil, nil
	}
	var errs []string
	out := make(map[string]map[string]CadenceValue, len(cs.Modes))
	for mode, agents := range cs.Modes {
		if !slices.Contains(GovernorModes, strings.ToLower(strings.TrimSpace(mode))) {
			errs = append(errs, fmt.Sprintf("spec.cadences.modes key %q is not one of %s", mode, strings.Join(GovernorModes, ", ")))
			continue
		}
		if len(agents) == 0 {
			errs = append(errs, fmt.Sprintf("spec.cadences.modes.%s declares no agent", mode))
			continue
		}
		entries := make(map[string]CadenceValue, len(agents))
		for agent, cad := range agents {
			name := strings.TrimSpace(agent)
			if name == "" {
				errs = append(errs, fmt.Sprintf("spec.cadences.modes.%s has an empty agent name", mode))
				continue
			}
			if err := validateCadenceValue(cad); err != nil {
				errs = append(errs, fmt.Sprintf("spec.cadences.modes.%s.%s: %v", mode, name, err))
				continue
			}
			entries[name] = cad
		}
		out[strings.ToLower(strings.TrimSpace(mode))] = entries
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return out, nil
}

// validateCadenceValue checks one declared cadence against the lexical
// rules the governor's own setting follows: exactly one of interval, times
// or cron; a positive duration or a pause keyword as the interval; HH:MM
// times; known days; a loadable zone; a parseable cron expression.
func validateCadenceValue(v CadenceValue) error {
	hasInterval := strings.TrimSpace(v.Interval) != ""
	hasTimes := len(v.Times) > 0
	hasCron := strings.TrimSpace(v.Cron) != ""
	modes := 0
	for _, has := range []bool{hasInterval, hasTimes, hasCron} {
		if has {
			modes++
		}
	}
	if modes > 1 {
		return fmt.Errorf("cadence must set exactly one of interval, times, or cron")
	}
	if modes == 0 {
		return fmt.Errorf("cadence object must set interval, non-empty times, or cron")
	}
	if !hasTimes && !hasCron {
		switch strings.ToLower(strings.TrimSpace(v.Interval)) {
		case "continuous":
			if v.IsObject() {
				return fmt.Errorf("cadence continuous must be the literal string %q", "continuous")
			}
			return nil
		case "pause", "paused", "off", "0", "on demand":
			return nil
		}
		d, err := time.ParseDuration(strings.TrimSpace(v.Interval))
		if err != nil || d <= 0 {
			return fmt.Errorf("interval %q is not a positive duration or a pause keyword", v.Interval)
		}
		return nil
	}
	if strings.TrimSpace(v.TZ) == "" {
		return fmt.Errorf("cadence timezone (tz) is required for times or cron")
	}
	if _, err := time.LoadLocation(strings.TrimSpace(v.TZ)); err != nil {
		return fmt.Errorf("invalid cadence timezone %q: %v", v.TZ, err)
	}
	for _, d := range v.Days {
		if _, ok := weekdays[strings.ToLower(strings.TrimSpace(d))]; !ok {
			return fmt.Errorf("day %q is not one of mon tue wed thu fri sat sun", d)
		}
	}
	if hasTimes {
		for _, tod := range v.Times {
			if _, _, err := parseHHMM(tod); err != nil {
				return err
			}
		}
		for _, spec := range cronSpecs(v) {
			if _, err := cadenceParser.Parse(spec); err != nil {
				return fmt.Errorf("invalid cadence time schedule %q: %v", spec, err)
			}
		}
		return nil
	}
	if _, err := cadenceParser.Parse(v.Cron); err != nil {
		return fmt.Errorf("invalid cadence cron %q: %v", v.Cron, err)
	}
	return nil
}

// cronSpecs builds the cron expressions a times-of-day cadence expands to,
// as config.Cadence does: "<minute> <hour> * * * <days>".
func cronSpecs(v CadenceValue) []string {
	var specs []string
	days := "MON,TUE,WED,THU,FRI,SAT,SUN"
	if len(v.Days) > 0 {
		var ds []string
		for _, d := range v.Days {
			ds = append(ds, strings.ToUpper(strings.TrimSpace(d)))
		}
		days = strings.Join(ds, ",")
	}
	for _, tod := range v.Times {
		h, m, _ := parseHHMM(tod)
		specs = append(specs, fmt.Sprintf("%d %d * * %s", m, h, days))
	}
	return specs
}

func parseHHMM(s string) (hour, minute int, err error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, 0, fmt.Errorf("time of day %q is not HH:MM", s)
	}
	return t.Hour(), t.Minute(), nil
}

// CadenceFor returns the cadence the workflow declares for agent in
// governor mode: the entry for the agent, else the entry for its base
// agent (a replica shares its base's cadence), else the same lookup in the
// idle mode — the same chain the hive's own table resolves
// (config.ResolveModeCadence). ok is false when the workflow declares no
// cadence for the agent and the hive's setting applies.
func (p *Profile) CadenceFor(modeName, agentName, baseName string) (CadenceValue, bool) {
	if p == nil || p.Cadences == nil {
		return CadenceValue{}, false
	}
	lookup := func(mode, agent string) (CadenceValue, bool) {
		agents, ok := p.Cadences[strings.ToLower(strings.TrimSpace(mode))]
		if !ok {
			return CadenceValue{}, false
		}
		v, ok := agents[agent]
		return v, ok
	}
	mode := strings.ToLower(strings.TrimSpace(modeName))
	if mode == "" {
		mode = GovernorModeIdle
	}
	if v, ok := lookup(mode, agentName); ok {
		return v, true
	}
	if baseName != "" && baseName != agentName {
		if v, ok := lookup(mode, baseName); ok {
			return v, true
		}
	}
	if mode != GovernorModeIdle {
		return lookup(GovernorModeIdle, agentName)
	}
	return CadenceValue{}, false
}
