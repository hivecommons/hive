package perspectives_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/perspectives"
)

// The dispatch and verdict paths of #28661 read the set through Known, Names,
// JoinPerspectives and the widening constructors (WithPlanMatch,
// WithFinalReview, AcceptingBuiltins, AcceptingExtra). Until now none of them
// had a direct unit test in this package: the conformance scenarios reach the
// resolution path only incidentally, and the widening constructors not at
// all.

func TestJoinPerspectives(t *testing.T) {
	got := perspectives.JoinPerspectives([]perspectives.Perspective{
		perspectives.PerspectiveCorrectness,
		perspectives.PerspectiveSecurity,
	})
	if got != "correctness, security" {
		t.Fatalf("JoinPerspectives = %q", got)
	}
	if got := perspectives.JoinPerspectives(nil); got != "" {
		t.Fatalf("JoinPerspectives(nil) = %q, want empty", got)
	}
}

func TestKnownAndNames(t *testing.T) {
	set, err := perspectives.NewPerspectiveSet([]string{"security", "style"}, nil)
	if err != nil {
		t.Fatalf("NewPerspectiveSet: %v", err)
	}
	if !set.Known(perspectives.PerspectiveSecurity) {
		t.Error("Known(security) = false for a selected perspective")
	}
	if set.Known(perspectives.PerspectiveCorrectness) {
		t.Error("Known(correctness) = true for a perspective that is not selected")
	}
	if got := set.Names(); got != "security, style" {
		t.Fatalf("Names() = %q", got)
	}
}

// The zero value means the built-in default set, so a caller that never
// resolved configuration still knows the defaults and nothing else.
func TestZeroValueSetListsDefaults(t *testing.T) {
	var zero perspectives.PerspectiveSet
	if got := zero.List(); len(got) != len(perspectives.DefaultPerspectives) {
		t.Fatalf("zero List() = %v, want the built-in defaults", got)
	}
	if !zero.Known(perspectives.PerspectiveCorrectness) {
		t.Error("zero set does not know the built-in defaults")
	}
	if zero.Known(perspectives.Perspective("api-compat")) {
		t.Error("zero set knows a hive-defined perspective")
	}
}

// A cleared override falls back to the built-in focus line, and a set focus
// overrides it.
func TestFocusFallsBackToBuiltinDefault(t *testing.T) {
	set, err := perspectives.NewPerspectiveSet([]string{"style"}, map[string]string{"style": "   "})
	if err != nil {
		t.Fatalf("NewPerspectiveSet: %v", err)
	}
	if got := set.Focus(perspectives.PerspectiveStyle); got != perspectives.DefaultFocus(perspectives.PerspectiveStyle) {
		t.Fatalf("Focus(style) = %q, want the built-in default %q", got, perspectives.DefaultFocus(perspectives.PerspectiveStyle))
	}
	if got := set.Overrides(); len(got) != 0 {
		t.Fatalf("cleared override was stored: %v", got)
	}

	set, err = perspectives.NewPerspectiveSet([]string{"style"}, map[string]string{"style": "match CONVENTIONS.md"})
	if err != nil {
		t.Fatalf("NewPerspectiveSet: %v", err)
	}
	if got := set.Focus(perspectives.PerspectiveStyle); got != "match CONVENTIONS.md" {
		t.Fatalf("Focus(style) = %q, want the override", got)
	}
}

