package config

import (
	"testing"
	"time"
)

// ReviewFanOutImplied is display-only state: it reports that this process
// turned fan-out on because require_approval was set, after the resolved
// config already reads FanOut true. Nil-safe like the setters that populate
// it.
func TestReviewFanOutImplied(t *testing.T) {
	var c *Config
	if c.ReviewFanOutImplied() {
		t.Fatal("nil Config reports implied fan-out")
	}
	c = &Config{}
	if c.ReviewFanOutImplied() {
		t.Fatal("empty Config reports implied fan-out")
	}
	c.Review.fanOutImplied = true
	if !c.ReviewFanOutImplied() {
		t.Fatal("Config with fanOutImplied set reports it as not implied")
	}
}

// auto_merge.min_head_age: unset means the fail-closed default quiet period,
// a set value wins.
func TestAutoMergeEffectiveMinHeadAge(t *testing.T) {
	if got := (AutoMergeConfig{}).EffectiveMinHeadAge(); got != DefaultAutoMergeMinHeadAge {
		t.Fatalf("EffectiveMinHeadAge() = %s, want the default %s", got, DefaultAutoMergeMinHeadAge)
	}
	if got := (AutoMergeConfig{MinHeadAge: 10 * time.Minute}).EffectiveMinHeadAge(); got != 10*time.Minute {
		t.Fatalf("EffectiveMinHeadAge(10m) = %s", got)
	}
}
