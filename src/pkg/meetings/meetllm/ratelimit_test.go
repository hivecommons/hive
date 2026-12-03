package meetllm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
			name: "in hours",
			text: "API rate limit exceeded, try again in 2 hours",
			want: now.Add(2 * time.Hour),
		},
		{
			name: "in seconds",
			text: "rate limit exceeded, try again in 30 seconds",
			want: now.Add(30 * time.Second),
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

func TestRateLimitErrorTextAndHelpers(t *testing.T) {
	reset := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	rl := &RateLimitError{Backend: "copilot", Detail: "API rate limit exceeded", ResetAt: reset, Err: errors.New("exit status 1")}
	for _, want := range []string{"copilot", "rate-limited", "retry after 2026-12-03T15:00:00Z", "API rate limit exceeded", "exit status 1"} {
		if !strings.Contains(rl.Error(), want) {
			t.Errorf("Error() = %q, missing %q", rl.Error(), want)
		}
	}
	if !errors.Is(rl, ErrRateLimited) || !IsRateLimited(rl) || IsRateLimited(nil) || IsRateLimited(errors.New("x")) {
		t.Error("rate-limit sentinel helpers")
	}
	if got := RateLimitReset(fmt.Errorf("wrapped: %w", rl)); !got.Equal(reset) {
		t.Errorf("RateLimitReset = %v, want %v", got, reset)
	}
	if !RateLimitReset(errors.New("x")).IsZero() {
		t.Error("RateLimitReset on a plain error must be zero")
	}
}

func TestRateLimitDetailAndStderrExcerpt(t *testing.T) {
	long := "API rate limit exceeded " + strings.Repeat("x", maxRateLimitDetail+50)
	if got := RateLimitDetail("noise\n" + long); !strings.HasSuffix(got, "...") || len(got) > maxRateLimitDetail+3 {
		t.Errorf("RateLimitDetail not bounded: %d %q", len(got), got)
	}
	if got := RateLimitDetail("no rate limit here"); got != "" {
		t.Errorf("RateLimitDetail = %q, want empty", got)
	}
	if got := stderrExcerpt("\nOAuth token revoked.\nmore"); got != "OAuth token revoked." {
		t.Errorf("stderrExcerpt = %q", got)
	}
	if got := stderrExcerpt("   \n\n"); got != "" {
		t.Errorf("stderrExcerpt on blank = %q", got)
	}
}

func TestComplete429IsRateLimited(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limit exceeded"}`))
	}))
	defer srv.Close()
	c := Config{Endpoint: srv.URL, Model: "m", Timeout: time.Second}
	_, err := Complete(context.Background(), c, &http.Client{}, "p")
	if !IsRateLimited(err) {
		t.Fatalf("Complete 429 = %v, want a rate-limit error", err)
	}
	reset := RateLimitReset(err)
	if reset.IsZero() || time.Until(reset) < 100*time.Second {
		t.Errorf("reset = %v, want about now+120s", reset)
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
