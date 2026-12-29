package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestStackedPRsPolicyDefaultsOn(t *testing.T) {
	var g GovernorConfig
	got := g.StackedPRsPolicyFor("tuna-os/tuna-desktop")
	want := StackedPRsPolicy{Enabled: true, HeadContainment: true, BodyConvention: true, OnStackMerged: StackMergedOff, Mode: StackModeOff, MaxLayers: DefaultStackMaxLayers}
	if got != want {
		t.Fatalf("default policy = %+v, want %+v", got, want)
	}
	if !got.Detects() {
		t.Fatal("default policy does not detect")
	}
}

func TestStackedPRsPolicyPerRepoOverride(t *testing.T) {
	src := `
stacked_prs:
  on_stack_merged: label
  body_convention: false
  per_repo:
    Tuna-OS/Tuna-Desktop:
      on_stack_merged: close
    other:
      enabled: false
`
	var g GovernorConfig
	if err := yaml.Unmarshal([]byte(src), &g); err != nil {
		t.Fatal(err)
	}
	if err := g.StackedPRs.Validate(); err != nil {
		t.Fatal(err)
	}
	td := g.StackedPRsPolicyFor("tuna-os/tuna-desktop")
	if td.OnStackMerged != StackMergedClose || td.BodyConvention || !td.Enabled || !td.HeadContainment {
		t.Fatalf("tuna-desktop = %+v, want close, body off (hive-wide), on", td)
	}
	if o := g.StackedPRsPolicyFor("acme/other"); o.Enabled || o.Detects() {
		t.Fatalf("bare-name override not applied: %+v", o)
	}
	if x := g.StackedPRsPolicyFor("acme/x"); x.OnStackMerged != StackMergedLabel || !x.Enabled {
		t.Fatalf("hive-wide = %+v, want label", x)
	}
}

func TestStackedPRsActiveStackingIsIndependentOfEnabled(t *testing.T) {
	src := `
stacked_prs:
  enabled: false
  mode: dependent
`
	var g GovernorConfig
	if err := yaml.Unmarshal([]byte(src), &g); err != nil {
		t.Fatal(err)
	}
	p := g.StackedPRsPolicyFor("acme/x")
	if p.Enabled || p.Detects() {
		t.Fatalf("enabled: false still detects: %+v", p)
	}
	if !p.ActiveStacking() {
		t.Fatalf("mode: dependent with enabled: false does not actively stack: %+v", p)
	}
	p.Mode = StackModeOff
	if p.ActiveStacking() {
		t.Fatal("mode: off actively stacks")
	}
	p.Mode = StackModeFamily
	if !p.ActiveStacking() {
		t.Fatal("mode: family does not actively stack")
	}
}

func TestStackedPRsValidateRejectsUnknownAction(t *testing.T) {
	c := StackedPRsConfig{PerRepo: map[string]StackedPRsRepo{"a/b": {OnStackMerged: "delete"}}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "per_repo[a/b].on_stack_merged") {
		t.Fatalf("Validate = %v, want an on_stack_merged error", err)
	}
}

func TestStackedPRsModeAndMaxLayers(t *testing.T) {
	var none GovernorConfig
	if d := none.StackedPRsPolicyFor("acme/x"); d.Mode != StackModeOff || d.MaxLayers != 4 {
		t.Fatalf("defaults = %+v, want off, 4", d)
	}
	src := `
stacked_prs:
  mode: dependent
  max_layers: 6
  per_repo:
    acme/fam:
      mode: Family
      max_layers: 2
    acme/layers:
      max_layers: 3
    acme/mode:
      mode: off
`
	var g GovernorConfig
	if err := yaml.Unmarshal([]byte(src), &g); err != nil {
		t.Fatal(err)
	}
	if err := g.StackedPRs.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		repo   string
		mode   string
		layers int
	}{
		{"acme/x", StackModeDependent, 6},
		{"acme/fam", StackModeFamily, 2},
		{"acme/layers", StackModeDependent, 3},
		{"acme/mode", StackModeOff, 6},
	} {
		p := g.StackedPRsPolicyFor(tc.repo)
		if p.Mode != tc.mode || p.MaxLayers != tc.layers {
			t.Fatalf("%s = %+v, want mode %s, max_layers %d", tc.repo, p, tc.mode, tc.layers)
		}
	}
}

func TestStackedPRsValidateRejectsBadModeAndMaxLayers(t *testing.T) {
	c := StackedPRsConfig{StackedPRsRepo: StackedPRsRepo{Mode: "chain"}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "mode") || !strings.Contains(err.Error(), `"chain"`) {
		t.Fatalf("Validate = %v, want a mode error naming chain", err)
	}
	zero := 0
	c = StackedPRsConfig{PerRepo: map[string]StackedPRsRepo{"a/b": {MaxLayers: &zero}}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "per_repo[a/b].max_layers") {
		t.Fatalf("Validate = %v, want a max_layers error", err)
	}
}

func TestNormalizeStackMergedActionSpellings(t *testing.T) {
	for in, want := range map[string]string{
		"none":    StackMergedOff,
		"false":   StackMergedOff,
		" Label ": StackMergedLabel,
		"CLOSE":   StackMergedClose,
		"delete":  "",
	} {
		if got := NormalizeStackMergedAction(in); got != want {
			t.Errorf("NormalizeStackMergedAction(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRerunQueueLimitEffective(t *testing.T) {
	var c GovernorCIConfig
	if got := c.RerunQueueLimitEffective(); got != DefaultRerunQueueLimit {
		t.Fatalf("default = %d", got)
	}
	zero, neg, five := 0, -3, 5
	for _, tc := range []struct {
		v    *int
		want int
	}{{&zero, 0}, {&neg, 0}, {&five, 5}} {
		c.RerunQueueLimit = tc.v
		if got := c.RerunQueueLimitEffective(); got != tc.want {
			t.Fatalf("limit %d = %d, want %d", *tc.v, got, tc.want)
		}
	}
}
