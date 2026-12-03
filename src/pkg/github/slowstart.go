package github

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Slow-start pacing after a GitHub SECONDARY rate limit.
//
// GitHub's secondary limit throttles BURST/concurrency, not hourly volume.
// When the hive trips it, go-github records the reset time and synthesizes
// 403s client-side until then ("not making remote request") — but the moment
// the window expires, every queued caller (pr-request watcher retries, the
// enumeration pass, the automerge sweep, stats) fires SIMULTANEOUSLY, GitHub
// sees the burst, and the limit re-trips for another hour. Observed live on
// kubestellar/console (2026-08-23): three consecutive hourly re-trips —
// 07:49 → 08:49 → 09:49 — with the spoke's entire GitHub output dark the
// whole time. The client backed off correctly; it just un-backed-off as a
// stampede.
//
// slowStartTransport breaks the loop at the one place all callers converge:
// the shared HTTP transport. When a REAL secondary-limit 403 passes through
// (identified by the Retry-After header GitHub attaches to abuse/secondary
// blocks — permission 403s do not carry it), it enters a caution window
// extending past the limit's reset. While cautious, requests are globally
// serialized with a ~2s jittered gap — the post-reset wave becomes a trickle
// the secondary limiter tolerates, and normal concurrency resumes when the
// window ends.
const (
	// slowStartWindow is how long past the limit's reset the pacing lasts.
	// Long enough for the queued backlog to drain gently; short enough that
	// full throughput returns within one governor cycle.
	slowStartWindow = 10 * time.Minute
	// slowStartGap is the minimum spacing between requests while cautious.
	slowStartGap = 2 * time.Second
	// slowStartJitter is added (0..jitter) per request so even multiple
	// spokes behind one App key do not phase-lock.
	slowStartJitter = time.Second
	// slowStartDefaultRetryAfterDefault is assumed when a secondary 403 carries
	// no usable Retry-After; GitHub's guidance is to wait at least a minute.
	slowStartDefaultRetryAfterDefault = time.Minute
	// slowStartMaxRetryAfterDefault caps how long a secondary Retry-After is
	// believed; GitHub documents waits of about a minute, so anything far
	// beyond that is a bad header and would idle the hive.
	slowStartMaxRetryAfterDefault = 10 * time.Minute
	// slowStartSecondaryWindowDefault is the paced tail after a secondary
	// limit's reset (the primary limit keeps slowStartWindow).
	slowStartSecondaryWindowDefault = 2 * time.Minute
	// searchMinGapDefault is the minimum spacing between /search requests:
	// GitHub asks for search to stay serial with a couple of seconds between.
	searchMinGapDefault = 2 * time.Second
	// searchGapJitter is added (0..jitter) to each search gap.
	searchGapJitter = 500 * time.Millisecond
	// listMaxConcurrencyDefault caps in-flight issue/PR list reads.
	listMaxConcurrencyDefault = 4
	// monitorListMaxQueueDefault is how far ahead the activity monitor's list
	// reads may queue during a caution window even at low priority.
	monitorListMaxQueueDefault = 30 * time.Second

	secondaryDefaultRetryAfterEnv = "HIVE_GITHUB_SECONDARY_DEFAULT_RETRY_AFTER"
	secondaryMaxRetryAfterEnv     = "HIVE_GITHUB_SECONDARY_MAX_RETRY_AFTER"
	secondaryWindowEnv            = "HIVE_GITHUB_SECONDARY_CAUTION_TAIL"
	searchMinGapEnv               = "HIVE_GITHUB_SEARCH_MIN_GAP"
	listMaxConcurrencyEnv         = "HIVE_GITHUB_LIST_MAX_CONCURRENCY"
	monitorListMaxQueueEnv        = "HIVE_GITHUB_MONITOR_LIST_MAX_QUEUE"
	// slowStartDeadlineMargin preserves time for the actual HTTP round trip once a
	// paced request reaches its slot.
	slowStartDeadlineMargin = 500 * time.Millisecond
	// slowStartLogInterval bounds caution-window logs during repeated extensions.
	slowStartLogInterval = time.Minute

	// pacingLimitHeader is set on a 403/429 response the pacer recognised as
	// a rate-limit refusal; its value is "primary" or "secondary". The OTel
	// transport (otel_transport.go) reads it to count secondary-limit hits.
	pacingLimitHeader = "X-Hive-Pacing-Limit"
	// pacingErrPrefix starts every error the pacer returns in place of a
	// response (deadline-miss refusals today, priority shedding when it
	// lands); the OTel transport reports those as github.shed.
	pacingErrPrefix = "github pacing:"
)