func TestNewPerspectiveSetRefusals(t *testing.T) {
	overLimit := make([]string, 0, perspectives.MaxPerspectives+1)
	for _, p := range perspectives.DefaultPerspectives {
		overLimit = append(overLimit, string(p))
	}
	focus := map[string]string{}
	for i := 0; i < perspectives.MaxPerspectives+1-len(perspectives.DefaultPerspectives); i++ {
		name := fmt.Sprintf("extra-%d", i)
		overLimit = append(overLimit, name)
		focus[name] = "something to look for"
	}
	cases := []struct {
		name  string
		names []string
		focus map[string]string
		want  string
	}{
		{"bad custom name in selection", []string{"bad_name"}, nil, "must be lowercase letters"},
		{"over-long name", []string{strings.Repeat("a", perspectives.MaxPerspectiveNameLen+1)}, nil, "over the"},
		{"custom perspective without focus", []string{"api-compatibility"}, nil, "no focus text"},
		{"over the limit in selection", overLimit, focus, "over the limit"},
		{"bad custom name as focus key", nil, map[string]string{"bad_key": "text"}, "must be lowercase letters"},
		{"over-long focus text", nil, map[string]string{"style": strings.Repeat("x", perspectives.MaxFocusLen+1)}, "over the"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := perspectives.NewPerspectiveSet(tc.names, tc.focus)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestWithPlanMatch(t *testing.T) {
	set, err := perspectives.NewPerspectiveSet([]string{"security"}, nil)
	if err != nil {
		t.Fatalf("NewPerspectiveSet: %v", err)
	}
	with := set.WithPlanMatch()
	if !with.Known(perspectives.PerspectivePlanMatch) {
		t.Fatal("plan_match not added")
	}
	if got := with.List(); got[len(got)-1] != perspectives.PerspectivePlanMatch || len(got) != 2 {
		t.Fatalf("List() = %v, want [security plan_match]", got)
	}
	// Adding it twice does not duplicate it.
	if again := with.WithPlanMatch(); again.Len() != with.Len() {
		t.Fatalf("WithPlanMatch twice = %d perspectives, want %d", again.Len(), with.Len())
	}
	// A set already at the cap is returned unchanged.
	names := make([]string, 0, perspectives.MaxPerspectives)
	for _, p := range perspectives.DefaultPerspectives {
		names = append(names, string(p))
	}
	focus := map[string]string{}
	for i := len(names); i < perspectives.MaxPerspectives; i++ {
		name := fmt.Sprintf("extra-%d", i)
		names = append(names, name)
		focus[name] = "something to look for"
	}
	capped, err := perspectives.NewPerspectiveSet(names, focus)
	if err != nil {
		t.Fatalf("NewPerspectiveSet: %v", err)
	}
	if capped.Len() != perspectives.MaxPerspectives {
		t.Fatalf("capped set has %d perspectives", capped.Len())
	}
	if uncapped := capped.WithPlanMatch(); uncapped.Len() != perspectives.MaxPerspectives || uncapped.Known(perspectives.PerspectivePlanMatch) {
		t.Fatalf("WithPlanMatch at the cap = %d perspectives, plan_match=%t", uncapped.Len(), uncapped.Known(perspectives.PerspectivePlanMatch))
	}
}

func TestWithFinalReview(t *testing.T) {
	set, err := perspectives.NewPerspectiveSet([]string{"final_review", "security"}, nil)
	if err != nil {
		t.Fatalf("NewPerspectiveSet: %v", err)
	}
	with := set.WithFinalReview()
	got := with.List()
	if len(got) != 2 || got[len(got)-1] != perspectives.PerspectiveFinalReview {
		t.Fatalf("List() = %v, want final_review moved to the end", got)
	}
	// Added when absent, always last.
	set, err = perspectives.NewPerspectiveSet([]string{"security"}, nil)
	if err != nil {
		t.Fatalf("NewPerspectiveSet: %v", err)
	}
	with = set.WithFinalReview()
	got = with.List()
	if len(got) != 2 || got[len(got)-1] != perspectives.PerspectiveFinalReview {
		t.Fatalf("List() = %v, want [security final_review]", got)
	}
}

func TestAcceptingBuiltins(t *testing.T) {
	set, err := perspectives.NewPerspectiveSet([]string{"api-compat"}, map[string]string{"api-compat": "public API breakage"})
	if err != nil {
		t.Fatalf("NewPerspectiveSet: %v", err)
	}
	wide := set.AcceptingBuiltins()
	// Every built-in, including the opt-in ones, plus the hive's own.
	for _, p := range append(append([]perspectives.Perspective(nil), perspectives.DefaultPerspectives...), perspectives.PerspectivePlanMatch, perspectives.PerspectiveFinalReview) {
		if !wide.Known(p) {
			t.Errorf("AcceptingBuiltins() does not accept built-in %q", p)
		}
	}
	if !wide.Known("api-compat") {
		t.Error("AcceptingBuiltins() dropped the hive's own perspective")
	}
	if got := wide.Focus("api-compat"); got != "public API breakage" {
		t.Fatalf("focus not carried over: %q", got)
	}
	// The original set is unchanged: it still does not know plan_match.
	if set.Known(perspectives.PerspectivePlanMatch) {
		t.Error("AcceptingBuiltins() widened the original set")
	}
}

func TestAcceptingExtra(t *testing.T) {
	set, err := perspectives.NewPerspectiveSet([]string{"api-compat"}, map[string]string{"api-compat": "public API breakage"})
	if err != nil {
		t.Fatalf("NewPerspectiveSet: %v", err)
	}
	// No extras: same as AcceptingBuiltins.
	base := set.AcceptingExtra()
	if base.Len() != set.AcceptingBuiltins().Len() {
		t.Fatalf("AcceptingExtra() with no extras = %d, want %d", base.Len(), set.AcceptingBuiltins().Len())
	}
	wide := set.AcceptingExtra("historical-persp", "api-compat", "", "security")
	if !wide.Known("historical-persp") {
		t.Error("AcceptingExtra() dropped the extra perspective")
	}
	if got := wide.Len(); got != base.Len()+1 {
		t.Fatalf("AcceptingExtra() = %d perspectives, want %d (duplicates and blanks skipped)", got, base.Len()+1)
	}
}
