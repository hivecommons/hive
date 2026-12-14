package betty

import (
	"context"
	"errors"
	"testing"

	"github.com/hivecommons/hive/pkg/meetings/meetllm"
)

func TestClassifyFailure(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want FailureKind
	}{
		{"rate limit", &meetllm.RateLimitError{Backend: "copilot"}, FailureRateLimited},
		{"budget", meetllm.ErrBudget, FailureBudget},
		{"deadline", context.DeadlineExceeded, FailureTimeout},
		{"provider 503", &meetllm.StatusError{Code: 503}, FailureProvider},
		{"provider 403", &meetllm.StatusError{Code: 403}, FailureProvider},
		{"empty answer", errEmptyAnswer, FailureTruncated},
		{"cli timeout text", errors.New("command timed out after 30s"), FailureTimeout},
		{"connection refused", errors.New("dial tcp: connection refused"), FailureOutage},
		{"unknown", errors.New("something odd"), FailureUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ClassifyFailure(c.err).Kind; got != c.want {
				t.Fatalf("ClassifyFailure(%v) = %q, want %q", c.err, got, c.want)
			}
		})
	}
	if got := ClassifyFailure(nil); got.Kind != "" {
		t.Fatalf("nil classified as %q", got.Kind)
	}
}

func TestFailureLinesAreTruthfulAndLocalized(t *testing.T) {
	// A failed model call says what happened, in the persona's language,
	// and is never the generic unsure line.
	for _, lang := range []string{"en", "es", "fr", "de", "pt"} {
		for _, err := range []error{
			&meetllm.RateLimitError{}, meetllm.ErrBudget, context.DeadlineExceeded,
			&meetllm.StatusError{Code: 502}, errors.New("connection refused"), errEmptyAnswer,
		} {
			line := failureLine(lang, err)
			if line == "" || line == fallbackUnsure || hasUnsurePhrase(line) {
				t.Fatalf("%s: %v produced %q", lang, err, line)
			}
			if ClassifyFailure(err).Kind == FailureRateLimited && line != phrasesFor(lang).rateLimitedLine() {
				t.Fatalf("%s: rate limit line %q", lang, line)
			}
		}
	}
	// The lines differ by class: a timeout is not reported as an outage.
	if failureLine("en", context.DeadlineExceeded) == failureLine("en", &meetllm.StatusError{Code: 503}) {
		t.Fatal("timeout and provider lines must differ")
	}
	// A locale with no translation falls back to English rather than empty.
	if got := failureLine("xx", context.DeadlineExceeded); got != localized["en"].modelTimeout {
		t.Fatalf("unknown locale line %q", got)
	}
}

func TestFailureRetryable(t *testing.T) {
	for kind, want := range map[FailureKind]bool{
		FailureTimeout: true, FailureProvider: true, FailureOutage: true,
		FailureRateLimited: false, FailureBudget: false, FailureTruncated: false, FailureUnknown: false,
	} {
		if got := (Failure{Kind: kind}).Retryable(); got != want {
			t.Errorf("%s Retryable = %v, want %v", kind, got, want)
		}
	}
}
