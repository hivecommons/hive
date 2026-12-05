package betty

import (
	"context"
	"log/slog"
	"time"
)

// Retry defaults. The answer budget (AddressedTimeout) is the hard ceiling:
// a retry never waits past the caller's deadline, so when the budget is
// spent the persona still speaks the truthful failure line inside it rather
// than staying silent.
const (
	// DefaultRetryAttempts is the total number of calls, first one included.
	DefaultRetryAttempts = 2
	// DefaultRetryBase is the first backoff; it doubles per attempt.
	DefaultRetryBase = 400 * time.Millisecond
	// DefaultRetryMaxWait caps one backoff.
	DefaultRetryMaxWait = 2 * time.Second
	// retryMinBudget is the least time a retry needs left on the clock to be
	// worth making: a call started with less is doomed.
	retryMinBudget = 250 * time.Millisecond
)

var _ StreamingLLM = (*RetryLLM)(nil)

// RetryLLM gives a transient model failure one or more bounded retries with
// backoff (rate limits already carry their reset, and the FallbackLLM waits
// for it; here a rate-limit reset is honoured too when it fits the answer's
// own deadline). It wraps the whole fallback chain: a chain that answered
// with its fallback is a success and is not called again.
//
// A streamed partial answer is never retried: the room already heard it,
// and a second answer would be worse than a short one.
type RetryLLM struct {
	// Inner is the backend or fallback chain.
	Inner LLM
	// Attempts is the total number of tries; zero means DefaultRetryAttempts.
	Attempts int
	// Base is the first backoff; zero means DefaultRetryBase. MaxWait caps
	// one backoff; zero means DefaultRetryMaxWait.
	Base, MaxWait time.Duration
	Logger        *slog.Logger
}

// Complete implements LLM.
func (r *RetryLLM) Complete(ctx context.Context, system, prompt string) (string, error) {
	return r.run(ctx, system, prompt, nil, true)
}

// CompleteStream implements StreamingLLM, retrying only while nothing has
// been streamed yet.
func (r *RetryLLM) CompleteStream(ctx context.Context, system, prompt string, onText func(string)) (string, error) {
	return r.run(ctx, system, prompt, onText, false)
}

func (r *RetryLLM) run(ctx context.Context, system, prompt string, onText func(string), plain bool) (string, error) {
	if r.Inner == nil {
		return "", errEmptyAnswer
	}
	attempts := r.attempts()
	base, maxWait := r.base(), r.maxWait()
	var last error
	for i := 0; i < attempts; i++ {
		var (
			out      string
			err      error
			streamed bool
		)
		if plain {
			out, err = r.Inner.Complete(ctx, system, prompt)
		} else {
			emit := onText
			if onText != nil {
				emit = func(d string) {
					if d != "" {
						streamed = true
					}
					onText(d)
				}
			}
			if s, ok := r.Inner.(StreamingLLM); ok && onText != nil {
				out, err = s.CompleteStream(ctx, system, prompt, emit)
			} else if onText != nil {
				out, err = r.Inner.Complete(ctx, system, prompt)
				if err == nil && out != "" {
					onText(out)
				}
			} else {
				out, err = r.Inner.Complete(ctx, system, prompt)
			}
		}
		if err == nil {
			return out, nil
		}
		last = err
		// A streamed answer, a spent budget, or the end of the answer window
		// ends the retries.
		if streamed || i == attempts-1 || ctx.Err() != nil {
			return "", err
		}
		f := ClassifyFailure(err)
		if !f.Retryable() && f.Kind != FailureRateLimited {
			return "", err
		}
		wait := retryWait(f, i, base, maxWait)
		if wait <= 0 || !fitsDeadline(ctx, time.Now().Add(wait+retryMinBudget)) {
			return "", err
		}
		if r.Logger != nil {
			r.Logger.Warn("[meetings] model call failed; retrying", "kind", string(f.Kind), "attempt", i+1, "wait", wait.String(), "error", err)
		}
		if werr := waitUntil(ctx, time.Now().Add(wait)); werr != nil {
			return "", err
		}
	}
	return "", last
}

// retryWait is the backoff before the next attempt: the rate limit's own
// reset when it is inside MaxWait, else the exponential backoff.
func retryWait(f Failure, i int, base, maxWait time.Duration) time.Duration {
	if f.Kind == FailureRateLimited && !f.RetryAfter.IsZero() {
		if d := time.Until(f.RetryAfter); d > 0 && d <= maxWait {
			return d
		}
		return 0
	}
	d := base << i
	if d > maxWait || d <= 0 {
		d = maxWait
	}
	return d
}

func (r *RetryLLM) attempts() int {
	if r.Attempts > 0 {
		return r.Attempts
	}
	return DefaultRetryAttempts
}

func (r *RetryLLM) base() time.Duration {
	if r.Base > 0 {
		return r.Base
	}
	return DefaultRetryBase
}

func (r *RetryLLM) maxWait() time.Duration {
	if r.MaxWait > 0 {
		return r.MaxWait
	}
	return DefaultRetryMaxWait
}
