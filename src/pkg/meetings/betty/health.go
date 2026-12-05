package betty

import (
	"sync"
	"time"
)

// Health states as the live panel shows them.
const (
	HealthOK       = "ok"
	HealthDegraded = "degraded"
	HealthUnknown  = "unknown"
)

// HealthWindow is how long one failed model call keeps the persona's model
// marked degraded: a single blip that the next answer survived is not an
// outage, but a repeating one shows on the panel.
const HealthWindow = 2 * time.Minute

// Health is the persona's view of its model path: whether the last calls
// succeeded, and what failed when they did not.
type Health struct {
	Model string `json:"model,omitempty"`
	// LastFailure is the classified kind of the last failed call
	// (rate_limited, timeout, provider_failure, ...); empty when none.
	LastFailure string `json:"last_failure,omitempty"`
	// LastFailureAt is when that call failed.
	LastFailureAt *time.Time `json:"last_failure_at,omitempty"`
	// LastOKAt is when the model last answered.
	LastOKAt *time.Time `json:"last_ok_at,omitempty"`
	// Fallbacks counts answers that came from the configured fallback.
	Fallbacks int `json:"fallbacks,omitempty"`
}

// healthState is the engine's mutable record, under its own lock so a
// worker goroutine can update it without touching loop state.
type healthState struct {
	mu sync.Mutex
	h  Health
}

// recordModelOK records a successful model answer.
func (e *Engine) recordModelOK(now time.Time) {
	e.health.mu.Lock()
	defer e.health.mu.Unlock()
	e.health.h.LastOKAt = &now
}

// recordModelFailure records a classified model failure for the panel and
// the improvement loop.
func (e *Engine) recordModelFailure(f Failure, now time.Time) {
	e.health.mu.Lock()
	defer e.health.mu.Unlock()
	e.health.h.LastFailure, e.health.h.LastFailureAt = string(f.Kind), &now
}

// Health returns the model path's health as of now. A failure older than
// HealthWindow no longer marks the model degraded.
func (e *Engine) Health() Health {
	e.health.mu.Lock()
	defer e.health.mu.Unlock()
	h := e.health.h
	switch {
	case h.LastFailureAt == nil && h.LastOKAt == nil:
		h.Model = HealthUnknown
	case h.LastFailureAt != nil && e.now().Sub(*h.LastFailureAt) <= HealthWindow:
		h.Model = HealthDegraded
	default:
		h.Model = HealthOK
	}
	return h
}

// Language returns the persona's configured language tag, for the live
// loop's fixed lines (a transcription notice, a chat fallback note).
func (e *Engine) Language() string { return e.s.Persona.Language }

// now is the engine's clock: the injected one when a test set it.
func (e *Engine) now() time.Time {
	if e.d.Now != nil {
		return e.d.Now()
	}
	return time.Now()
}
