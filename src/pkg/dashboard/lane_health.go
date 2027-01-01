package dashboard

import (
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/lanehealth"
	"github.com/hivecommons/hive/pkg/rotation"
)

// Lane health and the standby failover trigger (hivecommons/hive#29294).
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

// LaneHealthRow is one lane's health verdict in the status payload. It is
// server-derived like the autoscaler snapshots beside it: built in the
// status pass, never written by a client.
type LaneHealthRow struct {
	// Lane is the agent name the verdict is about.
	Lane string `json:"lane"`
	// State is lanehealth.StateHealthy or lanehealth.StateDegraded.
	State string `json:"state"`
	// Reason names the provider guard that latched a degraded lane
	// (autoscale's GuardProviderBudget / GuardProviderHeadroom).
	Reason string `json:"reason,omitempty"`
	// Since is when the lane entered the state it is in.
	Since time.Time `json:"since,omitzero"`
	// Failover is true when the lane is degraded and its standby block
	// opted into failover_on_degraded: the lane's queued work is being
	// offered to standby clankers (auto dispatch additionally requires
	// auto_dispatch, exactly as a paused lane's does).
	Failover bool `json:"failover,omitempty"`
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
// provider-guard inputs: the same two signals the autoscale controller
// reads each cycle, so a lane-health row can never disagree with an
// autoscale decision about the same cycle. No I/O — the budget latch is
// the registered provider's in-memory state and the headroom is the
// rotation manager's last snapshot.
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
		}
	}
	return obs
}

// observeLaneHealth evaluates one status cycle's provider signals against
// the lane-health latch and returns status's rows: every configured lane's
// verdict, with the failover marker where the lane's standby block opted
// in. The cycle is staged, not adopted: UpdateStatusIfFresh commits it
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
	}, now)
}

// laneHealthDetail renders the row's one sentence. A degraded lane without
// the failover switch says so: "degraded, standby failover not configured"
// is the honest board state, not a silent park.
func laneHealthDetail(row LaneHealthRow, now time.Time) string {
	switch {
	case row.State != lanehealth.StateDegraded:
		return ""
	case row.Failover:
		return "degraded (" + row.Reason + ") since " + formatLaneHealthTime(row.Since, now) + "; its queued work is offered to standby clankers"
	default:
		return "degraded (" + row.Reason + ") since " + formatLaneHealthTime(row.Since, now) + "; standby failover is not configured for this lane"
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
// opted into failover_on_degraded. A hive where no lane opted in gets
// exactly the suppressed list, byte for byte the previous behaviour.
func (s *Server) standbyDispatchLanes(status *StatusPayload) []string {
	if status == nil {
		return nil
	}
	lanes := make([]string, 0, len(status.Governor.SuppressedLanes)+len(status.LaneHealth))
	lanes = append(lanes, status.Governor.SuppressedLanes...)
	for _, row := range status.LaneHealth {
		if !row.Failover {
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
	return lanes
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
// the row shaping (the failover marker, the detail sentence) is testable
// without a monitor or a status build. A nil standbyFor means no lane has
// a standby block.
func laneHealthRowsForConfig(verdicts []lanehealth.Status, standbyFor func(lane string) *config.StandbyConfig, now time.Time) []LaneHealthRow {
	rows := make([]LaneHealthRow, 0, len(verdicts))
	for _, v := range verdicts {
		row := LaneHealthRow{Lane: v.Lane, State: v.State, Reason: v.Reason, Since: v.Since}
		degraded := v.State == lanehealth.StateDegraded
		var standby *config.StandbyConfig
		if standbyFor != nil {
			standby = standbyFor(v.Lane)
		}
		row.Failover = degraded && standby != nil && standby.IsStandbyEnabled() && standby.StandbyFailoverOnDegraded()
		row.Detail = laneHealthDetail(row, now)
		rows = append(rows, row)
	}
	return rows
}
