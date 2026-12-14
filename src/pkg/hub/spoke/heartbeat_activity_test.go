package spoke

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/cruxtest"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/governor"
)

func activityTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func activityTestConfig() *config.Config {
	return &config.Config{
		AgentRuntimeConfig: config.AgentRuntimeConfig{
			Agents: map[string]config.AgentConfig{
				"scanner": {Backend: "claude", Enabled: true},
			},
		},
		Governor: config.GovernorConfig{
			Modes: map[string]config.ModeConfig{
				"busy": {Cadences: map[string]config.Cadence{"scanner": "1h"}},
			},
		},
	}
}

func TestAgentActivityForRidesPauseProvenance(t *testing.T) {
	cfg := activityTestConfig()
	mgr := cruxtest.NewRuntime(cfg.Agents, activityTestLogger(), crux.ProjectContext{})
	pausedAt := time.Date(2026, 8, 20, 9, 0, 0, 0, time.UTC)
	lastPane := time.Date(2026, 8, 20, 8, 55, 0, 0, time.UTC)
	proc := &crux.Process{
		Paused:         true,
		PausedTrigger:  "dashboard-api",
		PausedReason:   "manual pause",
		PausedBy:       "owner",
		PausedAt:       pausedAt,
		NeedsLogin:     true,
		QuotaExhausted: true,
		LastPaneChange: lastPane,
	}

	act := AgentActivityFor(mgr, cfg, governor.State{}, "busy", "scanner", proc, nil)

	if !act.Paused || act.PausedTrigger != "dashboard-api" || act.PausedReason != "manual pause" ||
		act.PausedBy != "owner" || !act.PausedAt.Equal(pausedAt) {
		t.Errorf("pause provenance did not ride through verbatim: %+v", act)
	}
	if !act.NeedsLogin || !act.QuotaExhausted {
		t.Error("NeedsLogin/QuotaExhausted flags were dropped")
	}
	if !act.LastActivityAt.Equal(lastPane) {
		t.Errorf("LastActivityAt = %v, want %v", act.LastActivityAt, lastPane)
	}
	if !act.StartedAt.IsZero() {
		t.Errorf("StartedAt = %v for a never-started process, want zero", act.StartedAt)
	}
	if act.Backend != "claude" {
		t.Errorf("Backend = %q, want claude", act.Backend)
	}
}

