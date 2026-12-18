package governor

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// boostStopHarness is a governor with one scanner and one reviewer, a clock
// the test moves, and the boost events the governor emitted.
type boostStopHarness struct {
	g      *Governor
	now    time.Time
	events []BoostEvent
}

func newBoostStopHarness(t *testing.T) *boostStopHarness {
	t.Helper()
	h := &boostStopHarness{now: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)}
	cfg, agents := standardConfig("scanner", "reviewer")
	agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true}
	agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true}
	h.g = New(cfg, agents, testLogger())
	h.g.now = func() time.Time { return h.now }
	h.g.SetBoostObserver(func(ev BoostEvent) { h.events = append(h.events, ev) })
	// Past the first evaluation, so the queue counts are trusted.
	h.g.Evaluate(1, 0, 0, 0)
	return h
}

func (h *boostStopHarness) lastKind(t *testing.T) BoostEventKind {
	t.Helper()
	if len(h.events) == 0 {
		t.Fatal("no boost event emitted")
	}
	return h.events[len(h.events)-1].Kind
}

func TestBoostEndsWhenQueueEmpty(t *testing.T) {
	h := newBoostStopHarness(t)
	if _, err := h.g.StartBoost(2*time.Hour, nil, false, "alice"); err != nil {
		t.Fatal(err)
	}
	h.g.Evaluate(3, 0, 0, 0)
	if h.g.GetState().Boost == nil {
		t.Fatal("boost ended with issues still queued")
	}
	h.g.Evaluate(0, 4, 0, 0)
	if h.g.GetState().Boost != nil {
		t.Fatal("a scanner boost must end when no issues are queued, whatever PRs are open")
	}
	last := h.events[len(h.events)-1]
	if last.Kind != BoostEventQueueEmpty || last.Boost.StartedBy != "alice" || last.By != "" {
		t.Fatalf("event = %+v", last)
	}
}

func TestBoostKeepsReviewerWhileOnlyPRsQueued(t *testing.T) {
	h := newBoostStopHarness(t)
	if _, err := h.g.StartBoost(2*time.Hour, []string{"reviewer"}, false, "alice"); err != nil {
		t.Fatal(err)
	}
	h.g.Evaluate(0, 2, 0, 0)
	if h.g.GetState().Boost == nil {
		t.Fatal("reviewer boost ended while PRs are queued")
	}
	h.g.Evaluate(0, 0, 0, 0)
	if h.g.GetState().Boost != nil || h.lastKind(t) != BoostEventQueueEmpty {
		t.Fatalf("reviewer boost must end with nothing queued; events %+v", h.events)
	}
}

func TestBoostIgnoresEmptyQueueOnFirstEvaluation(t *testing.T) {
	cfg, agents := standardConfig("scanner")
	agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true}
	g := New(cfg, agents, testLogger())
	if _, err := g.StartBoost(time.Hour, nil, false, "alice"); err != nil {
		t.Fatal(err)
	}
	g.Evaluate(0, 0, 0, 0)
	if g.GetState().Boost == nil {
		t.Fatal("a restored boost must survive the empty queue counts of the first evaluation")
	}
	g.Evaluate(0, 0, 0, 0)
	if g.GetState().Boost != nil {
		t.Fatal("boost must end on the next evaluation with an empty queue")
	}
}

func TestBoostEndsAtContinuousBudgetPct(t *testing.T) {
	h := newBoostStopHarness(t)
	h.g.SetBudgetLimit(1000)
	if _, err := h.g.StartBoost(2*time.Hour, nil, false, "alice"); err != nil {
		t.Fatal(err)
	}
	h.g.SeedBudget(799, nil, nil, h.now)
	h.g.Evaluate(3, 0, 0, 0)
	if h.g.GetState().Boost == nil {
		t.Fatal("boost ended below continuous_budget_pct (default 80)")
	}
	h.g.SeedBudget(800, nil, nil, h.now)
	h.g.Evaluate(3, 0, 0, 0)
	if h.g.GetState().Boost != nil || h.lastKind(t) != BoostEventBudget {
		t.Fatalf("boost must end at continuous_budget_pct; events %+v", h.events)
	}
}

