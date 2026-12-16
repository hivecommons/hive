package config

import (
	"testing"
	"time"
)

func TestEffectivePauseMaxHold(t *testing.T) {
	intp := func(v int) *int { return &v }
	for _, tc := range []struct {
		name string
		in   *int
		want time.Duration
	}{
		{"unset uses the default", nil, DefaultPauseMaxHold},
		{"zero refuses pauses", intp(0), 0},
		{"negative refuses pauses", intp(-5), 0},
		{"explicit value", intp(900), 15 * time.Minute},
		{"clamped to the ceiling", intp(7 * 24 * 3600), MaxPauseMaxHold},
	} {
		got := ContributeConfig{PauseMaxHoldS: tc.in}.EffectivePauseMaxHold()
		if got != tc.want {
			t.Errorf("%s: EffectivePauseMaxHold() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