// slowStartState is the shared pacing ledger. It is deliberately SEPARATE
// from the wrapper that carries the inner transport: pacing must be global
// (the herd is a cross-caller phenomenon — per-client pacing would still
// stampede in aggregate), but the inner transport must be whatever is CURRENT
// at wrap time. An earlier design cached the first inner in a sync.Once,
// which pinned the process to a stale transport after the proxy-trust layer
// rebuilt it (new CA) — every later client silently used dead TLS roots.
type slowStartState struct {
	// gap/jitter/window default from the package consts; fields so tests can
	// use millisecond values without minute-long sleeps.
	gap            time.Duration
	jitter         time.Duration
	window         time.Duration
	deadlineMargin time.Duration
	// secondaryWindow is the paced tail after a secondary limit; maxRetryAfter
	// bounds the Retry-After honoured; searchGap spaces /search requests;
	// monitorListMaxQueue is the queue budget of low-priority list reads.
	secondaryWindow     time.Duration
	maxRetryAfter       time.Duration
	searchGap           time.Duration
	monitorListMaxQueue time.Duration
	listSem             chan struct{}

	mu             sync.Mutex
	cautiousUntil  time.Time
	nextSlot       time.Time
	abandonedSlots []time.Time
	lastCautionLog time.Time
	nextSearch     time.Time
}

type slowStartTransport struct {
	inner http.RoundTripper
	state *slowStartState
}

func newSlowStartState() *slowStartState {
	return &slowStartState{
		gap:            slowStartGap,
		jitter:         slowStartJitter,
		window:         slowStartWindow,
		deadlineMargin: slowStartDeadlineMargin,

		secondaryWindow:     durationFromEnv(secondaryWindowEnv, slowStartSecondaryWindowDefault),
		maxRetryAfter:       durationFromEnv(secondaryMaxRetryAfterEnv, slowStartMaxRetryAfterDefault),
		searchGap:           durationFromEnvAllowZero(searchMinGapEnv, searchMinGapDefault),
		monitorListMaxQueue: durationFromEnv(monitorListMaxQueueEnv, monitorListMaxQueueDefault),
		listSem:             make(chan struct{}, intFromEnv(listMaxConcurrencyEnv, listMaxConcurrencyDefault)),
	}
}

// slowStartDefaultRetryAfter is the backoff assumed for a secondary 403 with
// no usable Retry-After.
var slowStartDefaultRetryAfter = durationFromEnv(secondaryDefaultRetryAfterEnv, slowStartDefaultRetryAfterDefault)

func intFromEnv(name string, fallback int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name))); err == nil && n > 0 {
		return n
	}
	return fallback
}

func isSearchRequest(req *http.Request) bool {
	return req.URL != nil && strings.HasPrefix(req.URL.Path, "/search/")
}

// isRepoListRead matches GET /repos/{owner}/{repo}/(issues|pulls): the open
// PR / issue listings that feed the activity monitor.
func isRepoListRead(req *http.Request) bool {
	if req.Method != http.MethodGet || req.URL == nil {
		return false
	}
	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	return len(parts) == 4 && parts[0] == "repos" && (parts[3] == "issues" || parts[3] == "pulls")
}

