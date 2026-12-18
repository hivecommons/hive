package escalate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

const defaultQueueSize = 32

// defaultDrainTimeout bounds how long a stopped dispatcher keeps delivering
// the events already queued before it cancels in-flight deliveries and
// audits whatever is left as escalation_dropped_on_stop.
const defaultDrainTimeout = 30 * time.Second

// defaultRetryBackoff is the wait before each re-attempt of a failed
// delivery: three attempts in all, spread over a few seconds so a provider
// throttling a burst (ntfy.sh, Pushover answer 429) has time to recover.
// Once Stop has begun draining, no wait runs past the drain deadline.
var defaultRetryBackoff = []time.Duration{time.Second, 4 * time.Second}

// maxRetryAfter bounds how long a provider's Retry-After can hold a sink's
// worker. The worker is serial, so a longer wait would only move the loss to
// the queue's drop_oldest instead of this event.
const maxRetryAfter = 30 * time.Second

type AuditFunc func(action, detail, sink string)

// Outcome reports how one addressed escalation ended (#25214). Delivered is
// true only when the sink accepted the event; Err then explains why not.
type Outcome struct {
	Sink      string
	Delivered bool
	Err       error
}

var (
	// ErrSinkNotRegistered means DispatchTo named a sink this dispatcher
	// does not have, so nothing was queued.
	ErrSinkNotRegistered = errors.New("escalate: no sink registered under that name")
	// ErrDispatcherStopped means the dispatcher was stopping and could not
	// take the event.
	ErrDispatcherStopped = errors.New("escalate: dispatcher stopped before delivery")
	// ErrDispatcherUnavailable means no dispatcher exists yet, as on a hive
	// with no escalation sink configured.
	ErrDispatcherUnavailable = errors.New("escalate: no dispatcher available")
	// ErrQueueFull means the addressed sink's queue was full.
	ErrQueueFull = errors.New("escalate: sink queue full")
	// ErrInvalidEvent means the event had no valid severity.
	ErrInvalidEvent = errors.New("escalate: invalid event")
)

type Dispatcher struct {
	ctx          context.Context
	cancel       context.CancelFunc
	logger       *slog.Logger
	audit        AuditFunc
	backoff      []time.Duration
	drainTimeout time.Duration
	// drainDeadline is set by Stop before it closes stopping; read it only
	// after receiving from stopping.
	drainDeadline time.Time
	stopping      chan struct{}
	workers       sync.WaitGroup
	mu            sync.RWMutex
	closed        bool
	sinks         []*worker
}

type worker struct {
	sink Sink
	min  Severity
	ch   chan queued
}

// queued is one event waiting on a sink's worker. A fan-out Dispatch leaves
// done nil; a targeted DispatchTo sets it to report the send's outcome.
type queued struct {
	ev   Event
	done func(Outcome)
}

// finish reports this queued event's outcome, if its sender asked for one.
func (q queued) finish(sink string, err error) {
	if q.done != nil {
		q.done(Outcome{Sink: sink, Delivered: err == nil, Err: err})
	}
}

func NewDispatcher(ctx context.Context, logger *slog.Logger, audit AuditFunc) *Dispatcher {
	if ctx == nil {
		ctx = context.Background()
	}
	if logger == nil {
		logger = slog.Default()
	}
	child, cancel := context.WithCancel(ctx)
	return &Dispatcher{ctx: child, cancel: cancel, logger: logger, audit: audit, backoff: defaultRetryBackoff, drainTimeout: defaultDrainTimeout, stopping: make(chan struct{})}
}

func (d *Dispatcher) Register(sink Sink, min Severity, queueSize int) {
	if d == nil || sink == nil || severityRank(min) == 0 {
		return
	}
	if queueSize <= 0 {
		queueSize = defaultQueueSize
	}
	w := &worker{sink: sink, min: min, ch: make(chan queued, queueSize)}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.sinks = append(d.sinks, w)
	d.workers.Add(1)
	d.mu.Unlock()
	go d.run(w)
}

// Stop closes intake and returns without blocking. Workers keep delivering
// the events already queued; once every queue is empty, or after the drain
// timeout, the dispatcher context is cancelled. Anything still queued at
// that point is audited as escalation_dropped_on_stop, never silently lost.
// A retry wait in progress or begun during the drain never runs past the
// drain deadline: the event gets its final attempt at once instead.
func (d *Dispatcher) Stop() {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	d.drainDeadline = time.Now().Add(d.drainTimeout)
	close(d.stopping)
	d.mu.Unlock()
	drained := make(chan struct{})
	go func() {
		d.workers.Wait()
		close(drained)
	}()
	go func() {
		t := time.NewTimer(time.Until(d.drainDeadline))
		defer t.Stop()
		select {
		case <-drained:
		case <-t.C:
		case <-d.ctx.Done():
		}
		d.cancel()
	}()
}

