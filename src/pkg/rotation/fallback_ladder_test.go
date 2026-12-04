package rotation

import (
	"errors"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
)

func ladderTestManager(now *time.Time) *Manager {
	m := NewManager(config.RotationConfig{
		Enabled: true,
		Providers: map[string]config.ProviderRotationConfig{
			"anthropic": {Class: ClassSubscription, Backends: []string{"claude"}},
			"openai":    {Class: ClassMetered, Backends: []string{"codex"}},
		},
		FallbackLadder: []config.RotationFallbackTarget{
			{Backend: "muse", Model: "muse-spark-1.3-contributor"},
			{Backend: "opencode", Model: "opencode/hy4-flash-free"},
		},
		FallbackHoldS: 600,
	})
	m.now = func() time.Time { return *now }
	return m
}

// failOpenAnthropic mimics ClaudeProber on the long-lived OAuth token: the
// probe fails open, so the reading alone always says "available".
func failOpenAnthropic(m *Manager) {
	m.SetHeadroom(failOpen("anthropic", errors.New("long-lived token has no usage scope")))
}

func TestObservedAvailabilityExhaustsFailOpenProvider(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	m := ladderTestManager(&now)
	failOpenAnthropic(m)
	if m.Exhausted("claude") {
		t.Fatal("fail-open probe with no observation must not read exhausted")
	}
	for _, state := range []string{"exhausted", "rate_limited", "limited", "unavailable", crux.ProviderQuotaExhausted, crux.ProviderRateLimited} {
		m.SetObservedAvailability(map[string]string{"claude": state})
		if !m.Exhausted("claude") {
			t.Errorf("observed %q: Exhausted(claude) = false, want true", state)
		}
	}
	m.SetObservedAvailability(map[string]string{"claude": crux.ProviderAvailable})
	if m.Exhausted("claude") {
		t.Error("observed available: Exhausted(claude) = true, want false")
	}
}

func TestObservedAvailabilityNeverOverridesSuccessfulProbe(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	m := ladderTestManager(&now)
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: true, PctRemaining: 60})
	m.SetObservedAvailability(map[string]string{"claude": "rate_limited"})
	if m.Exhausted("claude") {
		t.Error("a successful probe reporting headroom must win over observation")
	}
}

func TestObservedAvailabilityRotatesOffFailOpenProvider(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	m := ladderTestManager(&now)
	failOpenAnthropic(m)
	m.SetHeadroom(Headroom{Provider: "openai", Available: true, PctRemaining: 80})
	m.SetObservedAvailability(map[string]string{"claude": crux.ProviderQuotaExhausted})
	if !m.ShouldRotate("quality", "claude", 0) {
		t.Fatal("ShouldRotate = false for an observed-exhausted fail-open provider")
	}
	if got := m.NextBackend("quality", "claude"); got != "codex" {
		t.Errorf("NextBackend = %q, want codex", got)
	}
}

func TestNextFallbackWalksLadder(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	m := ladderTestManager(&now)

	target, idx, ok := m.NextFallback("quality", "claude")
	if !ok || idx != 0 || target.Backend != "muse" || target.Model != "muse-spark-1.3-contributor" {
		t.Fatalf("NextFallback = %+v, %d, %v; want muse rung 0", target, idx, ok)
	}
	m.RecordFallback("quality", idx, "claude", "", "claude-opus")

	// The ladder target is available until its own agents fail.
	if m.Exhausted("muse") {
		t.Fatal("unprobed ladder target must read available before any failure")
	}
	m.SetObservedAvailability(map[string]string{"muse": "rate_limited"})
	if !m.Exhausted("muse") {
		t.Fatal("ladder target whose agents fail must read exhausted")
	}
	target, idx, ok = m.NextFallback("quality", "muse")
	if !ok || idx != 1 || target.Backend != "opencode" {
		t.Fatalf("NextFallback after muse failed = %+v, %d, %v; want opencode rung 1", target, idx, ok)
	}
	m.RecordFallback("quality", idx, "muse", "muse", "muse-spark-1.3-contributor")
	a, _ := m.FallbackFor("quality")
	if a.OrigBackend != "claude" || a.OrigModelOverride != "claude-opus" || a.OrigBackendOverride != "" || a.Index != 1 {
		t.Errorf("assignment = %+v; stepping down must keep the agent's own backend/model", a)
	}
	if _, _, ok := m.NextFallback("quality", "opencode"); ok {
		t.Error("NextFallback past the last rung must report ok=false")
	}
}

