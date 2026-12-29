package github

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// The hive's own core bucket below github.api_critical (hivecommons/hive#22866).
//
// The API budget mode (apibudget.go) only tells loops to skip work; loops that
// never ask it kept spending in critical mode. On knuckle (2026-12-09) the
// stage-label, review-dispatch, automerge and contributor-lane loops spent the
// last 247 calls in 81 seconds, and every enumeration pass then failed for
// all 21 repos until the reset, up to 30 minutes later. The hive saw no new
// issue or PR state for that time.
//
// The transport is the one place every caller passes, so the reserve is kept
// there: once the hive's own core bucket is below github.api_critical, only
// the enumeration/reconcile class (PacingHigh) may spend what is left. Every
// other request on that bucket fails at once with ErrAPIBudgetReserve, which
// matches ErrPacingShed and ErrAPIBudgetCritical so callers that already
// skip on a shed or a critical budget skip on it too. Searches and GraphQL
// spend other buckets, /rate_limit is free, and agents' pass-through and the
// reviewer identity spend other installations, so none of those is refused.
//
// Cold start: after a restart every loop runs its first pass at once against
// a cold in-memory ETag cache. When the first core reading of the process
// shows less headroom above github.api_reserve than the window's linear share
// of what lies above the reserve ((limit - reserve) × time to reset / one
// hour), the shared pacer engages the slow-start
// caution window for slowStartWindow, the same spacing used after a reset, so
// the first pass is spread out instead of spending the rest of the hour.

// ErrAPIBudgetReserve is returned in place of a response when a request is
// refused because the hive's core bucket is below github.api_critical and the
// request is not enumeration.
var ErrAPIBudgetReserve = errors.New("github pacing: request refused below the GitHub API critical reserve")

type apiBudgetReserveError struct{ msg string }

func (e *apiBudgetReserveError) Error() string { return e.msg }

// Is lets callers that already treat a shed or a critical budget as "skip
// this tick" handle a reserve refusal the same way.
func (e *apiBudgetReserveError) Is(target error) bool {
	return target == ErrAPIBudgetReserve || target == ErrPacingShed || target == ErrAPIBudgetCritical
}

// apiBudgetFloors are github.api_reserve and github.api_critical as the
// transport applies them. Zero (the default until SetAPIBudgetFloors) arms
// neither the reserve nor cold-start pacing.
var apiBudgetFloors struct {
	reserve  atomic.Int64
	critical atomic.Int64
}

// SetAPIBudgetFloors arms the transport's critical reserve and cold-start
// pacing with github.api_reserve and github.api_critical. Values at or below
// zero disarm the corresponding rule.
func SetAPIBudgetFloors(reserve, critical int) {
	apiBudgetFloors.reserve.Store(int64(max(reserve, 0)))
	apiBudgetFloors.critical.Store(int64(max(critical, 0)))
}

// spendsOwnCoreBucket reports whether req spends the hive's own core bucket.
func spendsOwnCoreBucket(req *http.Request) bool {
	if req.URL != nil {
		path := req.URL.Path
		if strings.HasSuffix(path, "/rate_limit") || strings.HasSuffix(path, "/graphql") || isSearchRequest(req) {
			return false
		}
	}
	return ownCoreBucketCaller(restCallerFromContext(req.Context()))
}

// apiBudgetReserveRefusal is the critical-reserve rule: nil when req may
// spend, else the error the transport returns in place of a response.
func apiBudgetReserveRefusal(req *http.Request, now time.Time) error {
	critical := int(apiBudgetFloors.critical.Load())
	if critical <= 0 || PacingClassOf(req.Context()) == PacingHigh || !spendsOwnCoreBucket(req) {
		return nil
	}
	ev, ok := coreRateLimitEvidence()
	if !ok || !now.Before(ev.Reset) || ev.Remaining >= critical {
		return nil
	}
	caller := restCallerFromContext(req.Context())
	resetIn := ev.Reset.Sub(now).Round(time.Second)
	logShedOnce("github api budget below the critical reserve: only enumeration may spend until the reset",
		"reserve:"+caller, now, "path", req.URL.Path, "remaining", ev.Remaining, "critical", critical, "reset_in", resetIn)
	return &apiBudgetReserveError{msg: fmt.Sprintf("%s (caller %s, %d core calls left, critical %d, reset in %s)",
		ErrAPIBudgetReserve.Error(), caller, ev.Remaining, critical, resetIn)}
}

// coldStartPaceUntil is the cold-start rule for the first core reading of the
// process: when the headroom above reserve is below the window's linear share
// of limit, it returns the end of the paced span. The reserve is left out of
// the share as well, so a hive that has spent nothing is never paced.
func coldStartPaceUntil(ev RateLimitEntry, reserve int, now time.Time, span time.Duration) (time.Time, bool) {
	toReset := ev.Reset.Sub(now)
	if ev.Limit <= 0 || toReset <= 0 {
		return time.Time{}, false
	}
	toReset = min(toReset, restAccountingWindow)
	share := float64(max(ev.Limit-reserve, 0)) * toReset.Seconds() / restAccountingWindow.Seconds()
	if float64(ev.Remaining-reserve) >= share {
		return time.Time{}, false
	}
	return now.Add(span), true
}

// coldStartGap is the spacing that spends the calls left above reserve evenly
// until the window resets: what the cold-start rule asks for. The fixed gap of
// a rate-limit refusal is its upper bound, coldStartGapMin its lower one
// (hivecommons/hive#28250).
func coldStartGap(ev RateLimitEntry, reserve int, now time.Time, refusalGap time.Duration) time.Duration {
	headroom, toReset := ev.Remaining-reserve, ev.Reset.Sub(now)
	if headroom <= 0 || toReset <= 0 {
		return refusalGap
	}
	return min(max(toReset/time.Duration(headroom), coldStartGapMin), refusalGap)
}

// coldStartGapMin keeps the calls of a restart apart, whatever is left to
// spend, so that they are no burst.
const coldStartGapMin = 250 * time.Millisecond

// observeColdStartLocked applies the cold-start rule once per process, at the
// first core reading after the floors are armed. st.mu is held.
func (st *slowStartState) observeColdStartLocked(now time.Time, req *http.Request) {
	if !st.ownBucket || st.coldStartChecked {
		return
	}
	reserve := int(apiBudgetFloors.reserve.Load())
	if reserve <= 0 && apiBudgetFloors.critical.Load() <= 0 {
		return
	}
	ev, ok := coreRateLimitEvidence()
	if !ok {
		return
	}
	st.coldStartChecked = true
	until, pace := coldStartPaceUntil(ev, reserve, now, st.window)
	if !pace || !until.After(st.cautiousUntil) {
		return
	}
	st.cautiousUntil = until
	st.cautionKind = pacingReasonColdStart
	st.coldStartGap = coldStartGap(ev, reserve, now, st.gap)
	slog.Warn("github cold-start pacing engaged: the remaining core budget is below the window's share",
		"remaining", ev.Remaining, "limit", ev.Limit, "reserve", reserve,
		"reset_in", ev.Reset.Sub(now).Round(time.Second), "until", until, "gap", st.coldStartGap, "path", req.URL.Path)
}
