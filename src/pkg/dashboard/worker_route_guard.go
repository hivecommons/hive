package dashboard

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// ── worker route guard (hivecommons/hive#25981) ────────────────────────────
//
// The worker routes (POST /api/contribute/worker-presence and the role-work
// listing, claim, renew and release) are called by a whole fleet behind ONE
// GitHub login, often in the same second. Workers reported HTTP 500 on them
// in short bursts, and nothing on the hive said why: the presence and claim
// handlers have no path that writes a 500, so a 500 there either came from in
// front of the process (the hosted Ingress turns a failed auth subrequest
// into a bare HTML 500 that never reaches the hive) or from a panic the
// server answers by dropping the connection. Neither left a line an operator
// could match to a worker's log.
//
// The guard makes the hive's own share attributable and actionable:
//
//   - every 5xx one of these routes answers is logged ONCE at error level
//     with the route, the worker instance, the duration and a machine-readable
//     reason, and never with the credential;
//   - a panic is answered as a JSON 500 naming internal_error instead of a
//     dropped connection, and logged the same way;
//   - a problem that clears on its own (GitHub cannot confirm the caller's
//     identity right now) answers 429 or 503 with Retry-After and the same
//     seconds in the body, so a worker backs off instead of reading a valid
//     credential as rejected.
//
// A 500 a worker sees with NO matching line here was not written by the hive.

// workerRouteReasonField is the JSON field carrying the machine-readable
// reason on a worker route's refusal. The claim answers already use `reason`
// for a sentence, so the code has its own field.
const workerRouteReasonField = "reason_code"

// workerRouteRetryAfterField carries the Retry-After seconds in the body, the
// same field name the external verdict route uses.
const workerRouteRetryAfterField = externalVerdictRetryAfterField

// The machine-readable reasons a worker route names.
const (
	// workerRouteReasonIdentityRateLimited: GitHub is rate limiting the
	// identity check. The credential was not rejected.
	workerRouteReasonIdentityRateLimited = "identity_rate_limited"
	// workerRouteReasonIdentityUnavailable: GitHub could not be reached, or
	// answered something that is neither a login nor a rejection.
	workerRouteReasonIdentityUnavailable = "identity_unavailable"
	// workerRouteReasonReviewStateUnreadable: the review verdicts or the
	// review dispatch state could not be read, so the reviewer lane cannot be
	// computed, or the adjudication lane's work list could not be read. This
	// is a fault on the hive, not a transient one.
	workerRouteReasonReviewStateUnreadable = "review_state_unreadable"
	// workerRouteReasonPullRequestUnreadable: the pull request an adjudicator
	// claims or rules on could not be read from the forge.
	workerRouteReasonPullRequestUnreadable = "pull_request_unreadable"
	// workerRouteReasonInternalError: the handler panicked.
	workerRouteReasonInternalError = "internal_error"
	// workerRouteReasonUnnamed is logged for a 5xx whose handler named no
	// reason, so the log line is still written and says so.
	workerRouteReasonUnnamed = "unnamed"
)

// workerRouteLogInstanceInvalid stands in the log for an instance name that
// is not a plain worker name, so caller-supplied text never reaches the log.
const workerRouteLogInstanceInvalid = "(invalid)"

type workerRouteStateKey struct{}

// workerRouteState is what a worker route learns about one request for its
// single log line. Handlers fill it through the note* helpers; a handler
// called without the guard (a unit test) has none, and the helpers do nothing.
type workerRouteState struct {
	mu       sync.Mutex
	instance string
	login    string
	reason   string
	detail   string
}

func workerRouteStateFrom(r *http.Request) *workerRouteState {
	if r == nil {
		return nil
	}
	st, _ := r.Context().Value(workerRouteStateKey{}).(*workerRouteState)
	return st
}

