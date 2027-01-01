package dashboard

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/lanehealth"
	"github.com/hivecommons/hive/pkg/rotation"
)

// Lane health and the standby failover trigger (hivecommons/hive#29294),
// widened to any unavailability and to clanker parity
// (hivecommons/hive#29386).
//
// A native agent lane whose provider guards fire — the inference budget
// latch, or the provider headroom below the autoscale floor — used to keep
// its queue while standby clankers sat idle: suppression (the governor
// pausing the lane) was the only trigger the standby machinery had, and the
// dashboard said nothing about a lane that was degraded but not paused. The
// 2026-12-31 stall on hosted-kubestellar-hive-ojv6 was exactly that shape:
// the reviewer and adjudicator hit the Anthropic monthly spend limit,
// review heads ended in review-dispatch-exhausted holds, and GLM-backed
// clankers were connected and idle the whole time.
//
// This file closes the gap in the smallest way that reuses everything: the
// pure latch lives in pkg/lanehealth, the rows below fold it into the
// status payload, and the standby dispatch path (contribute_standby_dispatch.go)
// accepts a degraded lane whose standby block opted into
// failover_on_degraded. Qualification, floors, daily caps, suspension and
// hold-gated completion are untouched — the trigger widened, not the path.
//
// #29386 widens it twice more, both times the same way — the policy, not
// the path:
//
//   - The latch also folds the agent-liveness guard: a lane whose native
//     fleet cannot take work (crashed, failed, stopped, or parked at a
//     login prompt) is degraded under lanehealth.ReasonAgentsDown, so the
//     failover fires on any limitation, not only provider throttles.
//   - A lane whose standby block opted into parity shares its queued work
//     with standby clankers while HEALTHY too: the dispatch gate accepts
//     it, auto dispatch load-balances across the combined pool (the side
//     with fewer in-flight items takes the next one), and the rows carry
//     the native/clanker split so "equally used" is observable.

// LaneHealthRow is one lane's health verdict in the status payload. It is
// server-derived like the autoscaler snapshots beside it: built in the
// status pass, never written by a client.
type LaneHealthRow struct {
	// Lane is the agent name the verdict is about.
	Lane string `json:"lane"`
	// State is lanehealth.StateHealthy or lanehealth.StateDegraded.
	State string `json:"state"`
	// Reason names the guard that latched a degraded lane (autoscale's
	// GuardProviderBudget / GuardProviderHeadroom, or lanehealth's
	// ReasonAgentsDown).
	Reason string `json:"reason,omitempty"`
	// Since is when the lane entered the state it is in.
	Since time.Time `json:"since,omitzero"`
	// Failover is true when the lane is degraded and its standby block
	// opted into failover_on_degraded: the lane's queued work is being
	// offered to standby clankers (auto dispatch additionally requires
	// auto_dispatch, exactly as a paused lane's does).
	Failover bool `json:"failover,omitempty"`
	// Parity is true when the lane's standby block is enabled and opted
	// into parity (hivecommons/hive#29386): while the lane is healthy its
	// queued work is shared with standby clankers, the side with fewer
	// in-flight items taking the next one. It composes with Failover —
	// parity covers the healthy lane, failover the degraded one.
	Parity bool `json:"parity,omitempty"`
	// NativeInFlight is how many of the lane's native agents (the lane
	// itself plus its replicas) are mid-turn right now. With
	// StandbyInFlight it is the lane's native/clanker split, the numbers
	// the parity balancer decides on and the Governor board renders.
	NativeInFlight int `json:"nativeInFlight,omitempty"`
	// StandbyInFlight is how many tasks standby contributors currently
	// hold on this lane.
	StandbyInFlight int `json:"standbyInFlight,omitempty"`
	// Detail is the one-sentence form the dashboard renders, so the board
	// says "degraded, failed over to clankers" instead of silently parking
	// items.
	Detail string `json:"detail,omitempty"`
}

