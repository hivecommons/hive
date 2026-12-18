package config

import (
	"strings"
	"testing"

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
		" Always ":                     "",
		"never":                        SpareCIPendingNever,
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
		{"", unknownHeadroomForTest, true},
		{"always", 0, true},
		{"never", 100, false},
		{" NEVER ", 100, false},
		{"when_headroom_above:20", 21, true},
		{"when_headroom_above:20", 20, false},
		{"when_headroom_above:20", 9, false},
		// No provider reading: withheld, even at a 0% threshold.
		{"when_headroom_above:0", unknownHeadroomForTest, false},
		{"when_headroom_above:0", 0.5, true},
		// Invalid values never load; if one did, today's behaviour stands.
		{"sometimes", unknownHeadroomForTest, true},
	} {
		if got := tc.value.AllowsSpareReview(tc.headroom); got != tc.want {
			t.Fatalf("%q.AllowsSpareReview(%v) = %v, want %v", tc.value, tc.headroom, got, tc.want)
		}
	}
}

// unknownHeadroomForTest is cmd/hive's unknownProviderHeadroom.
const unknownHeadroomForTest = -1
