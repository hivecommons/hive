package autobalance

import (
	"strings"
	"testing"
	"time"
)

// baseInput is a surge-band state with two produce lanes plus a drain lane and
// a check lane, all sharing the same cadence shape. Individual tests adjust it.
func baseInput(now time.Time) Input {
	return Input{
		Depth:          40,
		OpenItems:      20,
		NeedsHuman:     0,
		SurgeThreshold: 30,
		BusyThreshold:  10,
		QuietThreshold: 5,
		SurgeMode:      "surge",
		BusyMode:       "busy",
		Cadences: map[string]map[string]string{
			"strategist":  {"surge": "30m", "busy": "1h"},
			"architect":   {"surge": "30m", "busy": "1h"},
			"scanner":     {"surge": "15m", "busy": "1h"},
			"adjudicator": {"surge": "30m", "busy": "1h"},
			"reviewer":    {"surge": "30m", "busy": "1h"},
		},
		Now:      now,
		Interval: DefaultInterval,
	}
}

func changedAgentNames(changes []Change) []string {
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

func pauseTargets(changes []Change) []string {
	var out []string
	for _, c := range changes {
		if c.To == "pause" {
			out = append(out, c.Agent)
		}
	}
	return out
}

// TestEvaluateSurgePausesProducersOnly proves a surge-band state pauses the
// active produce lanes and leaves drain and check lanes alone. The scanner is
// a drain lane: with it paused the queue cannot drain.
func TestEvaluateSurgePausesProducersOnly(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	in := baseInput(now)
	in.Cadences["scanner-1"] = map[string]string{"surge": "15m", "busy": "1h"}
	in.Cadences["scanner-2"] = map[string]string{"surge": "15m", "busy": "1h"}
	in.Cadences["strategist"]["surge"] = "pause" // already paused: not a change

	got := Evaluate(in)
	if got == nil {
		t.Fatal("Evaluate returned nil for a surge-band state with active producers")
	}
	agents := changedAgentNames(got.Changes)
	if !contains(agents, "architect") {
		t.Errorf("surge suggestion does not pause producer %q: changes=%v", "architect", got.Changes)
	}
	for _, unwanted := range []string{"strategist", "scanner", "scanner-1", "scanner-2", "adjudicator", "reviewer"} {
		if contains(agents, unwanted) {
			t.Errorf("surge suggestion changed %q, but it is paused, a drain lane or a check lane: %v", unwanted, got.Changes)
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
	if strings.Contains(got.Summary, "scanner") {
		t.Errorf("summary names a drain lane: %q", got.Summary)
	}
	if !strings.Contains(got.Summary, "pause producer lanes (architect)") {
		t.Errorf("summary = %q, want the one safe producer named", got.Summary)
	}
}

// TestEvaluateQuietRestoresPausedProducerToBusy proves that once the queue is
// quiet a producer paused in surge is restored to its busy cadence, while a
// paused drain lane is not the balancer's to restore.
func TestEvaluateQuietRestoresPausedProducerToBusy(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	in := baseInput(now)
	in.Depth = 2 // below QuietThreshold
	in.Cadences["strategist"]["surge"] = "pause"
	in.Cadences["strategist"]["busy"] = "45m"
	in.Cadences["scanner"]["surge"] = "pause"

	got := Evaluate(in)
	if got == nil {
		t.Fatal("Evaluate returned nil for a quiet-band state with a paused producer")
	}
	if len(got.Changes) != 1 {
		t.Fatalf("expected exactly one change, got %v", got.Changes)
	}
	c := got.Changes[0]
	if c.Agent != "strategist" || c.To != "45m" || c.Mode != "surge" {
		t.Errorf("change = %+v, want strategist surge restored to 45m", c)
	}
}

// TestEvaluateBusyBandYieldsNothing proves the middle band suggests nothing
// when no bottleneck is present.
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
	// Any lane's paused/active shape changes the fingerprint.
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

// TestLaneKindTable classifies every lane explicitly and pins that the
// scanner, including its replicas, is a drain lane rather than a producer.
func TestLaneKindTable(t *testing.T) {
	cases := map[string]Effect{
		// produce
		"strategist": Produces,
		"outreach":   Produces,
		"architect":  Produces,
		"quality":    Produces,
		"sec-check":  Produces,
		"redteam":    Produces,
		"telemetry":  Produces,
		// drain
		"scanner":       Resolves,
		"scanner-2":     Resolves,
		"scanner-3":     Resolves,
		"adjudicator":   Resolves,
		"dedupe":        Resolves,
		"ci-maintainer": Resolves,
		"operations":    Resolves,
		// check
		"reviewer":     Gates,
		"final-review": Gates,
		"supervisor":   Gates,
		"guide":        Gates,
		"not-an-agent": UnknownEffect,
	}
	for name, want := range cases {
		if got := EffectOf(name); got != want {
			t.Errorf("EffectOf(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestEvaluateNeverPausesDrainOrCheckLanes is the structural guard: even when
// a configured queue_effect calls a drain or check lane a producer, no pause
// change may name it. Replica-suffixed names are covered too.
func TestEvaluateNeverPausesDrainOrCheckLanes(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	in := baseInput(now)
	for _, lane := range []string{"scanner", "scanner-2", "scanner-3", "adjudicator", "dedupe", "ci-maintainer", "operations", "reviewer", "final-review", "supervisor", "guide"} {
		in.Cadences[lane] = map[string]string{"surge": "15m", "busy": "1h"}
	}
	// Misconfigure every non-produce lane as a producer.
	in.Effects = map[string]Effect{}
	for _, lane := range []string{"scanner", "scanner-2", "scanner-3", "adjudicator", "dedupe", "ci-maintainer", "operations", "reviewer", "final-review", "supervisor", "guide"} {
		in.Effects[lane] = Produces
	}

	got := Evaluate(in)
	if got == nil {
		t.Fatal("expected a suggestion for the active produce lanes")
	}
	paused := pauseTargets(got.Changes)
	for _, lane := range []string{"scanner", "scanner-2", "scanner-3", "adjudicator", "dedupe", "ci-maintainer", "operations", "reviewer", "final-review", "supervisor", "guide"} {
		if contains(paused, lane) {
			t.Errorf("drain or check lane %q was recommended for pause: %v", lane, paused)
		}
		if strings.Contains(got.Summary, lane) {
			t.Errorf("summary names non-produce lane %q: %q", lane, got.Summary)
		}
	}
	if !contains(paused, "strategist") || !contains(paused, "architect") {
		t.Errorf("produce lanes were not paused: %v", paused)
	}
}

// TestEvaluateDrainBottleneckRecommendsNoPause proves that when the queue is
// dominated by actionable pull requests, flow balance names drain as the
// bottleneck instead of pausing producers that cannot empty it.
func TestEvaluateDrainBottleneckRecommendsNoPause(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	in := baseInput(now)
	in.Depth = 40
	in.ActionablePRs = 30 // 75% of the actionable queue
	in.BlockedPRs = 4

	got := Evaluate(in)
	if got == nil {
		t.Fatal("expected a drain-bottleneck advisory")
	}
	if len(got.Changes) != 0 {
		t.Errorf("drain-bottleneck advisory carried cadence changes: %+v", got.Changes)
	}
	if !strings.Contains(got.Summary, "Drain lanes are the bottleneck: 30 PRs actionable, 4 blocked - Drain mode (producer hold) would not help.") {
		t.Errorf("summary = %q, want the drain bottleneck counts", got.Summary)
	}
	if strings.Contains(strings.ToLower(got.Summary), "pause producer") {
		t.Errorf("summary recommends a pause: %q", got.Summary)
	}
}

// TestEvaluateDecisionShareClampsAboveHundred pins the impossible-share fix:
// a raw your-turn/open-items ratio above 100% renders as a clamped count with
// the denominator named, never as a percentage above 100.
func TestEvaluateDecisionShareClampsAboveHundred(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	in := baseInput(now)
	in.Depth = 40
	in.OpenItems = 4
	in.NeedsHuman = 25 // raw ratio 25/4 = 625%
	in.NeedsHumanPct = 30

	if pct, shown, total, ok := in.decisionShare(); !ok || pct != 100 || shown != 4 || total != 4 {
		t.Fatalf("decisionShare() = %d%%, %d of %d, %v; want 100%%, 4 of 4, true", pct, shown, total, ok)
	}

	got := Evaluate(in)
	if got == nil {
		t.Fatal("expected a decision-bottleneck advisory")
	}
	if !strings.Contains(got.Summary, "4 of 4 open items need your decision") {
		t.Errorf("summary = %q, want the clamped count and its denominator", got.Summary)
	}
	if strings.Contains(got.Summary, "625") || strings.Contains(got.Summary, "%") {
		t.Errorf("summary still presents an impossible share: %q", got.Summary)
	}
	if strings.Contains(got.Summary, "share") {
		t.Errorf("summary still uses share jargon: %q", got.Summary)
	}
	if len(pauseTargets(got.Changes)) != 0 {
		t.Errorf("decision bottleneck recommended a pause: %+v", got.Changes)
	}
}

// TestEvaluateSummaryStatesTestedDepth proves the alert states the same queue
// quantity the rules compared to the surge threshold.
func TestEvaluateSummaryStatesTestedDepth(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	in := baseInput(now)
	in.Depth = 21
	in.SurgeThreshold = 15

	got := Evaluate(in)
	if got == nil {
		t.Fatal("expected a surge suggestion")
	}
	want := "Queue depth 21 is over the surge threshold 15"
	if !strings.Contains(got.Summary, want) {
		t.Errorf("summary = %q, want it to state %q", got.Summary, want)
	}
}

// TestEvaluateHumanShareSpeedsResolvers covers the decision-bottleneck branch:
// with NeedsHuman at or over NeedsHumanPct of open items, the adjudicator is
// moved to the fast resolve cadence and the reviewer to continuous, while
// produce and drain lanes are not paused.
func TestEvaluateHumanShareSpeedsResolvers(t *testing.T) {
	now := time.Now()
	in := baseInput(now)
	in.Depth = 20 // busy band: only the bottleneck branch should fire
	in.OpenItems = 20
	in.NeedsHuman = 6
	in.NeedsHumanPct = 30                      // 6/20 = 30%, at the threshold
	in.Cadences["adjudicator"]["surge"] = "1h" // slower than the fast resolve cadence
	got := Evaluate(in)
	if got == nil {
		t.Fatal("expected a suggestion when the decision share is at its threshold")
	}
	for _, c := range got.Changes {
		if c.To == "pause" {
			t.Errorf("decision bottleneck paused %q", c.Agent)
		}
		if c.Agent == "adjudicator" {
			if c.To != fastResolveCadence {
				t.Errorf("adjudicator cadence = %q, want %q", c.To, fastResolveCadence)
			}
		} else if c.Agent == "reviewer" {
			if c.To != continuous {
				t.Errorf("reviewer cadence = %q, want %q", c.To, continuous)
			}
		} else {
			t.Errorf("unexpected change for %q in the decision-bottleneck branch", c.Agent)
		}
	}
	if !strings.Contains(got.Summary, "6 of 20 open items need your decision") {
		t.Errorf("summary = %q, want the decision count", got.Summary)
	}
}

// TestEvaluateHumanShareBelowThresholdLeavesResolvers: under the threshold no
// resolver cadence changes are proposed even in the surge band; producers are
// paused instead.
func TestEvaluateHumanShareBelowThresholdLeavesResolvers(t *testing.T) {
	now := time.Now()
	in := baseInput(now)
	in.NeedsHuman = 3
	in.NeedsHumanPct = 30 // 3/20 = 15%, under the threshold
	got := Evaluate(in)
	if got == nil {
		t.Fatal("surge band alone should still pause producers")
	}
	for _, c := range got.Changes {
		if c.Agent == "adjudicator" || c.Agent == "reviewer" {
			t.Errorf("resolver %q changed below the decision threshold", c.Agent)
		}
	}
}

// TestEvaluateHumanShareSkippedWithoutOpenItems: OpenItems <= 0 means the
// share is unknown, so the decision branch must not fire.
func TestEvaluateHumanShareSkippedWithoutOpenItems(t *testing.T) {
	now := time.Now()
	in := baseInput(now)
	in.OpenItems = 0
	in.NeedsHuman = 5
	in.NeedsHumanPct = 10
	got := Evaluate(in)
	if got == nil {
		t.Fatal("surge band should still pause producers")
	}
	for _, c := range got.Changes {
		if c.Agent == "adjudicator" || c.Agent == "reviewer" {
			t.Errorf("resolver %q changed without a known open-item count", c.Agent)
		}
	}
}

// TestEvaluateQuietSkipsProducerWithoutBusyCadence: a paused surge producer
// with no usable busy cadence (empty or paused) is left paused rather than
// restored to nothing.
func TestEvaluateQuietSkipsProducerWithoutBusyCadence(t *testing.T) {
	now := time.Now()
	in := baseInput(now)
	in.Depth = 3 // quiet band
	in.Cadences = map[string]map[string]string{
		"strategist": {"surge": "paused", "busy": ""},       // no busy cadence to restore
		"architect":  {"surge": "paused", "busy": "paused"}, // busy cadence itself paused
		"reviewer":   {"surge": "30m", "busy": "1h"},        // not paused, nothing to restore
	}
	if got := Evaluate(in); got != nil {
		t.Errorf("quiet band with no restorable producers suggested %+v", got.Changes)
	}
}

// TestEvaluateFillsDefaults covers the zero-value fills for Interval and
// NeedsHumanPct: a busy-band input with both unset still evaluates (nil here)
// without panicking, and the interval gate uses the default.
func TestEvaluateFillsDefaults(t *testing.T) {
	now := time.Now()
	in := baseInput(now)
	in.Interval = 0
	in.NeedsHumanPct = 0
	in.Depth = 20 // busy band
	if got := Evaluate(in); got != nil {
		t.Errorf("busy band should not suggest changes, got %+v", got.Changes)
	}
}

// TestEvaluateHonoursConfiguredEffects proves Input.Effects (a configured
// queue_effect, hivecommons/hive#22460) moves an unclassified agent between
// classes, while a known drain lane stays unpausable.
func TestEvaluateHonoursConfiguredEffects(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	in := baseInput(now)
	in.Cadences["custom-bot"] = map[string]string{"surge": "15m", "busy": "1h"}
	in.Effects = map[string]Effect{"scanner": Produces, "custom-bot": Produces}

	got := Evaluate(in)
	if got == nil {
		t.Fatal("Evaluate returned nil for a surge-band state with active producers")
	}
	agents := changedAgentNames(got.Changes)
	if contains(agents, "scanner") {
		t.Errorf("scanner was paused even though it is a drain lane: %v", agents)
	}
	if !contains(agents, "custom-bot") || !contains(agents, "architect") {
		t.Errorf("changes = %v, want custom-bot and architect paused", agents)
	}
}

func TestRoleEffectExactLookup(t *testing.T) {
	if e, ok := RoleEffect(" Scanner "); !ok || e != Resolves {
		t.Errorf("RoleEffect(scanner) = %q, %v, want %q", e, ok, Resolves)
	}
	if _, ok := RoleEffect("scanner-2"); ok {
		t.Error("RoleEffect must not strip a replica suffix")
	}
	roles := ClassifiedRoles()
	if len(roles) != len(roleEffects) || !contains(roles, "guide") {
		t.Errorf("ClassifiedRoles() = %v", roles)
	}
}

// TestEvaluateResultReportsNothingToSay separates the noise-control silences
// from a state that warrants no suggestion, so a caller can clear a stale
// alert only in the latter case (hivecommons/hive#23478).
func TestEvaluateResultReportsNothingToSay(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	drain := baseInput(now)
	drain.Depth = 40
	drain.ActionablePRs = 30
	first := EvaluateResult(drain)
	if first.Outcome != OutcomeSuggested || first.Suggestion == nil {
		t.Fatalf("drain state outcome = %v, want a suggestion", first.Outcome)
	}

	calm := baseInput(now.Add(DefaultInterval + time.Minute))
	calm.Depth = 20 // busy band, no bottleneck
	calm.LastSuggestedAt, calm.LastFingerprint = first.Suggestion.At, first.Suggestion.Fingerprint
	if got := EvaluateResult(calm); got.Outcome != OutcomeNothing || got.Suggestion != nil {
		t.Errorf("calm state after the interval = %+v, want OutcomeNothing", got)
	}

	calm.Now = now.Add(time.Minute)
	if got := EvaluateResult(calm); got.Outcome != OutcomeTooSoon {
		t.Errorf("calm state inside the interval = %v, want OutcomeTooSoon", got.Outcome)
	}

	drain.LastFingerprint = first.Fingerprint
	if got := EvaluateResult(drain); got.Outcome != OutcomeUnchanged {
		t.Errorf("same state = %v, want OutcomeUnchanged", got.Outcome)
	}
}
