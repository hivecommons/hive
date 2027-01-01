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
	}, nil, now)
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

// TestLaneHealthRowsParityMarkerAndSplit pins the parity row shaping
// (hivecommons/hive#29386): the marker belongs to the HEALTHY lane whose
// standby block is enabled and opted in, the row carries the lane's
// native/clanker in-flight split from the inFlight callback, and the detail
// sentence renders it. A degraded parity lane without failover_on_degraded
// keeps the honest not-configured sentence — parity is the healthy lane's
// route, failover the degraded one's, and the markers must not blur them.
func TestLaneHealthRowsParityMarkerAndSplit(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	verdicts := []lanehealth.Status{
		{Lane: "reviewer", State: lanehealth.StateHealthy, Since: now},
		{Lane: "scanner", State: lanehealth.StateHealthy, Since: now},
		{Lane: "fixer", State: lanehealth.StateHealthy, Since: now},
		{Lane: "adjudicator", State: lanehealth.StateDegraded, Reason: lanehealth.ReasonAgentsDown, Since: now},
		{Lane: "architect", State: lanehealth.StateHealthy, Since: now},
	}
	standby := map[string]*config.StandbyConfig{
		// reviewer: opted in — the parity marker and the split sentence.
		"reviewer": {Enabled: true, Parity: true},
		// scanner: switch on but standby disabled — no parity.
		"scanner": {Parity: true},
		// fixer: standby on, parity off — no marker.
		"fixer": {Enabled: true},
		// adjudicator: parity on but degraded without failover — the
		// not-configured sentence, not a parity marker its state cannot use.
		"adjudicator": {Enabled: true, Parity: true},
	}
	split := map[string][2]int{"reviewer": {2, 1}}
	rows := laneHealthRowsForConfig(verdicts, func(lane string) *config.StandbyConfig {
		return standby[lane]
	}, func(lane string) (int, int) {
		if s, ok := split[lane]; ok {
			return s[0], s[1]
		}
		return 0, 0
	}, now)
	byLane := map[string]LaneHealthRow{}
	for _, r := range rows {
		byLane[r.Lane] = r
	}
	r := byLane["reviewer"]
	if !r.Parity {
		t.Fatalf("reviewer parity = false, want true (opted in)")
	}
	if r.NativeInFlight != 2 || r.StandbyInFlight != 1 {
		t.Fatalf("reviewer split = %d/%d, want 2/1", r.NativeInFlight, r.StandbyInFlight)
	}
	if !strings.Contains(r.Detail, "shared with standby clankers (parity): 2 native / 1 clanker in flight") {
		t.Fatalf("reviewer detail = %q, want the parity split sentence", r.Detail)
	}
	if r := byLane["scanner"]; r.Parity {
		t.Fatalf("scanner parity = true, want false (standby disabled)")
	}
	if r := byLane["fixer"]; r.Parity || r.Detail != "" {
		t.Fatalf("fixer row carries parity state: %+v", r)
	}
	if r := byLane["adjudicator"]; r.Parity {
		t.Fatalf("degraded parity lane carries the parity marker: %+v", r)
	} else if !strings.Contains(r.Detail, "standby failover is not configured") {
		t.Fatalf("adjudicator detail = %q, want the not-configured sentence", r.Detail)
	}
	if r := byLane["architect"]; r.Parity || r.Detail != "" {
		t.Fatalf("plain healthy row carries parity state: %+v", r)
	}
}

// laneHealthParityConfig is the standby auto-dispatch config with the
// parity switch set per parity: the quality lane, one approved contributor,
// a T2 mapping so the relay qualifies (#29386).
func laneHealthParityConfig(parity bool) *config.Config {
	cfg := standbyAutoDispatchConfig(true, "T2", 1)
	quality := cfg.Agents["quality"]
	quality.Enabled = true
	quality.Standby.Parity = parity
	cfg.Agents["quality"] = quality
	return cfg
}