func (d *Dispatcher) Context() context.Context {
	if d == nil {
		return context.Background()
	}
	return d.ctx
}

// Admits reports whether Dispatch would hand an event of severity sev to at
// least one registered sink. Dispatch delivers asynchronously and returns
// nothing, so a producer that latches "already escalated" checks this first
// rather than spending its latch on an event every sink's floor would drop.
func (d *Dispatcher) Admits(sev Severity) bool {
	if d == nil {
		return false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return false
	}
	for _, w := range d.sinks {
		if SeverityAtLeast(sev, w.min) {
			return true
		}
	}
	return false
}

func (d *Dispatcher) Dispatch(ev Event) {
	if d == nil || !ev.valid() {
		return
	}
	// Scrub once, on the way in, so every registered sink — and every future
	// one — receives text that has already been through the shared scrubber.
	ev = scrubEvent(ev)
	// Hold the read lock through the enqueue: Stop takes the write lock to
	// close intake, so every event a worker's drain can miss is one Dispatch
	// saw as closed and audited here.
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		d.record("escalation_dropped_on_stop", fmt.Sprintf("severity=%s title=%q", ev.Severity, ev.Title), "dispatcher")
		return
	}
	for _, w := range d.sinks {
		if !SeverityAtLeast(ev.Severity, w.min) {
			continue
		}
		select {
		case w.ch <- queued{ev: ev}:
		default:
			select {
			case dropped := <-w.ch:
				d.record("escalation_drop_oldest", fmt.Sprintf("severity=%s title=%q", dropped.ev.Severity, dropped.ev.Title), w.sink.Name())
				dropped.finish(w.sink.Name(), ErrQueueFull)
			default:
			}
			select {
			case w.ch <- queued{ev: ev}:
			default:
				d.record("escalation_drop_newest", fmt.Sprintf("severity=%s title=%q", ev.Severity, ev.Title), w.sink.Name())
			}
		}
	}
}

// DispatchTo queues ev for the one sink registered under sinkName, bypassing
// severity routing, and reports the outcome through done when the worker has
// finished the send or the event was dropped (#25214). done may be nil. It
// runs on the worker goroutine for an accepted event and on the caller's
// goroutine when nothing could be queued.
func (d *Dispatcher) DispatchTo(sinkName string, ev Event, done func(Outcome)) {
	fail := func(err error) {
		if done != nil {
			done(Outcome{Sink: sinkName, Err: err})
		}
	}
	if d == nil {
		fail(ErrDispatcherUnavailable)
		return
	}
	if !ev.valid() {
		fail(ErrInvalidEvent)
		return
	}
	// Scrub on the way in, as Dispatch does, so an addressed event reaches
	// its sink already filtered.
	ev = scrubEvent(ev)
	d.mu.RLock()
	w := d.sinkLocked(sinkName)
	if w == nil {
		d.mu.RUnlock()
		fail(ErrSinkNotRegistered)
		return
	}
	if d.closed {
		d.mu.RUnlock()
		d.record("escalation_dropped_on_stop", fmt.Sprintf("severity=%s title=%q", ev.Severity, ev.Title), sinkName)
		fail(ErrDispatcherStopped)
		return
	}
	// Do not evict another event to make room: a targeted send is not
	// entitled to drop a fan-out escalation queued ahead of it.
	select {
	case w.ch <- queued{ev: ev, done: done}:
		d.mu.RUnlock()
	default:
		d.mu.RUnlock()
		d.record("escalation_drop_newest", fmt.Sprintf("severity=%s title=%q", ev.Severity, ev.Title), sinkName)
		fail(ErrQueueFull)
	}
}

// sinkLocked returns the worker registered under name; d.mu must be held.
func (d *Dispatcher) sinkLocked(name string) *worker {
	for _, w := range d.sinks {
		if w.sink.Name() == name {
			return w
		}
	}
	return nil
}

func (d *Dispatcher) run(w *worker) {
	defer d.workers.Done()
	for {
		select {
		case <-d.ctx.Done():
			d.dropQueued(w)
			return
		case <-d.stopping:
			d.drain(w)
			return
		case q := <-w.ch:
			if d.ctx.Err() != nil {
				d.recordDropped(w, q)
				continue
			}
			d.deliver(w, q)
		}
	}
}

