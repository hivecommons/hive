package config

import (
	"testing"
	"time"
)

func TestEffectiveFiledForHelpRelease(t *testing.T) {
	cases := []struct {
		in    string
		off   bool
		after time.Duration
		valid bool
	}{
		{"", false, 0, true},
		{"off", true, 0, true},
		{" OFF ", true, 0, true},
		{"24h", false, 24 * time.Hour, true},
		{"90m", false, 90 * time.Minute, true},
		{"-1h", false, 0, false},
		{"0s", false, 0, false},
		{"soon", false, 0, false},
	}
	for _, tc := range cases {
		off, after := ProjectConfig{FiledForHelpReleaseAfter: tc.in}.EffectiveFiledForHelpRelease()
		if off != tc.off || after != tc.after {
			t.Errorf("%q: got (%v, %v), want (%v, %v)", tc.in, off, after, tc.off, tc.after)
		}
		if got := ValidateFiledForHelpReleaseAfter(tc.in); got != tc.valid {
			t.Errorf("%q: valid = %v, want %v", tc.in, got, tc.valid)
		}
	}
}
