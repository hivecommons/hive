package workflowmodel

import (
	"fmt"
	"strings"
	"time"
)

// This file holds the worker lane's mode and clocks
// (hivecommons/hive#28663): whether a repository's items follow the simple
// or the detailed workflow, and the hold and takeover clocks a pull request
// in progress runs on. Each field mirrors one hub setting of the same name;
// a workflow that declares none of them keeps the hive's settings, so
// hive-default's file and every workflow that leaves the section out are
// unchanged, and each field falls back to the hive's setting when a bundle
// leaves it out.

// Worker modes, mirroring the hub.workflow_mode values.
const (
	WorkerModeSimple   = "simple"
	WorkerModeDetailed = "detailed"
)

// WorkerSpec is a workflow's worker-lane declarations: the mode and the
// hold and takeover clocks. Zero on a workflow that declares none, so the
// hash of an existing model does not change.
type WorkerSpec struct {
	// Mode is "simple" or "detailed" (hub.workflow_mode). Empty keeps the
	// hive's setting.
	Mode string `json:"mode,omitempty"`
	// SimpleParkedFix mirrors hub.simple_parked_fix. Nil keeps the hive's
	// setting.
	SimpleParkedFix *bool `json:"simpleParkedFix,omitempty"`
	// PRWaitOwnDraftIdle, PRWaitOfferLimit, PRWaitRecheck, PRCopyAfter,
	// PRStuckAfter and PRRetryPauseMax mirror the hub settings of the same
	// names: a Go duration ("30m") or "off" where the setting accepts it
	// (PRWaitOwnDraftIdle, PRCopyAfter and PRStuckAfter). Empty keeps the
	// hive's setting.
	PRWaitOwnDraftIdle string `json:"prWaitOwnDraftIdle,omitempty"`
	PRWaitOfferLimit   string `json:"prWaitOfferLimit,omitempty"`
	PRWaitRecheck      string `json:"prWaitRecheck,omitempty"`
	PRCopyAfter        string `json:"prCopyAfter,omitempty"`
	PRStuckAfter       string `json:"prStuckAfter,omitempty"`
	PRRetryPauseMax    string `json:"prRetryPauseMax,omitempty"`
	// PRTakeoverLimit mirrors hub.pr_takeover_limit. Nil keeps the hive's
	// setting; negative switches takeovers off, as the setting does.
	PRTakeoverLimit *int `json:"prTakeoverLimit,omitempty"`
}

// ClockWait is one declared clock: how long to wait, or off. Wait is zero
// when On is false.
type ClockWait struct {
	Wait time.Duration
	On   bool
}

// Worker is the compiled WorkerSpec. A nil field means the workflow does
// not declare it and the hive's setting applies; a non-nil field is the
// workflow's own value, parsed.
type Worker struct {
	// SimpleMode is the declared mode: true for simple, false for detailed.
	SimpleMode *bool
	// SimpleParkedFix is the declared hub.simple_parked_fix.
	SimpleParkedFix *bool
	// PRWaitOwnDraftIdle, PRCopyAfter and PRStuckAfter are declared clocks
	// that accept "off".
	PRWaitOwnDraftIdle *ClockWait
	PRCopyAfter        *ClockWait
	PRStuckAfter       *ClockWait
	// PRWaitOfferLimit, PRWaitRecheck and PRRetryPauseMax are declared
	// waits; the settings they mirror take no "off".
	PRWaitOfferLimit *time.Duration
	PRWaitRecheck    *time.Duration
	PRRetryPauseMax  *time.Duration
	// PRTakeoverLimit is the declared takeover limit, negative for off.
	PRTakeoverLimit *int
}

// CompileWorker checks and compiles a WorkerSpec. It returns every problem
// it finds, so an editor can show them at once. A zero spec compiles to
// nil: the workflow declares nothing and the hive's settings apply.
func CompileWorker(ws WorkerSpec) (*Worker, []string) {
	if ws == (WorkerSpec{}) {
		return nil, nil
	}
	var errs []string
	out := &Worker{}
	if mode := strings.ToLower(strings.TrimSpace(ws.Mode)); mode != "" {
		on := mode == WorkerModeSimple
		if !on && mode != WorkerModeDetailed {
			errs = append(errs, fmt.Sprintf("spec.worker.mode %q is not one of %s, %s", ws.Mode, WorkerModeSimple, WorkerModeDetailed))
		} else {
			out.SimpleMode = &on
		}
	}
	out.SimpleParkedFix = ws.SimpleParkedFix
	clock := func(field, raw string) *ClockWait {
		if strings.TrimSpace(raw) == "" {
			return nil
		}
		if strings.EqualFold(strings.TrimSpace(raw), "off") {
			return &ClockWait{On: false}
		}
		d, err := time.ParseDuration(strings.TrimSpace(raw))
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Sprintf("spec.worker.%s %q is not a positive duration or \"off\"", field, raw))
			return nil
		}
		return &ClockWait{Wait: d, On: true}
	}
	wait := func(field, raw string) *time.Duration {
		if strings.TrimSpace(raw) == "" {
			return nil
		}
		d, err := time.ParseDuration(strings.TrimSpace(raw))
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Sprintf("spec.worker.%s %q is not a positive duration", field, raw))
			return nil
		}
		return &d
	}
	out.PRWaitOwnDraftIdle = clock("prWaitOwnDraftIdle", ws.PRWaitOwnDraftIdle)
	out.PRCopyAfter = clock("prCopyAfter", ws.PRCopyAfter)
	out.PRStuckAfter = clock("prStuckAfter", ws.PRStuckAfter)
	out.PRWaitOfferLimit = wait("prWaitOfferLimit", ws.PRWaitOfferLimit)
	out.PRWaitRecheck = wait("prWaitRecheck", ws.PRWaitRecheck)
	out.PRRetryPauseMax = wait("prRetryPauseMax", ws.PRRetryPauseMax)
	if ws.PRTakeoverLimit != nil {
		n := *ws.PRTakeoverLimit
		out.PRTakeoverLimit = &n
	}
	if len(errs) > 0 {
		return nil, errs
	}
	return out, nil
}

// EffectiveWorkerMode returns the mode the workflow runs its repositories'
// worker lane in: its own declaration, or the hive's hiveMode (already
// resolved, "simple" or "detailed") when it declares none.
func (p *Profile) EffectiveWorkerMode(hiveMode string) string {
	if p == nil || p.Worker == nil || p.Worker.SimpleMode == nil {
		return hiveMode
	}
	if *p.Worker.SimpleMode {
		return WorkerModeSimple
	}
	return WorkerModeDetailed
}

// SimpleWorkflow reports whether the workflow's repositories follow the
// simple worker lane. hiveSimple is the hive's own answer for the same
// question.
func (p *Profile) SimpleWorkflow(hiveSimple bool) bool {
	if p == nil || p.Worker == nil || p.Worker.SimpleMode == nil {
		return hiveSimple
	}
	return *p.Worker.SimpleMode
}
