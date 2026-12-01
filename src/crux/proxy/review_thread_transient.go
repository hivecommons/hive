package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Transient failures of the review-thread gate's own lookup.
//
// The gate GETs the comment a reply answers (or a delete targets) to learn
// which PR it sits on. When GitHub refuses that GET for quota (a primary or
// secondary rate limit) or fails it (5xx, timeout, network), the gate knows
// nothing about the reply. Refusing it as a policy decision told the agent
// "do NOT retry" and handed its draft to a person over a rate limit
// (hive-wild-mole, alongside #20844). Such a failure is answered with a 503
// and Retry-After instead and recorded as no violation; the draft is still
// handed on, marked transient (fail-safe), in case the retry never lands.
// A real ownership mismatch, a 404, a plain 403, an unreadable answer and a
// lookup that panicked stay permanent refusals.

// DenyReasonReviewThreadRetry is the reason code on the retryable 503 the
// review-thread gate answers when its own GitHub lookup failed transiently.
const DenyReasonReviewThreadRetry = "review_thread_retry"

const (
	// reviewLookupRetryDefault is the Retry-After when GitHub named no time.
	reviewLookupRetryDefault = time.Minute
	// reviewLookupRetryMax caps the Retry-After; GitHub's primary limit
	// resets within the hour.
	reviewLookupRetryMax = time.Hour
)

// githubLookupStatusError is a non-2xx answer to the proxy's own GitHub GET
// (defaultReferenceLookup). It keeps the status, headers and GitHub's message
// so a caller can tell a rate limit or an outage from a refusal; its text is
// the one the lookup always returned. The body is already bounded by
// referenceLookupLimit.
type githubLookupStatusError struct {
	Status  int
	Header  http.Header
	Message string
}

func newGitHubLookupStatusError(resp *http.Response, body []byte) *githubLookupStatusError {
	e := &githubLookupStatusError{Status: resp.StatusCode, Header: resp.Header.Clone()}
	var payload struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &payload) == nil {
		e.Message = payload.Message
	}
	return e
}

func (e *githubLookupStatusError) Error() string {
	return fmt.Sprintf("GitHub answered %d", e.Status)
}

// rateLimited reports a primary or secondary rate limit: a 429, or a 403
// carrying Retry-After, X-RateLimit-Remaining: 0 or a rate-limit message. The
// same test as pkg/github's dependencyBotRedRateLimited, which crux/proxy
// cannot import.
func (e *githubLookupStatusError) rateLimited() bool {
	switch e.Status {
	case http.StatusTooManyRequests:
		return true
	case http.StatusForbidden:
		if e.Header.Get("Retry-After") != "" || e.Header.Get("X-RateLimit-Remaining") == "0" {
			return true
		}
		msg := strings.ToLower(e.Message)
		return strings.Contains(msg, "rate limit") || strings.Contains(msg, "abuse detection")
	}
	return false
}

// retryAfter is GitHub's own wait: Retry-After, else the primary limit's
// X-RateLimit-Reset when it is exhausted, else 0.
func (e *githubLookupStatusError) retryAfter(now time.Time) time.Duration {
	if d, ok := parseInferenceRetryAfter(e.Header.Get("Retry-After"), now); ok && d > 0 {
		return d
	}
	if e.Header.Get("X-RateLimit-Remaining") == "0" {
		if epoch, err := strconv.ParseInt(strings.TrimSpace(e.Header.Get("X-RateLimit-Reset")), 10, 64); err == nil {
			return time.Unix(epoch, 0).Sub(now)
		}
	}
	return 0
}

// transientLookupRetry reports whether err from the gate's own lookup is
// transient (rate limit, 5xx, timeout, network failure, or the lookup
// overrunning its policy-seam deadline) and how long the agent should wait.
func transientLookupRetry(err error, now time.Time) (time.Duration, bool) {
	if err == nil {
		return 0, false
	}
	var se *githubLookupStatusError
	if errors.As(err, &se) {
		if se.rateLimited() || (se.Status >= http.StatusInternalServerError && se.Status <= 599) {
			return clampReviewLookupRetry(se.retryAfter(now)), true
		}
		return 0, false
	}
	// errReferenceLookupTimedOut only: a lookup that panicked is a hive bug
	// that a retry would hit again.
	if errors.Is(err, errReferenceLookupTimedOut) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return reviewLookupRetryDefault, true
	}
	switch classifyDialError(err) {
	case dialErrTimeout, dialErrRefused, dialErrReset, dialErrUnreachable, dialErrDNS:
		return reviewLookupRetryDefault, true
	}
	return 0, false
}

// clampReviewLookupRetry is d capped at reviewLookupRetryMax, or
// reviewLookupRetryDefault when GitHub named no wait.
func clampReviewLookupRetry(d time.Duration) time.Duration {
	if d <= 0 {
		return reviewLookupRetryDefault
	}
	return min(d, reviewLookupRetryMax)
}

// reviewThreadRetryText is the agent-facing body when the gate's own lookup
// failed transiently: retry later, unlike reviewThreadRefusalText.
func reviewThreadRetryText(why string, retryAfter time.Duration, now time.Time) string {
	secs := retryAfterSeconds(now, now.Add(retryAfter))
	until := now.Add(time.Duration(secs) * time.Second).UTC().Format(time.RFC3339)
	return "review-thread write not checked yet: " + why + ". GitHub refused or failed the hive's own lookup (a rate limit or an outage); this is not a refusal of the write. " +
		"Wait until " + until + " (Retry-After " + strconv.Itoa(secs) + "s), then retry the same request unchanged. Do NOT post the reply as an issue comment instead, and NEVER post a test or probe comment."
}

// reviewThreadTransientReason is the reason a transiently answered draft is
// handed on with, for the person who reads the needs-human note.
func reviewThreadTransientReason(retryAfter time.Duration, now time.Time) string {
	return "the hive's GitHub lookup failed transiently (a rate limit or an outage) and the agent was told to retry after " +
		strconv.Itoa(retryAfterSeconds(now, now.Add(retryAfter))) + "s, so it may still post this reply itself"
}

// reviewLookupFailure answers a failed gate lookup: a transient failure sets
// *retry and asks the agent to retry later; any other failure refuses.
func reviewLookupFailure(g ReviewThreadGuard, retry *time.Duration, why string, err error) (string, bool) {
	now := g.now()
	if d, ok := transientLookupRetry(err, now); ok {
		*retry = d
		return reviewThreadRetryText(why, d, now), true
	}
	return reviewThreadRefusalText(why), true
}
