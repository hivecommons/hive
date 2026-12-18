// Package prnotice stores and delivers operator notices about pull request
// progress (hivecommons/hive#25213, part of #25209).
//
// Nothing here talks to GitHub. The package owns a durable, versioned
// store under /data (preferences, watches, pending settle items, the
// at-most-once ledger, burst windows and email digest items) and an engine
// that resolves who should hear about a transition, applies the settle
// window, deduplicates per occurrence and channel, coalesces a burst into
// one summary per channel, and writes an audit row for every send and
// every suppression. The engine takes an injected Clock, Sender and
// AuditFunc, so its tests are deterministic and the package imports no
// GitHub client.
package prnotice

import (
	"fmt"
	"time"
)

// The two audit actions this package writes. Both are prefixed
// notify_pr_ so the dashboard and the admin MCP audit log can filter the
// feature's rows with one prefix (#25216, #25217).
const (
	// ActionSent is written once per operator for every notice delivered.
	ActionSent = "notify_pr_sent"
	// ActionSuppressed is written once per operator for every notice that
	// was not delivered, with the reason it was not.
	ActionSuppressed = "notify_pr_suppressed"
)

// Reason says why a notice was not delivered. The first six are the
// reasons the spec lists; ReasonSendFailed is a definite delivery failure
// (the ledger keeps it for retry, and the row explains the attempt
// without pretending the notice was suppressed for good).
type Reason string

const (
	// ReasonSettle: the PR left the settled stage (or stalled episode)
	// before the settle window closed, or its stage visit could not be
	// confirmed at flush time.
	ReasonSettle Reason = "settle"
	// ReasonDedupe: this occurrence was already queued, sent or believed
	// sent on this channel.
	ReasonDedupe Reason = "dedupe"
	// ReasonRateLimit: the channel's own rate limit held the notice back.
	ReasonRateLimit Reason = "rate_limit"
	// ReasonScope: the operator does not watch the PR and it does not
	// match their filters (or PR notices were switched off mid-flight).
	ReasonScope Reason = "scope"
	// ReasonChannelDisabled: the operator picked the channel but the hive
	// does not have it enabled.
	ReasonChannelDisabled Reason = "channel_disabled"
	// ReasonDeliveryUnknown: a send started, the hive could not tell
	// whether it finished (a crash or a timeout), so it is not resent.
	ReasonDeliveryUnknown Reason = "delivery_unknown"
	// ReasonSendFailed: the sender rejected the notice outright. The
	// ledger keeps it for a retry.
	ReasonSendFailed Reason = "send_failed"
)

// AuditRow is one notify_pr_* row. User is the operator the row is for;
// Channel is empty for a row that never reached channel selection.
type AuditRow struct {
	Action     string
	Reason     Reason
	Detail     string
	User       string
	Channel    string
	Occurrence string
	Repo       string
	Number     int
	Transition string
	Event      string
	At         time.Time
}

// AuditFunc receives every row. It is called synchronously while the
// engine holds its lock, so an adapter may write to the audit store or
// the dashboard's log but must not call back into the Engine (Handle,
// Flush, or the Store's mutators): the mutex is not reentrant and the
// call would deadlock. Hand the row to another goroutine if the sink
// needs the engine.
type AuditFunc func(AuditRow)

func (e *Engine) auditRow(r AuditRow) {
	if e.opts.Audit == nil {
		return
	}
	if r.At.IsZero() {
		r.At = e.clock.Now()
	}
	e.opts.Audit(r)
}

// String renders a row for logs and test failures.
func (r AuditRow) String() string {
	return fmt.Sprintf("%s user=%s channel=%s occurrence=%s reason=%s detail=%s",
		r.Action, r.User, r.Channel, r.Occurrence, r.Reason, r.Detail)
}
