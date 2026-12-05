package betty

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/meetings/meetllm"
)

// Failure taxonomy for the persona's model path (live meeting test: a
// provider error surfaced as the generic "I'm not sure", which blames what
// she knows instead of saying the model could not be reached). The classes
// reuse the gap loop's vocabulary (provider_failure, rate_limited, timeout,
// truncated) so one failure reads the same in the gap store, the improvement
// loop and the line the room hears.

// FailureKind is why a model call produced no answer.
type FailureKind string

// Failure kinds.
const (
	// FailureRateLimited: the backend refused the call because its limit is
	// spent (429, or the CLI's own rate-limit message).
	FailureRateLimited FailureKind = "rate_limited"
	// FailureTimeout: the call ran past its deadline.
	FailureTimeout FailureKind = "timeout"
	// FailureProvider: the provider answered with an error or a refusal
	// (5xx, 401/403).
	FailureProvider FailureKind = "provider_failure"
	// FailureOutage: the transport failed (connection refused, DNS, a
	// dropped stream).
	FailureOutage FailureKind = "outage"
	// FailureBudget: the meeting's token budget is spent.
	FailureBudget FailureKind = "budget"
	// FailureTruncated: the model answered with nothing usable (an empty or
	// cut-off reply).
	FailureTruncated FailureKind = "truncated"
	// FailureUnknown: anything else.
	FailureUnknown FailureKind = "unknown"
)

// errEmptyAnswer is the model answering with no usable text, classified as
// a truncated reply rather than a knowledge gap.
var errEmptyAnswer = errors.New("betty: the model returned no usable answer")

// Failure is the classifier's verdict on one model error.
type Failure struct {
	Kind FailureKind
	// Status is the provider's HTTP status when there was one.
	Status int
	// RetryAfter is when the backend said it may be called again (a rate
	// limit's reset), zero when it named none.
	RetryAfter time.Time
	// Detail is a short, log-safe reason.
	Detail string
}

// Retryable reports whether one more call could plausibly succeed inside
// the same answer budget: a timeout, a provider error or a transport blip.
// A rate limit is not retried blindly; its reset is waited for instead.
func (f Failure) Retryable() bool {
	switch f.Kind {
	case FailureTimeout, FailureProvider, FailureOutage:
		return true
	}
	return false
}

// ClassifyFailure is the single classifier for a failed model call.
func ClassifyFailure(err error) Failure {
	if err == nil {
		return Failure{}
	}
	if errors.Is(err, errEmptyAnswer) {
		return Failure{Kind: FailureTruncated, Detail: err.Error()}
	}
	if errors.Is(err, meetllm.ErrBudget) {
		return Failure{Kind: FailureBudget, Detail: err.Error()}
	}
	var rl *meetllm.RateLimitError
	if errors.As(err, &rl) || errors.Is(err, meetllm.ErrRateLimited) {
		f := Failure{Kind: FailureRateLimited, Detail: err.Error()}
		if rl != nil {
			f.RetryAfter = rl.ResetAt
		}
		return f
	}
	if code, ok := meetllm.StatusCode(err); ok {
		kind := FailureProvider
		if code == 429 {
			// A throttled call with no typed reset is still a rate limit.
			kind = FailureRateLimited
		}
		return Failure{Kind: kind, Status: code, Detail: err.Error()}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return Failure{Kind: FailureTimeout, Detail: err.Error()}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return Failure{Kind: FailureTimeout, Detail: err.Error()}
	}
	// The agent CLI reports its failures as text; classify the ones that
	// name a timeout or an unreachable service so the room hears the right
	// line even when there is no typed error.
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "deadline exceeded"), strings.Contains(lower, "timed out"),
		strings.Contains(lower, "timeout"), strings.Contains(lower, "context deadline"):
		return Failure{Kind: FailureTimeout, Detail: err.Error()}
	case strings.Contains(lower, "connection refused"), strings.Contains(lower, "no such host"),
		strings.Contains(lower, "network is unreachable"), strings.Contains(lower, "connection reset"),
		strings.Contains(lower, "eof"):
		return Failure{Kind: FailureOutage, Detail: err.Error()}
	case strings.Contains(lower, "rate limit"), strings.Contains(lower, "429"):
		return Failure{Kind: FailureRateLimited, Detail: err.Error()}
	}
	return Failure{Kind: FailureUnknown, Detail: err.Error()}
}

// line is the truthful, short line the room hears when the model could not
// answer, localized. It never says "I'm not sure": a failed call is not a
// gap in what she knows.
func (f Failure) line(lang string) string {
	ph := phrasesFor(lang)
	switch f.Kind {
	case FailureRateLimited:
		return ph.rateLimitedLine()
	case FailureTimeout:
		return ph.modelTimeoutLine()
	case FailureProvider, FailureOutage, FailureUnknown:
		return ph.modelDownLine()
	case FailureBudget:
		return ph.modelDownLine()
	case FailureTruncated:
		return ph.truncatedLine()
	}
	return ph.modelDownLine()
}

// failureLine is the truthful line for err; an empty error is a truncated
// reply.
func failureLine(lang string, err error) string {
	if err == nil {
		err = errEmptyAnswer
	}
	return ClassifyFailure(err).line(lang)
}
