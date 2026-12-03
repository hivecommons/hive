package meetllm

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ErrRateLimited marks a failure where the backend refused the call because
// an account-wide rate limit was exhausted (GitHub's 5000/hr limit, or a
// provider's weekly/quota limit). The CLI's own error text names the reset
// when it knows it; see RateLimitError.
var ErrRateLimited = errors.New("meeting-llm: backend rate-limited")

// RateLimitError is a rate-limited backend failure. ResetAt is zero when
// the CLI named no reset time; callers then fall back to a configured
// cooldown. Err carries the underlying failure text (the CLI exit status and
// the stderr excerpt) so a log still shows what happened.
type RateLimitError struct {
	// Backend is the completion backend or endpoint that refused the call.
	Backend string
	// Detail is the rate-limit sentence from the backend, trimmed.
	Detail string
	// ResetAt is when the backend said the window resets.
	ResetAt time.Time
	// Err is the underlying failure.
	Err error
}

// Error implements error.
func (e *RateLimitError) Error() string {
	var b strings.Builder
	b.WriteString("meeting-llm: backend")
	if e.Backend != "" {
		b.WriteString(" " + e.Backend)
	}
	b.WriteString(" rate-limited")
	if !e.ResetAt.IsZero() {
		b.WriteString("; retry after " + e.ResetAt.UTC().Format(time.RFC3339))
	}
	if e.Detail != "" {
		b.WriteString(": " + e.Detail)
	}
	if e.Err != nil && !strings.Contains(b.String(), e.Err.Error()) {
		b.WriteString(" (" + e.Err.Error() + ")")
	}
	return b.String()
}

// Unwrap exposes the underlying failure.
func (e *RateLimitError) Unwrap() error { return e.Err }

// Is reports the ErrRateLimited sentinel, so errors.Is works.
func (e *RateLimitError) Is(target error) bool { return target == ErrRateLimited }

// IsRateLimited reports whether err is a rate-limit failure.
func IsRateLimited(err error) bool {
	var rl *RateLimitError
	return errors.As(err, &rl)
}

// RateLimitReset returns the reset time a rate-limit error named, or the
// zero time.
func RateLimitReset(err error) time.Time {
	var rl *RateLimitError
	if errors.As(err, &rl) {
		return rl.ResetAt
	}
	return time.Time{}
}

var (
	// rateLimitRE matches the messages GitHub and the Copilot CLI emit when
	// an account's rate limit is spent.
	rateLimitRE = regexp.MustCompile(`(?i)(api rate limit exceeded|secondary rate limit|rate limit exceeded|too many requests|abuse detection|you'?ve (?:hit|exceeded) your (?:weekly|usage|rate) limit|\b429\b)`)
	// rfc3339RE finds a reset time written as an RFC 3339 timestamp.
	rfc3339RE = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})`)
	// unixResetRE finds a reset time written as epoch seconds after a
	// "reset"/"retry" word.
	unixResetRE = regexp.MustCompile(`(?i)(?:reset|retry)[^0-9]{0,24}(\d{10})`)
	// inDurationRE finds "try again in 42 minutes" / "retry after 30 seconds".
	inDurationRE = regexp.MustCompile(`(?i)(?:try again in|retry after|resets? in)\s+(\d+)\s*(second|minute|hour)s?`)
	// retryAfterRE finds an HTTP Retry-After delta-seconds header, as the
	// OpenAI-compatible 429 path forwards it.
	retryAfterRE = regexp.MustCompile(`(?i)retry-after:\s*(\d+)`)
	// clampRE finds "resets Dec 4, 11pm (UTC)".
	clampRE = regexp.MustCompile(`(?i)resets?\s+([A-Z][a-z]{2})\s+(\d{1,2}),?\s+(\d{1,2})(?::(\d{2}))?\s*(am|pm)\s*(?:\(UTC\)|UTC)?`)
)

// IsRateLimitText reports whether text carries a rate-limit refusal.
func IsRateLimitText(text string) bool {
	return rateLimitRE.MatchString(text)
}

// RateLimitDetail returns the sentence of text that names the rate limit,
// trimmed and bounded, for a log line.
func RateLimitDetail(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if rateLimitRE.MatchString(line) {
			line = strings.TrimSpace(line)
			if len(line) > maxRateLimitDetail {
				line = line[:maxRateLimitDetail] + "..."
			}
			return line
		}
	}
	return ""
}

// maxRateLimitDetail bounds the backend excerpt kept in an error.
const maxRateLimitDetail = 300

// ParseRateLimitReset reads the reset time from a CLI's error text, in the
// forms GitHub and the provider CLIs use. now anchors the relative forms
// ("in 42 minutes", "resets Dec 4, 11pm"). It returns the zero time when no
// reset is named.
func ParseRateLimitReset(text string, now time.Time) time.Time {
	if m := rfc3339RE.FindString(text); m != "" {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05"} {
			if t, err := time.Parse(layout, m); err == nil {
				return t
			}
		}
	}
	if m := unixResetRE.FindStringSubmatch(text); m != nil {
		if secs, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			return time.Unix(secs, 0)
		}
	}
	if m := inDurationRE.FindStringSubmatch(text); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return now.Add(durationForUnit(n, strings.ToLower(m[2])))
		}
	}
	if m := retryAfterRE.FindStringSubmatch(text); m != nil {
		if secs, err := strconv.Atoi(m[1]); err == nil && secs > 0 {
			return now.Add(time.Duration(secs) * time.Second)
		}
	}
	if m := clampRE.FindStringSubmatch(text); m != nil {
		if t, ok := parseClampReset(m, now); ok {
			return t
		}
	}
	return time.Time{}
}

func durationForUnit(n int, unit string) time.Duration {
	switch unit {
	case "hour":
		return time.Duration(n) * time.Hour
	case "minute":
		return time.Duration(n) * time.Minute
	default:
		return time.Duration(n) * time.Second
	}
}

// parseClampReset reads "Dec 4, 11pm (UTC)" as the next occurrence of that
// month/day/hour in UTC.
func parseClampReset(m []string, now time.Time) (time.Time, bool) {
	month, err := time.Parse("Jan", m[1])
	if err != nil {
		return time.Time{}, false
	}
	day, err := strconv.Atoi(m[2])
	if err != nil {
		return time.Time{}, false
	}
	hour, err := strconv.Atoi(m[3])
	if err != nil {
		return time.Time{}, false
	}
	minute := 0
	if m[4] != "" {
		if minute, err = strconv.Atoi(m[4]); err != nil {
			return time.Time{}, false
		}
	}
	switch strings.ToLower(m[5]) {
	case "pm":
		if hour < 12 {
			hour += 12
		}
	case "am":
		if hour == 12 {
			hour = 0
		}
	}
	now = now.UTC()
	t := time.Date(now.Year(), month.Month(), day, hour, minute, 0, 0, time.UTC)
	if t.Before(now) {
		t = t.AddDate(1, 0, 0)
	}
	return t, true
}

// rateLimitError classifies a backend failure: when the combined error text
// and captured stderr name a rate limit, it returns a *RateLimitError with
// the reset time; otherwise it returns base unchanged.
func rateLimitError(backend string, base error, stderr string, now time.Time) error {
	text := stderr
	if base != nil {
		text += "\n" + base.Error()
	}
	if !IsRateLimitText(text) {
		return base
	}
	return &RateLimitError{
		Backend: backend,
		Detail:  RateLimitDetail(text),
		ResetAt: ParseRateLimitReset(text, now),
		Err:     base,
	}
}
