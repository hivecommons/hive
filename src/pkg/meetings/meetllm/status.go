package meetllm

import (
	"errors"
	"fmt"
	"net/http"
)

// StatusError is a non-2xx answer from a model endpoint, kept typed so the
// meeting persona can tell a provider outage (5xx, an auth refusal) from a
// knowledge gap: a failed model call is never "I'm not sure".
type StatusError struct {
	// Code is the HTTP status.
	Code int
	// Body is a short excerpt of the response body, when it is safe to keep.
	Body string
}

// Error keeps the historical wording so logs and existing checks do not
// change shape.
func (e *StatusError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("meeting-llm: model returned %d: %s", e.Code, e.Body)
	}
	return fmt.Sprintf("meeting-llm: model returned %d", e.Code)
}

// StatusCode returns the HTTP status carried by err, if any.
func StatusCode(err error) (int, bool) {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Code, true
	}
	return 0, false
}

// IsProviderFailure reports a status a retry or a truthful "can't reach the
// model" line, rather than "not sure", is the honest answer to: a server
// error or a refusal (401/403 the way copilot-cli answers a spent seat).
func IsProviderFailure(err error) bool {
	code, ok := StatusCode(err)
	if !ok {
		return false
	}
	return code >= http.StatusInternalServerError || code == http.StatusUnauthorized || code == http.StatusForbidden
}

// IsTransientStatus reports a status worth one bounded retry: a server
// error, a request timeout, or a throttled call (whose Retry-After the
// caller honours).
func IsTransientStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}
