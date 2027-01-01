package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/lanehealth"
	"github.com/hivecommons/hive/pkg/rotation"
)

// Lane health and the standby failover trigger (hivecommons/hive#29294).
//
// The pure latch is table-tested in pkg/lanehealth; what these tests pin is
// the wiring: the rows the status payload carries, the lane set standby
// auto-dispatch considers, and the dispatch gate accepting a degraded lane
// only when its standby block opted in.

// laneHealthFailoverConfig is the standby auto-dispatch config with the
// failover switch set per failover: the quality lane, one approved
// contributor, a T2 mapping so the relay qualifies.
func laneHealthFailoverConfig(failover bool) *config.Config {
	cfg := standbyAutoDispatchConfig(true, "T2", 1)
	quality := cfg.Agents["quality"]
	// The builder skips the config defaults pass, so Enabled is not
	// defaulted on: lane health observes configured, enabled lanes.
	quality.Enabled = true
	quality.Standby.FailoverOnDegraded = failover
	cfg.Agents["quality"] = quality
	return cfg
}

// laneHealthStatus is a published status whose quality lane is degraded:
// with failover on, standbyDispatchLanes must consider it; with the switch
// off it must not. SuppressedLanes is empty — degradation, not a governor
// pause, is the trigger under test.
func laneHealthStatus(failover bool) *StatusPayload {
	st := standbyAutoStatus(1, false)
	st.Governor.SuppressedLanes = nil
	st.LaneHealth = []LaneHealthRow{{
		Lane:     "quality",
		State:    lanehealth.StateDegraded,
		Reason:   lanehealth.ReasonProviderBudget,
		Since:    time.Now().UTC(),
		Failover: failover,
	}}
	return st
}

// seedLaneHealthStatus publishes st on the harness server so the dispatch
// gate's status read (standbyLaneFailoverEligible) sees it.
func seedLaneHealthStatus(s *Server, st *StatusPayload) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.status = st
}

func TestStandbyDispatchLanesSuppressedOnlyWithoutFailover(t *testing.T) {
	// No lane opted in: the lane set is exactly the suppressed list, the
	// pre-#29294 behaviour, byte for byte. A degraded row without the
	// failover marker must not widen it.
	st := laneHealthStatus(false)
	st.Governor.SuppressedLanes = []string{"quality"}
	got := (&Server{}).standbyDispatchLanes(st)
	if len(got) != 1 || got[0] != "quality" {
		t.Fatalf("standbyDispatchLanes = %v, want the suppressed list only", got)
	}
	// A nil status answers nil.
	if lanes := (&Server{}).standbyDispatchLanes(nil); lanes != nil {
		t.Fatalf("standbyDispatchLanes(nil) = %v, want nil", lanes)
	}
}

func TestStandbyDispatchLanesAddDegradedFailoverLanes(t *testing.T) {
	st := laneHealthStatus(true)
	st.Governor.SuppressedLanes = []string{"quality"} // duplicated on purpose
	st.LaneHealth = append(st.LaneHealth,
		LaneHealthRow{Lane: "reviewer", State: lanehealth.StateDegraded, Reason: lanehealth.ReasonProviderHeadroom, Failover: true},
		LaneHealthRow{Lane: "scanner", State: lanehealth.StateHealthy},
		LaneHealthRow{Lane: "fixer", State: lanehealth.StateDegraded, Reason: lanehealth.ReasonProviderBudget, Failover: false},
	)
	got := (&Server{}).standbyDispatchLanes(st)
	want := []string{"quality", "reviewer"}
	if len(got) != len(want) {
		t.Fatalf("standbyDispatchLanes = %v, want %v", got, want)
	}
	for i, lane := range want {
		if got[i] != lane {
			t.Fatalf("standbyDispatchLanes[%d] = %s, want %s", i, got[i], lane)
		}
	}
}

