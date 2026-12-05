package betty

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/meetings/meetllm"
)

// countsLLM fails a set number of times, then answers.
type countsLLM struct {
	calls    atomic.Int32
	failWith error
	failsFor int
}

func (c *countsLLM) Complete(context.Context, string, string) (string, error) {
	n := int(c.calls.Add(1))
	if c.failWith != nil && n <= c.failsFor {
		return "", c.failWith
	}
	return `{"answer":"It ships Friday."}`, nil
}

func TestRetryLLMBoundedAttempts(t *testing.T) {
	// A provider error is retried exactly the configured number of times,
	// and the last error is what the caller sees.
	l := &countsLLM{failWith: &meetllm.StatusError{Code: 503}, failsFor: 10}
	r := &RetryLLM{Inner: l, Attempts: 3, Base: time.Millisecond, MaxWait: time.Millisecond}
	_, err := r.Complete(context.Background(), "s", "p")
	if err == nil {
		t.Fatal("want the last error")
	}
	if got := l.calls.Load(); got != 3 {
		t.Fatalf("calls = %d, want 3 (bounded)", got)
	}
	if !meetllm.IsProviderFailure(err) {
		t.Fatalf("the provider error must be preserved: %v", err)
	}
}

func TestRetryLLMRecoversOnSecondAttempt(t *testing.T) {
	l := &countsLLM{failWith: &meetllm.StatusError{Code: 502}, failsFor: 1}
	r := &RetryLLM{Inner: l, Attempts: 2, Base: time.Millisecond, MaxWait: time.Millisecond}
	out, err := r.Complete(context.Background(), "s", "p")
	if err != nil || out == "" {
		t.Fatalf("out %q err %v", out, err)
	}
	if got := l.calls.Load(); got != 2 {
		t.Fatalf("calls = %d, want 2", got)
	}
}

func TestRetryLLMDoesNotRetryPermanentFailures(t *testing.T) {
	for _, fail := range []error{meetllm.ErrBudget, errEmptyAnswer, errors.New("a parsing problem")} {
		l := &countsLLM{failWith: fail, failsFor: 10}
		r := &RetryLLM{Inner: l, Attempts: 3, Base: time.Millisecond, MaxWait: time.Millisecond}
		if _, err := r.Complete(context.Background(), "s", "p"); err == nil {
			t.Fatalf("%v: want an error", fail)
		}
		if got := l.calls.Load(); got != 1 {
			t.Fatalf("%v: calls = %d, want 1", fail, got)
		}
	}
}

func TestRetryLLMRespectsDeadline(t *testing.T) {
	// A retry never waits past the answer's own deadline: the persona must
	// be able to speak the truthful line within the budget.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	l := &countsLLM{failWith: &meetllm.StatusError{Code: 503}, failsFor: 10}
	r := &RetryLLM{Inner: l, Attempts: 5, Base: time.Second, MaxWait: time.Second}
	start := time.Now()
	_, err := r.Complete(ctx, "s", "p")
	if err == nil {
		t.Fatal("want an error")
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatalf("retry outran the deadline: %v", time.Since(start))
	}
	if got := l.calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1 (the backoff did not fit)", got)
	}
}

func TestRetryLLMNoInner(t *testing.T) {
	if _, err := (&RetryLLM{}).Complete(context.Background(), "s", "p"); err == nil {
		t.Fatal("want an error without an inner model")
	}
}

func TestRetryLLMStreamDoesNotRepeatASpokenAnswer(t *testing.T) {
	// Once text streamed, a late failure is not retried: the room already
	// heard part of it.
	l := &streamThenFail{}
	r := &RetryLLM{Inner: l, Attempts: 3, Base: time.Millisecond, MaxWait: time.Millisecond}
	var got []string
	if _, err := r.CompleteStream(context.Background(), "s", "p", func(d string) { got = append(got, d) }); err == nil {
		t.Fatal("want the error")
	}
	if l.calls != 1 || len(got) != 1 {
		t.Fatalf("calls %d streamed %q", l.calls, got)
	}
}

func TestRetryLLMDefaultsAndNonStreamingInner(t *testing.T) {
	l := &countsLLM{}
	r := &RetryLLM{Inner: l}
	if r.attempts() != DefaultRetryAttempts || r.base() != DefaultRetryBase || r.maxWait() != DefaultRetryMaxWait {
		t.Fatal("zero config must use the defaults")
	}
	var got []string
	out, err := r.CompleteStream(context.Background(), "s", "p", func(d string) { got = append(got, d) })
	if err != nil || out == "" || len(got) != 1 || got[0] != out {
		t.Fatalf("a non-streaming inner reports its reply once: out %q got %q err %v", out, got, err)
	}
	// No onText: the plain path is used and nothing is reported.
	if _, err := r.CompleteStream(context.Background(), "s", "p", nil); err != nil {
		t.Fatal(err)
	}
}

func TestRetryLLMWaitsForARateLimitResetInsideTheWindow(t *testing.T) {
	reset := time.Now().Add(50 * time.Millisecond)
	l := &countsLLM{failWith: &meetllm.RateLimitError{ResetAt: reset}, failsFor: 1}
	r := &RetryLLM{Inner: l, Attempts: 2, Base: time.Millisecond, MaxWait: 500 * time.Millisecond}
	if out, err := r.Complete(context.Background(), "s", "p"); err != nil || out == "" {
		t.Fatalf("out %q err %v", out, err)
	}
	if got := l.calls.Load(); got != 2 {
		t.Fatalf("calls = %d, want 2", got)
	}
}

type streamThenFail struct {
	calls int
}

func (s *streamThenFail) Complete(context.Context, string, string) (string, error) {
	s.calls++
	return "", errors.New("late failure")
}

func (s *streamThenFail) CompleteStream(_ context.Context, _, _ string, onText func(string)) (string, error) {
	s.calls++
	onText("It ships")
	return "", errors.New("late failure")
}
