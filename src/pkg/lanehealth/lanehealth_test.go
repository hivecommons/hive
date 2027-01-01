package lanehealth

import (
	"testing"
	"time"
)

var base = time.Date(2026, 12, 31, 22, 0, 0, 0, time.UTC)

func obs(now time.Time, budget bool, headroom float64) map[string]Observation {
	return map[string]Observation{"reviewer": {Now: now, BudgetExceeded: budget, HeadroomPct: headroom}}
}

// TestDegraded mirrors autoscale.ProviderGuard: the budget latch fires
// first, a headroom below the floor fires second, unknown headroom never
// fires, and a healthy reading never fires.
func TestDegraded(t *testing.T) {
	cases := []struct {
		name       string
		budget     bool
		headroom   float64
		want       bool
		wantReason string
	}{
		{"budget latch", true, 80, true, ReasonProviderBudget},
		{"headroom below floor", false, 9.9, true, ReasonProviderHeadroom},
		{"headroom at floor", false, 10, false, ""},
		{"headroom above floor", false, 42, false, ""},
		{"unknown headroom", false, UnknownHeadroomPct, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := Degraded(tc.budget, tc.headroom)
			if got != tc.want || reason != tc.wantReason {
				t.Fatalf("Degraded(%v, %v) = (%v, %q), want (%v, %q)", tc.budget, tc.headroom, got, reason, tc.want, tc.wantReason)
			}
		})
	}
}

// TestLatchNeedsTwoCycles is the hysteresis property one direction: a
// single degraded observation is a blip and must not latch, two consecutive
// ones must, and the reason and since-when are recorded with the latch.
func TestLatchNeedsTwoCycles(t *testing.T) {
	m := NewMonitor()
	if s := m.Observe(obs(base, true, 80))[0]; s.State != StateHealthy {
		t.Fatalf("first degraded observation latched: %+v", s)
	}
	got := m.Observe(obs(base.Add(time.Minute), true, 80))[0]
	if got.State != StateDegraded || got.Reason != ReasonProviderBudget {
		t.Fatalf("second consecutive observation did not latch: %+v", got)
	}
	if !got.Since.Equal(base.Add(time.Minute)) {
		t.Fatalf("latch since = %v, want the second observation's time", got.Since)
	}
}

// TestBlipDoesNotLatch is the flapping guard: degraded, healthy, degraded
// never reaches two consecutive degraded cycles, so the lane stays healthy.
func TestBlipDoesNotLatch(t *testing.T) {
	m := NewMonitor()
	for i, o := range []bool{true, false, true, false, true} {
		s := m.Observe(obs(base.Add(time.Duration(i)*time.Minute), o, 80))[0]
		if s.State != StateHealthy {
			t.Fatalf("cycle %d (degraded=%v) latched the lane: %+v", i, o, s)
		}
	}
}

// TestRecoverNeedsTwoCycles is the hysteresis property the other direction:
// a latched lane recovers only after two consecutive healthy observations,
// and a single healthy blip while degraded resets nothing.
func TestRecoverNeedsTwoCycles(t *testing.T) {
	m := NewMonitor()
	m.Observe(obs(base, true, 80))
	latchedAt := base.Add(time.Minute)
	m.Observe(obs(latchedAt, true, 80))
	// One healthy cycle: still degraded.
	if s := m.Observe(obs(latchedAt.Add(time.Minute), false, 80))[0]; s.State != StateDegraded {
		t.Fatalf("single healthy observation unlatched the lane: %+v", s)
	}
	recoveredAt := latchedAt.Add(2 * time.Minute)
	got := m.Observe(obs(recoveredAt, false, 80))[0]
	if got.State != StateHealthy || got.Reason != "" {
		t.Fatalf("second consecutive healthy observation did not recover: %+v", got)
	}
	if !got.Since.Equal(recoveredAt) {
		t.Fatalf("recovery since = %v, want %v", got.Since, recoveredAt)
	}
}

// TestRecoveryDoesNotFlapAtTheFloor: degraded, healthy, degraded, degraded
// — the healthy blip reset the degraded streak, so the lane re-latches only
// after two more consecutive degraded cycles.
func TestRecoveryDoesNotFlapAtTheFloor(t *testing.T) {
	m := NewMonitor()
	m.Observe(obs(base, false, 5))
	m.Observe(obs(base.Add(time.Minute), false, 5)) // latched
	m.Observe(obs(base.Add(2*time.Minute), false, 80))
	m.Observe(obs(base.Add(3*time.Minute), false, 5))
	if s := m.Observe(obs(base.Add(4*time.Minute), false, 5))[0]; s.State != StateDegraded {
		t.Fatalf("lane did not re-latch after two consecutive degraded cycles: %+v", s)
	}
}

