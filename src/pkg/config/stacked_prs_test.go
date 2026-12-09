package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestStackedPRsPolicyDefaultsOn(t *testing.T) {
	var g GovernorConfig
	got := g.StackedPRsPolicyFor("tuna-os/tuna-desktop")
	want := StackedPRsPolicy{Enabled: true, HeadContainment: true, BodyConvention: true, OnStackMerged: StackMergedOff}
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

func TestStackedPRsValidateRejectsUnknownAction(t *testing.T) {
	c := StackedPRsConfig{PerRepo: map[string]StackedPRsRepo{"a/b": {OnStackMerged: "delete"}}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "per_repo[a/b].on_stack_merged") {
		t.Fatalf("Validate = %v, want an on_stack_merged error", err)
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