func TestBoostBudgetPctFollowsEachAgent(t *testing.T) {
	h := newBoostStopHarness(t)
	h.g.agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true, ContinuousBudgetPct: 50}
	h.g.agents["reviewer"] = config.AgentConfig{Role: "reviewer", Enabled: true, ContinuousBudgetPct: 90}
	h.g.SetBudgetLimit(1000)
	if _, err := h.g.StartBoost(2*time.Hour, []string{"scanner", "reviewer"}, false, "alice"); err != nil {
		t.Fatal(err)
	}
	h.g.SeedBudget(600, nil, nil, h.now)
	h.g.Evaluate(3, 3, 0, 0)
	if h.g.GetState().Boost == nil {
		t.Fatal("boost ended while the reviewer is still under its own budget pct")
	}
	h.g.SeedBudget(900, nil, nil, h.now)
	h.g.Evaluate(3, 3, 0, 0)
	if h.g.GetState().Boost != nil {
		t.Fatal("boost must end once every selected agent is over its budget pct")
	}
}

func TestBoostUsesSubscriptionGaugeWithoutTokenBudget(t *testing.T) {
	h := newBoostStopHarness(t)
	used, known := 79.0, true
	h.g.SetBoostUsageGauge(func() (float64, bool) { return used, known })
	if _, err := h.g.StartBoost(2*time.Hour, nil, false, "alice"); err != nil {
		t.Fatal(err)
	}
	h.g.Evaluate(3, 0, 0, 0)
	if h.g.GetState().Boost == nil {
		t.Fatal("boost ended below the gauge threshold")
	}
	used, known = 95, false
	h.g.Evaluate(3, 0, 0, 0)
	if h.g.GetState().Boost == nil {
		t.Fatal("an unreadable gauge must not end the boost")
	}
	known = true
	h.g.Evaluate(3, 0, 0, 0)
	if h.g.GetState().Boost != nil || h.lastKind(t) != BoostEventBudget {
		t.Fatalf("boost must end at the gauge threshold; events %+v", h.events)
	}
}

func TestBoostIgnoresGaugeWhenTokenBudgetSet(t *testing.T) {
	h := newBoostStopHarness(t)
	h.g.SetBoostUsageGauge(func() (float64, bool) { return 99, true })
	h.g.SetBudgetLimit(1000)
	h.g.SeedBudget(10, nil, nil, h.now)
	if _, err := h.g.StartBoost(2*time.Hour, nil, false, "alice"); err != nil {
		t.Fatal(err)
	}
	h.g.Evaluate(3, 0, 0, 0)
	if h.g.GetState().Boost == nil {
		t.Fatal("with governor.budget.total_tokens set the token budget, not the gauge, is the budget")
	}
}

func TestBoostCountsKicksAndReportsStopAndExpiry(t *testing.T) {
	h := newBoostStopHarness(t)
	boost, err := h.g.StartBoost(2*time.Hour, nil, false, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if boost.StartedBy != "alice" || h.lastKind(t) != BoostEventStarted || h.events[0].By != "alice" {
		t.Fatalf("start: boost %+v events %+v", boost, h.events)
	}
	h.g.RecordKick("scanner")
	h.g.RecordKick("scanner")
	h.g.RecordKick("reviewer") // not selected
	if got := h.g.GetState().Boost.IssuesTaken; got != 2 {
		t.Fatalf("IssuesTaken = %d, want 2", got)
	}

	if !h.g.StopBoost("bob") {
		t.Fatal("StopBoost reported no running boost")
	}
	stop := h.events[len(h.events)-1]
	if stop.Kind != BoostEventStopped || stop.By != "bob" || stop.Boost.StartedBy != "alice" || stop.Boost.IssuesTaken != 2 {
		t.Fatalf("stop event = %+v", stop)
	}
	if h.g.StopBoost("bob") {
		t.Fatal("StopBoost of an absent boost must report false")
	}
	if n := len(h.events); n != 2 {
		t.Fatalf("a no-op stop emitted an event: %+v", h.events)
	}

	if _, err := h.g.StartBoost(time.Hour, nil, false, "carol"); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(time.Hour)
	h.g.Evaluate(3, 0, 0, 0)
	exp := h.events[len(h.events)-1]
	if exp.Kind != BoostEventExpired || exp.Boost.StartedBy != "carol" || exp.By != "" {
		t.Fatalf("expiry event = %+v", exp)
	}
}