// admit enforces GitHub's documented search limits regardless of any caution
// window: /search calls are serial with a minimum gap, and issue/PR list reads
// run under a small concurrency cap. The returned func releases the cap.
func (st *slowStartState) admit(req *http.Request) (func(), error) {
	ctx := req.Context()
	if isSearchRequest(req) && st.searchGap > 0 {
		st.mu.Lock()
		now := time.Now()
		slot := st.nextSearch
		if slot.Before(now) {
			slot = now
		}
		if deadline, ok := ctx.Deadline(); ok && slot.Add(slowStartDeadlineMargin).After(deadline) {
			st.mu.Unlock()
			return nil, fmt.Errorf("github pacing: search slot would miss request deadline: %w", context.DeadlineExceeded)
		}
		st.nextSearch = slot.Add(st.searchGap + time.Duration(rand.Int63n(int64(searchGapJitter)+1))) // #nosec G404 -- request-spacing jitter, not security-sensitive
		st.mu.Unlock()
		if wait := slot.Sub(now); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
	}
	if isRepoListRead(req) && st.listSem != nil {
		select {
		case st.listSem <- struct{}{}:
			return func() { <-st.listSem }, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return func() {}, nil
}

func newSlowStartTransport(inner http.RoundTripper) *slowStartTransport {
	return &slowStartTransport{inner: inner, state: newSlowStartState()}
}

// cautious reports whether the caution window is engaged at now. Optional
// housekeeping callers use it to stand down instead of queueing for slots.
func (st *slowStartState) cautious(now time.Time) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return now.Before(st.cautiousUntil)
}

// sharedSlowStartState is the process-wide pacing ledger every wrapped client
// shares. The wrapper itself is cheap and constructed per client around the
// CURRENT inner transport.
var sharedSlowStartState = newSlowStartState()

func slowStartWrap(inner http.RoundTripper) http.RoundTripper {
	return &slowStartTransport{inner: inner, state: sharedSlowStartState}
}

// processSlowStartStates lists the process-wide pacing ledgers. They are
// package-level vars built during package initialization.
func processSlowStartStates() []*slowStartState {
	return []*slowStartState{sharedSlowStartState, externalSlowStartState, reviewerSlowStartState}
}

// ResetRateLimitPacingForTest clears the process-wide pacing ledger. A test
// that deliberately answers a real client with a rate-limit 403 engages the
// caution window for the whole test binary (every later request through the
// shared chain is spaced ~2s apart); call this in that test's Cleanup.
func ResetRateLimitPacingForTest() {
	for _, st := range processSlowStartStates() {
		st.mu.Lock()
		st.cautiousUntil = time.Time{}
		st.nextSlot = time.Time{}
		st.abandonedSlots = nil
		st.lastCautionLog = time.Time{}
		st.nextSearch = time.Time{}
		st.mu.Unlock()
	}
	resetPacingShedLogForTest()
}

// SetSearchMinGapForTest sets the /search spacing of the process-wide pacing
// ledgers (0 disables it) and returns a func that restores the previous
// spacing. Those ledgers read HIVE_GITHUB_SEARCH_MIN_GAP during package
// initialization, before any TestMain runs, so setting the env var from a
// test binary has no effect. Call this from TestMain before m.Run, while no
// request is in flight.
func SetSearchMinGapForTest(gap time.Duration) func() {
	states := processSlowStartStates()
	prev := make([]time.Duration, len(states))
	for i, st := range states {
		st.mu.Lock()
		prev[i] = st.searchGap
		st.searchGap = gap
		st.mu.Unlock()
	}
	return func() {
		for i, st := range states {
			st.mu.Lock()
			st.searchGap = prev[i]
			st.mu.Unlock()
		}
	}
}

func (st *slowStartState) claimSlotLocked(now time.Time) (time.Time, bool) {
	for len(st.abandonedSlots) > 0 && st.abandonedSlots[0].Before(now) {
		st.abandonedSlots = st.abandonedSlots[1:]
	}
	if len(st.abandonedSlots) > 0 {
		return st.abandonedSlots[0], true
	}
	if st.nextSlot.Before(now) {
		return now, false
	}
	return st.nextSlot, false
}

func (st *slowStartState) consumeAbandonedSlotLocked(slot time.Time) {
	if len(st.abandonedSlots) > 0 && st.abandonedSlots[0].Equal(slot) {
		st.abandonedSlots = st.abandonedSlots[1:]
	}
}

func (st *slowStartState) reclaimSlot(slot time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := time.Now()
	if slot.Before(now) || !now.Before(st.cautiousUntil) {
		return
	}
	i := 0
	for i < len(st.abandonedSlots) && st.abandonedSlots[i].Before(slot) {
		i++
	}
	if i < len(st.abandonedSlots) && st.abandonedSlots[i].Equal(slot) {
		return
	}
	st.abandonedSlots = append(st.abandonedSlots, time.Time{})
	copy(st.abandonedSlots[i+1:], st.abandonedSlots[i:])
	st.abandonedSlots[i] = slot
}

func (st *slowStartState) logCautionLocked(now time.Time, kind string, until time.Time, req *http.Request) {
	if !st.lastCautionLog.IsZero() && now.Sub(st.lastCautionLog) < slowStartLogInterval {
		return
	}
	st.lastCautionLog = now
	path := ""
	if req != nil && req.URL != nil {
		path = req.URL.Path
	}
	slog.Warn("github slow-start caution window engaged", "kind", kind, "until", until, "path", path)
}

func (t *slowStartTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// Pacing: while cautious, hand each request the next free slot and sleep
	// until it. Slots are claimed under the lock; the sleep happens outside it
	// so pacing serializes REQUEST STARTS, not the lock.
	st := t.state
	var slot time.Time
	var wait time.Duration
	var claimed bool
	st.mu.Lock()
	now := time.Now()
	if now.Before(st.cautiousUntil) {
		gap := st.gap + time.Duration(rand.Int63n(int64(st.jitter)+1)) // #nosec G404 -- request-spacing jitter, not security-sensitive
		var fromAbandoned bool
		slot, fromAbandoned = st.claimSlotLocked(now)
		// Priority ladder (pacing_priority.go): a request whose class may
		// not queue this deep is shed without taking a slot, so periodic
		// housekeeping cannot push the governor's enumeration past its
		// deadline.
		class := PacingClassOf(req.Context())
		limit, bounded := class.maxQueue()
		if class == PacingLow && st.monitorListMaxQueue > limit && isRepoListRead(req) {
			// The monitor's open PR / issue lists stay served, with spacing.
			limit = st.monitorListMaxQueue
		}
		if bounded {
			if eta := slot.Sub(now); eta > limit {
				st.mu.Unlock()
				logPacingShedOnce("transport:"+class.String(), now, "path", req.URL.Path, "queue_eta", eta.Round(time.Millisecond), "limit", limit)
				return nil, pacingShedError(class, eta, limit)
			}
		}
		deadlineMargin := st.deadlineMargin
		if deadlineMargin == 0 {
			deadlineMargin = slowStartDeadlineMargin
		}
		if deadline, ok := req.Context().Deadline(); ok && slot.Add(deadlineMargin).After(deadline) {
			st.mu.Unlock()
			return nil, fmt.Errorf("github pacing: slot would miss request deadline: %w", context.DeadlineExceeded)
		}
		if fromAbandoned {
			st.consumeAbandonedSlotLocked(slot)
		} else {
			st.nextSlot = slot.Add(gap)
		}
		wait = slot.Sub(now)
		claimed = true
	}
	st.mu.Unlock()

	if wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-req.Context().Done():
			if !timer.Stop() {
				<-timer.C
			}
			if claimed {
				st.reclaimSlot(slot)
			}
			return nil, req.Context().Err()
		case <-timer.C:
		}
	}

	release, err := st.admit(req)
	if err != nil {
		if claimed {
			st.reclaimSlot(slot)
		}
		return nil, err
	}
	defer release()

	resp, err := t.inner.RoundTrip(req)

	// Detect a secondary-limit 403 and enter (or extend) the caution window to
	// its reset plus the slow-start tail. GitHub does NOT reliably attach
	// Retry-After to secondary blocks (observed live: the 2026-08-23 re-trip
	// happened with header-only detection armed — caution never engaged and the
	// reset-boundary stampede fired anyway), so match the way go-github itself
	// does: the documented "secondary rate limit" phrase in the 403 body. The
	// body is peeked and restored so downstream error decoding still sees it.
	//
	// The PRIMARY (hourly) limit gets the same treatment (#7430): go-github
	// refuses pre-emptively until X-RateLimit-Reset, and at that instant every
	// queued caller fires at once — the projectbluefin spoke re-exhausted a
	// 6650/hr installation quota within ONE SECOND of every reset ("rate limit
	// was reset 1s ago"). Pacing the first slowStartWindow after the reset
	// turns that stampede into a trickle the new window can absorb.
	if err == nil && resp != nil && (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests) {
		var until time.Time
		var kind string
		if after, secondary := secondaryLimitBackoff(resp); secondary {
			if st.maxRetryAfter > 0 && after > st.maxRetryAfter {
				after = st.maxRetryAfter
			}
			tail := st.secondaryWindow
			if tail <= 0 || tail > st.window {
				tail = st.window
			}
			until = time.Now().Add(after + tail)
			kind = "secondary"
		} else if reset, primary := primaryLimitReset(resp, time.Now()); primary {
			until = reset.Add(st.window)
			kind = "primary"
		}
		if !until.IsZero() {
			// Tell the observability layer outside this transport which
			// limit tripped without it having to re-sniff the body.
			resp.Header.Set(pacingLimitHeader, kind)
			st.mu.Lock()
			now := time.Now()
			if until.After(st.cautiousUntil) {
				st.cautiousUntil = until
				st.logCautionLocked(now, kind, until, req)
			}
			st.mu.Unlock()
		}
	}
	return resp, err
}

