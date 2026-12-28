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
