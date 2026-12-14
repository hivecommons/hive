package governor

import (
	"encoding/json"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func TestBoostReplicasExpiresWithoutChangingConfig(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	cfg := config.GovernorConfig{Modes: map[string]config.ModeConfig{
		"idle": {Cadences: map[string]config.Cadence{"scanner": "6h", "reviewer": "6h"}},
	}}
	agents := map[string]config.AgentConfig{
		"scanner":   {Role: "scanner", Enabled: true, ReplicaIndex: 1, ReplicaCount: 2},
		"scanner-2": {Role: "scanner", Enabled: true, ReplicaOf: "scanner", ReplicaIndex: 2, ReplicaCount: 2},
		"reviewer":  {Role: "reviewer", Enabled: true},
	}
	before, err := json.Marshal(struct {
		Config config.GovernorConfig
		Agents map[string]config.AgentConfig
	}{cfg, agents})
	if err != nil {
		t.Fatal(err)
	}
	g := New(cfg, agents, slog.Default())
	g.now = func() time.Time { return now }
	g.Evaluate(1, 0, 0, 0)
	g.RecordKick("scanner")
	g.RecordKick("scanner-2")
	g.RecordKick("reviewer")
	for _, name := range []string{"scanner", "scanner-2", "reviewer"} {
		g.RecordKickOutcome(name, KickOutcomeEnded, "done", now, now)
	}
	boost, err := g.StartBoost(2*time.Hour, []string{"scanner"}, false, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if !boost.ExpiresAt.Equal(now.Add(2 * time.Hour)) {
		t.Fatalf("expiry = %v", boost.ExpiresAt)
	}
	g.Evaluate(1, 0, 0, 0)
	now = now.Add(2 * time.Minute)
	due := g.Evaluate(1, 0, 0, 0)
	for _, name := range []string{"scanner", "scanner-2"} {
		found := false
		for _, got := range due {
			if got == name {
				found = true
			}
		}
		if !found {
			t.Errorf("boosted replica %s not due: %v", name, due)
		}
	}
	for _, name := range due {
		if name == "reviewer" {
			t.Errorf("unselected reviewer due: %v", due)
		}
	}
	now = boost.ExpiresAt
	g.Evaluate(1, 0, 0, 0)
	if g.GetState().Boost != nil {
		t.Fatal("boost remains active at expiry")
	}
	for _, name := range g.Evaluate(1, 0, 0, 0) {
		if name == "scanner" || name == "scanner-2" {
			t.Errorf("replica %s remains continuous after expiry", name)
		}
	}
	after, err := json.Marshal(struct {
		Config config.GovernorConfig
		Agents map[string]config.AgentConfig
	}{cfg, agents})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("boost changed configuration: before %s after %s", before, after)
	}
}

func TestBoostDurationBoundsAndRestart(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	makeGovernor := func() *Governor {
		g := New(config.GovernorConfig{Modes: map[string]config.ModeConfig{"idle": {Cadences: map[string]config.Cadence{"scanner": "1h"}}}}, map[string]config.AgentConfig{"scanner": {Role: "scanner", Enabled: true}}, slog.Default())
		g.now = func() time.Time { return now }
		return g
	}
	for _, duration := range []time.Duration{time.Hour - time.Nanosecond, 72*time.Hour + time.Nanosecond, -time.Hour} {
		if _, err := makeGovernor().StartBoost(duration, nil, false, "tester"); err == nil {
			t.Errorf("duration %v accepted", duration)
		}
	}
	for _, duration := range []time.Duration{0, time.Hour, 72 * time.Hour} {
		g := makeGovernor()
		state, err := g.StartBoost(duration, nil, false, "tester")
		if err != nil {
			t.Fatalf("duration %v: %v", duration, err)
		}
		want := duration
		if want == 0 {
			want = 24 * time.Hour
		}
		if !state.ExpiresAt.Equal(now.Add(want)) {
			t.Errorf("duration %v: expiry %v", duration, state.ExpiresAt)
		}
	}
	g := makeGovernor()
	state, err := g.StartBoost(2*time.Hour, []string{"scanner"}, false, "tester")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(g.GetState().Boost)
	if err != nil {
		t.Fatal(err)
	}
	var restored BoostState
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	restarted := makeGovernor()
	restarted.SeedBoost(&restored)
	if got := restarted.GetState().Boost; got == nil || !got.ExpiresAt.Equal(state.ExpiresAt) {
		t.Fatalf("restored boost = %+v, want expiry %v", got, state.ExpiresAt)
	}
	now = state.ExpiresAt
	restarted.Evaluate(1, 0, 0, 0)
	if restarted.GetState().Boost != nil {
		t.Fatal("restored boost did not expire")
	}
}