// laneHealthParityStatus is a published status whose quality lane is
// healthy with the parity marker on: neither paused nor degraded, so
// parity is the only route into the dispatch lane set (#29386).
func laneHealthParityStatus(parity bool) *StatusPayload {
	st := standbyAutoStatus(1, false)
	st.Governor.SuppressedLanes = nil
	st.LaneHealth = []LaneHealthRow{{
		Lane:   "quality",
		State:  lanehealth.StateHealthy,
		Parity: parity,
	}}
	return st
}

// TestStandbyDispatchLanesAddHealthyParityLanes: the dispatch lane set
// widens to healthy parity lanes, deduped against the suppressed list,
// while a healthy lane without the marker still does not widen it
// (hivecommons/hive#29386).
func TestStandbyDispatchLanesAddHealthyParityLanes(t *testing.T) {
	st := laneHealthParityStatus(true)
	st.Governor.SuppressedLanes = []string{"quality"} // duplicated on purpose
	st.LaneHealth = append(st.LaneHealth,
		LaneHealthRow{Lane: "reviewer", State: lanehealth.StateHealthy, Parity: true},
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
	// No parity lane: the set is the suppressed list only, byte for byte
	// the pre-#29386 behaviour.
	st = laneHealthParityStatus(false)
	st.Governor.SuppressedLanes = []string{"fixer"}
	got = (&Server{}).standbyDispatchLanes(st)
	if len(got) != 1 || got[0] != "fixer" {
		t.Fatalf("standbyDispatchLanes without parity = %v, want the suppressed list only", got)
	}
}

// TestStandbyParityGateAcceptsHealthyLane: with the parity switch on, the
// manual dispatch gate accepts a healthy lane's queue — clankers eligible
// as equals, not only as failover (#29386). With it off, the same lane is
// refused with the not-paused wire value.
func TestStandbyParityGateAcceptsHealthyLane(t *testing.T) {
	cfg := laneHealthParityConfig(true)
	s, conn := standbyAutoDispatchHarness(t, cfg)
	seedLaneHealthStatus(s, laneHealthParityStatus(true))

	msg, err := s.contributeHub.DispatchStandby("quality", "")
	if err != nil {
		t.Fatalf("DispatchStandby on a healthy parity lane: %v", err)
	}
	if msg.StandbyLane != "quality" {
		t.Fatalf("standby lane = %q, want quality", msg.StandbyLane)
	}
	// The relay received the assignment.
	if got := readMsg(t, conn); got.Type != "task_assign" {
		t.Fatalf("relay msg = %s: %s", got.Type, got.Reason)
	}
}

// TestStandbyParityGateRefusesHealthyLaneWithoutSwitch pins the default:
// a healthy lane with parity off is refused exactly as before, with the
// not-paused wire value, and no assignment reaches the relay (#29386).
func TestStandbyParityGateRefusesHealthyLaneWithoutSwitch(t *testing.T) {
	cfg := laneHealthParityConfig(false)
	s, conn := standbyAutoDispatchHarness(t, cfg)
	st := laneHealthParityStatus(false)
	seedLaneHealthStatus(s, st)

	if _, err := s.contributeHub.DispatchStandby("quality", ""); err == nil ||
		!strings.Contains(err.Error(), taskUnavailableLanePaused) {
		t.Fatalf("DispatchStandby on a healthy lane without parity: err = %v, want the not-paused refusal", err)
	}
	conn.SetReadDeadline(testReadDeadline())
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("dispatch reached the relay without the parity switch")
	}
}