// laneHealthLatch is the Server's handle on the provider lane-health latch:
// the monitor plus the mutex guarding its lazy construction, so the server
// struct carries one field instead of three (hivecommons/hive#29294).
//
// pending is the cycle the latest status build evaluated but has not yet
// published: UpdateStatusIfFresh commits it only once the build survives
// the stale-snapshot guard, so a dropped build never advances a lane's
// latch or recovery streak. pendingFor names the build it belongs to; a
// newer build replaces it, and the older build's commit is then a no-op.
type laneHealthLatch struct {
	mu         sync.Mutex
	monitor    *lanehealth.Monitor
	pending    *lanehealth.Pending
	pendingFor *StatusPayload
}

// stage records status's evaluated lane-health cycle for commit.
func (l *laneHealthLatch) stage(status *StatusPayload, p *lanehealth.Pending) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pending, l.pendingFor = p, status
}

// commit adopts status's staged cycle into the monitor, if it is still the
// one staged. Called once status is being published; a build that was
// dropped as stale never reaches it.
func (l *laneHealthLatch) commit(status *StatusPayload) {
	l.mu.Lock()
	p, m := l.pending, l.monitor
	if status == nil || l.pendingFor != status {
		p = nil
	}
	if p != nil {
		l.pending, l.pendingFor = nil, nil
	}
	l.mu.Unlock()
	m.Commit(p)
}

// laneHealthMonitor returns the server's lane-health latch, building it on
// first use so a Server assembled without one (tests, embedded hives)
// still observes lanes.
func (s *Server) laneHealthMonitor() *lanehealth.Monitor {
	s.laneHealth.mu.Lock()
	defer s.laneHealth.mu.Unlock()
	if s.laneHealth.monitor == nil {
		s.laneHealth.monitor = lanehealth.NewMonitor()
	}
	return s.laneHealth.monitor
}

// laneHealthObservations reads every configured, enabled agent lane's
// unavailability inputs: the same provider signals the autoscale controller
// reads each cycle, so a lane-health row can never disagree with an
// autoscale decision about the same cycle, plus the agent-liveness guard
// over the runtime's own per-agent snapshots (hivecommons/hive#29386). No
// I/O — the budget latch is the registered provider's in-memory state, the
// headroom is the rotation manager's last snapshot, and the agent states
// are the runtime's in-memory map.
//
// Lanes keep their config key as written (trimmed only), so the row's Lane
// looks up cfg.Agents and DispatchStandby the same way a mixed-case lane's
// paused path does. A lane whose backend maps to no usage provider reads no
// headroom at all: LowestPctRemainingFor("") means "every provider", and an
// unrelated provider below the floor must not fail a lane over whose own
// provider is unknown. The budget latch still applies to it.
func (s *Server) laneHealthObservations(now time.Time) map[string]lanehealth.Observation {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return nil
	}
	cfg := s.deps.Config
	cause, _, _, _ := InferenceBudgetExceeded()
	budgetExceeded := strings.TrimSpace(cause) != ""
	var reporter rotation.HeadroomReporter
	if !headroomReporterDisabled(s.deps.RotationMgr) {
		reporter = s.deps.RotationMgr
	} else if !headroomReporterDisabled(s.deps.HeadroomPublisher) {
		reporter = s.deps.HeadroomPublisher
	}
	var statuses map[string]*crux.Process
	if s.deps.AgentMgr != nil {
		statuses = s.deps.AgentMgr.AllStatuses()
	}
	obs := make(map[string]lanehealth.Observation)
	for lane, ac := range cfg.Agents {
		if strings.TrimSpace(lane) == "" || !ac.Enabled {
			continue
		}
		headroom := lanehealth.UnknownHeadroomPct
		if reporter != nil {
			provider := rotation.UsageProviderForBackend(ac.Backend, cfg.Governor.Rotation.Providers)
			if provider != "" {
				if pct, ok := reporter.HeadroomResponse().LowestPctRemainingFor(provider); ok {
					headroom = pct
				}
			}
		}
		obs[lane] = lanehealth.Observation{
			Now:            now,
			BudgetExceeded: budgetExceeded,
			HeadroomPct:    headroom,
			AgentsDown:     laneAgentsDown(statuses, cfg, lane),
		}
	}
	return obs
}

