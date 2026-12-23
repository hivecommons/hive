package config

import "testing"

// review.fix_exhausted_reroute_attempts: unset means one extra attempt
// past the re-engagement cap, negative disables the reroute, and an
// explicit value is honoured as-is.
func TestEffectiveFixExhaustedRerouteAttempts(t *testing.T) {
	cases := []struct {
		name string
		set  int
		want int
	}{
		{"unset means the default", 0, DefaultFixExhaustedRerouteAttempts},
		{"explicit value honoured", 3, 3},
		{"negative disables", -1, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := ReviewConfig{FixExhaustedRerouteAttempts: tc.set}
			if got := r.EffectiveFixExhaustedRerouteAttempts(); got != tc.want {
				t.Fatalf("EffectiveFixExhaustedRerouteAttempts() = %d, want %d", got, tc.want)
			}
		})
	}
	if DefaultFixExhaustedRerouteAttempts != 1 {
		t.Fatalf("default reroute attempts = %d, want 1", DefaultFixExhaustedRerouteAttempts)
	}
}