// TestStandbyAutoDispatchParityBalancesByInFlight is the parity policy's
// one rule, end to end through the auto path (#29386): a healthy parity
// lane whose standby side holds at most as many tasks as the native side
// has turns in flight hands its next queued item to the relay, and one
// whose standby side is already the busier does not. The native count is
// faked through the agent runtime (a running agent mid-turn counts via
// TurnInFlight); the standby count through the connected relay's held
// assignment.
func TestStandbyAutoDispatchParityBalancesByInFlight(t *testing.T) {
	cfg := laneHealthParityConfig(true)
	s, conn := standbyAutoDispatchHarness(t, cfg)
	seedLaneHealthStatus(s, laneHealthParityStatus(true))

	rec := cruxtest.NewRecorder()
	p := rec.Add("quality", "quality-1", crux.StateRunning)
	now := time.Now().UTC()
	p.LastKick = &now // mid-turn: TurnInFlight
	s.deps.AgentMgr = rec

	// Native 1 / standby 0: the balance dispatches.
	s.contributeHub.AutoDispatchStandby((&Server{}).standbyDispatchLanes(laneHealthParityStatus(true)))
	msg := readMsg(t, conn)
	if msg.Type != "task_assign" || msg.StandbyLane != "quality" {
		t.Fatalf("auto dispatch msg = %s (lane %q), want a quality task_assign", msg.Type, msg.StandbyLane)
	}
	// The relay now holds the task: standby 1 / native 1 still balances, so
	// a second item would also go — but there is only one queued item, and
	// the daily cap is 1, so assert the held state directly instead.
	if n := s.contributeHub.laneStandbyInFlight("quality"); n != 1 {
		t.Fatalf("standby in flight = %d, want 1 (the relay holds the assignment)", n)
	}
	if n := s.laneNativeInFlight("quality"); n != 1 {
		t.Fatalf("native in flight = %d, want 1 (the fake runtime's agent is mid-turn)", n)
	}
}

// TestStandbyAutoDispatchParityHoldsWhenStandbyBusier: the other half of
// the rule — a healthy parity lane whose standby side already holds more
// than the native side has in flight parks the queue rather than piling
// more work onto clankers (#29386). The standby side is loaded by hand:
// one dispatched task held by the relay, and no agent runtime at all, so
// the native side reads zero.
func TestStandbyAutoDispatchParityHoldsWhenStandbyBusier(t *testing.T) {
	cfg := laneHealthParityConfig(true)
	// A cap of 2 so the balance check, not the daily cap, is what holds
	// the second dispatch back.
	quality := cfg.Agents["quality"]
	quality.Standby.DailyCapPerContributor = 2
	cfg.Agents["quality"] = quality
	s, conn := standbyAutoDispatchHarness(t, cfg)
	seedLaneHealthStatus(s, laneHealthParityStatus(true))

	// First dispatch: native 0 / standby 0 — equal, so it goes.
	s.contributeHub.AutoDispatchStandby((&Server{}).standbyDispatchLanes(laneHealthParityStatus(true)))
	if msg := readMsg(t, conn); msg.Type != "task_assign" {
		t.Fatalf("first auto dispatch msg = %s: %s", msg.Type, msg.Reason)
	}
	// Standby 1 / native 0: the standby side is the busier one, so the
	// balance must hold even though another item is queued (seeded below)
	// and the cap allows it. (The manual gate's acceptance of a healthy
	// parity lane is pinned by TestStandbyParityGateAcceptsHealthyLane; the
	// relay here already holds a task, so it is not a candidate either way.)
	seedSecondStandbyItem(s)
	s.contributeHub.AutoDispatchStandby((&Server{}).standbyDispatchLanes(laneHealthParityStatus(true)))
	conn.SetReadDeadline(testReadDeadline())
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("parity dispatched a second item while the standby side was the busier one")
	}
}

// seedSecondStandbyItem queues a second dispatchable item in the quality
// lane alongside the seeded one, so a dispatch that should not fire has
// work it could have fired on.
func seedSecondStandbyItem(s *Server) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	st := *s.status
	st.Repos = append(append([]FrontendRepo(nil), st.Repos...), FrontendRepo{
		Name: "repo",
		Full: "alice/repo",
		ActionableIssues: []any{map[string]any{
			"repo":   "alice/repo",
			"number": float64(2),
			"title":  "second standby item",
			"lane":   "quality",
			"labels": []any{"standby-e2e-t3"},
		}},
	})
	s.status = &st
}

