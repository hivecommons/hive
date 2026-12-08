package autobalance

import (
	"testing"
	"time"
)

// baseInput is a surge-band state with one producer per class plus a resolver
// and a gate, all sharing the same cadence shape. Individual tests adjust it.
func baseInput(now time.Time) Input {
	return Input{
		Depth:          40,
		OpenIssues:     20,
		NeedsHuman:     0,
		SurgeThreshold: 30,
		BusyThreshold:  10,
		QuietThreshold: 5,
		SurgeMode:      "surge",
		BusyMode:       "busy",
		Cadences: map[string]map[string]string{
			"strategist":  {"surge": "30m", "busy": "1h"},
			"scanner":     {"surge": "15m", "busy": "1h"},
			"adjudicator": {"surge": "30m", "busy": "1h"},
			"reviewer":    {"surge": "30m", "busy": "1h"},
		},
		Now:      now,
		Interval: DefaultInterval,
	}
}

func changeAgents(changes []Change) []string {
	out := make([]string, 0, len(changes))
	for _, c := range changes {
		out = append(out, c.Agent)
	}
	return out
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// TestEvaluateSurgePausesProducersOnly proves that a surge-band state pauses
// every producing agent whose surge cadence is not already paused, and that
// resolvers and gates are left alone.
func TestEvaluateSurgePausesProducersOnly(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	in := baseInput(now)
	in.Cadences["scanner-1"] = map[string]string{"surge": "15m", "busy": "1h"}
	in.Cadences["strategist"]["surge"] = "pause" // already paused: not a change

	got := Evaluate(in)
	if got == nil {
		t.Fatal("Evaluate returned nil for a surge-band state with active producers")
	}
	agents := changeAgents(got.Changes)
	for _, want := range []string{"scanner", "scanner-1"} {
		if !contains(agents, want) {
			t.Errorf("surge suggestion does not pause producer %q: changes=%v", want, got.Changes)
		}
	}
	for _, unwanted := range []string{"strategist", "adjudicator", "reviewer"} {
		if contains(agents, unwanted) {
			t.Errorf("surge suggestion changed %q, but it is paused or not a producer: %v", unwanted, got.Changes)
		}
	}
	for _, c := range got.Changes {
		if c.To != "pause" {
			t.Errorf("change %+v: To=%q, want pause", c, c.To)
		}
		if c.Mode != "surge" {
			t.Errorf("change %+v: Mode=%q, want surge", c, c.Mode)
		}
	}
}

// TestEvaluateQuietRestoresPausedProducerToBusy proves that once the queue is
// quiet a producer paused in surge is restored to its busy cadence, and an
// already-active producer is left alone.
func TestEvaluateQuietRestoresPausedProducerToBusy(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	in := baseInput(now)
	in.Depth = 2 // below QuietThreshold
	in.Cadences["scanner"]["surge"] = "pause"
	in.Cadences["scanner"]["busy"] = "45m"

	got := Evaluate(in)
	if got == nil {
		t.Fatal("Evaluate returned nil for a quiet-band state with a paused producer")
	}
	if len(got.Changes) != 1 {
		t.Fatalf("expected exactly one change, got %v", got.Changes)
	}
	c := got.Changes[0]
	if c.Agent != "scanner" || c.To != "45m" || c.Mode != "surge" {
		t.Errorf("change = %+v, want scanner surge restored to 45m", c)
	}
}

// TestEvaluateBusyBandYieldsNothing proves the middle band suggests nothing.
func TestEvaluateBusyBandYieldsNothing(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	in := baseInput(now)
	in.Depth = 15 // between quiet (5) and surge (30)

	if got := Evaluate(in); got != nil {
		t.Fatalf("busy-band state produced a suggestion: %+v", got)
	}
}

// TestEvaluateFingerprintGatesRepeat proves that unchanged inputs are not
// re-suggested even after the interval has elapsed, while a fingerprint
// change lets the balancer speak again.
func TestEvaluateFingerprintGatesRepeat(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	first := Evaluate(baseInput(now))
	if first == nil {
		t.Fatal("first evaluation yielded no suggestion")
	}

	same := baseInput(now.Add(3 * DefaultInterval))
	same.LastFingerprint = first.Fingerprint
	same.LastSuggestedAt = now
	if got := Evaluate(same); got != nil {
		t.Fatalf("unchanged state re-suggested after the interval: %+v", got)
	}

	changed := baseInput(now.Add(3 * DefaultInterval))
	changed.LastFingerprint = first.Fingerprint
	changed.LastSuggestedAt = now
	// Pausing another producer changes the paused/active fingerprint shape.
	changed.Cadences["scanner"]["surge"] = "pause"
	if got := Evaluate(changed); got == nil {
		t.Fatal("a changed fingerprint did not clear the repeat gate")
	}
}

// TestEvaluateIntervalGatesRepeat proves a changed fingerprint is still held
// back until the minimum interval has elapsed.
func TestEvaluateIntervalGatesRepeat(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	first := Evaluate(baseInput(now))
	if first == nil {
		t.Fatal("first evaluation yielded no suggestion")
	}

	soon := baseInput(now.Add(time.Hour))
	soon.LastFingerprint = first.Fingerprint
	soon.LastSuggestedAt = now
	soon.Cadences["scanner"]["surge"] = "pause" // fingerprint moves, time has not
	if got := Evaluate(soon); got != nil {
		t.Fatalf("suggestion repeated inside the interval: %+v", got)
	}

	later := baseInput(now.Add(DefaultInterval + time.Minute))
	later.LastFingerprint = first.Fingerprint
	later.LastSuggestedAt = now
	later.Cadences["scanner"]["surge"] = "pause"
	if got := Evaluate(later); got == nil {
		t.Fatal("suggestion was not emitted once the interval elapsed and the fingerprint changed")
	}
}

// TestEvaluateSameInputsIdenticalID proves the balancer is deterministic: the
// same state always yields the same suggestion id.
func TestEvaluateSameInputsIdenticalID(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	a := Evaluate(baseInput(now))
	b := Evaluate(baseInput(now))
	if a == nil || b == nil {
		t.Fatalf("expected two suggestions, got %+v and %+v", a, b)
	}
	if a.ID != b.ID {
		t.Fatalf("same inputs produced different ids: %q vs %q", a.ID, b.ID)
	}
	if a.Fingerprint != b.Fingerprint {
		t.Fatalf("same inputs produced different fingerprints: %q vs %q", a.Fingerprint, b.Fingerprint)
	}
}

// TestEffectOfClassifiesReplicasAndUnknowns pins the class map used by both the
// rules and the UI badges.
func TestEffectOfClassifiesReplicasAndUnknowns(t *testing.T) {
	cases := map[string]Effect{
		"scanner":       Produces,
		"scanner-2":     Produces,
		"adjudicator":   Resolves,
		"ci-maintainer": Resolves,
		"reviewer":      Gates,
		"not-an-agent":  UnknownEffect,
	}
	for name, want := range cases {
		if got := EffectOf(name); got != want {
			t.Errorf("EffectOf(%q) = %q, want %q", name, got, want)
		}
	}
}