func TestLaneHealthRowsForConfig(t *testing.T) {
	degradedAt := time.Date(2026, 12, 31, 22, 2, 0, 0, time.UTC)
	now := degradedAt.Add(10 * time.Minute)
	verdicts := []lanehealth.Status{
		{Lane: "reviewer", State: lanehealth.StateDegraded, Reason: lanehealth.ReasonProviderBudget, Since: degradedAt},
		{Lane: "scanner", State: lanehealth.StateDegraded, Reason: lanehealth.ReasonProviderHeadroom, Since: degradedAt},
		{Lane: "fixer", State: lanehealth.StateDegraded, Reason: lanehealth.ReasonProviderBudget, Since: degradedAt},
		{Lane: "architect", State: lanehealth.StateHealthy, Since: degradedAt},
	}
	standby := map[string]*config.StandbyConfig{
		// reviewer: opted in — the failover marker.
		"reviewer": {Enabled: true, FailoverOnDegraded: true},
		// scanner: switch on but standby disabled — no failover.
		"scanner": {FailoverOnDegraded: true},
		// fixer: standby on, switch off — no failover.
		"fixer": {Enabled: true},
	}
	rows := laneHealthRowsForConfig(verdicts, func(lane string) *config.StandbyConfig {
		return standby[lane]
	}, now)
	if len(rows) != len(verdicts) {
		t.Fatalf("rows = %d, want %d", len(rows), len(verdicts))
	}
	byLane := map[string]LaneHealthRow{}
	for _, r := range rows {
		byLane[r.Lane] = r
	}
	if r := byLane["reviewer"]; !r.Failover {
		t.Fatalf("reviewer failover = false, want true (opted in)")
	} else if !strings.Contains(r.Detail, "offered to standby clankers") {
		t.Fatalf("reviewer detail = %q, want the failover sentence", r.Detail)
	}
	for _, lane := range []string{"scanner", "fixer"} {
		if r := byLane[lane]; r.Failover {
			t.Fatalf("%s failover = true, want false (standby disabled / switch off)", lane)
		} else if !strings.Contains(r.Detail, "standby failover is not configured") {
			t.Fatalf("%s detail = %q, want the not-configured sentence", lane, r.Detail)
		}
	}
	if r := byLane["architect"]; r.Failover || r.Detail != "" {
		t.Fatalf("healthy row carries failover state: %+v", r)
	}
}

func TestStandbyAutoDispatchFailoverOnDegradedLane(t *testing.T) {
	cfg := laneHealthFailoverConfig(true)
	s, conn := standbyAutoDispatchHarness(t, cfg)
	seedLaneHealthStatus(s, laneHealthStatus(true))

	// The publish path's own lane computation: suppressed lanes (none) plus
	// degraded failover lanes (quality).
	s.contributeHub.AutoDispatchStandby((&Server{}).standbyDispatchLanes(laneHealthStatus(true)))
	msg := readMsg(t, conn)
	if msg.Type != "task_assign" {
		t.Fatalf("auto dispatch msg = %s: %s", msg.Type, msg.Reason)
	}
	if msg.StandbyLane != "quality" {
		t.Fatalf("standby lane = %q, want quality", msg.StandbyLane)
	}
}

func TestStandbyAutoDispatchNoFailoverWhenSwitchOff(t *testing.T) {
	cfg := laneHealthFailoverConfig(false)
	s, conn := standbyAutoDispatchHarness(t, cfg)
	st := laneHealthStatus(false)
	seedLaneHealthStatus(s, st)

	s.contributeHub.AutoDispatchStandby((&Server{}).standbyDispatchLanes(st))
	conn.SetReadDeadline(testReadDeadline())
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("auto dispatch assigned a degraded lane's work without failover_on_degraded")
	}
	// The manual path refuses the same lane at the gate.
	if _, err := s.contributeHub.DispatchStandby("quality", ""); err == nil ||
		!strings.Contains(err.Error(), taskUnavailableLanePaused) {
		t.Fatalf("DispatchStandby on a degraded lane without the switch: err = %v, want the not-paused refusal", err)
	}
}

func TestStandbyFailoverGateStillAcceptsPausedLane(t *testing.T) {
	// A governor-paused lane keeps its standby behaviour with the switch
	// off: suppression is a trigger on its own (#29294 AC 5).
	cfg := laneHealthFailoverConfig(false)
	s, conn := standbyAutoDispatchHarness(t, cfg)
	seedStandbyAutoQueue(s) // SuppressedLanes: ["quality"], no LaneHealth rows

	s.contributeHub.AutoDispatchStandby([]string{"quality"})
	msg := readMsg(t, conn)
	if msg.Type != "task_assign" {
		t.Fatalf("auto dispatch msg = %s: %s", msg.Type, msg.Reason)
	}
}

