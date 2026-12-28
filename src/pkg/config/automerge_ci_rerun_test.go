package config

import (
	"testing"
	"time"
)

func TestCIRerunConfigDefaultsAndValidation(t *testing.T) {
	var c CIRerunConfig
	if c.IsEnabled() || c.EffectiveMaxPerHead() != DefaultCIRerunMaxPerHead || c.EffectiveRequiredCheckReportGrace() != DefaultRequiredCheckReportGrace {
		t.Fatalf("defaults = %v %d %v", c.IsEnabled(), c.EffectiveMaxPerHead(), c.EffectiveRequiredCheckReportGrace())
	}
	// Unset, the one re-run a worker asked for is on and the others are off
	// (hivecommons/hive#27632).
	if !c.NoChangeIsEnabled() {
		t.Fatal("unset: the re-run a worker asked for is off")
	}
	off := false
	c = CIRerunConfig{Enabled: &off, MaxPerHead: 1, RequiredCheckReportGrace: "0"}
	if c.NoChangeIsEnabled() {
		t.Fatal("enabled: false leaves the re-run a worker asked for on")
	}
	if c.IsEnabled() || c.EffectiveMaxPerHead() != 1 || c.EffectiveRequiredCheckReportGrace() != 0 || c.Validate() != nil {
		t.Fatalf("explicit values not kept: %+v", c)
	}
	on := true
	if !(CIRerunConfig{Enabled: &on}).IsEnabled() || !(CIRerunConfig{Enabled: &on}).NoChangeIsEnabled() {
		t.Fatal("enabled: true does not turn the re-runs on")
	}
	if got := (CIRerunConfig{RequiredCheckReportGrace: "90m"}).EffectiveRequiredCheckReportGrace(); got != 90*time.Minute {
		t.Fatalf("grace = %v, want 90m", got)
	}
	for _, bad := range []CIRerunConfig{{MaxPerHead: -1}, {RequiredCheckReportGrace: "soon"}, {RequiredCheckReportGrace: "-1m"}} {
		if bad.Validate() == nil {
			t.Fatalf("%+v validated", bad)
		}
	}
	var m MergeTrainAutoMergeConfig
	if m.EffectiveRequeueTurnsPerPass() != DefaultMergeTrainRequeueTurnsPerPass {
		t.Fatalf("requeue turns = %d", m.EffectiveRequeueTurnsPerPass())
	}
	zero, negative := 0, -1
	if m.RequeueTurnsPerPass = &zero; m.EffectiveRequeueTurnsPerPass() != 0 || m.Validate() != nil {
		t.Fatal("an explicit 0 is off")
	}
	if m.RequeueTurnsPerPass = &negative; m.Validate() == nil {
		t.Fatal("a negative requeue_turns_per_pass validated")
	}
}

// auto_merge.ci_rerun.before_asking is on unless switched off, and the re-run
// nobody asked for also stops with `enabled: false`.
func TestCIRerunBeforeAsking(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name          string
		cfg           CIRerunConfig
		acts, cutOffs bool
	}{
		{"nothing set", CIRerunConfig{}, true, true},
		{"before_asking: true", CIRerunConfig{BeforeAsking: &on}, true, true},
		{"before_asking: false", CIRerunConfig{BeforeAsking: &off}, false, false},
		{"enabled: false", CIRerunConfig{Enabled: &off}, true, false},
		{"enabled: true, before_asking: false", CIRerunConfig{Enabled: &on, BeforeAsking: &off}, false, false},
	} {
		if got := tc.cfg.ActsBeforeAsking(); got != tc.acts {
			t.Errorf("%s: acts before asking = %v, want %v", tc.name, got, tc.acts)
		}
		if got := tc.cfg.CutOffIsEnabled(); got != tc.cutOffs {
			t.Errorf("%s: re-runs a cut-off head = %v, want %v", tc.name, got, tc.cutOffs)
		}
		if err := tc.cfg.Validate(); err != nil {
			t.Errorf("%s: Validate = %v", tc.name, err)
		}
	}
}
