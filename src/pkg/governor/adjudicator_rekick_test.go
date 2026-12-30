package governor

import (
	"log/slog"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// These tests pin #28822 on the governor side: the in-pod adjudicator's
// cadence is due when its lane has work waiting, and only then. A scheduled
// kick that finds nothing to adjudicate is already skipped (#11046); what the
// re-kick adds is the other direction — a queue that fills between two
// cadence intervals no longer waits out an interval set for quiet hours.

func rekickTestGovernor(now *time.Time) *Governor {
	g := New(config.GovernorConfig{Modes: map[string]config.ModeConfig{
		"idle": {Cadences: map[string]config.Cadence{"adjudicator": "6h"}},
	}}, map[string]config.AgentConfig{
		"adjudicator": {Backend: "claude", Enabled: true},
	}, slog.Default())
	g.now = func() time.Time { return *now }
	return g
}

// TestAdjudicatorWorkRekickDueWhenLaneWaits: with rows waiting, the cadence
// is due adjudicatorRekickDelay after the last kick, far inside the 6h
// interval; with nothing waiting the interval holds; and the re-kick repeats
// while work keeps waiting (each delivered kick re-arms the delay), so a deep
// backlog is worked at one turn per delay instead of one per interval.
func TestAdjudicatorWorkRekickDueWhenLaneWaits(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	g := rekickTestGovernor(&now)

	if !contains(g.Evaluate(0, 0, 0, 0), "adjudicator") {
		t.Fatal("never-kicked agent must be due")
	}
	g.RecordKick("adjudicator")
	kickAt := now

	// Work waits, but inside the delay: not yet.
	g.SetAdjudicatorLaneWaiting(map[string]int{"adjudicator": 4})
	now = kickAt.Add(adjudicatorRekickDelay - time.Minute)
	if contains(g.Evaluate(0, 0, 0, 0), "adjudicator") {
		t.Fatal("re-kick fired before adjudicatorRekickDelay elapsed")
	}

	// Past the delay, far inside the 6h cadence: due.
	now = kickAt.Add(adjudicatorRekickDelay + time.Second)
	if !contains(g.Evaluate(0, 0, 0, 0), "adjudicator") {
		t.Fatal("a lane with work waiting must make the cadence due instead of waiting out the 6h interval (#28822)")
	}

	// The re-kick repeats while work keeps waiting: one turn per delay, and
	// not twice inside one window.
	g.RecordKick("adjudicator")
	secondKickAt := now
	now = secondKickAt.Add(adjudicatorRekickDelay - time.Minute)
	if contains(g.Evaluate(0, 0, 0, 0), "adjudicator") {
		t.Fatal("re-kick fired twice inside one delay window")
	}
	now = secondKickAt.Add(adjudicatorRekickDelay + time.Minute)
	if !contains(g.Evaluate(0, 0, 0, 0), "adjudicator") {
		t.Fatal("a lane that still has work waiting must re-kick after the delay")
	}

	// The work is done: the cadence goes quiet until the interval elapses.
	g.SetAdjudicatorLaneWaiting(nil)
	g.RecordKick("adjudicator")
	lastKickAt := now
	now = lastKickAt.Add(adjudicatorRekickDelay + time.Hour)
	if contains(g.Evaluate(0, 0, 0, 0), "adjudicator") {
		t.Fatal("re-kick fired with the lane empty")
	}
	now = lastKickAt.Add(6*time.Hour + time.Minute)
	if !contains(g.Evaluate(0, 0, 0, 0), "adjudicator") {
		t.Fatal("the normal cadence must still fire")
	}
}

// TestAdjudicatorWorkRekickOnlyForLaneAgents: rows waiting for one agent say
// nothing about another, and an agent the map does not name is never re-kicked
// early — only a kick that routes to the adjudication lane is fed to the
// governor (main's adjudicatorLaneWaiting leaves the rest out).
func TestAdjudicatorWorkRekickOnlyForLaneAgents(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	g := New(config.GovernorConfig{Modes: map[string]config.ModeConfig{
		"idle": {Cadences: map[string]config.Cadence{
			"adjudicator": "6h",
			"quality":     "6h",
		}},
	}}, map[string]config.AgentConfig{
		"adjudicator": {Backend: "claude", Enabled: true},
		"quality":     {Backend: "claude", Enabled: true},
	}, slog.Default())
	g.now = func() time.Time { return now }
	g.Evaluate(0, 0, 0, 0)
	g.RecordKick("adjudicator")
	g.RecordKick("quality")

	g.SetAdjudicatorLaneWaiting(map[string]int{"adjudicator": 3})
	now = now.Add(adjudicatorRekickDelay + time.Minute)
	due := g.Evaluate(0, 0, 0, 0)
	if !contains(due, "adjudicator") {
		t.Fatal("the adjudicator with rows waiting must be due")
	}
	if contains(due, "quality") {
		t.Fatal("an agent whose lane has nothing waiting was re-kicked early")
	}
}

// TestAdjudicatorWorkRekickHeldByBudget: the re-kick sits after the budget
// gate in the cadence loop, so an exhausted weekly budget suppresses it like
// any other kick.
func TestAdjudicatorWorkRekickHeldByBudget(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	g := rekickTestGovernor(&now)
	g.Evaluate(0, 0, 0, 0)
	g.RecordKick("adjudicator")

	g.SetAdjudicatorLaneWaiting(map[string]int{"adjudicator": 3})
	g.SetBudgetLimit(1000)
	g.SeedBudget(1000, map[string]int64{"adjudicator": 1000}, nil, now)
	now = now.Add(adjudicatorRekickDelay + time.Minute)
	if contains(g.Evaluate(0, 0, 0, 0), "adjudicator") {
		t.Fatal("a work re-kick fired with the weekly budget exhausted")
	}
}