// TestUpdateStatusIfFreshLatchesDegradedLane is the end-to-end monitor
// wiring: two published statuses with the budget latch set latch the lane
// degraded in the payload, and two published after it clears recover it.
func TestUpdateStatusIfFreshLatchesDegradedLane(t *testing.T) {
	inferenceBudgetMu.RLock()
	prev := inferenceBudgetFn
	inferenceBudgetMu.RUnlock()
	t.Cleanup(func() { SetInferenceBudgetProvider(prev) })

	cfg := laneHealthFailoverConfig(false)
	quality := cfg.Agents["quality"] // map values are not addressable; copy, edit, store
	quality.Standby = nil            // health is observed with no standby block too
	cfg.Agents["quality"] = quality
	s, _ := standbyAutoDispatchHarnessNoRelay(t, cfg)

	publish := func() *StatusPayload {
		st := standbyAutoStatus(1, false)
		st.Governor.SuppressedLanes = nil
		if !s.UpdateStatusIfFresh(st, s.BeginStatusSnapshot()) {
			t.Fatal("fresh status was not published")
		}
		s.statusMu.RLock()
		defer s.statusMu.RUnlock()
		return s.status
	}

	SetInferenceBudgetProvider(func() (string, time.Time, time.Time, int) {
		return "provider spending limit reached", time.Now().UTC(), time.Now().UTC(), 3
	})
	// First cycle: the guard fires but one observation is a blip.
	if st := publish(); laneHealthRow(st, "quality").State != lanehealth.StateHealthy {
		t.Fatalf("first budget-latched cycle already degraded: %+v", laneHealthRow(st, "quality"))
	}
	// Second cycle: latched, with the guard named and the no-failover
	// sentence (this config has no standby block).
	row := laneHealthRow(publish(), "quality")
	if row.State != lanehealth.StateDegraded || row.Reason != lanehealth.ReasonProviderBudget {
		t.Fatalf("second budget-latched cycle = %+v, want degraded/provider-budget", row)
	}
	if row.Failover || !strings.Contains(row.Detail, "standby failover is not configured") {
		t.Fatalf("row without a standby block = %+v, want no failover and the honest sentence", row)
	}
	// Recovery needs two clean cycles as well.
	SetInferenceBudgetProvider(nil)
	if st := publish(); laneHealthRow(st, "quality").State != lanehealth.StateDegraded {
		t.Fatal("single clean cycle unlatched the lane")
	}
	if row := laneHealthRow(publish(), "quality"); row.State != lanehealth.StateHealthy || row.Reason != "" {
		t.Fatalf("second clean cycle = %+v, want healthy with no reason", row)
	}
}

func laneHealthRow(st *StatusPayload, lane string) LaneHealthRow {
	for _, r := range st.LaneHealth {
		if r.Lane == lane {
			return r
		}
	}
	return LaneHealthRow{}
}

// standbyAutoDispatchHarnessNoRelay is standbyAutoDispatchHarness without
// the websocket relay: the lane-health wiring has no worker to hand work
// to, and the test must not depend on one connecting.
func standbyAutoDispatchHarnessNoRelay(t *testing.T, cfg *config.Config) (*Server, *httptest.Server) {
	t.Helper()
	s, ts := setupWSTest(t)
	t.Cleanup(ts.Close)
	if s.deps == nil {
		s.deps = &Dependencies{}
	}
	s.deps.Config = cfg
	s.deps.GHClient = standbyRepoVisibilityClient(t, false, false)
	s.contributeHub.persistTaskLedgers = false
	seedStandbyAutoQueue(s)
	return s, ts
}

