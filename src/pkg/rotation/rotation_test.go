package rotation

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func deepSeekServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/balance" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("Authorization = %q", got)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDeepSeekProber_Available(t *testing.T) {
	srv := deepSeekServer(t, http.StatusOK, `{"is_available":true,"total_balance":"8.42"}`)
	p := DeepSeekProber{APIKey: "test-key", BaseURL: srv.URL}
	h := p.Probe(context.Background())
	if h.ProbeErr != nil {
		t.Fatalf("ProbeErr = %v", h.ProbeErr)
	}
	if !h.Available {
		t.Error("Available = false, want true")
	}
	if h.PctRemaining != 100 {
		t.Errorf("PctRemaining = %d, want 100", h.PctRemaining)
	}
}

func TestDeepSeekProber_Exhausted(t *testing.T) {
	srv := deepSeekServer(t, http.StatusOK, `{"is_available":true,"total_balance":"0.42"}`)
	p := DeepSeekProber{APIKey: "test-key", BaseURL: srv.URL}
	h := p.Probe(context.Background())
	if h.ProbeErr != nil {
		t.Fatalf("ProbeErr = %v", h.ProbeErr)
	}
	if h.Available {
		t.Error("Available = true, want false (balance < $1.00)")
	}
}

func TestDeepSeekProber_HTTPError(t *testing.T) {
	srv := deepSeekServer(t, http.StatusInternalServerError, `oops`)
	p := DeepSeekProber{APIKey: "test-key", BaseURL: srv.URL}
	h := p.Probe(context.Background())
	if h.ProbeErr == nil {
		t.Fatal("ProbeErr = nil, want error")
	}
	if !h.Available {
		t.Error("Available = false, want true (fail-open on probe failure)")
	}
}

func rotationTestConfig() config.RotationConfig {
	return config.RotationConfig{
		Enabled: true,
		Providers: map[string]config.ProviderRotationConfig{
			"anthropic": {Class: ClassSubscription, Backends: []string{"claude", "pi"}},
			"openai":    {Class: ClassSubscription, Backends: []string{"codex"}},
			"deepseek":  {Class: ClassMetered, Backends: []string{"litellm"}},
		},
		AgentTiers: map[string]string{"worker": "T1"},
	}
}

func TestManager_ShouldRotate_ExhaustedProvider(t *testing.T) {
	m := NewManager(rotationTestConfig())
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: false, PctRemaining: 5})
	m.SetHeadroom(Headroom{Provider: "openai", Available: true, PctRemaining: 60})
	m.SetHeadroom(Headroom{Provider: "deepseek", Available: true, PctRemaining: 100})
	if !m.ShouldRotate("worker", "claude", 14400) {
		t.Error("ShouldRotate = false, want true (anthropic exhausted, alternatives exist)")
	}
}

func TestManager_ShouldRotate_ProbeError(t *testing.T) {
	m := NewManager(rotationTestConfig())
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: false, ProbeErr: errors.New("probe failed")})
	m.SetHeadroom(Headroom{Provider: "openai", Available: true, PctRemaining: 60})
	if m.ShouldRotate("worker", "claude", 14400) {
		t.Error("ShouldRotate = true, want false (never rotate on failed measurement)")
	}
}

func TestManager_ShouldRotate_HealthyProvider(t *testing.T) {
	m := NewManager(rotationTestConfig())
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: true, PctRemaining: 50})
	if m.ShouldRotate("worker", "claude", 14400) {
		t.Error("ShouldRotate = true, want false (provider has headroom)")
	}
}

func TestManager_NextBackend_SameTier(t *testing.T) {
	m := NewManager(rotationTestConfig())
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: false, PctRemaining: 5})
	m.SetHeadroom(Headroom{Provider: "openai", Available: true, PctRemaining: 60})
	m.SetHeadroom(Headroom{Provider: "deepseek", Available: false, PctRemaining: 0})
	if got := m.NextBackend("worker", "claude"); got != "codex" {
		t.Errorf("NextBackend = %q, want %q", got, "codex")
	}
}

func TestManager_NextBackend_NoHeadroom(t *testing.T) {
	m := NewManager(rotationTestConfig())
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: false})
	m.SetHeadroom(Headroom{Provider: "openai", Available: false})
	m.SetHeadroom(Headroom{Provider: "deepseek", Available: false})
	if got := m.NextBackend("worker", "claude"); got != "" {
		t.Errorf("NextBackend = %q, want \"\" (strand)", got)
	}
}

