package config

import (
	"testing"
	"time"
)

// Unset answers a worker's report and re-runs nothing else; false stops both and
// true allows both (hivecommons/hive#27632).
func TestCIRerunAnswersWorkerReportUnlessTurnedOff(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name            string
		enabled         *bool
		answers, unasks bool
	}{{"unset", nil, true, false}, {"true", &on, true, true}, {"false", &off, false, false}} {
		c := CIRerunConfig{Enabled: tc.enabled}
		if c.AnswersWorkerReport() != tc.answers || c.IsEnabled() != tc.unasks {
			t.Errorf("%s: answers a worker %v, re-runs unasked %v, want %v and %v", tc.name, c.AnswersWorkerReport(), c.IsEnabled(), tc.answers, tc.unasks)
		}
	}
}

func TestCIRerunConfigDefaultsAndValidation(t *testing.T) {
	var c CIRerunConfig
	if c.IsEnabled() || c.EffectiveMaxPerHead() != DefaultCIRerunMaxPerHead || c.EffectiveRequiredCheckReportGrace() != DefaultRequiredCheckReportGrace {
		t.Fatalf("defaults = %v %d %v", c.IsEnabled(), c.EffectiveMaxPerHead(), c.EffectiveRequiredCheckReportGrace())
	}
	off := false
	c = CIRerunConfig{Enabled: &off, MaxPerHead: 1, RequiredCheckReportGrace: "0"}
	if c.IsEnabled() || c.EffectiveMaxPerHead() != 1 || c.EffectiveRequiredCheckReportGrace() != 0 || c.Validate() != nil {
		t.Fatalf("explicit values not kept: %+v", c)
	}
	on := true
	if !(CIRerunConfig{Enabled: &on}).IsEnabled() {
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
