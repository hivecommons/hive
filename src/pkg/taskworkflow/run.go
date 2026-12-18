package taskworkflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// SchemaVersion is the version of every persisted task workflow file
// (Definition and Run). Bump it on a change a reader could notice other
// than a new field.
const SchemaVersion = 1

// RunStatus is a run's state.
type RunStatus string

// Run states. Paused is a resumable side state (budget exhausted).
const (
	RunPending   RunStatus = "pending"
	RunRunning   RunStatus = "running"
	RunPaused    RunStatus = "paused"
	RunSucceeded RunStatus = "succeeded"
	RunFailed    RunStatus = "failed"
	RunCancelled RunStatus = "cancelled"
)

// Terminal reports whether the run has ended.
func (s RunStatus) Terminal() bool {
	return s == RunSucceeded || s == RunFailed || s == RunCancelled
}

// StepStatus is a step's state within a run.
type StepStatus string

// Step states (design "Runner", "States").
const (
	StepPending          StepStatus = "pending"
	StepAwaitingApproval StepStatus = "awaiting-approval"
	StepQueued           StepStatus = "queued"
	StepRunning          StepStatus = "running"
	StepRetryWait        StepStatus = "retry-wait"
	StepSucceeded        StepStatus = "succeeded"
	StepFailed           StepStatus = "failed"
	StepSkipped          StepStatus = "skipped"
	StepCancelled        StepStatus = "cancelled"
)

// Terminal reports whether the step can no longer change.
func (s StepStatus) Terminal() bool {
	return s == StepSucceeded || s == StepFailed || s == StepSkipped || s == StepCancelled
}

// AttemptStatus is one attempt's state.
type AttemptStatus string

// Attempt states. Dispatching is between asking the runtime to deliver the
// kick and seeing it delivered.
const (
	AttemptDispatching AttemptStatus = "dispatching"
	AttemptRunning     AttemptStatus = "running"
	AttemptSucceeded   AttemptStatus = "succeeded"
	AttemptFailed      AttemptStatus = "failed"
	AttemptCancelled   AttemptStatus = "cancelled"
)

// Active reports whether the attempt holds its agent.
func (s AttemptStatus) Active() bool { return s == AttemptDispatching || s == AttemptRunning }

// Attempt failure reasons (design "Timeouts and turn end").
const (
	ReasonReportedFailed   = "reported-failed"
	ReasonTimeout          = "timeout"
	ReasonNoReport         = "no-report"
	ReasonPreempted        = "preempted"
	ReasonAgentUnavailable = "agent-unavailable"
	ReasonDeliveryFailed   = "delivery-failed"
	ReasonPromptTooLong    = "prompt-too-long"
	ReasonRenderFailed     = "render-failed"
	ReasonRunTimeout       = "run-timeout"
	ReasonCancelled        = "cancelled"
)

// Trigger kinds.
const (
	TriggerManual   = "manual"
	TriggerSchedule = "schedule"
	TriggerToken    = "token"
	TriggerRerun    = "rerun"
	TriggerResume   = "resume"
)

// Trigger records what started a run.
type Trigger struct {
	Kind    string `json:"kind"`
	By      string `json:"by,omitempty"`
	TokenID string `json:"token_id,omitempty"`
	RerunOf string `json:"rerun_of,omitempty"`
	// ResumedFrom is the failed or cancelled run a resume continues.
	ResumedFrom string `json:"resumed_from,omitempty"`
}

// Definition is one saved TaskWorkflow and its catalogue fields.
type Definition struct {
	SchemaVersion int          `json:"schema_version"`
	Name          string       `json:"name"`
	Revision      int          `json:"revision"`
	Enabled       bool         `json:"enabled"`
	Hash          string       `json:"hash"`
	SavedBy       string       `json:"saved_by,omitempty"`
	SavedAt       time.Time    `json:"saved_at"`
	Workflow      TaskWorkflow `json:"workflow"`
}

