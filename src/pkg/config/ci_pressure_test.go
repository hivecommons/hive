package config

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestCIPressureDefaults(t *testing.T) {
	got := GovernorConfig{}.CIPressure()
	want := CIPressureConfig{
		Mode: "observe", QueuedBusy: 5, QueuedSaturated: 20,
		OldestQueuedBusy: 10 * time.Minute, OldestQueuedSaturated: 30 * time.Minute, Scope: "repo",
	}
	if got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
}

func TestCIPressureYAMLOverridesAndValidation(t *testing.T) {
	var g GovernorConfig
	src := "ci_pressure:\n  mode: off\n  queued_busy: 2\n  oldest_queued_busy: 3m\n  scope: org\n"
	if err := yaml.Unmarshal([]byte(src), &g); err != nil {
		t.Fatal(err)
	}
	got := g.CIPressure()
	if got.Mode != "off" || got.QueuedBusy != 2 || got.QueuedSaturated != 20 || got.OldestQueuedBusy != 3*time.Minute || got.Scope != "org" {
		t.Fatalf("overrides = %+v", got)
	}
	for name, c := range map[string]CIPressureConfig{
		"bad mode":  {Mode: "block"},
		"bad scope": {Scope: "global"},
		"negative":  {QueuedBusy: -1},
	} {
		if validateCIPressure(c) == nil {
			t.Errorf("%s: want a validation error", name)
		}
	}
	if err := validateCIPressure(CIPressureConfig{Mode: "enforce", Scope: "org"}); err != nil {
		t.Errorf("enforce/org must validate: %v", err)
	}
}