func TestManager_NextBackend_NeverOntoProbeError(t *testing.T) {
	m := NewManager(rotationTestConfig())
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: false})
	m.SetHeadroom(Headroom{Provider: "openai", Available: true, ProbeErr: errors.New("x")})
	m.SetHeadroom(Headroom{Provider: "deepseek", Available: false})
	if got := m.NextBackend("worker", "claude"); got != "" {
		t.Errorf("NextBackend = %q, want \"\" (fail-open target never receives load)", got)
	}
}

func TestManager_HighVolumeCadence(t *testing.T) {
	m := NewManager(rotationTestConfig())
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: false})
	m.SetHeadroom(Headroom{Provider: "openai", Available: true, PctRemaining: 90})
	m.SetHeadroom(Headroom{Provider: "deepseek", Available: false})
	// 300s cadence is high-volume: openai (subscription) is off-limits even
	// though it has headroom, and deepseek has none → strand.
	if got := m.NextBackendForCadence("worker", "claude", 300); got != "" {
		t.Errorf("NextBackendForCadence = %q, want \"\" (high-volume must not use subscription)", got)
	}
	// The metered provider is allowed once it has headroom.
	m.SetHeadroom(Headroom{Provider: "deepseek", Available: true, PctRemaining: 100})
	if got := m.NextBackendForCadence("worker", "claude", 300); got != "litellm" {
		t.Errorf("NextBackendForCadence = %q, want %q", got, "litellm")
	}
}

func TestManager_HighVolumeMeteredExhaustionFailsOverToSubscription(t *testing.T) {
	m := NewManager(rotationTestConfig())
	// worker is on the metered DeepSeek/litellm rung. Its balance is positively
	// measured exhausted, while Codex/OpenAI has headroom. A high-cadence
	// agent must fail over rather than strand.
	m.SetHeadroom(Headroom{Provider: "deepseek", Available: false, PctRemaining: 0})
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: false})
	m.SetHeadroom(Headroom{Provider: "openai", Available: true, PctRemaining: 90})
	if got := m.NextBackendForCadence("worker", "litellm", 300); got != "codex" {
		t.Errorf("NextBackendForCadence = %q, want %q (metered exhaustion must fail over)", got, "codex")
	}
}

func TestManager_StrandRecovered(t *testing.T) {
	m := NewManager(rotationTestConfig())
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: false})
	if m.StrandRecovered("claude") {
		t.Error("StrandRecovered = true, want false")
	}
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: true, PctRemaining: 100})
	if !m.StrandRecovered("claude") {
		t.Error("StrandRecovered = false, want true")
	}
	// A probe error is not recovery.
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: true, ProbeErr: errors.New("x")})
	if m.StrandRecovered("claude") {
		t.Error("StrandRecovered = true on probe error, want false")
	}
}

func TestManager_HeadroomResponse(t *testing.T) {
	m := NewManager(rotationTestConfig())
	m.SetHeadroom(Headroom{Provider: "openai", Available: true, PctRemaining: 60})
	m.SetHeadroom(Headroom{Provider: "anthropic", Available: false, PctRemaining: 5})
	resp := m.HeadroomResponse()
	if len(resp.Providers) != 2 {
		t.Fatalf("len(Providers) = %d, want 2", len(resp.Providers))
	}
	if resp.Providers[0].Provider != "anthropic" || resp.Providers[1].Provider != "openai" {
		t.Errorf("providers not sorted: %+v", resp.Providers)
	}
	if resp.UpdatedAt.IsZero() {
		t.Error("UpdatedAt is zero")
	}
}

type fakeHeadroomSource struct {
	provider string
	reading  Headroom
}

func (s fakeHeadroomSource) Provider() string { return s.provider }

func (s fakeHeadroomSource) Probe(context.Context) Headroom { return s.reading }