// laneAgentsDown is the agent-liveness guard's answer for one lane: none of
// its native agents can take work (hivecommons/hive#29386). The fleet is
// the lane itself plus every configured replica of it; an agent counts as
// runnable when the runtime reports it running or idle and not parked at a
// login prompt. Unknown is never a verdict, mirroring the AgentLiveness
// contract: a lane with no agent runtime, or whose agents the runtime does
// not know, is not down — and neither is a fleet that is entirely paused
// (the governor paused it on purpose; suppression is that state's own
// standby trigger) or still starting (a boot-staggered agent is coming, not
// gone). A fleet is down when at least one agent is known and incapable —
// stopped, failed, or needs-login — and none is runnable or starting.
func laneAgentsDown(statuses map[string]*crux.Process, cfg *config.Config, lane string) bool {
	known, runnable, starting, incapable := 0, 0, 0, 0
	for _, name := range laneFleetMembers(cfg, lane) {
		proc := statuses[name]
		if proc == nil {
			continue
		}
		known++
		switch {
		case proc.Starting:
			starting++
		case proc.NeedsLogin:
			incapable++
		case proc.State == crux.StateRunning || proc.State == crux.StateIdle:
			runnable++
		case proc.State == crux.StateStopped || proc.State == crux.StateFailed:
			incapable++
		}
	}
	return known > 0 && runnable == 0 && starting == 0 && incapable > 0
}

// laneFleetMembers lists a lane's native agent names: the lane itself plus
// every configured replica of it (agents whose ReplicaOf names the lane),
// so a lane scaled to N replicas is one fleet, not N unrelated lanes.
func laneFleetMembers(cfg *config.Config, lane string) []string {
	if cfg == nil || lane == "" {
		return nil
	}
	members := []string{lane}
	for name, ac := range cfg.Agents {
		if name != lane && ac.ReplicaOf == lane {
			members = append(members, name)
		}
	}
	return members
}

// laneNativeInFlight is the lane's native half of the parity split: how
// many of its agents (the lane itself plus its replicas) are mid-turn
// right now, the same TurnInFlight signal the board's busy flag and the
// reviewer autoscaler read. A hive with no agent runtime answers 0 — it has
// no native side, so the parity balancer hands the lane's work to standby.
func (s *Server) laneNativeInFlight(lane string) int {
	if s == nil || s.deps == nil || s.deps.Config == nil || s.deps.AgentMgr == nil {
		return 0
	}
	return laneNativeInFlightFor(s.deps.AgentMgr.AllStatuses(), s.deps.Config, lane)
}

// laneNativeInFlightFor is the pure half of laneNativeInFlight, testable
// without a runtime.
func laneNativeInFlightFor(statuses map[string]*crux.Process, cfg *config.Config, lane string) int {
	n := 0
	for _, name := range laneFleetMembers(cfg, lane) {
		if proc := statuses[name]; proc != nil && proc.TurnInFlight() {
			n++
		}
	}
	return n
}

// observeLaneHealth evaluates one status cycle's provider signals against
// the lane-health latch and returns status's rows: every configured lane's
// verdict, with the failover and parity markers where the lane's standby
// block opted in, and the native/clanker in-flight split. The cycle is
// staged, not adopted: UpdateStatusIfFresh commits it
// (laneHealthLatch.commit) only when status is published. Nil when the
// server has no config, so a hive without agents adds no rows.
func (s *Server) observeLaneHealth(status *StatusPayload, now time.Time) []LaneHealthRow {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return nil
	}
	cfg := s.deps.Config
	verdicts, pending := s.laneHealthMonitor().Evaluate(s.laneHealthObservations(now))
	s.laneHealth.stage(status, pending)
	return laneHealthRowsForConfig(verdicts, func(lane string) *config.StandbyConfig {
		return cfg.Agents[lane].Standby
	}, func(lane string) (int, int) {
		return s.laneNativeInFlight(lane), s.contributeHub.laneStandbyInFlight(lane)
	}, now)
}