// primaryLimitMaxReset caps how far ahead a primary-limit reset is believed.
// GitHub's primary windows are hourly; a reset further out than that is a
// clock problem or a bad header, and pacing until it would idle the hive.
const primaryLimitMaxReset = time.Hour

// primaryLimitReset reports whether resp is a PRIMARY rate-limit refusal —
// GitHub answers 403 (or 429) with X-RateLimit-Remaining: 0 — and when the
// window resets, read from X-RateLimit-Reset (Unix seconds) and capped at
// primaryLimitMaxReset ahead. A refusal that carries no usable reset is
// treated as resetting now: the caution window still engages, it just starts
// immediately.
func primaryLimitReset(resp *http.Response, now time.Time) (time.Time, bool) {
	if resp.Header.Get("X-RateLimit-Remaining") != "0" {
		return time.Time{}, false
	}
	if secs, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && secs > 0 {
		if reset := time.Unix(secs, 0); reset.After(now) {
			if reset.After(now.Add(primaryLimitMaxReset)) {
				reset = now.Add(primaryLimitMaxReset)
			}
			return reset, true
		}
	}
	return now, true
}

// secondaryLimitSniffBytes bounds how much of a 403 body is peeked for the
// secondary-limit phrase. GitHub's abuse/secondary payloads are a couple
// hundred bytes; 2 KiB is generous without buffering real content responses.
const secondaryLimitSniffBytes = 2048