func TestManager_ConsumesHeadroomSourceInterface(t *testing.T) {
	m := NewManager(config.RotationConfig{})
	m.SetHeadroomSources([]HeadroomSource{
		fakeHeadroomSource{
			provider: "openai",
			reading:  Headroom{Provider: "openai", Available: true, PctRemaining: 61},
		},
	})

	m.probeAll(context.Background())

	h := m.HeadroomFor("openai")
	if h.ProbeErr != nil {
		t.Fatalf("ProbeErr = %v", h.ProbeErr)
	}
	if !h.Available || h.PctRemaining != 61 {
		t.Fatalf("headroom = %+v, want available with 61%% remaining", h)
	}
}

func TestManager_UnknownBackend(t *testing.T) {
	m := NewManager(rotationTestConfig())
	if m.ShouldRotate("worker", "unmapped-backend", 0) {
		t.Error("ShouldRotate = true for unmapped backend, want false")
	}
	if m.Exhausted("unmapped-backend") {
		t.Error("Exhausted = true for unmapped backend, want false")
	}
}

// TestHeadroomMarshalJSONPlanType checks plan_type is emitted only when a
// probe reported one, and that a reading without one serializes exactly as
// it did before the field existed.
func TestHeadroomMarshalJSONPlanType(t *testing.T) {
	at := time.Date(2026, 11, 13, 17, 0, 0, 0, time.UTC)
	reset := time.Date(2026, 11, 20, 2, 0, 0, 0, time.UTC)
	h := Headroom{
		Provider:     "anthropic",
		Available:    true,
		PctRemaining: 62,
		ResetAt:      reset,
		CapturedAt:   at,
		Limits:       []LimitWindow{{ID: "weekly_all", Kind: "weekly", PercentUsed: 38, PctRemaining: 62, ResetAt: reset, DurationMins: 10080}},
	}
	data, err := json.Marshal(h)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	want := `{"provider":"anthropic","available":true,"pct_remaining":62,"reset_at":"2026-11-20T02:00:00Z","limits":[{"id":"weekly_all","kind":"weekly","percent_used":38,"pct_remaining":62,"resets_at":"2026-11-20T02:00:00Z","duration_mins":10080}],"captured_at":"2026-11-13T17:00:00Z"}`
	if string(data) != want {
		t.Fatalf("reading without a plan changed shape:\n got %s\nwant %s", data, want)
	}

	h.PlanType = "pro"
	data, err = json.Marshal(h)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !strings.Contains(string(data), `"plan_type":"pro"`) {
		t.Fatalf("plan_type missing from reading with a plan: %s", data)
	}
}

// hivecommons/hive#25260: a provider no lane runs on (here an exhausted
// google plan) must not be the floor a lane on another provider reads.
func TestLowestPctRemainingForSkipsOtherProviders(t *testing.T) {
	now := time.Now()
	resp := HeadroomResponse{Providers: []Headroom{
		{Provider: "anthropic", Available: true, PctRemaining: 41, CapturedAt: now},
		{Provider: "google", Available: false, PctRemaining: 0, CapturedAt: now},
	}}
	if pct, ok := resp.LowestPctRemainingFor("anthropic"); !ok || pct != 41 {
		t.Fatalf("LowestPctRemainingFor(anthropic) = %v, %v; want 41, true", pct, ok)
	}
	if pct, ok := resp.LowestPctRemainingFor(""); !ok || pct != 0 {
		t.Fatalf("LowestPctRemainingFor(\"\") = %v, %v; want 0, true", pct, ok)
	}
	if pct, ok := resp.LowestPctRemaining(); !ok || pct != 0 {
		t.Fatalf("LowestPctRemaining() = %v, %v; want 0, true", pct, ok)
	}
	if pct, ok := resp.LowestPctRemainingFor("openai"); ok || pct != 0 {
		t.Fatalf("LowestPctRemainingFor(openai) = %v, %v; want 0, false", pct, ok)
	}
}