// laneHealthDetail renders the row's one sentence. A degraded lane without
// the failover switch says so: "degraded, standby failover not configured"
// is the honest board state, not a silent park. A healthy parity lane says
// what parity is doing with its work, split included, so "clankers used as
// equals" is a sentence on the board rather than an assertion in a config
// file (hivecommons/hive#29386).
func laneHealthDetail(row LaneHealthRow, now time.Time) string {
	switch {
	case row.State == lanehealth.StateDegraded && row.Failover:
		return "degraded (" + row.Reason + ") since " + formatLaneHealthTime(row.Since, now) + "; its queued work is offered to standby clankers"
	case row.State == lanehealth.StateDegraded:
		return "degraded (" + row.Reason + ") since " + formatLaneHealthTime(row.Since, now) + "; standby failover is not configured for this lane"
	case row.Parity:
		return "healthy; queued work is shared with standby clankers (parity): " +
			strconv.Itoa(row.NativeInFlight) + " native / " + strconv.Itoa(row.StandbyInFlight) + " clanker in flight"
	default:
		return ""
	}
}

// formatLaneHealthTime renders a timestamp as the clock form the board's
// other rows use, falling back to the RFC3339 instant.
func formatLaneHealthTime(t, now time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	if sameDay(t, now) {
		return t.UTC().Format("15:04") + " UTC"
	}
	return t.UTC().Format(time.RFC3339)
}

// sameDay reports whether t and now fall on the same UTC calendar day.
func sameDay(t, now time.Time) bool {
	a, b := t.UTC(), now.UTC()
	return a.Year() == b.Year() && a.YearDay() == b.YearDay()
}

// standbyDispatchLanes is the lane set standby auto-dispatch considers this
// cycle: the governor-suppressed lanes (the original trigger, unchanged)
// plus the lanes the lane-health latch marked degraded whose standby block
// opted into failover_on_degraded, plus the healthy lanes whose standby
// block opted into parity (hivecommons/hive#29386) — a parity lane's queue
// is offerable exactly like a paused or degraded one's, which is what
// "clankers used as equals" means at the gate — plus the lanes whose latest
// kick was withheld or undeliverable and whose standby block opted into
// kick_failover (hivecommons/hive#29406), whose work is the kick's refs
// rather than a lane-named queue. A hive where no lane opted in gets
// exactly the suppressed list, byte for byte the previous behaviour.
func (s *Server) standbyDispatchLanes(status *StatusPayload) []string {
	if status == nil {
		return nil
	}
	lanes := make([]string, 0, len(status.Governor.SuppressedLanes)+len(status.LaneHealth))
	lanes = append(lanes, status.Governor.SuppressedLanes...)
	for _, row := range status.LaneHealth {
		if !row.Failover && !row.Parity {
			continue
		}
		seen := false
		for _, lane := range lanes {
			if strings.EqualFold(lane, row.Lane) {
				seen = true
				break
			}
		}
		if !seen {
			lanes = append(lanes, row.Lane)
		}
	}
	var kickCfg *config.Config
	if s.deps != nil {
		kickCfg = s.deps.Config
	}
	for _, lane := range kickFailoverDispatchLanes(&s.kickFailover, kickCfg, time.Now()) {
		seen := false
		for _, l := range lanes {
			if strings.EqualFold(l, lane) {
				seen = true
				break
			}
		}
		if !seen {
			lanes = append(lanes, lane)
		}
	}
	return lanes
}

// standbyLaneParityEligible reports whether the lane-health rows mark lane
// healthy with the parity marker on: the half of the standby dispatch gate
// that accepts a healthy lane where it used to accept only a paused or
// degraded one (hivecommons/hive#29386). A degraded parity lane is NOT
// parity-eligible — its route is failover_on_degraded, so the two switches
// stay orthogonal. It reads the published status under its lock, the same
// read standbyLaneCurrentlyPaused makes.
func (h *ContributeWSHub) standbyLaneParityEligible(lane string) bool {
	lane = strings.ToLower(strings.TrimSpace(lane))
	if lane == "" || h == nil || h.server == nil {
		return false
	}
	h.server.statusMu.RLock()
	defer h.server.statusMu.RUnlock()
	if h.server.status == nil {
		return false
	}
	for _, row := range h.server.status.LaneHealth {
		if strings.EqualFold(strings.TrimSpace(row.Lane), lane) {
			return row.State == lanehealth.StateHealthy && row.Parity
		}
	}
	return false
}