// TestLaneAgentsDown is the agent-liveness guard's pure predicate
// (hivecommons/hive#29386): a fleet is down when at least one agent is
// known and incapable (stopped, failed, needs-login) and none is runnable
// or starting; unknown (no runtime entry), paused, and starting fleets are
// never down, and replicas join the lane's fleet.
func TestLaneAgentsDown(t *testing.T) {
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{
		"reviewer":    {Enabled: true},
		"reviewer-2":  {Enabled: true, ReplicaOf: "reviewer"},
		"adjudicator": {Enabled: true},
	}}}
	proc := func(state crux.ProcessState, mutate func(*crux.Process)) *crux.Process {
		p := &crux.Process{State: state}
		if mutate != nil {
			mutate(p)
		}
		return p
	}
	cases := []struct {
		name     string
		lane     string
		statuses map[string]*crux.Process
		want     bool
	}{
		{"stopped fleet", "reviewer", map[string]*crux.Process{
			"reviewer": proc(crux.StateStopped, nil),
		}, true},
		{"failed fleet", "reviewer", map[string]*crux.Process{
			"reviewer": proc(crux.StateFailed, nil),
		}, true},
		{"needs-login fleet", "reviewer", map[string]*crux.Process{
			"reviewer": proc(crux.StateRunning, func(p *crux.Process) { p.NeedsLogin = true }),
		}, true},
		{"replica down holds the lane", "reviewer", map[string]*crux.Process{
			"reviewer-2": proc(crux.StateFailed, nil),
		}, true},
		{"one runnable replica saves the lane", "reviewer", map[string]*crux.Process{
			"reviewer":   proc(crux.StateStopped, nil),
			"reviewer-2": proc(crux.StateIdle, nil),
		}, false},
		{"running fleet", "reviewer", map[string]*crux.Process{
			"reviewer": proc(crux.StateRunning, nil),
		}, false},
		{"idle fleet", "reviewer", map[string]*crux.Process{
			"reviewer": proc(crux.StateIdle, nil),
		}, false},
		{"starting fleet is coming, not gone", "reviewer", map[string]*crux.Process{
			"reviewer": proc(crux.StateStopped, func(p *crux.Process) { p.Starting = true }),
		}, false},
		{"a starting replica shields a stopped sibling", "reviewer", map[string]*crux.Process{
			"reviewer":   proc(crux.StateStopped, nil),
			"reviewer-2": proc(crux.StateStopped, func(p *crux.Process) { p.Starting = true }),
		}, false},
		{"paused fleet is the governor's, not down", "reviewer", map[string]*crux.Process{
			"reviewer": proc(crux.StatePaused, nil),
		}, false},
		{"unknown fleet is not a verdict", "reviewer", map[string]*crux.Process{}, false},
		{"nil statuses is not a verdict", "reviewer", nil, false},
		{"no runtime entry for another lane", "adjudicator", map[string]*crux.Process{
			"reviewer": proc(crux.StateRunning, nil),
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := laneAgentsDown(tc.statuses, cfg, tc.lane); got != tc.want {
				t.Fatalf("laneAgentsDown(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

// TestLaneNativeInFlightFor counts mid-turn agents across the lane's
// fleet, the number the parity balance and the row split read
// (hivecommons/hive#29386).
func TestLaneNativeInFlightFor(t *testing.T) {
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{
		"reviewer":   {Enabled: true},
		"reviewer-2": {Enabled: true, ReplicaOf: "reviewer"},
	}}}
	now := time.Now().UTC()
	midTurn := func() *crux.Process {
		return &crux.Process{State: crux.StateRunning, LastKick: &now}
	}
	idle := &crux.Process{State: crux.StateRunning} // never kicked: idle, not working
	statuses := map[string]*crux.Process{
		"reviewer":   midTurn(),
		"reviewer-2": idle,
	}
	if n := laneNativeInFlightFor(statuses, cfg, "reviewer"); n != 1 {
		t.Fatalf("native in flight = %d, want 1 (one mid-turn, one never-kicked)", n)
	}
	if n := laneNativeInFlightFor(statuses, cfg, "adjudicator"); n != 0 {
		t.Fatalf("unknown lane in flight = %d, want 0", n)
	}
}

// TestUpdateStatusIfFreshLatchesDegradedLaneOnAgentsDown is the
// agent-liveness half of the latch wiring: with an agent runtime whose
// quality agent is stopped, two published cycles latch the lane degraded
// under the agents-down guard — no provider needs to fire (#29386).
func TestUpdateStatusIfFreshLatchesDegradedLaneOnAgentsDown(t *testing.T) {
	inferenceBudgetMu.RLock()
	prev := inferenceBudgetFn
	inferenceBudgetMu.RUnlock()
	t.Cleanup(func() { SetInferenceBudgetProvider(prev) })
	SetInferenceBudgetProvider(nil) // no provider guard: only the fleet is down

	cfg := laneHealthFailoverConfig(false)
	s, _ := standbyAutoDispatchHarnessNoRelay(t, cfg)
	rec := cruxtest.NewRecorder()
	rec.Add("quality", "quality-1", crux.StateStopped)
	s.deps.AgentMgr = rec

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

	// First cycle: the guard fires but one observation is a blip.
	if row := laneHealthRow(publish(), "quality"); row.State != lanehealth.StateHealthy {
		t.Fatalf("first agents-down cycle already degraded: %+v", row)
	}
	// Second cycle: latched under the agents-down guard, with the split
	// stamped from the runtime (zero native in flight).
	row := laneHealthRow(publish(), "quality")
	if row.State != lanehealth.StateDegraded || row.Reason != lanehealth.ReasonAgentsDown {
		t.Fatalf("second agents-down cycle = %+v, want degraded/agents-down", row)
	}
	if row.NativeInFlight != 0 {
		t.Fatalf("native in flight = %d, want 0 (the fleet is stopped)", row.NativeInFlight)
	}
	// The fleet comes back: two clean cycles recover the lane.
	rec.Add("quality", "quality-1", crux.StateRunning)
	if row := laneHealthRow(publish(), "quality"); row.State != lanehealth.StateDegraded {
		t.Fatal("single fleet-back cycle unlatched the lane")
	}
	if row := laneHealthRow(publish(), "quality"); row.State != lanehealth.StateHealthy || row.Reason != "" {
		t.Fatalf("second fleet-back cycle = %+v, want healthy with no reason", row)
	}
}

// TestStandbyParityEndToEndHealthyLaneToStandbyAssignment joins the whole
// parity chain through the production trigger point (#29386): a healthy
// parity lane's status publish itself — not a test-side
// AutoDispatchStandby call — hands the lane's queued item to the connected
// standby relay (UpdateStatusIfFresh -> standbyDispatchLanes ->
// AutoDispatchStandby -> parity balance -> DispatchStandby).
func TestStandbyParityEndToEndHealthyLaneToStandbyAssignment(t *testing.T) {
	inferenceBudgetMu.RLock()
	prev := inferenceBudgetFn
	inferenceBudgetMu.RUnlock()
	t.Cleanup(func() { SetInferenceBudgetProvider(prev) })
	SetInferenceBudgetProvider(nil)

	cfg := laneHealthParityConfig(true)
	s, conn := standbyAutoDispatchHarness(t, cfg)

	publish := func() *StatusPayload {
		st := standbyAutoStatus(1, false)
		st.Governor.SuppressedLanes = nil // healthy parity, not a pause, is the trigger
		if !s.UpdateStatusIfFresh(st, s.BeginStatusSnapshot()) {
			t.Fatal("fresh status was not published")
		}
		s.statusMu.RLock()
		defer s.statusMu.RUnlock()
		return s.status
	}

	// Cycle 1: the row is healthy with the parity marker and the split,
	// and the publish itself dispatches through the parity balance
	// (native 0 / standby 0 — equal counts are eligible).
	st := publish()
	row := laneHealthRow(st, "quality")
	if row.State != lanehealth.StateHealthy || !row.Parity {
		t.Fatalf("healthy parity row = %+v, want healthy with the parity marker", row)
	}
	if !strings.Contains(row.Detail, "shared with standby clankers (parity)") {
		t.Fatalf("row detail = %q, want the parity sentence", row.Detail)
	}
	msg := readMsg(t, conn)
	if msg.Type != "task_assign" {
		t.Fatalf("auto dispatch msg = %s: %s", msg.Type, msg.Reason)
	}
	if msg.StandbyLane != "quality" || msg.Number != 1 {
		t.Fatalf("standby assignment = lane %q issue %d, want quality/1", msg.StandbyLane, msg.Number)
	}
}