// A lane that spends several providers reads the lowest of them, an empty or
// unmatched set has no reading at all, and a provider whose probe failed for
// a credential or configuration reason never contributes one.
func TestLowestPctRemainingForProviders(t *testing.T) {
	now := time.Now()
	probeErr := func(cause ProbeErrorCause, stale bool) error {
		return withCause(cause, errors.New("probe failed"))
	}
	resp := HeadroomResponse{Providers: []Headroom{
		{Provider: "anthropic", Available: true, PctRemaining: 98, CapturedAt: now},
		{Provider: "openai", Available: true, PctRemaining: 40, CapturedAt: now},
		{Provider: "github", Available: false, PctRemaining: 2, CapturedAt: now},
		{Provider: "aws-kiro", Available: true, PctRemaining: 0, CapturedAt: now, ProbeErr: probeErr(ProbeCauseNoCredentials, false), ProbeErrCause: ProbeCauseNoCredentials},
		{Provider: "google", Available: true, PctRemaining: 0, CapturedAt: now, ProbeErr: probeErr(ProbeCauseNoCredentials, true), ProbeErrCause: ProbeCauseNoCredentials, Stale: true},
		{Provider: "deepseek", Available: true, PctRemaining: 30, CapturedAt: now, ProbeErr: probeErr(ProbeCauseRateLimited, true), ProbeErrCause: ProbeCauseRateLimited, Stale: true},
	}}
	if pct, ok := resp.LowestPctRemainingForProviders([]string{"anthropic"}); !ok || pct != 98 {
		t.Fatalf("reviewer providers = %v, %v; want 98, true", pct, ok)
	}
	if pct, ok := resp.LowestPctRemainingForProviders([]string{"anthropic", "openai"}); !ok || pct != 40 {
		t.Fatalf("anthropic+openai = %v, %v; want 40, true", pct, ok)
	}
	if pct, ok := resp.LowestPctRemainingForProviders([]string{"anthropic", "aws-kiro", "google"}); !ok || pct != 98 {
		t.Fatalf("with credential-failed providers = %v, %v; want 98, true", pct, ok)
	}
	if pct, ok := resp.LowestPctRemainingForProviders([]string{"anthropic", "deepseek"}); !ok || pct != 30 {
		t.Fatalf("stale rate-limited last-good reading = %v, %v; want 30, true", pct, ok)
	}
	if _, ok := resp.LowestPctRemainingForProviders([]string{"aws-kiro", "google"}); ok {
		t.Fatal("credential-failed providers alone must not yield a reading")
	}
	if _, ok := resp.LowestPctRemainingForProviders(nil); ok {
		t.Fatal("an empty provider set must be unknown, not every provider")
	}
	if _, ok := resp.LowestPctRemainingForProviders([]string{"not-a-provider"}); ok {
		t.Fatal("an unmatched provider set must be unknown")
	}
}

func TestPaceWindowPicksTheLongestAccountWindowOfTheMostUsedProvider(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	reset := now.Add(72 * time.Hour)
	week := func(used int) LimitWindow {
		return LimitWindow{ID: "weekly", Kind: "weekly", PercentUsed: used, ResetAt: reset, DurationMins: 10080}
	}
	session := LimitWindow{ID: "session", Kind: "session", PercentUsed: 99, ResetAt: now.Add(time.Hour), DurationMins: 300}
	scoped := week(95)
	scoped.Scope = map[string]string{"model": "x"}
	account := week(60)
	account.Scope = map[string]string{"unit": "tokens"}
	resp := HeadroomResponse{Providers: []Headroom{
		{Provider: "anthropic", Available: true, CapturedAt: now, Limits: []LimitWindow{session, scoped, account, week(40)}},
		{Provider: "openai", Available: true, CapturedAt: now, Limits: []LimitWindow{week(20)}},
		{Provider: "failed", Limits: []LimitWindow{week(100)}},
	}}
	got, ok := resp.PaceWindow(now)
	if !ok || got.ID != "weekly" || got.PercentUsed != 60 || !got.ResetAt.Equal(reset) {
		t.Fatalf("window = %+v, %v; want the account-wide weekly window at 60%%", got, ok)
	}
}

func TestPaceWindowNeedsALengthAndAFutureReset(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	for name, w := range map[string]LimitWindow{
		"no length":            {Kind: "weekly", PercentUsed: 50, ResetAt: now.Add(time.Hour)},
		"no reset":             {Kind: "weekly", PercentUsed: 50, DurationMins: 10080},
		"reset is in the past": {Kind: "weekly", PercentUsed: 50, ResetAt: now.Add(-time.Hour), DurationMins: 10080},
	} {
		resp := HeadroomResponse{Providers: []Headroom{{Provider: "p", Available: true, CapturedAt: now, Limits: []LimitWindow{w}}}}
		if got, ok := resp.PaceWindow(now); ok {
			t.Errorf("%s: got %+v, want no window", name, got)
		}
	}
}
