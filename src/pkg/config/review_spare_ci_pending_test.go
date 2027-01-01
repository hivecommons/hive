package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestSpareCIPendingYAMLForms(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"require_approval: true\n", ""},
		{"spare_ci_pending: never\n", "never"},
		{"spare_ci_pending: when_headroom_above:25\n", "when_headroom_above:25"},
		{"spare_ci_pending:\n  when_headroom_above: 25\n", "when_headroom_above:25"},
		{"spare_ci_pending: {when_headroom_above: 12.5}\n", "when_headroom_above:12.5"},
	} {
		var rc ReviewConfig
		if err := yaml.Unmarshal([]byte(tc.src), &rc); err != nil {
			t.Fatalf("%q: %v", tc.src, err)
		}
		if string(rc.SpareCIPending) != tc.want {
			t.Fatalf("%q loaded as %q, want %q", tc.src, rc.SpareCIPending, tc.want)
		}
		if err := rc.SpareCIPending.Validate(); err != nil {
			t.Fatalf("%q: %v", tc.src, err)
		}
	}
	for _, bad := range []string{
		"spare_ci_pending: {when_headroom: 25}\n",
		"spare_ci_pending: {when_headroom_above: 25, never: 1}\n",
		"spare_ci_pending: [never]\n",
	} {
		var rc ReviewConfig
		if err := yaml.Unmarshal([]byte(bad), &rc); err == nil || !strings.Contains(err.Error(), "spare_ci_pending") {
			t.Fatalf("%q: err = %v, want a spare_ci_pending error", bad, err)
		}
	}
}

func TestSpareCIPendingValidateAndParse(t *testing.T) {
	for _, bad := range []string{"sometimes", "headroom_above:20", "when_headroom_above", "when_headroom_above:-1", "when_headroom_above:101", "when_headroom_above:nan"} {
		if err := SpareCIPending(bad).Validate(); err == nil || !strings.Contains(err.Error(), "spare_ci_pending") {
			t.Fatalf("Validate(%q) = %v, want a spare_ci_pending error", bad, err)
		}
		if _, err := ParseSpareCIPending(bad); err == nil {
			t.Fatalf("ParseSpareCIPending(%q) accepted it", bad)
		}
	}
	for in, want := range map[string]SpareCIPending{
		"":                             "",
		" Always ":                     SpareCIPendingAlways,
		"never":                        "",
		"when_headroom_above:0":        "when_headroom_above:0",
		"when_headroom_above:100":      "when_headroom_above:100",
		" When_Headroom_Above : 25.0 ": "when_headroom_above:25",
	} {
		got, err := ParseSpareCIPending(in)
		if err != nil || got != want {
			t.Fatalf("ParseSpareCIPending(%q) = %q, %v; want %q", in, got, err, want)
		}
	}

	cfg := validatableConfig(nil)
	cfg.Review.SpareCIPending = "sometimes"
	if err := cfg.ValidateWithOptions(ValidateOptions{}); err == nil || !strings.Contains(err.Error(), "spare_ci_pending") {
		t.Fatalf("config validation = %v, want a spare_ci_pending error", err)
	}
}

func TestSpareCIPendingAllowsSpareReview(t *testing.T) {
	for _, tc := range []struct {
		value    SpareCIPending
		headroom float64
		want     bool
	}{
		{"", 100, false},
		{"always", 0, true},
		{"never", 100, false},
		{" NEVER ", 100, false},
		{"when_headroom_above:20", 21, true},
		{"when_headroom_above:20", 20, false},
		{"when_headroom_above:20", 9, false},
		// No provider reading: withheld, even at a 0% threshold.
		{"when_headroom_above:0", unknownHeadroomForTest, false},
		{"when_headroom_above:0", 0.5, true},
		// Invalid values never load; if one did, it withholds.
		{"sometimes", 100, false},
	} {
		if got := tc.value.AllowsSpareReview(tc.headroom); got != tc.want {
			t.Fatalf("%q.AllowsSpareReview(%v) = %v, want %v", tc.value, tc.headroom, got, tc.want)
		}
	}
}

// unknownHeadroomForTest is cmd/hive's unknownProviderHeadroom.
const unknownHeadroomForTest = -1

// review.checks_max_wait and review.no_checks_wait: unset, "0" and an
// unparsable value all mean the default; a set duration wins; a negative
// duration means no limit (or no wait), returned as 0.
func TestReviewWaitsEffectiveValues(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want time.Duration
	}{
		{"", DefaultChecksMaxWait},
		{"0", DefaultChecksMaxWait},
		{"not-a-duration", DefaultChecksMaxWait},
		{"  45m  ", 45 * time.Minute},
		{"-5m", 0},
	} {
		var r ReviewConfig
		r.ChecksMaxWait = tc.raw
		if got := r.EffectiveChecksMaxWait(); got != tc.want {
			t.Errorf("EffectiveChecksMaxWait(%q) = %s, want %s", tc.raw, got, tc.want)
		}
	}
	var r ReviewConfig
	r.NoChecksWait = "90s"
	if got := r.EffectiveNoChecksWait(); got != 90*time.Second {
		t.Errorf("EffectiveNoChecksWait(90s) = %s", got)
	}
	r.NoChecksWait = "0"
	if got := r.EffectiveNoChecksWait(); got != DefaultNoChecksWait {
		t.Errorf("EffectiveNoChecksWait(0) = %s, want %s", got, DefaultNoChecksWait)
	}
	r.NoChecksWait = "-1m"
	if got := r.EffectiveNoChecksWait(); got != 0 {
		t.Errorf("EffectiveNoChecksWait(-1m) = %s, want 0", got)
	}
}

func TestValidateChecksWaits(t *testing.T) {
	if err := (ReviewConfig{}).ValidateChecksWaits(); err != nil {
		t.Fatalf("empty config: %v", err)
	}
	if err := (ReviewConfig{ChecksMaxWait: "30m", NoChecksWait: "1m"}).ValidateChecksWaits(); err != nil {
		t.Fatalf("valid waits: %v", err)
	}
	if err := (ReviewConfig{ChecksMaxWait: "soon"}).ValidateChecksWaits(); err == nil || !strings.Contains(err.Error(), "checks_max_wait") {
		t.Fatalf("bad checks_max_wait: %v", err)
	}
	if err := (ReviewConfig{NoChecksWait: "later"}).ValidateChecksWaits(); err == nil || !strings.Contains(err.Error(), "no_checks_wait") {
		t.Fatalf("bad no_checks_wait: %v", err)
	}
}