// TestUpdateStatusIfFreshStaleDropDoesNotAdvanceLatch: a status build the
// stale-snapshot guard drops must not count as a lane-health cycle, so a
// blip observed only by a discarded build cannot latch a lane.
func TestUpdateStatusIfFreshStaleDropDoesNotAdvanceLatch(t *testing.T) {
	inferenceBudgetMu.RLock()
	prev := inferenceBudgetFn
	inferenceBudgetMu.RUnlock()
	t.Cleanup(func() { SetInferenceBudgetProvider(prev) })

	cfg := laneHealthFailoverConfig(false)
	s, _ := standbyAutoDispatchHarnessNoRelay(t, cfg)
	newStatus := func() *StatusPayload {
		st := standbyAutoStatus(1, false)
		st.Governor.SuppressedLanes = nil
		return st
	}
	SetInferenceBudgetProvider(func() (string, time.Time, time.Time, int) {
		return "provider spending limit reached", time.Now().UTC(), time.Now().UTC(), 3
	})
	if !s.UpdateStatusIfFresh(newStatus(), s.BeginStatusSnapshot()) {
		t.Fatal("fresh status was not published")
	}
	// A build that a mutation overtakes is dropped, and with it its cycle.
	epoch := s.BeginStatusSnapshot()
	s.noteStatusMutation()
	if s.UpdateStatusIfFresh(newStatus(), epoch) {
		t.Fatal("stale status was published")
	}
	// The budget clears: had the dropped build counted, this cycle would
	// publish a latched lane; it must publish the lane still healthy.
	SetInferenceBudgetProvider(nil)
	st := newStatus()
	if !s.UpdateStatusIfFresh(st, s.BeginStatusSnapshot()) {
		t.Fatal("fresh status was not published")
	}
	if row := laneHealthRow(st, "quality"); row.State != lanehealth.StateHealthy {
		t.Fatalf("lane after a dropped build = %+v, want healthy", row)
	}
}

// TestFormatLaneHealthTimeIsUTC: the same-day clock form is labelled UTC,
// so it must render the UTC clock, not the instant's own zone.
func TestFormatLaneHealthTimeIsUTC(t *testing.T) {
	zone := time.FixedZone("UTC+5", 5*3600)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	at := time.Date(2026, 12, 31, 15, 30, 0, 0, zone) // 10:30 UTC
	if got := formatLaneHealthTime(at, now); got != "10:30 UTC" {
		t.Fatalf("formatLaneHealthTime = %q, want 10:30 UTC", got)
	}
}

// laneHealthHeadroomConfig is the multi-provider config the headroom wiring
// needs: quality spends the anthropic plan (backend claude), scanner the
// github one (backend copilot), and fixer's backend maps to no usage
// provider at all. Every lane is enabled so all three are observed.
func laneHealthHeadroomConfig() *config.Config {
	cfg := standbyAutoDispatchConfig(true, "T2", 1)
	quality := cfg.Agents["quality"] // map values are not addressable; copy, edit, store
	quality.Enabled = true
	quality.Backend = "claude"
	cfg.Agents["quality"] = quality
	cfg.Agents["scanner"] = config.AgentConfig{Mode: "ISSUES_AND_PRS", Enabled: true, Backend: "copilot"}
	cfg.Agents["fixer"] = config.AgentConfig{Mode: "ISSUES_AND_PRS", Enabled: true, Backend: "zzz-unmapped"}
	return cfg
}

// laneHealthHeadroomReporter serves a snapshot where anthropic is nearly
// spent (2% remaining, below autoscale.MinProviderHeadroomPct) and github is
// not (80%): a dip that must matter only to the lane spending anthropic.
func laneHealthHeadroomReporter() fakeHeadroomReporter {
	return fakeHeadroomReporter{response: rotation.HeadroomResponse{
		Providers: []rotation.Headroom{
			{Provider: "anthropic", Available: true, PctRemaining: 2},
			{Provider: "github", Available: true, PctRemaining: 80},
		},
	}}
}

