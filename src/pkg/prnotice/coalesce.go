package prnotice

import (
	"errors"
	"time"
)

// Burst coalescing (hivecommons/hive#25213).
//
// One window per channel, because a channel's message rate is what a
// burst stresses and because "one summary per channel" is what the spec
// asks for. Inside a window:
//
//   - the first `threshold` due notices go out one by one;
//   - the notice that crosses the threshold opens a summary, and every
//     later due notice in the window — merge and close included, they are
//     due immediately — is queued into that summary;
//   - when the period ends, each channel with queued items receives one
//     summary naming every operator it is for.
//
// A window with no summary at its end is simply forgotten: its notices
// already went out individually. The window lives in the durable store,
// so a roll in the middle of a burst still ends in one summary rather
// than losing the queued notices or sending them twice.

// maxSendAttempts bounds the retry of a definite failure. After it the
// entry becomes `unknown` and is audited as delivery_unknown: the hive
// stops retrying rather than hammering a broken channel forever.
const maxSendAttempts = 5

// coalesceOrSend queues the notice into the channel's summary or sends it
// now. It reports whether the notice was queued.
func (e *Engine) coalesceOrSend(n Notice, ref ChannelRef, users []string, key, title, body string, prio int, now time.Time) bool {
	threshold := e.opts.BurstThreshold
	if threshold <= 0 {
		return false
	}
	// A summary whose period has ended must go out before this notice
	// can open a new window; otherwise the queued items would sit behind
	// the new window's start.
	e.flushSummary(ref.Key(), now)
	w, _ := e.store.Burst(ref.Key())
	if w.Channel == "" || now.Sub(w.StartedAt) >= e.opts.BurstPeriod {
		w = BurstWindow{Channel: ref.Key(), StartedAt: now}
	}
	if w.Summary || w.Individuals+1 > threshold {
		w.Summary = true
		w.Items = append(w.Items, BurstItem{
			Occurrence: n.Occurrence,
			Event:      n.Event,
			Repo:       n.Repo,
			Number:     n.Number,
			Line:       RenderLine(n),
			Users:      append([]string(nil), users...),
			At:         now,
		})
		if err := e.store.PutBurst(w); err != nil {
			e.log().Error("pr notice burst window write failed", "channel", ref.Key(), "error", err)
			// Falling through to an individual send is better than
			// dropping the notice.
		} else {
			e.store.PutLedger(key, LedgerEntry{
				State:      StateQueued,
				Occurrence: n.Occurrence,
				Channel:    ref.Key(),
				Event:      n.Event,
				Repo:       n.Repo,
				Number:     n.Number,
				Transition: n.Transition,
				Users:      users,
				Title:      title,
				Body:       body,
				Priority:   prio,
				At:         now,
			})
			return true
		}
	} else {
		w.Individuals++
		if err := e.store.PutBurst(w); err != nil {
			e.log().Error("pr notice burst window write failed", "channel", ref.Key(), "error", err)
		}
	}
	e.sendRendered(n, ref, users, key, title, body, prio, 0, now)
	return false
}

// flushSummary sends one channel's summary if its period has ended. It is
// called by Flush and before a new notice opens a fresh window.
func (e *Engine) flushSummary(channel string, now time.Time) (sent bool, err error) {
	w, ok := e.store.Burst(channel)
	if !ok {
		return false, nil
	}
	if !w.Summary || len(w.Items) == 0 {
		if now.Sub(w.StartedAt) >= e.opts.BurstPeriod {
			e.store.DeleteBurst(channel)
		}
		return false, nil
	}
	if now.Sub(w.StartedAt) < e.opts.BurstPeriod {
		return false, nil
	}
	ref := ChannelRefFromKey(channel)
	title, body := SummaryTitle(w.Items), SummaryBody(w.Items)

	// The whole summary is one delivery: mark every item in flight
	// durably first, so a crash mid-send makes them delivery_unknown
	// rather than queued for a second summary.
	entries := make([]LedgerEntry, 0, len(w.Items))
	for _, it := range w.Items {
		key := LedgerKey(it.Occurrence, ref)
		cur, have := e.store.Ledger(key)
		if !have {
			cur = LedgerEntry{
				Occurrence: it.Occurrence,
				Channel:    channel,
				Event:      it.Event,
				Repo:       it.Repo,
				Number:     it.Number,
				Users:      append([]string(nil), it.Users...),
				At:         it.At,
			}
		}
		cur.State = StateInFlight
		cur.Users = append([]string(nil), it.Users...)
		cur.Title, cur.Body = title, body
		cur.Priority = PriorityDefault
		cur.Attempts++
		e.store.PutLedger(key, cur)
		entries = append(entries, cur)
	}

	serr := e.sender.Send(ref, title, body, PriorityDefault)
	switch {
	case serr == nil:
		for i := range entries {
			entries[i].State = StateSent
			entries[i].Detail = ""
			e.store.PutLedger(LedgerKey(entries[i].Occurrence, ref), entries[i])
			e.auditSent(entries[i], ref, now)
		}
		e.store.DeleteBurst(channel)
		return true, nil
	case errors.Is(serr, ErrRateLimited):
		e.requeueSummary(entries, ref, ReasonRateLimit, serr, now)
		return false, serr
	default:
		e.requeueSummary(entries, ref, ReasonSendFailed, serr, now)
		return false, serr
	}
}

// requeueSummary puts a failed summary's items back to queued so the next
// flush retries the summary as a whole. Sending each item individually
// would duplicate the ones that did arrive and lose the burst shape.
func (e *Engine) requeueSummary(entries []LedgerEntry, ref ChannelRef, reason Reason, cause error, now time.Time) {
	detail := ""
	if cause != nil {
		detail = cause.Error()
	}
	for i := range entries {
		entries[i].State = StateQueued
		entries[i].Detail = detail
		e.store.PutLedger(LedgerKey(entries[i].Occurrence, ref), entries[i])
		row := AuditRow{
			Action:     ActionSuppressed,
			Reason:     reason,
			Detail:     detail,
			Channel:    ref.Key(),
			Occurrence: entries[i].Occurrence,
			Repo:       entries[i].Repo,
			Number:     entries[i].Number,
			Event:      entries[i].Event,
			At:         now,
		}
		for _, u := range entries[i].Users {
			row.User = u
			e.auditRow(row)
		}
	}
}

// flushDueSummaries sends every summary whose period has ended.
func (e *Engine) flushDueSummaries(now time.Time) int {
	sent := 0
	for _, w := range e.store.Bursts() {
		if ok, _ := e.flushSummary(w.Channel, now); ok {
			sent++
		}
	}
	return sent
}
