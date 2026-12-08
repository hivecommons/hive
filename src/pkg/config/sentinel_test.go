package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/sentinel"
)

func TestSentinelConfigDefaults(t *testing.T) {
	var s SentinelConfig
	if !s.IsEnabled() {
		t.Fatal("unset sentinel must be enabled")
	}
	if s.LabelOrDefault() != DefaultSentinelLabel {
		t.Fatalf("label=%q", s.LabelOrDefault())
	}
	if s.MaxActionsOrDefault() != DefaultSentinelMaxActions {
		t.Fatalf("max=%d", s.MaxActionsOrDefault())
	}
	if !reflect.DeepEqual(s.EffectiveSensitivePaths(), sentinel.DefaultSensitivePaths) {
		t.Fatal("nil sensitive_paths should resolve to defaults")
	}
	if !s.RepoAllowed("any/repo") {
		t.Fatal("empty repos means all")
	}
	if ec := s.EvaluatorConfig(); ec.SensitivePaths != nil || len(ec.Disabled) != 0 {
		t.Fatalf("evaluator config should pass through zero values: %+v", ec)
	}
}

func TestSentinelConfigOverrides(t *testing.T) {
	off := false
	s := SentinelConfig{
		Enabled:           &off,
		Label:             "  needs-security-look ",
		SensitivePaths:    []string{},
		DisabledBehaviors: []string{sentinel.RuleTestRemoval},
		ExemptLogins:      []string{"dependabot[bot]"},
		Repos:             []string{"Org/Repo"},
		MaxActions:        3,
	}
	if s.IsEnabled() {
		t.Fatal("explicit false must disable")
	}
	if s.LabelOrDefault() != "needs-security-look" {
		t.Fatalf("label=%q", s.LabelOrDefault())
	}
	if s.MaxActionsOrDefault() != 3 {
		t.Fatalf("max=%d", s.MaxActionsOrDefault())
	}
	if got := s.EffectiveSensitivePaths(); got == nil || len(got) != 0 {
		t.Fatalf("explicit empty list must stay empty, got %v", got)
	}
	if !s.RepoAllowed(" org/repo ") || s.RepoAllowed("org/other") {
		t.Fatal("repo allow-list should be case-insensitive and exact")
	}
	ec := s.EvaluatorConfig()
	if !reflect.DeepEqual(ec.Disabled, []string{sentinel.RuleTestRemoval}) || !reflect.DeepEqual(ec.ExemptLogins, []string{"dependabot[bot]"}) {
		t.Fatalf("evaluator config mismatch: %+v", ec)
	}
}

func TestValidateSentinel(t *testing.T) {
	if err := ValidateSentinel(SentinelConfig{DisabledBehaviors: []string{" Test_Removal "}}); err != nil {
		t.Fatalf("known rule (any case/space) should validate: %v", err)
	}
	err := ValidateSentinel(SentinelConfig{DisabledBehaviors: []string{"nope"}})
	if err == nil || !strings.Contains(err.Error(), "unknown behavior") {
		t.Fatalf("unknown rule should fail: %v", err)
	}
	if err := ValidateSentinel(SentinelConfig{SensitivePaths: []string{"OWNERS", " "}}); err == nil {
		t.Fatal("blank pattern should fail")
	}
	if err := ValidateSentinel(SentinelConfig{MaxActions: -1}); err == nil {
		t.Fatal("negative max_actions should fail")
	}
}

func TestSentinelBehaviorsAndDefaultPaths(t *testing.T) {
	bs := SentinelBehaviors()
	if len(bs) != len(sentinel.AllRules) {
		t.Fatalf("behaviors = %d, want %d", len(bs), len(sentinel.AllRules))
	}
	for i, b := range bs {
		if b.Name != sentinel.AllRules[i] || b.Description == "" {
			t.Fatalf("behavior %d = %+v", i, b)
		}
	}
	paths := DefaultSentinelSensitivePaths()
	if len(paths) != len(sentinel.DefaultSensitivePaths) {
		t.Fatal("default paths length mismatch")
	}
	paths[0] = "mutated"
	if sentinel.DefaultSensitivePaths[0] == "mutated" {
		t.Fatal("DefaultSentinelSensitivePaths must return a copy")
	}
}

func TestSentinelLabelDescriptionFitsGitHubLimit(t *testing.T) {
	d := DefaultSentinelLabelDescription
	if len(d) > GitHubLabelDescriptionMax {
		t.Fatalf("description is %d bytes, over the %d-byte GitHub label cap: %q", len(d), GitHubLabelDescriptionMax, d)
	}
	for _, dash := range []string{"—", "–"} {
		if strings.Contains(d, dash) {
			t.Fatalf("description contains a forbidden dash %q: %q", dash, d)
		}
	}
	if len(LegacySentinelLabelDescription) <= GitHubLabelDescriptionMax {
		t.Fatal("legacy description should be the over-long pre-fix text")
	}
}

// sentinel.auto_refine (#22248) is strictly opt-in: the zero value is off,
// N defaults to 3, the cap defaults to 5 and can never exceed the hard
// ceiling, and validation refuses N of 1 and a cap above the ceiling.
func TestSentinelAutoRefineDefaultsAndValidation(t *testing.T) {
	var s SentinelConfig
	if s.AutoRefine.Enabled {
		t.Fatal("auto-refinement must default off")
	}
	if got := s.AutoRefine.MinReleasesOrDefault(); got != 3 || got != DefaultSentinelAutoRefineMinReleases {
		t.Fatalf("N default=%d, want 3", got)
	}
	if got := s.AutoRefine.MaxShapesOrDefault(); got != DefaultSentinelAutoRefineMaxShapes {
		t.Fatalf("cap default=%d", got)
	}
	if got := (SentinelAutoRefine{MaxShapes: 1000}).MaxShapesOrDefault(); got != MaxSentinelAutoRefineShapes {
		t.Fatalf("cap must clamp to the hard ceiling, got %d", got)
	}
	if err := ValidateSentinel(SentinelConfig{AutoRefine: SentinelAutoRefine{Enabled: true, MinReleases: 2, MaxShapes: MaxSentinelAutoRefineShapes}}); err != nil {
		t.Fatalf("valid auto_refine refused: %v", err)
	}
	for name, a := range map[string]SentinelAutoRefine{
		"one release":      {MinReleases: 1},
		"negative N":       {MinReleases: -1},
		"negative cap":     {MaxShapes: -1},
		"cap over ceiling": {MaxShapes: MaxSentinelAutoRefineShapes + 1},
	} {
		if err := ValidateSentinel(SentinelConfig{AutoRefine: a}); err == nil || !strings.Contains(err.Error(), "auto_refine") {
			t.Fatalf("%s: want an auto_refine error, got %v", name, err)
		}
	}
}