// TestLaneHealthObservationsReadHeadroomForOwnProviderOnly pins the per-lane
// provider-headroom wiring (hivecommons/hive#29304's coverage gap): both
// #29295 end-to-end tests run with nil RotationMgr/HeadroomPublisher, so a
// regression in the UsageProviderForBackend mapping or the
// LowestPctRemainingFor(provider) read would pass the entire suite. With a
// non-nil reporter whose anthropic reading is nearly spent:
//
//   - the lane spending anthropic must read that provider's remaining quota
//     — a mapping that answers "" leaves the headroom unknown and headroom
//     failover silently dead, and
//   - every other lane must read its own provider's quota, never the
//     all-provider low — a mapping that is too broad degrades every lane on
//     one provider's dip.
func TestLaneHealthObservationsReadHeadroomForOwnProviderOnly(t *testing.T) {
	s, _ := standbyAutoDispatchHarnessNoRelay(t, laneHealthHeadroomConfig())
	s.deps.RotationMgr = laneHealthHeadroomReporter()

	obs := s.laneHealthObservations(time.Now().UTC())
	if len(obs) != 3 {
		t.Fatalf("observations = %d lanes (%v), want 3 (quality, scanner, fixer)", len(obs), obs)
	}
	if got := obs["quality"].HeadroomPct; got != 2 {
		t.Fatalf("quality (backend claude, provider anthropic) headroom = %v, want 2: a mapping that answers no provider leaves headroom failover silently dead", got)
	}
	if got := obs["scanner"].HeadroomPct; got != 80 {
		t.Fatalf("scanner (backend copilot, provider github) headroom = %v, want 80: an unrelated provider's dip must not be this lane's reading", got)
	}
	if got := obs["fixer"].HeadroomPct; got != lanehealth.UnknownHeadroomPct {
		t.Fatalf("fixer (backend no provider spends) headroom = %v, want unknown: an unmapped backend must read no headroom, never the all-provider low", got)
	}
	for lane, o := range obs {
		if o.BudgetExceeded {
			t.Fatalf("%s budget exceeded with no budget provider registered", lane)
		}
	}
}

// TestUpdateStatusIfFreshLatchesDegradedLaneOnProviderHeadroom is the
// headroom half of the latch wiring TestUpdateStatusIfFreshLatchesDegradedLane
// covers for the budget guard: with a non-nil rotation manager, two published
// cycles with the lane's own provider below
// autoscale.MinProviderHeadroomPct latch the lane degraded under the
// provider-headroom guard — and lanes spending other providers (or none)
// stay healthy on the same dip.
func TestUpdateStatusIfFreshLatchesDegradedLaneOnProviderHeadroom(t *testing.T) {
	inferenceBudgetMu.RLock()
	prev := inferenceBudgetFn
	inferenceBudgetMu.RUnlock()
	t.Cleanup(func() { SetInferenceBudgetProvider(prev) })
	SetInferenceBudgetProvider(nil) // the headroom guard is the only one firing

	s, _ := standbyAutoDispatchHarnessNoRelay(t, laneHealthHeadroomConfig())
	s.deps.RotationMgr = laneHealthHeadroomReporter()

	publish := func() *StatusPayload {
		st := standbyAutoStatus(1, false)
		st.Governor.SuppressedLanes = nil
		if !s.UpdateStatusIfFresh(st, s.BeginStatusSnapshot()) {
			t.Fatal("fresh status was not published")
		}
		s.statusMu.RLock()
		defer s.statusMu.RUnlock()
		return s.status
	}

	// First cycle: the provider floor fires but one observation is a blip.
	if row := laneHealthRow(publish(), "quality"); row.State != lanehealth.StateHealthy {
		t.Fatalf("first low-headroom cycle already degraded: %+v", row)
	}
	// Second cycle: latched under the provider-headroom guard, and the same
	// dip leaves the github lane and the unmapped-backend lane healthy.
	st := publish()
	if row := laneHealthRow(st, "quality"); row.State != lanehealth.StateDegraded || row.Reason != lanehealth.ReasonProviderHeadroom {
		t.Fatalf("second low-headroom cycle = %+v, want degraded/provider-headroom", row)
	}
	for _, lane := range []string{"scanner", "fixer"} {
		if row := laneHealthRow(st, lane); row.State != lanehealth.StateHealthy {
			t.Fatalf("%s degraded on anthropic's dip: %+v, want healthy", lane, row)
		}
	}
}

