// Package lanehealth latches a native agent lane's health so the hive can
// route around a degraded lane instead of parking its work
// (hivecommons/hive#29294), and fires on ANY unavailability, not only
// provider throttles (hivecommons/hive#29386).
//
// Today the signals a lane's guards read — the inference budget latch, the
// per-provider headroom floor, and the agent runtime's own liveness state —
// are surfaced (the usage gauge, the review queue's throttled_intervals, an
// autoscale decision's blocked reason, the crashed-agent dots) but nothing
// ACTS on them at the lane level: a reviewer lane whose provider hit its
// monthly spend limit, and a reviewer lane whose agents all crashed, both
// keep their queues while standby clankers sit idle, and the dashboard says
// nothing. This package is the missing half: a small, pure state machine
// that folds one observation per status cycle into a per-lane verdict, with
// hysteresis in both directions so a one-cycle blip neither fails work over
// nor claims recovery.
//
// Like pkg/standby it is deliberately pure — no I/O, no ambient clock, no
// hub or config types: every timestamp comes from Observation.Now. The dashboard reads the signals, calls in, and
// renders the answer; what lives here is the latch, so "when is a lane
// degraded?" has exactly one answer and that answer is a table test.
package lanehealth

import (
	"sort"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// Lane states on the wire. A lane with no row has never been observed.
const (
	// StateHealthy is a lane whose provider guards are not firing.
	StateHealthy = "healthy"
	// StateDegraded is a lane the monitor latched: an unavailability guard
	// — a provider guard, or the agent-liveness guard — fired for
	// LatchCycles consecutive observations.
	StateDegraded = "degraded"
)

// Reasons a lane is degraded. The provider reasons name the autoscale guard
// that fired, so a lane-health row never disagrees with the autoscaler's own
// vocabulary; the agent reason names the lanehealth-level liveness guard.
const (
	// ReasonProviderBudget is the inference budget latch
	// (autoscale.GuardProviderBudget): the provider is refusing on a money
	// limit.
	ReasonProviderBudget = autoscale.GuardProviderBudget
	// ReasonProviderHeadroom is the per-provider headroom floor
	// (autoscale.GuardProviderHeadroom): the lowest remaining quota of the
	// provider the lane's backends spend fell below
	// autoscale.MinProviderHeadroomPct.
	ReasonProviderHeadroom = autoscale.GuardProviderHeadroom
	// ReasonAgentsDown is the agent-liveness guard
	// (hivecommons/hive#29386): none of the lane's native agents can take
	// work — crashed, failed to start, stopped, or parked at a login prompt
	// — so the lane cannot run its own queue no matter how healthy its
	// provider is. It is a lanehealth reason, not an autoscale guard,
	// because the autoscaler scales reviewer pods, not agent liveness.
	ReasonAgentsDown = "agents-down"
)

const (
	// LatchCycles is how many consecutive degraded observations it takes to
	// latch a lane degraded. One cycle is a blip — a probe timeout, a status
	// build that raced a reset — and failing a lane's work over on it would
	// hand clankers work the lane was still able to run. Two consecutive
	// cycles is the shortest run that is not a blip.
	LatchCycles = 2
	// RecoverCycles is how many consecutive healthy observations it takes to
	// un-latch a degraded lane. It matches LatchCycles so recovery is no
	// easier to claim than degradation; anything shorter would flap a lane
	// whose quota sits exactly on the floor.
	RecoverCycles = 2
	// UnknownHeadroomPct is the sentinel for "no provider headroom
	// reading", the same convention the autoscale controller uses: negative
	// never fires the floor, because a missing probe must not stop a lane.
	UnknownHeadroomPct = -1.0
)

// Observation is one lane's unavailability inputs for one status cycle.
// The provider fields mirror what the autoscale controller's ProviderGuard
// reads, so a lane-health row and an autoscale decision can never disagree
// about the same cycle; AgentsDown mirrors the agent runtime's liveness
// state the same way.
type Observation struct {
	Now time.Time
	// BudgetExceeded is the inference budget latch
	// (dashboard.InferenceBudgetExceeded): true while the provider is
	// refusing on a money limit.
	BudgetExceeded bool
	// HeadroomPct is the lowest remaining quota of the provider the lane's
	// backends spend; UnknownHeadroomPct when no provider has a reading,
	// which never degrades the lane.
	HeadroomPct float64
	// AgentsDown is the agent-liveness guard's answer for the lane: none of
	// its native agents can take work (crashed, failed, stopped, or parked
	// at a login prompt). The caller derives it from the agent runtime's own
	// snapshots; false whenever liveness is unknown (no agent runtime, agent
	// not defined), because unknown is not a verdict and must not fail a
	// lane over (#29386).
	AgentsDown bool
}

// Degraded reports whether the provider guard fires for these inputs, and
// under which reason. It delegates to autoscale.ProviderGuard rather than
// restating it, so a lane-health verdict and an autoscale decision share one
// predicate and cannot drift apart.
func Degraded(budgetExceeded bool, headroomPct float64) (bool, string) {
	reason := autoscale.ProviderGuard(budgetExceeded, headroomPct)
	return reason != "", reason
}

// Unavailable reports whether ANY unavailability guard fires for one
// observation — the provider guards Degraded reads, plus the agent-liveness
// guard — and under which reason (hivecommons/hive#29386). The provider
// guards are consulted first, so a lane that is both spent-limited and
// agent-down names the provider reason: it is the one the operator can act
// on from the provider's console. This is the predicate the latch folds;
// Degraded stays the provider-only half so the autoscaler's vocabulary and
// the lane-health rows keep sharing it.
func Unavailable(o Observation) (bool, string) {
	if degraded, reason := Degraded(o.BudgetExceeded, o.HeadroomPct); degraded {
		return true, reason
	}
	if o.AgentsDown {
		return true, ReasonAgentsDown
	}
	return false, ""
}

// Status is one lane's verdict, the durable half of what the status payload
// exposes. The failover decision is the caller's: it needs the config, and
// this package must not.
type Status struct {
	// Lane is the agent name the observation was keyed on.
	Lane string `json:"lane"`
	// State is StateHealthy or StateDegraded.
	State string `json:"state"`
	// Reason names the guard that latched a degraded lane; empty while
	// healthy and until the latch fires.
	Reason string `json:"reason,omitempty"`
	// Since is when the lane entered the state it is in; zero (and omitted)
	// when the observation that set it carried no time.
	Since time.Time `json:"since,omitzero"`
}

// laneState is the monitor's private per-lane bookkeeping.
type laneState struct {
	status Status
	// degradedStreak counts consecutive cycles the guard fired;
	// healthyStreak counts consecutive cycles it did not. Only one is
	// non-zero at a time.
	degradedStreak int
	healthyStreak  int
}

// Monitor folds one observation set per status cycle into per-lane
// verdicts. Safe for concurrent use: the status build and the serve paths
// can overlap on a busy hive.
type Monitor struct {
	mu    sync.Mutex
	lanes map[string]laneState
	// gen counts committed cycles, so Commit can refuse a Pending folded
	// from a state that has since moved on.
	gen uint64
}

// NewMonitor returns an empty monitor.
func NewMonitor() *Monitor {
	return &Monitor{lanes: map[string]laneState{}}
}

// Observe folds one cycle's observations and returns the current verdict
// for every lane in obs, sorted by lane name. Lanes absent from obs are
// forgotten: a lane removed from the config must not keep a degraded row
// alive in the status payload. A nil or empty map clears everything, the
// same way. It is Evaluate followed at once by Commit.
func (m *Monitor) Observe(obs map[string]Observation) []Status {
	out, p := m.Evaluate(obs)
	m.Commit(p)
	return out
}

// Pending is a folded cycle that Evaluate computed but the monitor has not
// adopted yet. A caller whose cycle may still be thrown away (a status build
// dropped as stale) commits it only once the cycle counts, so a discarded
// build never advances a lane's latch or recovery streak.
type Pending struct {
	gen   uint64
	lanes map[string]laneState
}

// Evaluate folds one cycle's observations against the monitor's current
// state without changing it: the verdicts are what Observe would return,
// and the Pending is what Commit adopts.
func (m *Monitor) Evaluate(obs map[string]Observation) ([]Status, *Pending) {
	if m == nil {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p := &Pending{gen: m.gen, lanes: make(map[string]laneState, len(obs))}
	out := make([]Status, 0, len(obs))
	for lane, o := range obs {
		st, ok := m.lanes[lane]
		if !ok {
			st = laneState{status: Status{Lane: lane, State: StateHealthy, Since: o.Now}}
		}
		st = fold(lane, st, o)
		p.lanes[lane] = st
		out = append(out, st.status)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Lane < out[j].Lane })
	return out, p
}

// Commit adopts a Pending from Evaluate as the monitor's state. A Pending
// evaluated before another cycle was committed is ignored: it folded an
// older state, and adopting it would undo the newer cycle. Nil is a no-op.
func (m *Monitor) Commit(p *Pending) {
	if m == nil || p == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.gen != m.gen {
		return
	}
	m.lanes = p.lanes
	m.gen++
}

// fold is one lane's transition for one observation.
func fold(lane string, st laneState, o Observation) laneState {
	now := o.Now
	degraded, reason := Unavailable(o)
	switch {
	case degraded && st.status.State == StateDegraded:
		// Already latched and still firing: the streak matters only for the
		// latch itself, so it is reset rather than grown.
		st.degradedStreak, st.healthyStreak = 0, 0
		st.status.Reason = reason
	case degraded:
		st.degradedStreak++
		st.healthyStreak = 0
		if st.degradedStreak >= LatchCycles {
			st.status = Status{Lane: lane, State: StateDegraded, Reason: reason, Since: now}
		}
	case st.status.State == StateDegraded:
		st.healthyStreak++
		st.degradedStreak = 0
		if st.healthyStreak >= RecoverCycles {
			st.status = Status{Lane: lane, State: StateHealthy, Since: now}
		}
	default:
		st.degradedStreak, st.healthyStreak = 0, 0
	}
	return st
}
