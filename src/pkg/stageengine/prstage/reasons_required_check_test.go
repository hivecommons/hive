package prstage

import (
	"strings"
	"testing"
)

// The required-check refusal carries the check GitHub named. The name is
// GitHub's text, so it is made one bounded line that cannot close a code
// span or mention anyone, and it parses back out of the reason.
func TestMergeRefusedRequiredCheckReason(t *testing.T) {
	for _, tc := range []struct {
		check, want, parsed string
	}{
		{"Smoke", "merge-refused:required-check-failing:Smoke", "Smoke"},
		{"build (linux, 22)", "merge-refused:required-check-failing:build (linux, 22)", "build (linux, 22)"},
		{"  a\n`b`  (at) c\x40d ", "merge-refused:required-check-failing:a 'b' (at) c(at)d", "a 'b' (at) c(at)d"},
		{"", AutoMergeReasonMergeRefusedRequiredCheck, ""},
		{" \t ", AutoMergeReasonMergeRefusedRequiredCheck, ""},
	} {
		got := MergeRefusedRequiredCheckReason(tc.check)
		if got != tc.want {
			t.Errorf("MergeRefusedRequiredCheckReason(%q) = %q, want %q", tc.check, got, tc.want)
		}
		check, ok := ParseMergeRefusedRequiredCheck(got)
		if !ok || check != tc.parsed {
			t.Errorf("ParseMergeRefusedRequiredCheck(%q) = %q, %v; want %q, true", got, check, ok, tc.parsed)
		}
	}
	long := MergeRefusedRequiredCheckReason(strings.Repeat("x", 300))
	if check, _ := ParseMergeRefusedRequiredCheck(long); len([]rune(check)) != mergeRefusedRequiredCheckNameMax+len("...") {
		t.Errorf("a long name is not bounded: %d runes", len([]rune(check)))
	}
	for _, reason := range []string{"", "required-check-failing:Smoke", AutoMergeReasonMergeRefusedReview, "merge-refused:required-check-failingSmoke"} {
		if _, ok := ParseMergeRefusedRequiredCheck(reason); ok {
			t.Errorf("ParseMergeRefusedRequiredCheck(%q) matched", reason)
		}
	}
}