// TestStandbyFailoverEndToEndBudgetGuardToStandbyAssignment joins the whole
// chain through the production trigger point: the inference budget guard
// fires, two status publishes latch the lane degraded
// (UpdateStatusIfFresh -> observeLaneHealth -> laneHealth.commit), and the
// second publish itself — not a test-side AutoDispatchStandby call — hands
// the lane's queued item to the connected standby relay
// (UpdateStatusIfFresh -> standbyDispatchLanes -> AutoDispatchStandby ->
// DispatchStandby). The existing end-to-end tests either stub the status by
// hand or call AutoDispatchStandby directly; none joins the latch to dispatch.
func TestStandbyFailoverEndToEndBudgetGuardToStandbyAssignment(t *testing.T) {
	inferenceBudgetMu.RLock()
	prev := inferenceBudgetFn
	inferenceBudgetMu.RUnlock()
	t.Cleanup(func() { SetInferenceBudgetProvider(prev) })

	cfg := laneHealthFailoverConfig(true)
	s, conn := standbyAutoDispatchHarness(t, cfg)

	publish := func() *StatusPayload {
		st := standbyAutoStatus(1, false)
		st.Governor.SuppressedLanes = nil // degradation, not a governor pause, is the trigger
		if !s.UpdateStatusIfFresh(st, s.BeginStatusSnapshot()) {
			t.Fatal("fresh status was not published")
		}
		s.statusMu.RLock()
		defer s.statusMu.RUnlock()
		return s.status
	}

	SetInferenceBudgetProvider(func() (string, time.Time, time.Time, int) {
		return "provider spending limit reached", time.Now().UTC(), time.Now().UTC(), 3
	})
	// Cycle 1: the budget guard fires but one observation is a blip — the
	// lane has not latched, so the production trigger must dispatch nothing.
	// (Asserted server-side: a timed-out websocket read would leave the
	// gorilla connection unusable for the assignment read below.)
	if row := laneHealthRow(publish(), "quality"); row.State != lanehealth.StateHealthy {
		t.Fatalf("first budget-latched cycle already degraded: %+v", row)
	}
	if n := len(s.contributeHub.standbyDispatchWindow("alice", "quality", time.Now())); n != 0 {
		t.Fatalf("standby dispatches after the first (blip) cycle = %d, want 0", n)
	}
	// Cycle 2: the publish itself latches the lane and, through
	// UpdateStatusIfFresh's own standby trigger, assigns its queued item.
	st := publish()
	row := laneHealthRow(st, "quality")
	if row.State != lanehealth.StateDegraded || row.Reason != lanehealth.ReasonProviderBudget || !row.Failover {
		t.Fatalf("second budget-latched cycle = %+v, want degraded/provider-budget with the failover marker", row)
	}
	msg := readMsg(t, conn)
	if msg.Type != "task_assign" {
		t.Fatalf("auto dispatch msg = %s: %s", msg.Type, msg.Reason)
	}
	if msg.StandbyLane != "quality" || msg.Number != 1 {
		t.Fatalf("standby assignment = lane %q issue %d, want quality/1", msg.StandbyLane, msg.Number)
	}
}

func laneHealthParityConfig(parity bool) *config.Config {
	cfg := standbyAutoDispatchConfig(true, "T2", 5)
	quality := cfg.Agents["quality"]
	quality.Enabled = true
	quality.Standby.Parity = parity
	cfg.Agents["quality"] = quality
	return cfg
}