// drain delivers what is left in w's queue after Stop. No new events can
// arrive (intake is closed), so an empty queue means the worker is done.
func (d *Dispatcher) drain(w *worker) {
	for {
		if d.ctx.Err() != nil {
			d.dropQueued(w)
			return
		}
		select {
		case q := <-w.ch:
			d.deliver(w, q)
		default:
			return
		}
	}
}

// dropQueued audits every event left in w's queue once the dispatcher can no
// longer deliver it.
func (d *Dispatcher) dropQueued(w *worker) {
	for {
		select {
		case q := <-w.ch:
			d.recordDropped(w, q)
		default:
			return
		}
	}
}

func (d *Dispatcher) recordDropped(w *worker, q queued) {
	d.record("escalation_dropped_on_stop", fmt.Sprintf("severity=%s title=%q", q.ev.Severity, q.ev.Title), w.sink.Name())
	q.finish(w.sink.Name(), ErrDispatcherStopped)
}

// deliver attempts ev on w's sink, re-attempting a retryable failure after
// each backoff step, and records the event as failed once attempts run out,
// the failure is permanent, or the dispatcher stops. A wait cut short by the
// drain deadline makes the next attempt the last.
func (d *Dispatcher) deliver(w *worker, q queued) {
	ev := q.ev
	var err error
	last := false
	for attempt := 0; ; attempt++ {
		if err = w.sink.Deliver(d.ctx, ev); err == nil {
			d.delivered(w, ev, attempt)
			q.finish(w.sink.Name(), nil)
			return
		}
		if last || attempt >= len(d.backoff) || !retryable(err) || d.ctx.Err() != nil {
			break
		}
		last = !d.retryPause(retryWait(d.backoff[attempt], err))
		if d.ctx.Err() != nil {
			break
		}
	}
	d.logger.Warn("escalation sink delivery failed", "sink", w.sink.Name(), "severity", ev.Severity, "error", err)
	d.record("escalation_delivery_failed", fmt.Sprintf("severity=%s title=%q error=%v", ev.Severity, ev.Title, err), w.sink.Name())
	q.finish(w.sink.Name(), err)
}

// retryPause waits out one retry backoff and reports whether it ran in full.
// It ends early when the dispatcher context is cancelled, or when Stop's
// drain has begun (before or during the wait) and the wait would end past
// the drain deadline; the caller then makes its final attempt immediately.
func (d *Dispatcher) retryPause(wait time.Duration) bool {
	end := time.Now().Add(wait)
	t := time.NewTimer(wait)
	defer t.Stop()
	stopping := d.stopping
	for {
		select {
		case <-d.ctx.Done():
			return false
		case <-t.C:
			return true
		case <-stopping:
			if end.After(d.drainDeadline) {
				return false
			}
			stopping = nil
		}
	}
}

// retryable reports whether another attempt at the same delivery can
// succeed. Only a provider's explicit rejection of the request (a 4xx other
// than 408/429) is final; transport errors and non-HTTP sinks keep retrying.
func retryable(err error) bool {
	var se *statusError
	if errors.As(err, &se) {
		return se.retryable()
	}
	return true
}

// retryWait is the backoff step, stretched to the provider's Retry-After
// when it asks for longer, up to maxRetryAfter.
func retryWait(step time.Duration, err error) time.Duration {
	var se *statusError
	if errors.As(err, &se) && se.retryAfter > step {
		return min(se.retryAfter, maxRetryAfter)
	}
	return step
}

// delivered records a successful delivery as escalation_delivered so the
// audit trail names the provider, severity and title of every escalation
// that reached a human, not only the ones that failed. attempt is the
// zero-based index of the attempt that succeeded; retried deliveries say so.
func (d *Dispatcher) delivered(w *worker, ev Event, attempt int) {
	detail := fmt.Sprintf("severity=%s title=%q", ev.Severity, ev.Title)
	if attempt > 0 {
		detail += fmt.Sprintf(" attempts=%d", attempt+1)
	}
	if d.audit != nil {
		d.audit("escalation_delivered", detail, w.sink.Name())
	}
	if d.logger != nil {
		d.logger.Info("escalation delivered", "sink", w.sink.Name(), "severity", ev.Severity, "detail", detail)
	}
}

func (d *Dispatcher) record(action, detail, sink string) {
	if d.audit != nil {
		d.audit(action, detail, sink)
	}
	if d.logger != nil {
		d.logger.Warn(action, "sink", sink, "detail", detail)
	}
}
