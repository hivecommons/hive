package taskworkflow

import (
	"errors"
	"strings"
	"time"
)

// AuditScheduleSkipped is recorded when a schedule fires while a run of the
// same workflow is still active: runs of one workflow never overlap from
// the schedule.
const AuditScheduleSkipped = "task_workflow_schedule_skipped"

// AuditScheduleFailed is recorded when a schedule fires but the run cannot
// start (the workflow no longer validates, a param is missing).
const AuditScheduleFailed = "task_workflow_schedule_failed"

// Scheduler fires spec schedules. It remembers, per workflow, the last time
// it checked; a fire time between that and now starts a run. Fire times
// missed while hive was down are not replayed: the first check after boot
// only looks forward.
type Scheduler struct {
	eng  *Engine
	last map[string]time.Time
	// specs remembers which cron+tz each workflow was last checked with, so
	// an edited schedule starts counting from the edit.
	specs map[string]string
}

// NewScheduler returns a scheduler over eng.
func NewScheduler(eng *Engine) *Scheduler {
	return &Scheduler{eng: eng, last: map[string]time.Time{}, specs: map[string]string{}}
}

// Tick checks every enabled workflow's schedule once and starts the runs
// that are due. It returns the ids of the runs it started.
func (s *Scheduler) Tick(now time.Time) []string {
	defs, err := s.eng.store.Definitions()
	if err != nil {
		s.eng.logger.Warn("task workflows: cannot list definitions for schedules", "error", err)
		return nil
	}
	var started []string
	seen := map[string]bool{}
	for _, d := range defs {
		sch := d.Workflow.Spec.Schedule
		if !d.Enabled || sch == nil {
			continue
		}
		key := strings.TrimSpace(sch.Cron) + "|" + strings.TrimSpace(sch.TZ)
		seen[d.Name] = true
		prev, ok := s.last[d.Name]
		if !ok || s.specs[d.Name] != key {
			s.last[d.Name], s.specs[d.Name] = now, key
			continue
		}
		s.last[d.Name] = now
		due, ok := scheduleDue(sch, prev, now)
		if !ok || !due {
			continue
		}
		r, err := s.eng.Start(d.Name, sch.Params, Trigger{Kind: TriggerSchedule, By: "schedule"})
		if errors.Is(err, ErrRunActive) || errors.Is(err, ErrTooManyRuns) {
			s.eng.auditf(AuditScheduleSkipped, "schedule", "", "workflow=%s reason=%s", d.Name, err)
			continue
		}
		if err != nil {
			s.eng.auditf(AuditScheduleFailed, "schedule", "", "workflow=%s error=%s", d.Name, err)
			continue
		}
		started = append(started, r.ID)
	}
	for name := range s.last {
		if !seen[name] {
			delete(s.last, name)
			delete(s.specs, name)
		}
	}
	return started
}

// Reset forgets every workflow's last check, so the next Tick only looks
// forward. Call it when schedules are turned back on: fire times that fell
// while they were off are not replayed.
func (s *Scheduler) Reset() {
	s.last = map[string]time.Time{}
	s.specs = map[string]string{}
}

// scheduleDue reports whether sch has a fire time in (prev, now]. ok is
// false when the schedule does not parse.
func scheduleDue(sch *Schedule, prev, now time.Time) (due, ok bool) {
	loc, err := time.LoadLocation(strings.TrimSpace(sch.TZ))
	if err != nil {
		return false, false
	}
	spec, err := cronParser.Parse(strings.TrimSpace(sch.Cron))
	if err != nil {
		return false, false
	}
	next := spec.Next(prev.In(loc))
	return !next.After(now.In(loc)), true
}