// noteWorkerRouteInstance records the worker instance the request named. Only
// a plain instance name is kept: the value is the caller's own text.
func noteWorkerRouteInstance(r *http.Request, instance string) {
	st := workerRouteStateFrom(r)
	if st == nil || instance == "" {
		return
	}
	if !externalWorkerInstanceRE.MatchString(instance) {
		instance = workerRouteLogInstanceInvalid
	}
	st.mu.Lock()
	st.instance = instance
	st.mu.Unlock()
}

// noteWorkerRouteLogin records the server-verified login of the caller.
func noteWorkerRouteLogin(r *http.Request, login string) {
	st := workerRouteStateFrom(r)
	if st == nil {
		return
	}
	st.mu.Lock()
	st.login = login
	st.mu.Unlock()
}

// noteWorkerRouteReason records why the request is being refused: the
// machine-readable reason, and the underlying error text for the log only.
func noteWorkerRouteReason(r *http.Request, reason, detail string) {
	st := workerRouteStateFrom(r)
	if st == nil {
		return
	}
	st.mu.Lock()
	st.reason = reason
	st.detail = detail
	st.mu.Unlock()
}

// writeWorkerRouteFailure answers a worker route's failure in the one shape a
// worker can act on: the status, the sentence in `error`, the machine-readable
// reason in `reason_code`, and for a condition that may clear on its own a
// Retry-After header with the same whole seconds in `retry_after_s`. detail
// is the underlying error for the server log; it is never sent to the caller.
func writeWorkerRouteFailure(w http.ResponseWriter, r *http.Request, status int, reason, msg, detail string, retryAfter time.Duration) {
	noteWorkerRouteReason(r, reason, detail)
	out := map[string]any{"ok": false, "error": msg, workerRouteReasonField: reason}
	if retryAfter > 0 {
		secs := int(retryAfter / time.Second)
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		out[workerRouteRetryAfterField] = secs
	}
	writeJSONStatus(w, status, out)
}

// refuseWorkerRouteIdentity answers a worker whose GitHub identity could not
// be resolved, and reports whether it wrote the answer. Only the two failures
// that say nothing about the credential are answered here: a rate-limited
// check (429) and an unreachable GitHub (503), each with Retry-After. A
// missing or rejected credential returns false, and the caller writes its own
// 401 exactly as before, so authentication is not loosened: no failure ever
// yields a login.
func refuseWorkerRouteIdentity(w http.ResponseWriter, r *http.Request, failure, purpose string) bool {
	secs := strconv.Itoa(int(ghTokenRetryTTL / time.Second))
	switch failure {
	case ghTokenFailureRateLimited:
		writeWorkerRouteFailure(w, r, http.StatusTooManyRequests, workerRouteReasonIdentityRateLimited,
			"GitHub is rate limiting this hive, so the caller's identity cannot be checked right now; the credential was not rejected. Retry after "+secs+"s. "+purpose,
			"github identity check rate limited", ghTokenRetryTTL)
		return true
	case ghTokenFailureUnavailable:
		writeWorkerRouteFailure(w, r, http.StatusServiceUnavailable, workerRouteReasonIdentityUnavailable,
			"GitHub could not be reached to check the caller's identity; the credential was not rejected. Retry after "+secs+"s. "+purpose,
			"github identity check unavailable", ghTokenRetryTTL)
		return true
	}
	return false
}

// workerRouteResponseWriter remembers the status a worker route answered.
type workerRouteResponseWriter struct {
	http.ResponseWriter
	status int
}