func TestStandbyParityGateAndAutoDispatchLoadBalance(t *testing.T) {
	// With parity off (default), a healthy non-suppressed lane is refused.
	cfgOff := laneHealthParityConfig(false)
	sOff, connOff := standbyAutoDispatchHarness(t, cfgOff)
	stOff := standbyAutoStatus(1, false)
	stOff.Governor.SuppressedLanes = nil
	seedLaneHealthStatus(sOff, stOff)
	if _, err := sOff.contributeHub.DispatchStandby("quality", ""); err == nil || !strings.Contains(err.Error(), taskUnavailableLanePaused) {
		t.Fatalf("DispatchStandby with parity=false on healthy lane: err = %v, want %s", err, taskUnavailableLanePaused)
	}
	sOff.contributeHub.AutoDispatchStandby(sOff.standbyDispatchLanes(stOff))
	connOff.SetReadDeadline(testReadDeadline())
	if _, _, err := connOff.ReadMessage(); err == nil {
		t.Fatal("auto dispatch assigned a healthy lane with parity=false")
	}

	// With parity on, a healthy lane is eligible and load-balanced by
	// native in-flight turns vs standby-held tasks (#29386).
	cfg := laneHealthParityConfig(true)
	s, conn := standbyAutoDispatchHarness(t, cfg)
	kick := time.Now().Add(-time.Minute)
	rt := &healthStatusRuntime{statuses: map[string]*crux.Process{
		"quality": {Name: "quality", State: crux.StateRunning},
	}}
	s.deps.AgentMgr = rt

	st := standbyAutoStatus(1, false)
	st.Governor.SuppressedLanes = nil
	seedLaneHealthStatus(s, st)

	// Case 1: equal counts (0 native, 0 standby) -> standby is eligible.
	s.contributeHub.AutoDispatchStandby(s.standbyDispatchLanes(st))
	msg := readMsg(t, conn)
	if msg.Type != "task_assign" || msg.StandbyLane != "quality" || msg.Number != 1 {
		t.Fatalf("equal-count parity dispatch = %+v, want task_assign for quality#1", msg)
	}

	// Case 2: standby holds 1 task, native holds 0 -> standby must skip so
	// native takes the next item. Asserted server-side, not with a timed-out
	// websocket read: gorilla keeps the first read error on the connection,
	// so that timeout would leave conn unusable for case 3's assignment read
	// (the same reason TestStandbyFailoverEndToEndBudgetGuardToStandbyAssignment
	// asserts its no-dispatch cycle through the dispatch window).
	st2 := standbyAutoStatus(2, false)
	st2.Governor.SuppressedLanes = nil
	seedLaneHealthStatus(s, st2)
	s.contributeHub.AutoDispatchStandby(s.standbyDispatchLanes(st2))
	if n := len(s.contributeHub.standbyDispatchWindow("alice", "quality", time.Now())); n != 1 {
		t.Fatalf("parity dispatch window after the case-1 assignment = %d, want 1: standby must skip while native has fewer in-flight", n)
	}

	// Case 3: native now has 1 turn in-flight (equal 1 vs 1) -> standby is
	// eligible again when another standby relay is free (clear currentTask on
	// the test connection to simulate a second free relay while keeping native
	// busy, or check laneInFlightSplit directly + dispatch with native=1, standby=0).
	s.contributeHub.mu.RLock()
	for _, c := range s.contributeHub.connections {
		c.mu.Lock()
		c.currentTask = nil
		c.mu.Unlock()
	}
	s.contributeHub.mu.RUnlock()
	rt.statuses["quality"].LastKick = &kick // TurnInFlight() == true (1 native, 0 standby)
	s.contributeHub.AutoDispatchStandby(s.standbyDispatchLanes(st2))
	msg2 := readMsg(t, conn)
	if msg2.Type != "task_assign" || msg2.StandbyLane != "quality" || msg2.Number != 2 {
		t.Fatalf("native-busy parity dispatch = %+v, want task_assign for quality#2", msg2)
	}
}