// Hash is the sha256 of a workflow's canonical JSON, so a run can name the
// exact spec it started from.
func Hash(w *TaskWorkflow) string {
	b, _ := json.Marshal(w)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Run is one execution of a workflow.
type Run struct {
	SchemaVersion int               `json:"schema_version"`
	ID            string            `json:"id"`
	Workflow      string            `json:"workflow"`
	Revision      int               `json:"revision"`
	SpecHash      string            `json:"spec_hash"`
	Spec          TaskWorkflow      `json:"spec"`
	Params        map[string]string `json:"params"`
	Trigger       Trigger           `json:"trigger"`
	Status        RunStatus         `json:"status"`
	// PausedReason says why a paused run is paused ("budget").
	PausedReason string `json:"paused_reason,omitempty"`
	// Stopping is set once a step with on_failure: stop has failed: no new
	// step starts, running attempts finish.
	Stopping   bool       `json:"stopping,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Steps      []StepRun  `json:"steps"`
	// ResumedFrom is the run this one continues (see Engine.Resume).
	ResumedFrom string `json:"resumed_from,omitempty"`
	// Notifications are the outbound notification outcomes for this run
	// (notify.go), newest last, at most maxNotifyRecords. A failed
	// delivery never changes the run's status.
	Notifications []NotifyRecord `json:"notifications,omitempty"`
}

// StepRun is one step's state in a run.
type StepRun struct {
	ID            string     `json:"id"`
	Status        StepStatus `json:"status"`
	Reason        string     `json:"reason,omitempty"`
	ReadyAt       *time.Time `json:"ready_at,omitempty"`
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"`
	ApprovedBy    string     `json:"approved_by,omitempty"`
	// DeliveryFailures counts kicks the runtime could not deliver; they do
	// not use attempts until maxDeliveryFailures.
	DeliveryFailures int       `json:"delivery_failures,omitempty"`
	Result           string    `json:"result,omitempty"`
	ResultTruncated  bool      `json:"result_truncated,omitempty"`
	Attempts         []Attempt `json:"attempts,omitempty"`
	// Reused marks a step carried over from the run this one resumed: it
	// did not run again and Result is the original's.
	Reused bool `json:"reused,omitempty"`
}

// Attempt is one try of a step on one agent.
type Attempt struct {
	N               int           `json:"n"`
	Agent           string        `json:"agent"`
	Status          AttemptStatus `json:"status"`
	Reason          string        `json:"reason,omitempty"`
	Result          string        `json:"result,omitempty"`
	ResultTruncated bool          `json:"result_truncated,omitempty"`
	DispatchedAt    time.Time     `json:"dispatched_at"`
	KickedAt        *time.Time    `json:"kicked_at,omitempty"`
	TurnEndedAt     *time.Time    `json:"turn_ended_at,omitempty"`
	FinishedAt      *time.Time    `json:"finished_at,omitempty"`
	// Progress is the latest hive-step-progress report of a running attempt.
	Progress *Progress `json:"progress,omitempty"`
}

// Progress is what a running step last published.
type Progress struct {
	Message string `json:"message,omitempty"`
	// Percent is 0 to 100, or nil when the step gave none.
	Percent *int      `json:"percent,omitempty"`
	LogURL  string    `json:"log_url,omitempty"`
	At      time.Time `json:"at"`
}

// Step returns the run's state for step id, or nil.
func (r *Run) Step(id string) *StepRun {
	for i := range r.Steps {
		if r.Steps[i].ID == id {
			return &r.Steps[i]
		}
	}
	return nil
}

// current is the step's latest attempt, or nil.
func (s *StepRun) current() *Attempt {
	if len(s.Attempts) == 0 {
		return nil
	}
	return &s.Attempts[len(s.Attempts)-1]
}

// truncateResult caps a result at MaxResultBytes on a UTF-8 boundary.
func truncateResult(s string) (string, bool) {
	if len(s) <= MaxResultBytes {
		return s, false
	}
	cut := MaxResultBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut], true
}

func timePtr(t time.Time) *time.Time { return &t }