func TestNextFallbackEmptyLadder(t *testing.T) {
	m := NewManager(config.RotationConfig{Enabled: true})
	if _, _, ok := m.NextFallback("quality", "claude"); ok {
		t.Error("empty ladder must yield no fallback")
	}
	if m.Exhausted("muse") {
		t.Error("a backend outside providers and ladder stays outside rotation")
	}
}

func TestFallbackRestoreAfterHold(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	m := ladderTestManager(&now)
	failOpenAnthropic(m)
	m.SetObservedAvailability(map[string]string{"claude": crux.ProviderQuotaExhausted})
	m.RecordFallback("quality", 0, "claude", "", "claude-opus")

	now = now.Add(5 * time.Minute)
	if _, due := m.FallbackRestoreDue("quality"); due {
		t.Fatal("restore due before the hold window elapsed")
	}
	now = now.Add(10 * time.Minute)
	if _, due := m.FallbackRestoreDue("quality"); due {
		t.Fatal("restore due while the agent's own provider is still observed exhausted")
	}
	m.SetObservedAvailability(map[string]string{"muse": crux.ProviderAvailable})
	if _, due := m.FallbackRestoreDue("quality"); due {
		t.Fatal("restore due right after the provider dropped out of the observed map")
	}
	now = now.Add(15 * time.Minute)
	a, due := m.FallbackRestoreDue("quality")
	if !due {
		t.Fatal("restore not due after the hold window with the provider clear")
	}
	if a.OrigModelOverride != "claude-opus" || a.OrigBackend != "claude" {
		t.Errorf("restore assignment = %+v", a)
	}
	m.ClearFallback("quality")
	if _, ok := m.FallbackFor("quality"); ok {
		t.Error("ClearFallback left the assignment")
	}
}

func TestStrandRecoveredFromObservation(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	m := ladderTestManager(&now)
	failOpenAnthropic(m)
	if m.StrandRecovered("claude") {
		t.Fatal("fail-open with no observation must not read recovered")
	}
	m.SetObservedAvailability(map[string]string{"claude": crux.ProviderQuotaExhausted})
	m.SetObservedAvailability(map[string]string{})
	if m.StrandRecovered("claude") {
		t.Fatal("recovered before the hold window elapsed")
	}
	now = now.Add(11 * time.Minute)
	if !m.StrandRecovered("claude") {
		t.Error("observation clear for the hold window must read recovered")
	}
}

func TestObservedAvailabilityFromProcesses(t *testing.T) {
	statuses := map[string]*crux.Process{
		"a": {Config: config.AgentConfig{Backend: "claude", Enabled: true}, ProviderErrorClass: "rate_limit"},
		"b": {Config: config.AgentConfig{Backend: "claude", Enabled: true}},
		"c": {Config: config.AgentConfig{Backend: "pi", Enabled: true}, BackendOverride: "muse", QuotaExhausted: true},
		"d": {Config: config.AgentConfig{Backend: "codex", Enabled: true}},
		"e": {Config: config.AgentConfig{Backend: "opencode", Enabled: false}, ProviderErrorClass: "rate_limit"},
	}
	got := ObservedAvailabilityFromProcesses(statuses)
	if got["claude"] != crux.ProviderRateLimited {
		t.Errorf("claude = %q, want %q", got["claude"], crux.ProviderRateLimited)
	}
	if got["muse"] != crux.ProviderQuotaExhausted {
		t.Errorf("muse = %q, want %q", got["muse"], crux.ProviderQuotaExhausted)
	}
	if got["codex"] != crux.ProviderAvailable {
		t.Errorf("codex = %q, want %q", got["codex"], crux.ProviderAvailable)
	}
	if observedExhaustedState(got["opencode"]) {
		t.Errorf("disabled agent's failure leaked into opencode = %q", got["opencode"])
	}
}