// secondaryLimitBackoff reports whether resp is a secondary-rate-limit 403 and
// how long GitHub asked us to back off. Retry-After is honored when present;
// otherwise the 403 body is peeked (and RESTORED onto resp.Body) for the
// "secondary rate limit" phrase, with the default backoff covering a full
// window. A plain permission 403 returns false.
func secondaryLimitBackoff(resp *http.Response) (time.Duration, bool) {
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		after := slowStartDefaultRetryAfter
		if secs, err := strconv.Atoi(ra); err == nil && secs >= 0 {
			after = time.Duration(secs) * time.Second
		}
		return after, true
	}
	if resp.Body == nil {
		return 0, false
	}
	peek := make([]byte, secondaryLimitSniffBytes)
	n, _ := io.ReadFull(resp.Body, peek)
	rest := resp.Body
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(peek[:n]), rest), rest}
	if bytes.Contains(bytes.ToLower(peek[:n]), []byte("secondary rate limit")) {
		return slowStartDefaultRetryAfter, true
	}
	return 0, false
}

// durationFromEnvAllowZero is durationFromEnv, except that an explicit zero
// (for example HIVE_GITHUB_SEARCH_MIN_GAP=0) disables the setting instead of
// falling back to the default. Operators use it to turn request pacing off in
// tests and in environments where GitHub's search limits do not apply.
func durationFromEnvAllowZero(name string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return fallback
	}
	return d
}
