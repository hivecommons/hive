package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestNewGitHubLookupStatusError_Message(t *testing.T) {
	resp := &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{"X-Ratelimit-Remaining": {"0"}}}
	e := newGitHubLookupStatusError(resp, []byte(`{"message":"API rate limit of 5000 still exceeded"}`))
	if e.Status != http.StatusForbidden || e.Message != "API rate limit of 5000 still exceeded" || e.Header.Get("X-RateLimit-Remaining") != "0" {
		t.Fatalf("got %+v", e)
	}
	if e.Error() != "GitHub answered 403" {
		t.Fatalf("Error() = %q", e.Error())
	}
	if e := newGitHubLookupStatusError(resp, []byte(`<html>rate limit</html>`)); e.Message != "" {
		t.Fatalf("non-JSON body gave message %q", e.Message)
	}
}

func TestTransientLookupRetry_Classification(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	reset := func(d time.Duration) string { return strconv.FormatInt(now.Add(d).Unix(), 10) }
	status := func(code int, msg string, kv ...string) error {
		h := http.Header{}
		for i := 0; i+1 < len(kv); i += 2 {
			h.Set(kv[i], kv[i+1])
		}
		return fmt.Errorf("lookup: %w", &githubLookupStatusError{Status: code, Header: h, Message: msg})
	}
	cases := []struct {
		name      string
		err       error
		want      time.Duration
		transient bool
	}{
		{"nil", nil, 0, false},
		{"plain error", errors.New("GitHub answered 502"), 0, false},
		{"404", status(http.StatusNotFound, "Not Found"), 0, false},
		{"plain 403", status(http.StatusForbidden, "Resource not accessible by integration"), 0, false},
		{"403 remaining 1", status(http.StatusForbidden, "", "X-RateLimit-Remaining", "1", "X-RateLimit-Reset", reset(847*time.Second)), 0, false},
		{"403 remaining 0 uses reset", status(http.StatusForbidden, "", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset(847*time.Second)), 847 * time.Second, true},
		{"403 remaining 0 reset past", status(http.StatusForbidden, "", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset(-time.Minute)), reviewLookupRetryDefault, true},
		{"403 remaining 0 reset beyond cap", status(http.StatusForbidden, "", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset(2*time.Hour)), reviewLookupRetryMax, true},
		{"403 remaining 0 no reset", status(http.StatusForbidden, "", "X-RateLimit-Remaining", "0"), reviewLookupRetryDefault, true},
		{"403 Retry-After", status(http.StatusForbidden, "", "Retry-After", "120"), 120 * time.Second, true},
		{"403 Retry-After 0 falls back to reset", status(http.StatusForbidden, "", "Retry-After", "0", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset(300*time.Second)), 300 * time.Second, true},
		{"403 secondary limit message", status(http.StatusForbidden, "You have exceeded a secondary rate limit"), reviewLookupRetryDefault, true},
		{"403 abuse message", status(http.StatusForbidden, "You have triggered an abuse detection mechanism"), reviewLookupRetryDefault, true},
		{"429", status(http.StatusTooManyRequests, ""), reviewLookupRetryDefault, true},
		{"429 Retry-After", status(http.StatusTooManyRequests, "", "Retry-After", "30"), 30 * time.Second, true},
		{"499", status(499, ""), 0, false},
		{"500", status(http.StatusInternalServerError, ""), reviewLookupRetryDefault, true},
		{"599", status(599, ""), reviewLookupRetryDefault, true},
		{"600", status(600, ""), 0, false},
		{"seam timeout", fmt.Errorf("lookup: %w", errReferenceLookupTimedOut), reviewLookupRetryDefault, true},
		{"seam panic", fmt.Errorf("lookup: %w", errReferenceLookupPanicked), 0, false},
		{"seam failure", errReferenceLookupFailed, 0, false},
		{"EOF", io.EOF, reviewLookupRetryDefault, true},
		{"unexpected EOF", io.ErrUnexpectedEOF, reviewLookupRetryDefault, true},
		{"deadline", context.DeadlineExceeded, reviewLookupRetryDefault, true},
		{"refused", &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, reviewLookupRetryDefault, true},
		{"dns", &net.DNSError{Err: "no such host", Name: "api.github.com"}, reviewLookupRetryDefault, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, transient := transientLookupRetry(tc.err, now)
			if got != tc.want || transient != tc.transient {
				t.Fatalf("transientLookupRetry = %v, %v; want %v, %v", got, transient, tc.want, tc.transient)
			}
		})
	}
}

func TestClampReviewLookupRetry(t *testing.T) {
	for in, want := range map[time.Duration]time.Duration{
		-time.Second:                       reviewLookupRetryDefault,
		0:                                  reviewLookupRetryDefault,
		time.Nanosecond:                    time.Nanosecond,
		5 * time.Second:                    5 * time.Second,
		reviewLookupRetryMax:               reviewLookupRetryMax,
		reviewLookupRetryMax + time.Second: reviewLookupRetryMax,
	} {
		if got := clampReviewLookupRetry(in); got != want {
			t.Errorf("clampReviewLookupRetry(%v) = %v, want %v", in, got, want)
		}
	}
}

func TestReviewThreadRetryText_Until(t *testing.T) {
	now := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	text := reviewThreadRetryText("lookup failed", 120*time.Second, now)
	for _, want := range []string{"lookup failed", "Wait until 2026-11-02T10:02:00Z (Retry-After 120s)", "retry the same request unchanged"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Do NOT retry") {
		t.Fatalf("retry text tells the agent to stop:\n%s", text)
	}
}
