package config

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestAuthFailover_DisabledByDefault(t *testing.T) {
	var r RotationConfig
	if r.AuthFailover.Enabled {
		t.Fatal("AuthFailover.Enabled default = true, want false (opt-in)")
	}
	if got := r.AuthFailover.ApprovedRoutes("adjudicator", "copilot"); got != nil {
		t.Errorf("ApprovedRoutes on zero config = %v, want nil", got)
	}
	if err := r.AuthFailover.Validate(nil); err != nil {
		t.Errorf("Validate on zero config = %v, want nil", err)
	}
	if got := r.AuthFailover.EffectiveGrace(); got != 10*time.Minute {
		t.Errorf("EffectiveGrace = %v, want 10m", got)
	}
	if got := r.AuthFailover.EffectiveRecoveryCooldown(); got != 30*time.Minute {
		t.Errorf("EffectiveRecoveryCooldown = %v, want 30m", got)
	}
}

// Several configured providers, and quota rotation switched on, must not
// imply auth failover.
func TestAuthFailover_MultipleProvidersDoNotEnable(t *testing.T) {
	src := `
enabled: true
providers:
  anthropic:
    class: subscription
    backends: [claude]
  github:
    class: subscription
    backends: [copilot]
`
	var r RotationConfig
	if err := yaml.Unmarshal([]byte(src), &r); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if r.AuthFailover.Enabled {
		t.Error("AuthFailover.Enabled = true without an explicit opt-in")
	}
	if got := r.AuthFailover.ApprovedRoutes("dedupe", "copilot"); got != nil {
		t.Errorf("ApprovedRoutes = %v, want nil", got)
	}
}

func TestAuthFailover_RoutesWithoutOptInAreInert(t *testing.T) {
	a := AuthFailoverConfig{
		Agents: map[string][]AuthFailoverRoute{"dedupe": {{Backend: "claude", Model: "sonnet"}}},
	}
	if got := a.ApprovedRoutes("dedupe", "copilot"); got != nil {
		t.Errorf("ApprovedRoutes while disabled = %v, want nil", got)
	}
}

func TestAuthFailover_YAMLParse(t *testing.T) {
	src := `
auth_failover:
  enabled: true
  grace_s: 300
  recovery_cooldown_s: 900
  agents:
    adjudicator:
      - backend: claude
        model: opus
      - backend: litellm
    dedupe:
      - backend: claude
`
	var r RotationConfig
	if err := yaml.Unmarshal([]byte(src), &r); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if r.Enabled {
		t.Error("quota rotation Enabled = true, want false: auth_failover must not turn it on")
	}
	a := r.AuthFailover
	if !a.Enabled || a.EffectiveGrace() != 5*time.Minute || a.EffectiveRecoveryCooldown() != 15*time.Minute {
		t.Fatalf("parsed = %+v", a)
	}
	want := []AuthFailoverRoute{{Backend: "claude", Model: "opus"}, {Backend: "litellm"}}
	if got := a.ApprovedRoutes("adjudicator", "copilot"); !reflect.DeepEqual(got, want) {
		t.Errorf("ApprovedRoutes(adjudicator) = %v, want %v", got, want)
	}
	if got := a.ApprovedRoutes("worker", "claude"); got != nil {
		t.Errorf("ApprovedRoutes for unlisted agent = %v, want nil", got)
	}
}

func TestAuthFailover_YAMLRoundTrip(t *testing.T) {
	in := RotationConfig{AuthFailover: AuthFailoverConfig{
		Enabled:           true,
		GraceS:            120,
		RecoveryCooldownS: 600,
		Agents:            map[string][]AuthFailoverRoute{"dedupe": {{Backend: "claude", Model: "sonnet"}}},
	}}
	data, err := yaml.Marshal(in)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var out RotationConfig
	if err := yaml.Unmarshal(data, &out); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("round-trip mismatch:\n in=%+v\nout=%+v", in, out)
	}
}

func TestAuthFailover_ApprovedRoutesSkipsConfiguredBackend(t *testing.T) {
	a := AuthFailoverConfig{
		Enabled: true,
		Agents: map[string][]AuthFailoverRoute{"dedupe": {
			{Backend: "copilot", Model: "gpt"},
			{Backend: " "},
			{Backend: " claude ", Model: " sonnet "},
		}},
	}
	want := []AuthFailoverRoute{{Backend: "claude", Model: "sonnet"}}
	if got := a.ApprovedRoutes("dedupe", "copilot"); !reflect.DeepEqual(got, want) {
		t.Errorf("ApprovedRoutes = %v, want %v", got, want)
	}
}

func TestAuthFailover_Validate(t *testing.T) {
	agents := map[string]AgentConfig{
		"adjudicator": {Backend: "copilot"},
		"dedupe":      {Backend: "copilot"},
	}
	cases := []struct {
		name    string
		cfg     AuthFailoverConfig
		wantErr string
	}{
		{name: "disabled with routes", cfg: AuthFailoverConfig{Agents: map[string][]AuthFailoverRoute{"ghost": nil}}},
		{name: "negative grace", cfg: AuthFailoverConfig{GraceS: -1}, wantErr: "grace_s"},
		{name: "negative cooldown", cfg: AuthFailoverConfig{RecoveryCooldownS: -1}, wantErr: "recovery_cooldown_s"},
		{name: "enabled without routes", cfg: AuthFailoverConfig{Enabled: true}, wantErr: "no agents have approved fallback routes"},
		{
			name:    "unknown agent",
			cfg:     AuthFailoverConfig{Enabled: true, Agents: map[string][]AuthFailoverRoute{"ghost": {{Backend: "claude"}}}},
			wantErr: "no such agent",
		},
		{
			name:    "empty route list",
			cfg:     AuthFailoverConfig{Enabled: true, Agents: map[string][]AuthFailoverRoute{"dedupe": {}}},
			wantErr: "no fallback routes listed",
		},
		{
			name:    "missing backend",
			cfg:     AuthFailoverConfig{Enabled: true, Agents: map[string][]AuthFailoverRoute{"dedupe": {{Model: "sonnet"}}}},
			wantErr: "backend is required",
		},
		{
			name:    "self route",
			cfg:     AuthFailoverConfig{Enabled: true, Agents: map[string][]AuthFailoverRoute{"dedupe": {{Backend: "copilot"}}}},
			wantErr: "not a fallback",
		},
		{
			name: "valid",
			cfg: AuthFailoverConfig{Enabled: true, Agents: map[string][]AuthFailoverRoute{
				"adjudicator": {{Backend: "claude", Model: "opus"}},
				"dedupe":      {{Backend: "claude"}},
			}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate(agents)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}