// TestReasonFollowsTheFiringGuard: while latched, the reason names the guard
// that is firing now, so a lane that slid from headroom into the budget
// latch does not keep reporting the stale reason.
func TestReasonFollowsTheFiringGuard(t *testing.T) {
	m := NewMonitor()
	m.Observe(obs(base, false, 5))
	m.Observe(obs(base.Add(time.Minute), false, 5)) // latched: headroom
	got := m.Observe(obs(base.Add(2*time.Minute), true, 5))[0]
	if got.State != StateDegraded || got.Reason != ReasonProviderBudget {
		t.Fatalf("latched reason = %q, want %q", got.Reason, ReasonProviderBudget)
	}
}

// TestObserveForgetsRemovedLanes: a lane dropped from the observation set
// (removed from the config) disappears from the verdicts rather than
// keeping a stale degraded row in the status payload.
func TestObserveForgetsRemovedLanes(t *testing.T) {
	m := NewMonitor()
	m.Observe(map[string]Observation{
		"reviewer": {Now: base, BudgetExceeded: true, HeadroomPct: 80},
		"scanner":  {Now: base, BudgetExceeded: true, HeadroomPct: 80},
	})
	m.Observe(map[string]Observation{
		"reviewer": {Now: base.Add(time.Minute), BudgetExceeded: true, HeadroomPct: 80},
		"scanner":  {Now: base.Add(time.Minute), BudgetExceeded: true, HeadroomPct: 80},
	})
	got := m.Observe(map[string]Observation{
		"reviewer": {Now: base.Add(2 * time.Minute), BudgetExceeded: false, HeadroomPct: 80},
	})
	if len(got) != 1 || got[0].Lane != "reviewer" {
		t.Fatalf("verdicts = %+v, want only reviewer", got)
	}
	if len(m.lanes) != 1 {
		t.Fatalf("monitor still tracks %d lanes, want only reviewer", len(m.lanes))
	}
}

// TestObserveSortsByLane: the verdict order is deterministic so two builds
// of the same state serialize identically.
func TestObserveSortsByLane(t *testing.T) {
	m := NewMonitor()
	got := m.Observe(map[string]Observation{
		"scanner":     {Now: base, HeadroomPct: 80},
		"adjudicator": {Now: base, HeadroomPct: 80},
		"reviewer":    {Now: base, HeadroomPct: 80},
	})
	want := []string{"adjudicator", "reviewer", "scanner"}
	if len(got) != len(want) {
		t.Fatalf("verdicts = %d, want %d", len(got), len(want))
	}
	for i, lane := range want {
		if got[i].Lane != lane {
			t.Fatalf("verdict %d = %s, want %s", i, got[i].Lane, lane)
		}
	}
}

// TestNilMonitorIsInert: a nil monitor (a server built without one) answers
// nothing rather than panicking on the status path.
func TestNilMonitorIsInert(t *testing.T) {
	var m *Monitor
	if got := m.Observe(obs(base, true, 5)); got != nil {
		t.Fatalf("nil monitor observed: %+v", got)
	}
	got, p := m.Evaluate(obs(base, true, 5))
	if got != nil || p != nil {
		t.Fatalf("nil monitor evaluated: %+v, %+v", got, p)
	}
	m.Commit(p) // must not panic
}

// TestEvaluateWithoutCommitDoesNotAdvance: a cycle that is evaluated but
// never committed (a status build dropped as stale) leaves the latch where
// it was, so two dropped builds cannot latch a lane between them.
func TestEvaluateWithoutCommitDoesNotAdvance(t *testing.T) {
	m := NewMonitor()
	m.Observe(obs(base, true, 80))
	got, _ := m.Evaluate(obs(base.Add(time.Minute), true, 80))
	if got[0].State != StateDegraded {
		t.Fatalf("evaluated verdict = %+v, want the latch Observe would report", got[0])
	}
	// Dropped: the next committed cycle is only the second degraded one.
	if s := m.Observe(obs(base.Add(2*time.Minute), false, 80))[0]; s.State != StateHealthy {
		t.Fatalf("uncommitted evaluation advanced the latch: %+v", s)
	}
}

// TestCommitRefusesAnOutdatedPending: a Pending folded before another cycle
// committed is ignored rather than rolling the newer cycle back.
func TestCommitRefusesAnOutdatedPending(t *testing.T) {
	m := NewMonitor()
	_, older := m.Evaluate(obs(base, true, 80))
	m.Observe(obs(base, true, 80))
	m.Observe(obs(base.Add(time.Minute), true, 80)) // latched
	m.Commit(older)
	if s := m.lanes["reviewer"].status; s.State != StateDegraded {
		t.Fatalf("outdated pending rolled the latch back: %+v", s)
	}
}

