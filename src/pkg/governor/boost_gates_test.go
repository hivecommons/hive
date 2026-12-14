package governor

import (
	"errors"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func TestBoostDefaultSelectionAndPauseGates(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	g := New(config.GovernorConfig{Modes: map[string]config.ModeConfig{
		"idle": {Cadences: map[string]config.Cadence{
			"worker": "1h", "disabled": "1h", "paused": "1h", "modepause": "pause", "off": "off", "reviewer": "1h",
		}},
	}}, map[string]config.AgentConfig{
		"worker":    {Role: "scanner", Enabled: true},
		"disabled":  {Role: "scanner"},
		"paused":    {Role: "scanner", Enabled: true, Paused: true},
		"modepause": {Role: "scanner", Enabled: true},
		"off":       {Role: "scanner", Enabled: true},
		"reviewer":  {Role: "reviewer", Enabled: true},
	}, testLogger())
	g.now = func() time.Time { return now }
	if _, err := g.StartBoost(time.Hour, nil, false, "tester"); err != nil {
		t.Fatal(err)
	}
	if !g.BoostSelects("worker") || g.BoostSelects("reviewer") {
		t.Fatal("default boost must select scanner roles, not reviewer roles")
	}
	due := g.Evaluate(1, 0, 0, 0)
	if _, ok := g.GetState().Cadences["off"]; ok {
		t.Error("boost must not add a cadence entry for an off agent")
	}
	if !contains(due, "worker") {
		t.Fatal("eligible scanner was not scheduled")
	}
	for _, name := range []string{"disabled", "paused", "modepause", "off"} {
		if contains(due, name) {
			t.Errorf("boost bypassed %s gate", name)
		}
	}
}

func TestBoostRespectsContinuousBudgetAndBackoff(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	cfg, agents := standardConfig("scanner")
	agents["scanner"] = config.AgentConfig{Role: "scanner", Enabled: true, ContinuousCooldown: time.Minute}
	g := New(cfg, agents, testLogger())
	g.now = func() time.Time { return now }
	if _, err := g.StartBoost(time.Hour, nil, false, "tester"); err != nil {
		t.Fatal(err)
	}
	g.SetBudgetLimit(100)
	g.SeedBudget(100, nil, nil, now)
	if contains(g.Evaluate(1, 0, 0, 0), "scanner") {
		t.Fatal("boost bypassed budget")
	}
	if g.GetState().Boost != nil {
		t.Fatal("boost must end once the budget guard trips")
	}
	g.SeedBudget(0, nil, nil, now)
	if _, err := g.StartBoost(time.Hour, nil, false, "tester"); err != nil {
		t.Fatal(err)
	}
	g.RecordKickFailure("scanner", errors.New("rate limited"), now)
	if contains(g.Evaluate(1, 0, 0, 0), "scanner") {
		t.Fatal("boost bypassed continuous failure backoff")
	}
	now = now.Add(time.Minute)
	if !contains(g.Evaluate(1, 0, 0, 0), "scanner") {
		t.Fatal("boost did not resume after backoff")
	}
}
