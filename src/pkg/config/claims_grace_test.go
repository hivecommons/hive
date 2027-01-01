package config

import (
	"testing"
	"time"
)

func TestEffectiveContributorGrace(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    int
		want time.Duration
	}{
		{"unset uses the default", 0, DefaultContributorGrace},
		{"explicit", 300, 5 * time.Minute},
		{"negative turns it off", -1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := (ClaimsConfig{ContributorGraceS: tc.s}).EffectiveContributorGrace(); got != tc.want {
				t.Fatalf("EffectiveContributorGrace() = %v, want %v", got, tc.want)
			}
		})
	}
	if DefaultContributorGrace != 15*time.Minute {
		t.Fatalf("default grace = %v, want 15m", DefaultContributorGrace)
	}
}

func TestEffectiveLivenessGrace(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    int
		want time.Duration
	}{
		{"unset uses the default", 0, DefaultClaimLivenessGrace},
		{"explicit", 60, time.Minute},
		{"negative turns the reaper off", -1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := (ClaimsConfig{LivenessGraceS: tc.s}).EffectiveLivenessGrace(); got != tc.want {
				t.Fatalf("EffectiveLivenessGrace() = %v, want %v", got, tc.want)
			}
		})
	}
	if DefaultClaimLivenessGrace != 5*time.Minute {
		t.Fatalf("default liveness grace = %v, want 5m", DefaultClaimLivenessGrace)
	}
}

func TestEffectiveNoEvidenceRelease(t *testing.T) {
	for _, tc := range []struct {
		name string
		s    int
		want time.Duration
	}{
		{"unset uses the default", 0, DefaultClaimNoEvidenceRelease},
		{"explicit", 1800, 30 * time.Minute},
		{"negative turns the rule off", -1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := (ClaimsConfig{NoEvidenceReleaseS: tc.s}).EffectiveNoEvidenceRelease(); got != tc.want {
				t.Fatalf("EffectiveNoEvidenceRelease() = %v, want %v", got, tc.want)
			}
		})
	}
	if DefaultClaimNoEvidenceRelease != 30*time.Minute {
		t.Fatalf("default no-evidence window = %v, want 30m", DefaultClaimNoEvidenceRelease)
	}
}

func TestClaimQuietAfter(t *testing.T) {
	const windowS = 2700
	for name, tc := range map[string]struct {
		cfg  ClaimsConfig
		want time.Duration
	}{
		"a third of the default window":        {ClaimsConfig{}, 10 * time.Minute},
		"a third of a configured window":       {ClaimsConfig{NoEvidenceReleaseS: windowS}, 15 * time.Minute},
		"a configured fraction":                {ClaimsConfig{QuietAfterFraction: 0.5}, 15 * time.Minute},
		"out of range uses the default":        {ClaimsConfig{QuietAfterFraction: 2}, 10 * time.Minute},
		"negative uses the default":            {ClaimsConfig{QuietAfterFraction: -1}, 10 * time.Minute},
		"the rule off keeps a measure of time": {ClaimsConfig{NoEvidenceReleaseS: -1}, 10 * time.Minute},
	} {
		if got := tc.cfg.EffectiveQuietAfter(); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestEffectiveNoEvidenceReleaseLarge(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg  ClaimsConfig
		want time.Duration
	}{
		"unset follows the plain default":          {ClaimsConfig{}, DefaultClaimNoEvidenceRelease},
		"unset follows a configured window":        {ClaimsConfig{NoEvidenceReleaseS: 2700}, 45 * time.Minute},
		"unset follows the rule off":               {ClaimsConfig{NoEvidenceReleaseS: -1}, 0},
		"explicit is off with the rule off":        {ClaimsConfig{NoEvidenceReleaseS: -1, NoEvidenceReleaseLargeS: 3600}, 0},
		"negative follows the plain window":        {ClaimsConfig{NoEvidenceReleaseS: 2700, NoEvidenceReleaseLargeS: -1}, 45 * time.Minute},
		"explicit":                                 {ClaimsConfig{NoEvidenceReleaseLargeS: 3600}, time.Hour},
		"explicit outlives a shorter plain window": {ClaimsConfig{NoEvidenceReleaseS: 1800, NoEvidenceReleaseLargeS: 3600}, time.Hour},
	} {
		if got := tc.cfg.EffectiveNoEvidenceReleaseLarge(); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestQuietAfterFractionOf(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg    ClaimsConfig
		window time.Duration
		want   time.Duration
	}{
		"a third of a large window":     {ClaimsConfig{}, time.Hour, 20 * time.Minute},
		"a configured fraction":         {ClaimsConfig{QuietAfterFraction: 0.5}, time.Hour, 30 * time.Minute},
		"out of range uses the default": {ClaimsConfig{QuietAfterFraction: 2}, time.Hour, 20 * time.Minute},
		"the rule off keeps a measure":  {ClaimsConfig{}, 0, 10 * time.Minute},
	} {
		if got := tc.cfg.QuietAfterFractionOf(tc.window); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestEffectiveIdleDraftRelease(t *testing.T) {
	for name, tc := range map[string]struct {
		s    int
		want time.Duration
	}{
		"unset uses the default": {0, time.Hour},
		"a configured limit":     {5400, 90 * time.Minute},
		"negative is off":        {-1, 0},
	} {
		if got := (ClaimsConfig{IdleDraftReleaseS: tc.s}).EffectiveIdleDraftRelease(); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
