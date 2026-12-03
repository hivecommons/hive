package betty

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/meetings/meetllm"
)

// DefaultRateLimitCooldown is how long the primary backend is passed over
// after a rate-limit failure that named no reset time.
const DefaultRateLimitCooldown = 5 * time.Minute

var (
	_ LLM          = (*FallbackLLM)(nil)
	_ StreamingLLM = (*FallbackLLM)(nil)
	_ io.Closer    = (*FallbackLLM)(nil)
)

// FallbackLLM answers from Primary, and while Primary is rate-limited (or
// its CLI fails for another reason) from Fallback when one is configured.
// The primary is retried after the cooldown, or at the reset time the
// backend named, so an hourly window does not keep the better backend out
// of use for the rest of the meeting. A call never waits past its own
// context deadline: when the fallback is unavailable the caller gets an
// error (the persona then answers with the truthful rate-limited line), it
// does not stall the meeting.
type FallbackLLM struct {
	// Primary is the configured meetings backend.
	Primary LLM
	// Fallback answers while Primary is out; nil means there is none.
	Fallback LLM
	// FallbackFunc builds Fallback on first use, so a warm CLI fallback is
	// not started for every meeting that never needs it. Fallback wins when
	// both are set.
	FallbackFunc func() LLM
	// Cooldown is the demotion when the failure names no reset time.
	// DefaultRateLimitCooldown when zero.
	Cooldown time.Duration
	// Logger records the demotion and the switch.
	Logger *slog.Logger
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu    sync.Mutex
	until time.Time
	built LLM
}

// Complete implements LLM.
func (f *FallbackLLM) Complete(ctx context.Context, system, prompt string) (string, error) {
	return f.complete(ctx, system, prompt, nil)
}

// CompleteStream implements StreamingLLM: the chosen backend streams its
// text when it can (a warm CLI), otherwise its finished reply is reported
// once, so wrapping a model in a fallback does not lose streaming.
func (f *FallbackLLM) CompleteStream(ctx context.Context, system, prompt string, onText func(string)) (string, error) {
	return f.complete(ctx, system, prompt, onText)
}

// complete is Complete and CompleteStream: onText is nil for a plain call.
func (f *FallbackLLM) complete(ctx context.Context, system, prompt string, onText func(string)) (string, error) {
	if f.Primary == nil {
		if fb := f.fallback(); fb != nil {
			return callLLM(ctx, fb, system, prompt, onText)
		}
		return "", errors.New("betty: no meetings model configured")
	}
	now := f.now()
	if until := f.demotedUntil(); until.After(now) {
		// The primary is still in its penalty window: answer with the
		// fallback directly instead of paying for another failing call.
		if fb := f.fallback(); fb != nil {
			f.logSwitch(until)
			return callLLM(ctx, fb, system, prompt, onText)
		}
		return "", &meetllm.RateLimitError{ResetAt: until, Detail: "primary backend is rate-limited"}
	}
	// Track whether the primary already spoke: a turn that streamed text
	// and then failed must not be answered again by the fallback, or the
	// room hears two answers.
	streamed := false
	emit := onText
	if onText != nil {
		emit = func(d string) {
			if d != "" {
				streamed = true
			}
			onText(d)
		}
	}
	out, err := callLLM(ctx, f.Primary, system, prompt, emit)
	if err == nil {
		return out, nil
	}
	// The caller's budget is spent, the meeting's token budget is, or the
	// primary already streamed part of an answer: a fallback could not
	// answer within the first two, and would repeat the third.
	if ctx.Err() != nil || errors.Is(err, meetllm.ErrBudget) || streamed {
		return "", err
	}
	var rl *meetllm.RateLimitError
	limited := errors.As(err, &rl)
	if limited {
		until := rl.ResetAt
		if !until.After(now) {
			until = now.Add(f.cooldown())
		}
		f.demote(until)
		f.logRateLimited(rl, until)
	}
	if fb := f.fallback(); fb != nil {
		if fout, ferr := callLLM(ctx, fb, system, prompt, onText); ferr == nil {
			return fout, nil
		}
		// Both failed: the primary's error is the truthful one to tell the
		// room (a rate limit becomes the localized "model access is
		// rate-limited" line), so it wins over the fallback's failure.
		return "", err
	}
	// No fallback: retry the primary once at the reset when that fits the
	// call's own budget. A reset past the deadline is never waited for.
	if limited && rl.ResetAt.After(now) && fitsDeadline(ctx, rl.ResetAt) {
		if werr := waitUntil(ctx, rl.ResetAt); werr == nil {
			return callLLM(ctx, f.Primary, system, prompt, onText)
		}
	}
	return "", err
}

// callLLM calls l, streaming through StreamingLLM when onText is set and l
// supports it, else reporting l's finished reply once.
func callLLM(ctx context.Context, l LLM, system, prompt string, onText func(string)) (string, error) {
	if onText != nil {
		if s, ok := l.(StreamingLLM); ok {
			return s.CompleteStream(ctx, system, prompt, onText)
		}
	}
	out, err := l.Complete(ctx, system, prompt)
	if err == nil && onText != nil && out != "" {
		onText(out)
	}
	return out, err
}

// fallback returns the fallback model, building it on first use.
func (f *FallbackLLM) fallback() LLM {
	if f.Fallback != nil {
		return f.Fallback
	}
	if f.FallbackFunc == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.built == nil {
		f.built = f.FallbackFunc()
	}
	return f.built
}

// hasFallback reports whether one is configured, without building it.
func (f *FallbackLLM) hasFallback() bool {
	return f.Fallback != nil || f.FallbackFunc != nil
}

// Close implements io.Closer so the engine closes both backends' sessions.
func (f *FallbackLLM) Close() error {
	f.mu.Lock()
	built := f.built
	f.mu.Unlock()
	var errs []error
	for _, l := range []LLM{f.Primary, f.Fallback, built} {
		if c, ok := l.(io.Closer); ok {
			if err := c.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (f *FallbackLLM) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *FallbackLLM) cooldown() time.Duration {
	if f.Cooldown > 0 {
		return f.Cooldown
	}
	return DefaultRateLimitCooldown
}

func (f *FallbackLLM) demote(until time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if until.After(f.until) {
		f.until = until
	}
}

func (f *FallbackLLM) demotedUntil() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.until
}

func (f *FallbackLLM) logRateLimited(rl *meetllm.RateLimitError, until time.Time) {
	if f.Logger == nil {
		return
	}
	attrs := []any{"backend", rl.Backend, "retry_after", until.UTC().Format(time.RFC3339)}
	if rl.Detail != "" {
		attrs = append(attrs, "detail", rl.Detail)
	}
	if f.hasFallback() {
		attrs = append(attrs, "fallback", "answering with the configured fallback")
	}
	f.Logger.Warn("[meetings] meetings LLM backend rate-limited; retry after "+until.UTC().Format(time.RFC3339), attrs...)
}

func (f *FallbackLLM) logSwitch(until time.Time) {
	if f.Logger == nil {
		return
	}
	f.Logger.Info("[meetings] meetings LLM backend still rate-limited; answering with the fallback",
		"retry_after", until.UTC().Format(time.RFC3339))
}

// fitsDeadline reports whether t is before ctx's deadline (or ctx has none).
func fitsDeadline(ctx context.Context, t time.Time) bool {
	deadline, ok := ctx.Deadline()
	return !ok || !t.After(deadline)
}

// waitUntil sleeps until t or ctx ends.
func waitUntil(ctx context.Context, t time.Time) error {
	d := time.Until(t)
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