func (w *workerRouteResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *workerRouteResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *workerRouteResponseWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// workerRoute wraps one worker route handler with the guard described at the
// top of this file.
func (s *Server) workerRoute(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		st := &workerRouteState{}
		rw := &workerRouteResponseWriter{ResponseWriter: w}
		r = r.WithContext(context.WithValue(r.Context(), workerRouteStateKey{}, st))
		defer func() {
			if rec := recover(); rec != nil {
				if rec == http.ErrAbortHandler {
					// The server's own "stop this response" signal: not a
					// fault to answer or to log as one.
					panic(rec)
				}
				detail := "panic: " + panicText(rec)
				noteWorkerRouteReason(r, workerRouteReasonInternalError, detail)
				if rw.status == 0 {
					// The same failure envelope as every other worker-route
					// refusal, so a field added to it cannot miss the panic
					// path. writeWorkerRouteFailure re-notes the identical
					// reason and detail; the note above keeps them on the
					// request even when the answer already began.
					writeWorkerRouteFailure(rw, r, http.StatusInternalServerError, workerRouteReasonInternalError,
						"the hive hit an internal error serving this worker route; it is logged on the hive", detail, 0)
				}
			}
			s.logWorkerRouteFailure(r, st, rw.status, time.Since(start))
		}()
		next(rw, r)
	}
}

// panicText renders a recovered value for the log.
func panicText(rec any) string {
	switch v := rec.(type) {
	case error:
		return v.Error()
	case string:
		return v
	default:
		return "non-error panic value"
	}
}

// logWorkerRouteFailure writes the one log line for a 5xx a worker route
// answered. Nothing below 500 is logged here: a 4xx is the caller's own
// refusal and is already in the request log.
func (s *Server) logWorkerRouteFailure(r *http.Request, st *workerRouteState, status int, took time.Duration) {
	if status < http.StatusInternalServerError {
		return
	}
	st.mu.Lock()
	instance, login, reason, detail := st.instance, st.login, st.reason, st.detail
	st.mu.Unlock()
	if reason == "" {
		reason = workerRouteReasonUnnamed
	}
	logger := slog.Default()
	if s != nil && s.logger != nil {
		logger = s.logger
	}
	logger.Error("worker route answered 5xx",
		"route", r.Method+" "+r.URL.Path,
		"status", status,
		"reason", reason,
		"detail", detail,
		"instance", instance,
		"login", login,
		"duration_ms", float64(took.Microseconds())/1000,
	)
}

// inflightGroup shares one running call among every caller that asks for the
// same key while it runs. It is what keeps a fleet that calls in the same
// second from each doing the same slow piece of work: the first caller runs
// fn, the rest wait for its answer. Nothing is remembered once the call
// returns; a cache, where there is one, is the caller's.
type inflightGroup[T any] struct {
	mu    sync.Mutex
	calls map[string]*inflightCall[T]
}

type inflightCall[T any] struct {
	done    chan struct{}
	val     T
	failed  bool
	waiters int
}

// inflightSharedPanic is what a waiter panics with when the caller that ran
// the shared call panicked: the waiter has no answer, and a zero value would
// pass for one (an empty queue, a login-less identity).
const inflightSharedPanic = "shared call failed: the caller that ran it panicked"

// do runs fn for key, or waits for the run already in flight for it. shared
// reports whether the answer came from another caller's run. A panic in fn
// reaches the caller that ran it, and every waiter panics too.
func (g *inflightGroup[T]) do(key string, fn func() T) (val T, shared bool) {
	g.mu.Lock()
	if call, ok := g.calls[key]; ok {
		call.waiters++
		g.mu.Unlock()
		<-call.done
		if call.failed {
			panic(inflightSharedPanic)
		}
		return call.val, true
	}
	if g.calls == nil {
		g.calls = map[string]*inflightCall[T]{}
	}
	call := &inflightCall[T]{done: make(chan struct{}), failed: true}
	g.calls[key] = call
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.calls, key)
		g.mu.Unlock()
		close(call.done)
	}()
	call.val = fn()
	call.failed = false
	return call.val, false
}

// waiting reports how many callers are waiting on the run in flight for key.
// It is how a test knows a fleet has gathered behind one run without
// sleeping.
func (g *inflightGroup[T]) waiting(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if call, ok := g.calls[key]; ok {
		return call.waiters
	}
	return 0
}
