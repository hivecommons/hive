// Package rest is the shared minimal core of the hive's Discord bot REST
// clients: the API base URL, the bot-token Authorization header, the
// User-Agent the Discord API requires of bots, and the bounded 429
// retry_after retry (hivecommons/hive#28451). pkg/discord (the chat bot)
// and pkg/knowledge/connector (the meetings connector) both build on it,
// so the next auth, header or rate-limit fix lands once.
package rest

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// APIBase is the Discord REST API base URL.
	APIBase = "https://discord.com/api/v10"
	// UserAgent follows the format the Discord API requires of bots.
	UserAgent = "DiscordBot (https://github.com/hivecommons/hive, 5)"
)

// Authorize sets on h the headers every Discord bot REST call carries: the
// bot-token Authorization header and the UserAgent the API requires of
// bots. CDN fetches must not use it: they go out without the bot token.
func Authorize(h http.Header, token string) {
	h.Set("Authorization", "Bot "+token)
	h.Set("User-Agent", UserAgent)
}

// RateLimit is the bounded 429 retry policy of one client: Retries further
// attempts after the first, each waiting the 429's retry_after, capped at
// MaxWait, or DefaultWait when the reply carries no retry_after.
type RateLimit struct {
	Retries     int
	MaxWait     time.Duration
	DefaultWait time.Duration
}

// Attempt is one REST round trip: the HTTP status and body the server
// answered with, plus the reply's Retry-After header value when it sent
// one. Err carries the attempt's failure when there is one — a transport
// error, or the non-2xx response a caller's HTTP client already turned
// into an error (both keep their status in Status).
type Attempt struct {
	Status int
	Body   []byte
	// RetryAfterHeader is the reply's Retry-After header value, when present.
	RetryAfterHeader string
	Err              error
}

// Do drives attempt under the bounded 429 retry policy: while the server
// answers 429 (Status, whether or not the caller's client surfaced it as
// Err) and attempts remain, it waits the retry_after the reply asks for and
// tries again. It returns the last attempt, or one whose Err is the sleep's
// error when the wait was interrupted. A transport failure never retries.
func Do(rl RateLimit, attempt func() Attempt, sleep func(time.Duration) error) Attempt {
	for i := 0; ; i++ {
		a := attempt()
		if a.Status != http.StatusTooManyRequests || i >= rl.Retries {
			return a
		}
		if err := sleep(RetryAfter(a.Body, a.RetryAfterHeader, rl.DefaultWait, rl.MaxWait)); err != nil {
			return Attempt{Err: err}
		}
	}
}

// RetryAfter parses the wait a 429 asks for: retry_after (seconds, possibly
// fractional) from the JSON body, else the Retry-After header, else def. A
// positive wait above max is capped at max; max <= 0 means uncapped, and
// def <= 0 means a reply with no hint waits nothing.
func RetryAfter(body []byte, header string, def, max time.Duration) time.Duration {
	wait := def
	var rl struct {
		RetryAfter float64 `json:"retry_after"`
	}
	if err := json.Unmarshal(body, &rl); err == nil && rl.RetryAfter > 0 {
		wait = time.Duration(rl.RetryAfter * float64(time.Second))
	} else if secs, err := strconv.ParseFloat(strings.TrimSpace(header), 64); err == nil && secs > 0 {
		wait = time.Duration(secs * float64(time.Second))
	}
	if max > 0 && wait > max {
		wait = max
	}
	return wait
}
