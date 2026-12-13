package watchdog

import "time"

// unobservableRelogInterval bounds how often a persistently unobservable agent
// is reported at WARN (hivecommons/hive#23690). Observe is bounded by
// ObserveProbeTimeout on purpose (#16097), so a tmux capture-pane timeout is
// expected under host load; the agent is skipped for the sweep and retried on
// the next. Warning on every sweep tripped the fleet self-reporter's repeat
// threshold (5 in 10m), so repeats inside the window log at Debug.
const unobservableRelogInterval = time.Hour

// unobservableLog records when an agent's unobservable state was last
// reported at WARN. The zero value means the agent is observable.
type unobservableLog struct {
	warnedAt time.Time
}

// shouldWarnUnobservableLocked reports whether this unobservable sweep should
// log at WARN, and records it when so. Caller holds r.mu.
func shouldWarnUnobservableLocked(rec *agentRecord, now time.Time) bool {
	l := &rec.unobservable
	if !l.warnedAt.IsZero() && now.Sub(l.warnedAt) < unobservableRelogInterval {
		return false
	}
	l.warnedAt = now
	return true
}

// reportUnobservable logs a failed Observe: WARN the first time and at most
// once per unobservableRelogInterval while it persists, Debug otherwise.
func (r *Reconciler) reportUnobservable(name string, err error, now time.Time) {
	r.mu.Lock()
	warn := shouldWarnUnobservableLocked(r.recordLocked(name), now)
	r.mu.Unlock()
	if warn {
		r.logger.Warn("watchdog: agent unobservable", "agent", name, "error", err)
		return
	}
	r.logger.Debug("watchdog: agent still unobservable", "agent", name, "error", err)
}

// clearUnobservableLocked forgets the state once Observe succeeds, so a fresh
// failure warns immediately. Caller holds r.mu.
func clearUnobservableLocked(rec *agentRecord) {
	rec.unobservable = unobservableLog{}
}
