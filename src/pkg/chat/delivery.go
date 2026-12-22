package chat

import (
	"sort"
	"sync"
	"time"
)

// Outbound delivery and inbound poll health for the chat spine
// (hivecommons/hive#26056).
//
// Before this tracker a dead transport was invisible end to end: a Discord
// bot whose token was revoked logged one Error and then Debug lines forever,
// a chat chunk dropped after maxSendAttempts produced a single Warn, and a
// full queue dropped at enqueue — /api/health, /metrics and the dashboard
// stayed green while every notification and chat command silently stopped.
// The one-Error-then-Debug log dedup is kept (it exists to avoid ~17k
// lines/day); the counters and last-success timestamps replace the lost
// signal.
//
// Every Service owns one DeliveryHealth under its backend name and registers
// it in a package-level registry, so transports need no wiring of their own:
// chat.DeliverySnapshots() is the whole read surface the dashboard needs.
// The registry keeps only the tracker a Service last registered under a
// name: production builds one Service per transport per process, and a test
// that rebuilds a Service under the same name starts from a clean tracker
// instead of accumulating the previous one's counters.
//
// Label sets are deliberately bounded: backend name plus a fixed outcome
// vocabulary — never per-user or per-channel — so the exported series cannot
// grow with traffic.

// DeliverySnapshot is a point-in-time copy of one backend's delivery health.
type DeliverySnapshot struct {
	Backend string `json:"backend"`
	// SentTotal counts chunks the transport accepted.
	SentTotal int64 `json:"sent_total"`
	// RetriedTotal counts sends that failed at least once and were retried.
	RetriedTotal int64 `json:"retried_total"`
	// DroppedTotal counts chunks dropped after exhausting maxSendAttempts or
	// on a non-retryable error.
	DroppedTotal int64 `json:"dropped_total"`
	// QueueDroppedTotal counts messages dropped at enqueue because the
	// outbound queue was full.
	QueueDroppedTotal int64 `json:"queue_dropped_total"`
	// PollFailureTotal counts inbound poll errors of any kind.
	PollFailureTotal int64 `json:"poll_failure_total"`
	// PollAuthFailureTotal counts inbound poll errors the transport reported
	// as an authorization rejection (bad token, missing permissions).
	PollAuthFailureTotal int64 `json:"poll_auth_failure_total"`
	// ConsecutiveSendFailures is the send-failure streak: drops since the
	// last accepted chunk.
	ConsecutiveSendFailures int `json:"consecutive_send_failures"`
	// ConsecutivePollFailures is the poll-failure streak: failed polls since
	// the last successful one.
	ConsecutivePollFailures int `json:"consecutive_poll_failures"`
	// PollAuthRejected reports that the most recent poll failure was an
	// authorization rejection and no poll has succeeded since. It clears on
	// the first successful poll.
	PollAuthRejected bool `json:"poll_auth_rejected"`
	// LastSendSuccess / LastPollSuccess are zero when never.
	LastSendSuccess time.Time `json:"last_send_success"`
	LastPollSuccess time.Time `json:"last_poll_success"`
}

// DeliveryHealth records one backend's delivery outcomes. All methods are
// safe for concurrent use and nil-safe: a backend that was never wired to a
// Service's tracker (transports other than Discord do not report poll
// outcomes yet) records nothing instead of panicking.
type DeliveryHealth struct {
	backend string

	mu                      sync.Mutex
	sent                    int64
	retried                 int64
	dropped                 int64
	queueDropped            int64
	pollFailures            int64
	pollAuthFailures        int64
	consecutiveSendFailures int
	consecutivePollFailures int
	pollAuthRejected        bool
	lastSendSuccess         time.Time
	lastPollSuccess         time.Time
}

func newDeliveryHealth(backend string) *DeliveryHealth {
	return &DeliveryHealth{backend: backend}
}

// RecordSendSuccess notes one chunk the transport accepted, clearing the
// send-failure streak.
func (h *DeliveryHealth) RecordSendSuccess() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sent++
	h.consecutiveSendFailures = 0
	h.lastSendSuccess = time.Now()
}

// RecordSendRetry notes one send that failed and will be retried.
func (h *DeliveryHealth) RecordSendRetry() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.retried++
}

// RecordSendDrop notes one chunk dropped after exhausting retries or on a
// non-retryable error, extending the send-failure streak.
func (h *DeliveryHealth) RecordSendDrop() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropped++
	h.consecutiveSendFailures++
}

// RecordQueueDrop notes one message dropped at enqueue on a full queue.
func (h *DeliveryHealth) RecordQueueDrop() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.queueDropped++
}

// RecordPollSuccess notes one successful inbound poll, clearing the poll
// streaks.
func (h *DeliveryHealth) RecordPollSuccess() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.consecutivePollFailures = 0
	h.pollAuthRejected = false
	h.lastPollSuccess = time.Now()
}

// RecordPollFailure notes one failed inbound poll. authRejected marks
// failures the transport knows will not clear on their own (401/403: a bad
// token or missing permissions).
func (h *DeliveryHealth) RecordPollFailure(authRejected bool) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pollFailures++
	h.consecutivePollFailures++
	if authRejected {
		h.pollAuthFailures++
		h.pollAuthRejected = true
	}
}

// Snapshot returns a point-in-time copy. A nil tracker reports empty.
func (h *DeliveryHealth) Snapshot() DeliverySnapshot {
	if h == nil {
		return DeliverySnapshot{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return DeliverySnapshot{
		Backend:                 h.backend,
		SentTotal:               h.sent,
		RetriedTotal:            h.retried,
		DroppedTotal:            h.dropped,
		QueueDroppedTotal:       h.queueDropped,
		PollFailureTotal:        h.pollFailures,
		PollAuthFailureTotal:    h.pollAuthFailures,
		ConsecutiveSendFailures: h.consecutiveSendFailures,
		ConsecutivePollFailures: h.consecutivePollFailures,
		PollAuthRejected:        h.pollAuthRejected,
		LastSendSuccess:         h.lastSendSuccess,
		LastPollSuccess:         h.lastPollSuccess,
	}
}

var (
	deliveryMu       sync.Mutex
	deliveryRegistry = map[string]*DeliveryHealth{}
)

// registerDeliveryHealth publishes h under its backend name, replacing any
// tracker a previous Service registered there.
func registerDeliveryHealth(h *DeliveryHealth) {
	if h == nil {
		return
	}
	deliveryMu.Lock()
	defer deliveryMu.Unlock()
	deliveryRegistry[h.backend] = h
}

// DeliverySnapshots returns every registered backend's delivery health,
// sorted by backend name. Empty when no chat transport has been built.
func DeliverySnapshots() []DeliverySnapshot {
	deliveryMu.Lock()
	healths := make([]*DeliveryHealth, 0, len(deliveryRegistry))
	for _, h := range deliveryRegistry {
		healths = append(healths, h)
	}
	deliveryMu.Unlock()
	snaps := make([]DeliverySnapshot, 0, len(healths))
	for _, h := range healths {
		snaps = append(snaps, h.Snapshot())
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].Backend < snaps[j].Backend })
	return snaps
}

// resetDeliveryRegistryForTest clears the registry between tests so a
// rebuilt Service starts from a clean tracker.
func resetDeliveryRegistryForTest() {
	deliveryMu.Lock()
	defer deliveryMu.Unlock()
	deliveryRegistry = map[string]*DeliveryHealth{}
}
