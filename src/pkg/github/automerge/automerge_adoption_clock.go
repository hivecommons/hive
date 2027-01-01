package automerge

import (
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// One predicate for "hive adopts this PR" (hivecommons/hive#15565,
// #15566, #15609, #15312: PRs by an offline contributor clanker sat at
// 072 — conflicting, changes requested, an optional check red, a fork the
// App cannot update — while the tracker offered Adopt now and the operator
// had to click it). The sweep and the tracker used to keep separate
// clocks: the engine measured the offline wait from the author's freshest
// heartbeat (which a reconnect or a task completion moves, so the window
// restarted every time the clanker flapped), the tracker measured the
// nudge grace from the first nudge, and the presence pill projected a
// third variant. They are one function now, AutoAdoption: when it says the
// adoption is due the sweep performs it on that cycle, attributed to the
// hive with the trigger; the tracker's "adopt?" / grace-elapsed offer and
// its adopt-at projection are the same verdict. The operator's Adopt now
// stays as the manual override for a row the predicate has not reached.

// AdoptionClock is the timing slice of StageLabelPolicy the predicate
// needs; the dashboard builds one from governor.labels.stage so the two
// sides cannot drift.
type AdoptionClock struct {
	// GraceOnline / GraceOffline are the nudge graces when no live presence
	// source exists (and GraceOnline is the online wait with one).
	GraceOnline  time.Duration
	GraceOffline time.Duration
	// AdoptAfterOffline / AdoptAfterUnregistered are the waits with live
	// presence for a registered-but-offline relay and for an author with no
	// profile on this hive.
	AdoptAfterOffline      time.Duration
	AdoptAfterUnregistered time.Duration
	// AdoptOfflineGrace is the retry wait after an adoption attempt that
	// opened nothing (hivecommons/hive#15307).
	AdoptOfflineGrace time.Duration
	// AskWait is how long the maintainer_policy: ask question stays open.
	// Zero is the author's own wait; negative is no deadline.
	AskWait time.Duration
	// AskIdle bounds a question with no deadline (negative AskWait) while
	// the author's relay is connected: zero is the online grace, negative is
	// no bound (hivecommons/hive#29407).
	AskIdle time.Duration
}

// Defaults applied where the clock is zero (mirroring pkg/config).
const (
	defaultGraceOnline            = 2 * time.Hour
	defaultGraceOffline           = 15 * time.Minute
	defaultAdoptAfterOffline      = 15 * time.Minute
	defaultAdoptAfterUnregistered = 15 * time.Minute
	defaultAdoptOfflineGrace      = 30 * time.Minute
)

func (c AdoptionClock) graceOnline() time.Duration {
	return durationOr(c.GraceOnline, defaultGraceOnline)
}

func (c AdoptionClock) graceOffline() time.Duration {
	return durationOr(c.GraceOffline, defaultGraceOffline)
}

func (c AdoptionClock) afterOffline() time.Duration {
	return durationOr(c.AdoptAfterOffline, defaultAdoptAfterOffline)
}

func (c AdoptionClock) afterUnregistered() time.Duration {
	return durationOr(c.AdoptAfterUnregistered, defaultAdoptAfterUnregistered)
}

func (c AdoptionClock) offlineGrace() time.Duration {
	return durationOr(c.AdoptOfflineGrace, defaultAdoptOfflineGrace)
}

func durationOr(d, def time.Duration) time.Duration { return DurationOr(d, def) }

// DurationOr returns d, or def when d is not positive.
func DurationOr(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// AdoptionClock is the policy's timing slice.
func (p StageLabelPolicy) AdoptionClock() AdoptionClock {
	return AdoptionClock{
		GraceOnline:            p.GraceOnline,
		GraceOffline:           p.GraceOffline,
		AdoptAfterOffline:      p.AdoptAfterOffline,
		AdoptAfterUnregistered: p.AdoptAfterUnregistered,
		AdoptOfflineGrace:      p.AdoptOfflineGrace,
		AskWait:                p.AdoptAskWait,
		AskIdle:                p.AdoptAskIdle,
	}
}

// AdoptionVerdict is what AutoAdoption decided for a head.
type AdoptionVerdict struct {
	// Running is true when the adoption clock is running on this head: a
	// nudged clanker PR whose head has not moved since the nudge and that
	// is not already adopted (or whose recorded attempt opened nothing and
	// is retried). At is zero when it is not.
	Running bool
	// Due is true when hive adopts on this sweep.
	Due bool
	// Reason is the AdoptReason* that fires (or will fire at At).
	Reason string
	// At is when the verdict turns due.
	At time.Time
}

// AutoAdoption is the one predicate behind automatic adoption, the
// tracker's Adopt offer and its adopt-at projection. The clock runs once
// the author was nudged at head (a new head restarts it: a clanker that is
// pushing keeps its PR). Then:
//
//   - a registered relay that is online keeps the online grace from the
//     first nudge (its hive may be mid-fix);
//   - a registered relay that is offline is adopted after AdoptAfterOffline.
//     A heartbeat after the nudge — a reconnect, a queued task completing,
//     an acknowledgement — extends the wait by at most one window: the
//     clock counts from min(last heartbeat, nudge+wait), never from every
//     fresh heartbeat (that is how #15566 slid for an hour);
//   - an author with no profile here is adopted after AdoptAfterUnregistered;
//   - a relay push-held from the PR's repository (hivecommons/hive#23927) is
//     adopted as soon as it was nudged at head: it cannot land a fix there,
//     and a side commit it could push only moved the head and restarted
//     the clock;
//   - without a presence source the nudge-time grace applies.
//
// An adoption already recorded for the head that opened nothing is retried
// under AdoptOfflineGrace from the attempt, with the same one-window
// heartbeat cap, while the clanker stays offline or unregistered.
func AutoAdoption(rec stagelabels.Record, head string, clock AdoptionClock, now time.Time, presence ContributorPresence, hasPresence bool) AdoptionVerdict {
	started := rec.TakeoverClock()
	start := started.Since
	if head == "" || started.Head != head || !started.Started || start.IsZero() {
		return AdoptionVerdict{}
	}
	if rec.Adopted(head) || rec.AdoptedInPlace() {
		return adoptionRetryVerdict(rec, head, clock, now, presence, hasPresence)
	}
	var v AdoptionVerdict
	switch {
	case !hasPresence:
		grace := clock.graceOffline()
		if started.Online {
			grace = clock.graceOnline()
		}
		v = AdoptionVerdict{Running: true, Reason: AdoptReasonGrace, At: start.Add(grace)}
	case presence.PushHeld:
		v = AdoptionVerdict{Running: true, Reason: AdoptReasonPushHeld, At: start}
	case presence.Registered && presence.Online:
		v = AdoptionVerdict{Running: true, Reason: AdoptReasonGrace, At: start.Add(clock.graceOnline())}
	case presence.Registered:
		wait := clock.afterOffline()
		v = AdoptionVerdict{Running: true, Reason: AdoptReasonOffline, At: cappedSince(start, presence.LastSeen, wait).Add(wait)}
	default:
		v = AdoptionVerdict{Running: true, Reason: AdoptReasonUnregistered, At: start.Add(clock.afterUnregistered())}
	}
	v.Due = !now.Before(v.At)
	return v
}

// DraftAdoption is AutoAdoption for a contributor's draft. A draft is not
// nudged, so its clock counts from when it last moved (movedAt). A push GitHub
// refused does not end the wait early: a draft waits for its author to go on,
// not for a fix. The sweep and the tracker read this one function
// (hivecommons/hive#27329).
func DraftAdoption(head string, movedAt time.Time, clock AdoptionClock, now time.Time, presence ContributorPresence, hasPresence bool) AdoptionVerdict {
	presence.PushHeld = false
	return AutoAdoption(stagelabels.Record{DraftTakeoverHead: head, DraftMovedAt: movedAt}, head, clock, now, presence, hasPresence)
}

// AskTakeoverAt is when the hive takes a maintainer's pull request over under
// maintainer_policy: ask because the owner did not answer: the question gets
// clock.AskWait, or when that is zero the same wait the author got, counted
// from when it was put. ok is false when no unanswered question stands on head
// or the question has no deadline (negative AskWait and negative AskIdle with a
// connected, non-push-held relay; hivecommons/hive#27329, #27407). The sweep
// and the tracker read this one function.
//
// A question with no deadline (ask_wait "0") waits for an answer only while
// the author's relay is connected. A registered relay that is offline cannot
// answer or push, and the row sat pinned to it with no clock at all
// (hivecommons/hive#29304: #29247 waited 3.4h on an offline maintainer's
// relay): it gets the same bounded wait an offline contributor's PR gets,
// AdoptAfterOffline, counted from the question or from the relay's last
// heartbeat, whichever is later. The heartbeat is not capped here as it is for
// the offline clock: without a deadline the hive waits for as long as the relay
// is connected, so the wait starts once it goes away.
//
// Connected is not progress either: a relay can heartbeat for days without
// pushing (hivecommons/hive#29407: #29247, #29267 and #29203 sat 16-17h on
// online relays). While it is connected the question is bounded by AskIdle
// (ask_idle; the online grace when unset), counted from the question or the
// author's latest recorded comment or review on the PR, whichever is later
// (Record.AdoptionAskIdleSince). A push moves the head, which asks again and
// restarts it. Negative AskIdle (ask_idle "0") keeps no deadline.
func AskTakeoverAt(rec stagelabels.Record, head string, clock AdoptionClock, presence ContributorPresence, hasPresence bool) (at time.Time, ok bool) {
	at, _, ok = askTakeover(rec, head, clock, presence, hasPresence)
	return at, ok
}

// askTakeover is AskTakeoverAt that also reports whether the deadline is the
// ask_idle bound, the one the author's comments and reviews move: the sweep
// confirms no such activity before it acts on it.
func askTakeover(rec stagelabels.Record, head string, clock AdoptionClock, presence ContributorPresence, hasPresence bool) (at time.Time, idle, ok bool) {
	asked, ok := rec.AdoptionAskOpen(head)
	if !ok {
		return time.Time{}, false, false
	}
	if clock.AskWait < 0 {
		if !askRelayOffline(presence, hasPresence) {
			if clock.AskIdle < 0 {
				return time.Time{}, false, false
			}
			since, _ := rec.AdoptionAskIdleSince(head)
			return since.Add(durationOr(clock.AskIdle, clock.graceOnline())), true, true
		}
		since := asked
		if !presence.PushHeld && presence.LastSeen.After(since) {
			since = presence.LastSeen
		}
		return since.Add(clock.afterOffline()), false, true
	}
	if clock.AskWait > 0 {
		return asked.Add(clock.AskWait), false, true
	}
	wait := clock.afterUnregistered()
	switch {
	case !hasPresence:
		wait = clock.graceOffline()
		if rec.TakeoverClock().Online {
			wait = clock.graceOnline()
		}
	case presence.Registered && presence.Online:
		wait = clock.graceOnline()
	case presence.Registered:
		wait = clock.afterOffline()
	}
	return asked.Add(wait), false, true
}

// askRelayOffline reports an author whose registered relay is offline or
// push-held from the repository: nothing on it can answer the question or
// move the head, so a question with no deadline still gets the offline wait.
func askRelayOffline(presence ContributorPresence, hasPresence bool) bool {
	return hasPresence && presence.Registered && (!presence.Online || presence.PushHeld)
}

// cappedSince is where an offline wait counts from: the later of start
// and the last heartbeat, but a heartbeat buys at most one window past
// start.
func cappedSince(start, lastSeen time.Time, wait time.Duration) time.Time {
	if !lastSeen.After(start) {
		return start
	}
	if cap := start.Add(wait); lastSeen.After(cap) {
		return cap
	}
	return lastSeen
}

// adoptionRetryVerdict is AutoAdoption for a head whose recorded adoption
// attempt opened nothing (hivecommons/hive#15307): the supersede's replay
// conflicted and the attempt was recorded, so the plain clock never fired
// again while the PR sat at 072/085. With the clanker offline or
// unregistered the head is admitted again after AdoptOfflineGrace; an
// online clanker keeps the PR. A live adoption (a copy open, the branch
// held in place) is never re-admitted here.
func adoptionRetryVerdict(rec stagelabels.Record, head string, clock AdoptionClock, now time.Time, presence ContributorPresence, hasPresence bool) AdoptionVerdict {
	if !rec.AdoptionAttemptedNothingOpened(head) || rec.AdoptedAt.IsZero() {
		return AdoptionVerdict{}
	}
	if hasPresence && presence.Registered && presence.Online {
		return AdoptionVerdict{}
	}
	wait := clock.offlineGrace()
	since := rec.AdoptedAt
	if hasPresence {
		since = cappedSince(since, presence.LastSeen, wait)
	}
	v := AdoptionVerdict{Running: true, Reason: adoptionRetryReason(presence, hasPresence), At: since.Add(wait)}
	v.Due = !now.Before(v.At)
	return v
}
