package spoke

import (
	"errors"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/rotation"
)

func TestFleetHeadroomFromResponse(t *testing.T) {
	captured := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	resp := rotation.HeadroomResponse{Providers: []rotation.Headroom{
		{
			Provider:     "anthropic",
			Available:    true,
			PctRemaining: 37,
			CapturedAt:   captured,
			Limits: []rotation.LimitWindow{
				{Kind: "session", PercentUsed: 63, PctRemaining: 37, ResetAt: captured.Add(2 * time.Hour)},
				{Kind: "weekly_scoped", PercentUsed: 100, PctRemaining: 0, Scope: map[string]string{"model": "fable"}},
			},
		},
		{
			Provider:      "openai",
			Available:     false,
			PctRemaining:  0,
			ProbeErrCause: rotation.ProbeCauseRateLimited,
			ProbeErr:      errors.New("throttled"),
		},
		{
			Provider:  "unknown-provider",
			Available: true,
		},
	}}

	t.Run("operator pool_id wins", func(t *testing.T) {
		got := FleetHeadroomFromResponse(resp, map[string]config.ProviderRotationConfig{
			"anthropic": {PoolID: "acme-anthropic"},
		})
		if len(got) != 3 {
			t.Fatalf("len = %d, want 3", len(got))
		}
		if got[0].PoolKey != "acme-anthropic" || got[0].PoolSource != FleetPoolSourceOperator {
			t.Errorf("pool identity = %q/%q, want acme-anthropic/operator", got[0].PoolKey, got[0].PoolSource)
		}
	})

	got := FleetHeadroomFromResponse(resp, nil)
	byProvider := map[string]FleetProviderHeadroom{}
	for _, f := range got {
		byProvider[f.Provider] = f
	}

	t.Run("limits and freshness normalized", func(t *testing.T) {
		a := byProvider["anthropic"]
		if len(a.Limits) != 2 {
			t.Fatalf("limits = %d, want 2 (the list is kept, never collapsed)", len(a.Limits))
		}
		if a.CapturedAt != captured.Format(time.RFC3339) {
			t.Errorf("captured_at = %q", a.CapturedAt)
		}
		if !a.Available {
			t.Error("available lost")
		}
	})

	t.Run("error cause and state distinguishable", func(t *testing.T) {
		o := byProvider["openai"]
		if o.ErrorCause != string(rotation.ProbeCauseRateLimited) {
			t.Errorf("error_cause = %q, want rate_limited", o.ErrorCause)
		}
		if o.Available {
			t.Error("probe failure must not read as available")
		}
	})

	t.Run("provider-only fallback is low confidence", func(t *testing.T) {
		u := byProvider["unknown-provider"]
		if u.PoolKey != "" || u.PoolSource != FleetPoolSourceProvider {
			t.Errorf("pool identity = %q/%q, want provider-only fallback", u.PoolKey, u.PoolSource)
		}
	})

	t.Run("nil for no readings", func(t *testing.T) {
		if got := FleetHeadroomFromResponse(rotation.HeadroomResponse{}, nil); got != nil {
			t.Errorf("empty response = %v, want nil (no signal)", got)
		}
	})
}

func TestFleetHeadroomCredentialPoolDefault(t *testing.T) {
	// No operator pool_id: the anthropic reading derives its identity from
	// the credential path the probe reads (the default), never provider-only
	// aggregation.
	key := rotation.CredentialPoolKey("anthropic")
	if key == "" {
		t.Skip("no credential source derivable in this environment")
	}
	got := FleetHeadroomFromResponse(rotation.HeadroomResponse{Providers: []rotation.Headroom{
		{Provider: "anthropic", Available: true},
	}}, nil)
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
	if got[0].PoolSource != FleetPoolSourceCredential {
		t.Errorf("pool source = %q, want credential", got[0].PoolSource)
	}
	if got[0].PoolKey != key {
		t.Errorf("pool key = %q, want the credential path %q", got[0].PoolKey, key)
	}
}
