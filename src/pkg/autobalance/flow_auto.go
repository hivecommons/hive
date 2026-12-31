package autobalance

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Auto, the Flow panel's third switch position
// (hivecommons/hive#28692, plan step 3). The rules that pick what to change
// stay AdviseFlow's, pure and unchanged; what lives here is what Auto adds on
// top: a cool-down the owner can lengthen or shorten within bounds, and the
// clipping of a plan to the bounds before Auto applies it. Applying itself is
// the dashboard's (pkg/dashboard/flow_auto.go), never this package's.

// FlowReadings.Cooldown, in force.
func (r FlowReadings) cooldown() time.Duration {
	if r.Cooldown > 0 {
		return r.Cooldown
	}
	return FlowCooldown
}

// FlowAutoBounds is what Auto may change, in the shape the rules read: the
// producers it may move (empty is every one the advice names) and the least
// and most time between turns it leaves in place. The wait after a change
// rules through FlowReadings.Cooldown, like every holder. The name is plural
// like the config pair it reads (config.FlowAutoBoundsConfig), as
// FlowTargets pairs with FlowTargetsConfig.
type FlowAutoBounds struct {
	Producers map[string]bool
	Min, Max  time.Duration
}

// BoundFlowChanges clips a plan to Auto's bounds: a change to a producer the
// owner left out is dropped, and so is one whose new cadence would run
// outside the range set. What survives is what Auto applies; with no bounds
// set (Min and Max 0) every change survives, so Auto left unbounded moves
// exactly what the advice says.
func BoundFlowChanges(changes []Change, b FlowAutoBounds) []Change {
	var out []Change
	for _, c := range changes {
		if len(b.Producers) > 0 && !b.Producers[c.Agent] {
			continue
		}
		if b.Min > 0 || b.Max > 0 {
			every, ok := flowEvery(c.To)
			if !ok || (b.Min > 0 && every < b.Min) || (b.Max > 0 && every > b.Max) {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

// flowEvery reads a cadence the ladder writes ("30m", "4h") as the time
// between turns. ok is false for a value not of that shape.
func flowEvery(cadence string) (time.Duration, bool) {
	s := strings.TrimSpace(cadence)
	if len(s) < 2 {
		return 0, false
	}
	unit, rest := s[len(s)-1], s[:len(s)-1]
	n, err := strconv.Atoi(rest)
	if err != nil || n <= 0 {
		return 0, false
	}
	switch unit {
	case 'm':
		return time.Duration(n) * time.Minute, true
	case 'h':
		return time.Duration(n) * time.Hour, true
	}
	return 0, false
}

// flowWaitWords names a cool-down for the hold sentence's "in the last …":
// "hour" for the default, "2 hours" or "90 minutes" for one the owner set.
// A fraction of a minute rounds up, so the words never name less wait than
// the bounds set.
func flowWaitWords(d time.Duration) string {
	if d%time.Hour == 0 {
		switch n := int(d / time.Hour); n {
		case 1:
			return "hour"
		default:
			return fmt.Sprintf("%d hours", n)
		}
	}
	n := int((d + time.Minute - 1) / time.Minute)
	if n == 1 {
		return "minute"
	}
	return fmt.Sprintf("%d minutes", n)
}
