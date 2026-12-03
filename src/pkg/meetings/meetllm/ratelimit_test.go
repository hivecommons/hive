package meetllm

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestIsRateLimitText(t *testing.T) {
	yes := []string{
		"API rate limit exceeded for user ID 12345.",
		"You have exceeded a secondary rate limit.",
		"error: 429 Too Many Requests",
		"You've hit your weekly limit · resets Dec 4, 11pm (UTC)",
	}
	for _, s := range yes {
		if !IsRateLimitText(s) {
			t.Errorf("IsRateLimitText(%q) = false", s)
		}
	}
	no := []string{"OAuth token revoked", "exit status 1", "no result in CLI output"}
	for _, s := range no {
		if IsRateLimitText(s) {
			t.Errorf("IsRateLimitText(%q) = true", s)
		}
	}
}

func TestParseRateLimitReset(t *testing.T) {
	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		text string
		want time.Time
	}{
		{
			name: "rfc3339",
			text: "API rate limit exceeded; reset at 2026-12-03T15:00:00Z",
			want: time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC),
		},
		{
			name: "epoch after X-RateLimit-Reset",
			text: "X-RateLimit-Reset: 1764774000",
			want: time.Unix(1764774000, 0).UTC(),
		},
		{
			name: "in minutes",
			text: "API rate limit exceeded, try again in 42 minutes",
			want: now.Add(42 * time.Minute),
		},
		{
			name: "retry-after delta seconds",
			text: "429 Too Many Requests\nRetry-After: 90\nX-RateLimit-Reset: ",
			want: now.Add(90 * time.Second),
		},
		{
			name: "resets date",
			text: "You've hit your weekly limit · resets Dec 4, 11pm (UTC)",
			want: time.Date(2026, 12, 4, 23, 0, 0, 0, time.UTC),
		},
		{
			name: "none",
			text: "API rate limit exceeded",
			want: time.Time{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ParseRateLimitReset(tt.text, now); !got.Equal(tt.want) {
				t.Errorf("ParseRateLimitReset(%q) = %v, want %v", tt.text, got, tt.want)
			}
		})
	}
}

func TestCLIFailureCarriesRateLimit(t *testing.T) {
	base := fmt.Errorf("meeting-llm: CLI failed: %w", errors.New("exit status 1"))
	stderr := "error: API rate limit exceeded for user ID 12345. Retry after 2026-12-03T15:00:00Z\n"
	err := cliFailure("copilot", base, stderr)
	if !IsRateLimited(err) {
		t.Fatalf("cliFailure did not classify a rate limit: %v", err)
	}
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("errors.Is(err, ErrRateLimited) = false")
	}
	var rl *RateLimitError
	if !errors.As(err, &rl) {
		t.Fatalf("errors.As(*RateLimitError) failed")
	}
	if rl.Backend != "copilot" {
		t.Errorf("backend = %q, want copilot", rl.Backend)
	}
	if !rl.ResetAt.Equal(time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)) {
		t.Errorf("reset = %v", rl.ResetAt)
	}
	if !strings.Contains(err.Error(), "CLI failed") {
		t.Errorf("rate-limit error lost the CLI failure text: %v", err)
	}
}

func TestCLIFailureStderrExcerpt(t *testing.T) {
	base := fmt.Errorf("meeting-llm: CLI failed: %w", errors.New("exit status 1"))
	err := cliFailure("copilot", base, "OAuth token revoked. Please log in again.\n")
	if IsRateLimited(err) {
		t.Fatalf("a revoked token was classified as rate limit: %v", err)
	}
	if !strings.Contains(err.Error(), "OAuth token revoked") {
		t.Errorf("error does not carry the stderr excerpt: %v", err)
	}
}