// TestZeroNowLeavesSinceZero: the package reads no ambient clock, so an
// observation without a time records a zero Since rather than inventing one.
func TestZeroNowLeavesSinceZero(t *testing.T) {
	m := NewMonitor()
	m.Observe(obs(time.Time{}, true, 80))
	if s := m.Observe(obs(time.Time{}, true, 80))[0]; s.State != StateDegraded || !s.Since.IsZero() {
		t.Fatalf("zero-time latch = %+v, want degraded with zero since", s)
	}
}

// TestDegradedObservation_LivenessAndRelayOffline verifies the widened latch
// inputs (#29386): crashed/failed/stopped agents, needs-login agents, and
// offline relay-run agents all degrade with a named reason, while unknown
// liveness (LivenessKnown=false) is never a verdict.
func TestDegradedObservation_LivenessAndRelayOffline(t *testing.T) {
	cases := []struct {
		name       string
		obs        Observation
		want       bool
		wantReason string
	}{
		{
			name:       "unknown liveness never degrades",
			obs:        Observation{Now: base, HeadroomPct: UnknownHeadroomPct, LivenessKnown: false, NativeHealthy: false, NeedsLogin: true, RelayOffline: true},
			want:       false,
			wantReason: "",
		},
		{
			name:       "healthy native agent stays healthy",
			obs:        Observation{Now: base, HeadroomPct: 80, LivenessKnown: true, NativeHealthy: true},
			want:       false,
			wantReason: "",
		},
		{
			name:       "stopped/crashed/failed native agent degrades",
			obs:        Observation{Now: base, HeadroomPct: 80, LivenessKnown: true, NativeHealthy: false},
			want:       true,
			wantReason: ReasonAgentUnavailable,
		},
		{
			name:       "needs-login native agent degrades with login reason",
			obs:        Observation{Now: base, HeadroomPct: 80, LivenessKnown: true, NativeHealthy: false, NeedsLogin: true},
			want:       true,
			wantReason: ReasonAgentNeedsLogin,
		},
		{
			name:       "offline relay-run agent degrades with relay-offline reason",
			obs:        Observation{Now: base, HeadroomPct: 80, LivenessKnown: true, NativeHealthy: false, RelayOffline: true},
			want:       true,
			wantReason: ReasonRelayOffline,
		},
		{
			name:       "provider guard takes precedence over liveness",
			obs:        Observation{Now: base, BudgetExceeded: true, HeadroomPct: 80, LivenessKnown: true, NativeHealthy: false, NeedsLogin: true},
			want:       true,
			wantReason: ReasonProviderBudget,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := DegradedObservation(tc.obs)
			if got != tc.want || reason != tc.wantReason {
				t.Fatalf("DegradedObservation(%+v) = (%v, %q), want (%v, %q)", tc.obs, got, reason, tc.want, tc.wantReason)
			}
		})
	}
}

// TestLivenessHysteresis verifies two-cycle latch and two-cycle recovery for
// agent-liveness unavailability, matching the provider-guard hysteresis.
func TestLivenessHysteresis(t *testing.T) {
	m := NewMonitor()
	down := map[string]Observation{"reviewer": {Now: base, HeadroomPct: 80, LivenessKnown: true, NativeHealthy: false, NeedsLogin: true}}
	if s := m.Observe(down)[0]; s.State != StateHealthy {
		t.Fatalf("single unavailable cycle latched: %+v", s)
	}
	down["reviewer"] = Observation{Now: base.Add(time.Minute), HeadroomPct: 80, LivenessKnown: true, NativeHealthy: false, NeedsLogin: true}
	got := m.Observe(down)[0]
	if got.State != StateDegraded || got.Reason != ReasonAgentNeedsLogin {
		t.Fatalf("second unavailable cycle = %+v, want degraded/%s", got, ReasonAgentNeedsLogin)
	}
	up := map[string]Observation{"reviewer": {Now: base.Add(2 * time.Minute), HeadroomPct: 80, LivenessKnown: true, NativeHealthy: true}}
	if s := m.Observe(up)[0]; s.State != StateDegraded {
		t.Fatalf("single healthy cycle recovered: %+v", s)
	}
	up["reviewer"] = Observation{Now: base.Add(3 * time.Minute), HeadroomPct: 80, LivenessKnown: true, NativeHealthy: true}
	if s := m.Observe(up)[0]; s.State != StateHealthy || s.Reason != "" {
		t.Fatalf("second healthy cycle = %+v, want healthy", s)
	}
}
