package autobalance

import (
	"testing"
	"time"
)

// Auto's own pieces of the rules (hivecommons/hive#28692, plan step 3): the
// bounds that clip a plan and the wait after a change. The rules themselves
// are flow_test.go's; applying is the dashboard's.

func TestBoundFlowChanges(t *testing.T) {
	plan := []Change{
		{Agent: "strategist", Mode: "busy", From: "1h", To: "2h"},
		{Agent: "scanner", Mode: "busy", From: "3h", To: "4h"},
		{Agent: "odd", Mode: "busy", From: "pause", To: "schedule"},
	}
	names := func(changes []Change) string {
		out := ""
		for _, c := range changes {
			out += c.Agent + ","
		}
		return out
	}
	for name, c := range map[string]struct {
		bound FlowAutoBounds
		want  string
	}{
		"no bounds keep the whole plan":            {FlowAutoBounds{}, "strategist,scanner,odd,"},
		"a producer left out is dropped":           {FlowAutoBounds{Producers: map[string]bool{"scanner": true}}, "scanner,"},
		"a floor drops a step that is too fast":    {FlowAutoBounds{Min: 3 * time.Hour}, "scanner,"},
		"a ceiling drops a step that is too slow":  {FlowAutoBounds{Max: 3 * time.Hour}, "strategist,"},
		"a range the steps stay inside keeps them": {FlowAutoBounds{Min: time.Hour, Max: 8 * time.Hour}, "strategist,scanner,"},
		"a value not of the ladder is dropped":     {FlowAutoBounds{Max: 8 * time.Hour}, "strategist,scanner,"},
	} {
		if got := names(BoundFlowChanges(plan, c.bound)); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestFlowEvery(t *testing.T) {
	for s, want := range map[string]time.Duration{"30m": 30 * time.Minute, "4h": 4 * time.Hour, "90m": 90 * time.Minute} {
		if got, ok := flowEvery(s); !ok || got != want {
			t.Errorf("flowEvery(%q) = %v, %t", s, got, ok)
		}
	}
	for _, s := range []string{"", "pause", "schedule", "0h", "mx", "h"} {
		if got, ok := flowEvery(s); ok {
			t.Errorf("flowEvery(%q) = %v, accepted", s, got)
		}
	}
}

func TestFlowCooldownWait(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) FlowReadings {
		return FlowReadings{Now: now, StartedAt: now.Add(-24 * time.Hour), LastChange: now.Add(-d)}
	}
	// The default cool-down is an hour: a change half an hour ago holds.
	if a := AdviseFlow(ago(30*time.Minute), FlowTargets{}); a.State != FlowHold {
		t.Fatalf("default: %s, want a hold", a.State)
	}
	// A shorter wait the owner set lets the same change through.
	r := ago(30 * time.Minute)
	r.Cooldown = 20 * time.Minute
	if a := AdviseFlow(r, FlowTargets{}); a.State == FlowHold {
		t.Fatalf("short wait: %s, want no hold", a.State)
	}
	// A longer one holds a change the default would have let through.
	r = ago(90 * time.Minute)
	r.Cooldown = 2 * time.Hour
	if a := AdviseFlow(r, FlowTargets{}); a.State != FlowHold || a.Until == nil {
		t.Fatalf("long wait: %+v, want a hold with an end", a)
	}
}

func TestFlowWaitWords(t *testing.T) {
	if got := flowWaitWords(time.Hour); got != "hour" {
		t.Errorf("an hour: %q", got)
	}
	if got := flowWaitWords(2 * time.Hour); got != "2 hours" {
		t.Errorf("two hours: %q", got)
	}
	if got := flowWaitWords(90 * time.Minute); got != "90 minutes" {
		t.Errorf("90 minutes: %q", got)
	}
	if got := flowWaitWords(90 * time.Second); got != "2 minutes" {
		t.Errorf("90 seconds: %q", got)
	}
}