// The hub MCP fleet_health model field (#23448): the spoke reports each
// agent's effective model on the heartbeat, with the same precedence the
// launch path uses — a runtime override wins, then a pinned model, then
// the configured model — and NewAgentSummary carries it onto the wire.
func TestAgentActivityForCarriesEffectiveModel(t *testing.T) {
	cfg := activityTestConfig()
	mgr := cruxtest.NewRuntime(cfg.Agents, activityTestLogger(), crux.ProjectContext{})
	cases := []struct {
		name string
		proc *crux.Process
		want string
	}{
		{"config", &crux.Process{Config: config.AgentConfig{Model: "claude-config-model"}}, "claude-config-model"},
		{"pinned", &crux.Process{Config: config.AgentConfig{Model: "claude-config-model"}, PinnedModel: "claude-pinned-model"}, "claude-pinned-model"},
		{"override wins", &crux.Process{Config: config.AgentConfig{Model: "claude-config-model"}, PinnedModel: "claude-pinned-model", ModelOverride: "claude-override-model"}, "claude-override-model"},
		{"unset", &crux.Process{}, ""},
	}
	for _, tc := range cases {
		act := AgentActivityFor(mgr, cfg, governor.State{}, "busy", "scanner", tc.proc, nil)
		if act.Model != tc.want {
			t.Errorf("%s: Model = %q, want %q", tc.name, act.Model, tc.want)
		}
		if got := NewAgentSummary("scanner", "running", "", act).Model; got != tc.want {
			t.Errorf("%s: summary Model = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestAgentActivityForExpectedActiveHonorsOnDemandPack(t *testing.T) {
	cfg := activityTestConfig()
	mgr := cruxtest.NewRuntime(cfg.Agents, activityTestLogger(), crux.ProjectContext{})
	proc := &crux.Process{}

	scheduled := AgentActivityFor(mgr, cfg, governor.State{}, "busy", "scanner", proc, nil)
	if !scheduled.ExpectedActive || !scheduled.Enabled {
		t.Fatalf("scheduled enabled agent got ExpectedActive=%v Enabled=%v", scheduled.ExpectedActive, scheduled.Enabled)
	}

	packOnDemand := AgentActivityFor(mgr, cfg, governor.State{}, "busy", "scanner", proc, map[string]bool{"scanner": true})
	if packOnDemand.ExpectedActive {
		t.Error("pack-on-demand agent must never report ExpectedActive")
	}

	otherMode := AgentActivityFor(mgr, cfg, governor.State{}, "idle", "scanner", proc, nil)
	if otherMode.ExpectedActive {
		t.Error("agent with no cadence in current mode must not report ExpectedActive")
	}
}

func TestHeartbeatKickInterval(t *testing.T) {
	proc := &crux.Process{}
	govState := governor.State{Cadences: map[string]governor.AgentCadence{
		"quality": {Interval: 2 * time.Hour},
	}}
	if got := HeartbeatKickInterval(govState, "quality", proc, nil); got != 2*time.Hour {
		t.Errorf("HeartbeatKickInterval = %v, want 2h", got)
	}
	govState.Cadences["quality"] = governor.AgentCadence{Interval: 2 * time.Hour, Paused: true}
	if got := HeartbeatKickInterval(govState, "quality", proc, nil); got != 0 {
		t.Errorf("paused cadence interval = %v, want 0", got)
	}
}

func TestScheduledKickGapSpansSlots(t *testing.T) {
	// Weekday 09:00/12:00/15:00 UTC. Last fired Friday 15:00 → next slot is
	// Monday 09:00, so the gap must cover the whole weekend, not 3h.
	cad := governor.AgentCadence{Schedule: config.Cadence(`tod:{"times":["09:00","12:00","15:00"],"tz":"UTC","days":["mon","tue","wed","thu","fri"]}`)}
	if err := cad.Schedule.Validate(); err != nil {
		t.Fatalf("fixture cadence invalid: %v", err)
	}
	fri := time.Date(2026, 11, 13, 15, 0, 0, 0, time.UTC)
	cad.LastOccurrence = fri
	if got := scheduledKickGap(cad, fri, fri.Add(5*time.Hour)); got != 66*time.Hour {
		t.Errorf("weekend gap = %v, want 66h", got)
	}
	// Mid-day slot: 09:00 → 12:00.
	cad.LastOccurrence = time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	if got := scheduledKickGap(cad, time.Time{}, cad.LastOccurrence.Add(time.Hour)); got != 3*time.Hour {
		t.Errorf("intra-day gap = %v, want 3h", got)
	}
	// Never fired: gap runs from now to the first slot.
	cad.LastOccurrence = time.Time{}
	now := time.Date(2026, 11, 11, 7, 0, 0, 0, time.UTC)
	if got := scheduledKickGap(cad, time.Time{}, now); got != 2*time.Hour {
		t.Errorf("unfired gap = %v, want 2h", got)
	}
}

func TestQuotaExhaustedCountsAndReasons(t *testing.T) {
	statuses := map[string]*crux.Process{
		"counted":   {State: crux.StateRunning, QuotaExhausted: true},
		"paused":    {State: crux.StateRunning, QuotaExhausted: true, Paused: true},
		"stopped":   {State: crux.StateStopped, QuotaExhausted: true},
		"has-quota": {State: crux.StateRunning},
	}
	if got := QuotaExhaustedProcessCount(statuses); got != 1 {
		t.Errorf("QuotaExhaustedProcessCount = %d, want 1", got)
	}
	agents := []AgentSummary{
		{Name: "guide", State: "running", QuotaExhausted: true},
		{Name: "scanner", State: "running", QuotaExhausted: true},
		{Name: "paused", State: "paused", Paused: true, QuotaExhausted: true},
		{Name: "supervisor"},
	}
	if got := QuotaExhaustedAgentCount(agents); got != 2 {
		t.Errorf("QuotaExhaustedAgentCount = %d, want 2", got)
	}
	if got := QuotaExhaustedAgentReason(0); got != "" {
		t.Errorf("QuotaExhaustedAgentReason(0) = %q, want empty", got)
	}
	if got := QuotaExhaustedAgentReason(3); got != "3 agent(s) out of provider quota" {
		t.Errorf("QuotaExhaustedAgentReason(3) = %q", got)
	}
}

func TestProviderLimitHeartbeatFields(t *testing.T) {
	reason, rebuffs, _, _ := ProviderLimitHeartbeatFields([]AgentSummary{{State: "running", QuotaExhausted: true}}, nil)
	if rebuffs != 0 || reason != "1 agent(s) out of provider quota" {
		t.Fatalf("pane quota fallback = %q/%d", reason, rebuffs)
	}

	reason, rebuffs, _, _ = ProviderLimitHeartbeatFields(nil, func() (string, time.Time, time.Time, int) {
		return "credit balance too low", time.Now(), time.Now(), 1
	})
	if rebuffs != 1 || reason != "provider spending limit reached — credit balance too low" {
		t.Fatalf("single rebuff = %q/%d", reason, rebuffs)
	}

	reason, rebuffs, _, _ = ProviderLimitHeartbeatFields(nil, func() (string, time.Time, time.Time, int) {
		return "credit balance too low", time.Now(), time.Now(), 4
	})
	if rebuffs != 4 || reason != "provider spending limit reached — 4 refused calls: credit balance too low" {
		t.Fatalf("multi rebuff = %q/%d", reason, rebuffs)
	}
}
