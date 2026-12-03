package betty

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/meetings/meetllm"
)

type fakeLLM struct {
	reply string
	err   error
	calls int
}

func (f *fakeLLM) Complete(context.Context, string, string) (string, error) {
	f.calls++
	return f.reply, f.err
}

// rateLimited builds the error the CLI path returns for a spent limit.
func rateLimited(reset time.Time) error {
	return &meetllm.RateLimitError{Backend: "copilot", Detail: "API rate limit exceeded", ResetAt: reset}
}

func TestFallbackLLMUsesFallbackWhenPrimaryRateLimited(t *testing.T) {
	reset := time.Now().Add(time.Hour)
	primary := &fakeLLM{err: rateLimited(reset)}
	fallback := &fakeLLM{reply: "from the fallback"}
	f := &FallbackLLM{Primary: primary, Fallback: fallback}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := f.Complete(ctx, "system", "prompt")
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if out != "from the fallback" {
		t.Errorf("reply = %q, want the fallback's", out)
	}
	if primary.calls != 1 || fallback.calls != 1 {
		t.Errorf("calls = primary %d fallback %d, want 1/1", primary.calls, fallback.calls)
	}
}

func TestFallbackLLMSkipsDemotedPrimary(t *testing.T) {
	reset := time.Now().Add(time.Hour)
	primary := &fakeLLM{err: rateLimited(reset)}
	fallback := &fakeLLM{reply: "from the fallback"}
	f := &FallbackLLM{Primary: primary, Fallback: fallback}

	ctx := context.Background()
	if _, err := f.Complete(ctx, "s", "p"); err != nil {
		t.Fatalf("first Complete: %v", err)
	}
	if _, err := f.Complete(ctx, "s", "p"); err != nil {
		t.Fatalf("second Complete: %v", err)
	}
	if primary.calls != 1 {
		t.Errorf("primary calls = %d, want 1 (still in its cooldown)", primary.calls)
	}
	if fallback.calls != 2 {
		t.Errorf("fallback calls = %d, want 2", fallback.calls)
	}
}

func TestFallbackLLMWithoutFallbackKeepsRateLimitError(t *testing.T) {
	reset := time.Now().Add(time.Hour) // past any short test deadline
	f := &FallbackLLM{Primary: &fakeLLM{err: rateLimited(reset)}}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := f.Complete(ctx, "s", "p")
	if !meetllm.IsRateLimited(err) {
		t.Fatalf("err = %v, want a rate-limit error", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Complete waited %v for a reset past the deadline", elapsed)
	}
}

func TestFallbackLLMReturnsPrimaryErrorWhenFallbackAlsoFails(t *testing.T) {
	reset := time.Now().Add(time.Hour)
	f := &FallbackLLM{
		Primary:  &fakeLLM{err: rateLimited(reset)},
		Fallback: &fakeLLM{err: errors.New("fallback down")},
	}
	_, err := f.Complete(context.Background(), "s", "p")
	if !meetllm.IsRateLimited(err) {
		t.Fatalf("err = %v, want the primary's rate-limit error", err)
	}
}

func TestFallbackLLMBuildsFallbackOnFirstUse(t *testing.T) {
	built := 0
	fb := &fakeLLM{reply: "built"}
	f := &FallbackLLM{
		Primary: &fakeLLM{err: rateLimited(time.Now().Add(time.Hour))},
		FallbackFunc: func() LLM {
			built++
			return fb
		},
	}
	if built != 0 {
		t.Fatal("fallback was built before it was needed")
	}
	if _, err := f.Complete(context.Background(), "s", "p"); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if built != 1 {
		t.Errorf("fallback built %d times, want 1", built)
	}
}

func TestFallbackLLMNonRateLimitFailureUsesFallback(t *testing.T) {
	f := &FallbackLLM{
		Primary:  &fakeLLM{err: errors.New("meeting-llm: CLI failed: exit status 1")},
		Fallback: &fakeLLM{reply: "ok"},
	}
	out, err := f.Complete(context.Background(), "s", "p")
	if err != nil || out != "ok" {
		t.Fatalf("Complete = %q, %v; want the fallback's answer", out, err)
	}
}