func TestUpdateStatusIfFreshLatchesAgentLivenessAndRelayOffline(t *testing.T) {
	cfg := laneHealthFailoverConfig(true)
	// The embedded runtime must be non-nil: UpdateStatusIfFresh also asks the
	// agent manager for the owner's Copilot token source
	// (ownerProviderLogins), and a promoted method on a nil embedded
	// interface panics. The recorder answers "" (nothing owner-established);
	// AllStatuses stays overridden below so the lane reads its fake process.
	rt := &healthStatusRuntime{Runtime: cruxtest.NewRecorder(), statuses: map[string]*crux.Process{
		"quality": {Name: "quality", State: crux.StateStopped},
	}}
	s, _ := standbyAutoDispatchHarness(t, cfg)
	s.deps.AgentMgr = rt

	publish := func() *StatusPayload {
		st := standbyAutoStatus(1, false)
		st.Governor.SuppressedLanes = nil
		if !s.UpdateStatusIfFresh(st, s.BeginStatusSnapshot()) {
			t.Fatal("fresh status was not published")
		}
		s.statusMu.RLock()
		defer s.statusMu.RUnlock()
		return s.status
	}

	// Stopped native agent latches agent-unavailable on second publish.
	if row := laneHealthRow(publish(), "quality"); row.State != lanehealth.StateHealthy {
		t.Fatalf("first stopped cycle already degraded: %+v", row)
	}
	if row := laneHealthRow(publish(), "quality"); row.State != lanehealth.StateDegraded || row.Reason != lanehealth.ReasonAgentUnavailable || !row.Failover {
		t.Fatalf("second stopped cycle = %+v, want degraded/%s with failover", row, lanehealth.ReasonAgentUnavailable)
	}

	// NeedsLogin updates reason while latched.
	rt.statuses["quality"] = &crux.Process{Name: "quality", State: crux.StateRunning, NeedsLogin: true}
	if row := laneHealthRow(publish(), "quality"); row.State != lanehealth.StateDegraded || row.Reason != lanehealth.ReasonAgentNeedsLogin {
		t.Fatalf("needs-login cycle = %+v, want degraded/%s", row, lanehealth.ReasonAgentNeedsLogin)
	}

	// Nil AgentMgr (unknown liveness) on a non-relay lane never latches.
	sUnknown, _ := standbyAutoDispatchHarness(t, cfg)
	sUnknown.deps.AgentMgr = nil
	for i := 0; i < 3; i++ {
		st := standbyAutoStatus(1, false)
		st.Governor.SuppressedLanes = nil
		if !sUnknown.UpdateStatusIfFresh(st, sUnknown.BeginStatusSnapshot()) {
			t.Fatal("fresh status was not published")
		}
		sUnknown.statusMu.RLock()
		row := laneHealthRow(sUnknown.status, "quality")
		sUnknown.statusMu.RUnlock()
		if row.State != lanehealth.StateHealthy {
			t.Fatalf("unknown liveness cycle %d degraded: %+v", i+1, row)
		}
	}

	// Relay-run lane (clanker_agent_roles) with no connected relay latches relay-offline.
	cfgRelay := laneHealthFailoverConfig(true)
	cfgRelay.Hub.ClankerAgentRoles = []string{"quality"}
	sRelay, _ := standbyAutoDispatchHarness(t, cfgRelay)
	sRelay.deps.AgentMgr = nil
	for i := 0; i < 2; i++ {
		st := standbyAutoStatus(1, false)
		st.Governor.SuppressedLanes = nil
		if !sRelay.UpdateStatusIfFresh(st, sRelay.BeginStatusSnapshot()) {
			t.Fatal("fresh status was not published")
		}
	}
	sRelay.statusMu.RLock()
	relayRow := laneHealthRow(sRelay.status, "quality")
	sRelay.statusMu.RUnlock()
	if relayRow.State != lanehealth.StateDegraded || relayRow.Reason != lanehealth.ReasonRelayOffline {
		t.Fatalf("offline relay-run lane = %+v, want degraded/%s", relayRow, lanehealth.ReasonRelayOffline)
	}
}

func TestObserveLaneHealthReportsParityInFlightSplit(t *testing.T) {
	cfg := laneHealthParityConfig(true)
	s, _ := standbyAutoDispatchHarness(t, cfg)
	kick := time.Now().Add(-time.Minute)
	s.deps.AgentMgr = &healthStatusRuntime{statuses: map[string]*crux.Process{
		"quality": {Name: "quality", State: crux.StateRunning, LastKick: &kick},
	}}
	// Seed one standby-held task on the connected relay.
	s.contributeHub.mu.RLock()
	for _, c := range s.contributeHub.connections {
		c.mu.Lock()
		c.currentTask = &WSTaskAssign{Repo: "alice/repo", Number: 99, StandbyLane: "quality"}
		c.mu.Unlock()
	}
	s.contributeHub.mu.RUnlock()

	rows := s.observeLaneHealth(&StatusPayload{}, time.Now().UTC())
	var got *LaneHealthRow
	for i := range rows {
		if rows[i].Lane == "quality" {
			got = &rows[i]
			break
		}
	}
	if got == nil {
		t.Fatal("missing quality row")
	}
	if !got.Parity || got.NativeInFlight != 1 || got.StandbyInFlight != 1 {
		t.Fatalf("parity row = %+v, want Parity=true NativeInFlight=1 StandbyInFlight=1", got)
	}
	if !strings.Contains(got.Detail, "parity (1 native, 1 clanker in-flight)") {
		t.Fatalf("parity detail = %q, want split summary", got.Detail)
	}
}