// laneStandbyInFlight is the lane's clanker half of the parity split: how
// many tasks standby contributors currently hold on it, read off the
// connections' current assignments the same way the preempt paths read
// them.
func (h *ContributeWSHub) laneStandbyInFlight(lane string) int {
	if h == nil {
		return 0
	}
	lane = strings.ToLower(strings.TrimSpace(lane))
	h.mu.RLock()
	defer h.mu.RUnlock()
	n := 0
	for _, c := range h.connections {
		if c == nil {
			continue
		}
		c.mu.Lock()
		task := c.currentTask
		c.mu.Unlock()
		if task != nil && strings.EqualFold(strings.TrimSpace(task.StandbyLane), lane) {
			n++
		}
	}
	return n
}

// standbyParityBalanced is the parity policy's one rule: hand the lane's
// next queued item to a standby contributor when the standby side's
// in-flight count is not above the native side's
// (hivecommons/hive#29386). Equal counts dispatch — parity means equal
// eligibility, not native-first — and a native fleet at zero in-flight
// (idle, or crashed and waiting for the latch) keeps the door open, because
// standby <= native holds at zero. The native count comes from
// laneNativeInFlight (the runtime's mid-turn signal, replicas included) and
// the standby count from laneStandbyInFlight (held donated tasks).
func (h *ContributeWSHub) standbyParityBalanced(lane string) bool {
	if h == nil || h.server == nil {
		return false
	}
	return h.laneStandbyInFlight(lane) <= h.server.laneNativeInFlight(lane)
}

// standbyLaneFailoverEligible reports whether the lane-health latch marks
// lane degraded with the failover marker on: the half of the standby
// dispatch gate that accepts a degraded lane where it used to accept only
// a governor-paused one. It reads the published status under its lock, the
// same read standbyLaneCurrentlyPaused makes.
func (h *ContributeWSHub) standbyLaneFailoverEligible(lane string) bool {
	lane = strings.ToLower(strings.TrimSpace(lane))
	if lane == "" || h == nil || h.server == nil {
		return false
	}
	h.server.statusMu.RLock()
	defer h.server.statusMu.RUnlock()
	if h.server.status == nil {
		return false
	}
	for _, row := range h.server.status.LaneHealth {
		if strings.EqualFold(strings.TrimSpace(row.Lane), lane) {
			return row.State == lanehealth.StateDegraded && row.Failover
		}
	}
	return false
}

// laneHealthRowsForConfig is the pure half of observeLaneHealth: verdicts
// plus config folded into rows without touching the server. It exists so
// the row shaping (the failover and parity markers, the in-flight split,
// the detail sentence) is testable without a monitor or a status build. A
// nil standbyFor means no lane has a standby block; a nil inFlight means
// both counts read zero.
func laneHealthRowsForConfig(verdicts []lanehealth.Status, standbyFor func(lane string) *config.StandbyConfig, inFlight func(lane string) (int, int), now time.Time) []LaneHealthRow {
	rows := make([]LaneHealthRow, 0, len(verdicts))
	for _, v := range verdicts {
		row := LaneHealthRow{Lane: v.Lane, State: v.State, Reason: v.Reason, Since: v.Since}
		degraded := v.State == lanehealth.StateDegraded
		var standby *config.StandbyConfig
		if standbyFor != nil {
			standby = standbyFor(v.Lane)
		}
		enabled := standby != nil && standby.IsStandbyEnabled()
		row.Failover = degraded && enabled && standby.StandbyFailoverOnDegraded()
		// The parity marker is the healthy lane's route, exactly as the
		// failover marker is the degraded lane's: each names the switch
		// that covers the state the lane is in, so a degraded parity lane
		// without failover_on_degraded keeps the honest not-configured
		// sentence instead of a marker its state cannot use.
		row.Parity = !degraded && enabled && standby.StandbyParity()
		if inFlight != nil {
			row.NativeInFlight, row.StandbyInFlight = inFlight(v.Lane)
		}
		row.Detail = laneHealthDetail(row, now)
		rows = append(rows, row)
	}
	return rows
}
