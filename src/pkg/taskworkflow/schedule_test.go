package taskworkflow

import (
	"strings"
	"testing"
	"time"
)

const scheduledYAML = `
apiVersion: workflow.hivecommons.dev/v1alpha1
kind: TaskWorkflow
metadata: {name: nightly}
spec:
  params: [{name: build, required: true}]
  schedule: {cron: "0 2 * * *", tz: UTC, params: {build: nightly}}
  steps:
    - {id: s, agent: a1, prompt: "build {{params.build}}"}
`

func TestSchedulerFiresOnceAndSkipsOverlap(t *testing.T) {
	h := newHarness(t, scheduledYAML, "a1")
	h.clock.t = time.Date(2026, 11, 30, 1, 59, 0, 0, time.UTC)
	s := NewScheduler(h.eng)
	if got := s.Tick(h.clock.now()); len(got) != 0 {
		t.Fatal("the first check after boot only looks forward")
	}
	h.clock.advance(30 * time.Second)
	if got := s.Tick(h.clock.now()); len(got) != 0 {
		t.Fatal("fired early")
	}
	h.clock.advance(40 * time.Second) // 02:00:10
	got := s.Tick(h.clock.now())
	if len(got) != 1 {
		t.Fatalf("want one run at 02:00, got %v", got)
	}
	r := h.run("nightly", got[0])
	if r.Trigger.Kind != TriggerSchedule || r.Params["build"] != "nightly" {
		t.Fatalf("scheduled run %+v", r.Trigger)
	}
	h.clock.advance(time.Minute)
	if again := s.Tick(h.clock.now()); len(again) != 0 {
		t.Fatal("fired twice for one fire time")
	}
	// Next day: the first run is still active, so the fire is skipped.
	h.clock.advance(24 * time.Hour)
	if again := s.Tick(h.clock.now()); len(again) != 0 {
		t.Fatal("overlapping scheduled run started")
	}
	skipped := false
	for _, a := range h.audits {
		if strings.HasPrefix(a, AuditScheduleSkipped) {
			skipped = true
		}
	}
	if !skipped {
		t.Fatal("skipped fire not audited")
	}
}

func TestSchedulerIgnoresDisabled(t *testing.T) {
	h := newHarness(t, scheduledYAML, "a1")
	d, _ := h.store.Definition("nightly")
	d.Enabled = false
	_ = h.store.SaveDefinition(d)
	h.clock.t = time.Date(2026, 11, 30, 1, 59, 0, 0, time.UTC)
	s := NewScheduler(h.eng)
	s.Tick(h.clock.now())
	h.clock.advance(2 * time.Minute)
	if got := s.Tick(h.clock.now()); len(got) != 0 {
		t.Fatal("disabled workflow fired")
	}
}

func TestScheduleDueBadSpec(t *testing.T) {
	now := time.Now()
	if _, ok := scheduleDue(&Schedule{Cron: "bad", TZ: "UTC"}, now, now); ok {
		t.Fatal("bad cron reported ok")
	}
	if _, ok := scheduleDue(&Schedule{Cron: "* * * * *", TZ: "Nowhere/Land"}, now, now); ok {
		t.Fatal("bad tz reported ok")
	}
}

// Reset (schedules turned back on) looks forward only: a fire time that
// fell while schedules were off is not replayed.
func TestSchedulerResetDoesNotReplay(t *testing.T) {
	h := newHarness(t, scheduledYAML, "a1")
	h.clock.t = time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	s := NewScheduler(h.eng)
	s.Tick(h.clock.now())
	h.clock.advance(3 * time.Hour) // 04:00, past the 02:00 fire
	// Control: without Reset, the fire that fell in between is due.
	if due, ok := scheduleDue(&Schedule{Cron: "0 2 * * *", TZ: "UTC"}, s.last["nightly"], h.clock.now()); !ok || !due {
		t.Fatal("control: the 02:00 fire should be due without Reset")
	}
	s.Reset()
	if got := s.Tick(h.clock.now()); len(got) != 0 {
		t.Fatalf("a missed fire was replayed after Reset: %v", got)
	}
	h.clock.advance(23 * time.Hour) // 03:00 next day, past the next fire
	if got := s.Tick(h.clock.now()); len(got) != 1 {
		t.Fatalf("the next fire after Reset did not start a run: %v", got)
	}
}
