// Package rest is the Discord REST core shared by this repository's two
// Discord clients — the chat bot (pkg/discord) and the knowledge connector
// (pkg/knowledge/connector) — so the API base, the bot-token headers, the
// User-Agent Discord requires of bots and the bounded 429 retry land in one
// place instead of drifting apart again (hivecommons/hive#28451).
//
// The package owns only the wire mechanics. Each client keeps its own
// transport (the bot its http.Client, the connector its SSRF-hardened
// HTTPClient), its own error taxonomy and its own wait policy — the default
// and cap it puts on Discord's retry_after — passed in through Options.
package rest

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	// APIBase is the Discord REST API root every bot call is built on.
	APIBase = "https://discord.com/api/v10"

	// UserAgent follows the format the Discord API requires of bots,
	// DiscordBot (url, version): requests without it can be rejected or
	// throttled.
	UserAgent = "DiscordBot (https://github.com/hivecommons/hive, 5)"

	// MaxRateLimitRetries bounds how often a 429 is retried after waiting
	// out the retry_after the reply carries.
	MaxRateLimitRetries = 3
)

// Authorize sets the headers every authenticated bot REST call carries: the
// bot-token Authorization header and the UserAgent Discord requires of bots.
// It must not be used for CDN URLs: attachment fetches never carry the token.
func Authorize(h http.Header, token string) {
	h.Set("Authorization", "Bot "+token)
	h.Set("User-Agent", UserAgent)
}

// RetryAfter reads Discord's advertised 429 wait: the JSON body's
// retry_after (seconds, possibly fractional, per Discord's rate-limit
// response shape), then the Retry-After header. ok is false when neither
// carries a usable hint; the caller picks its own default and cap.
func RetryAfter(body []byte, header string) (wait time.Duration, ok bool) {
	var rl struct {
		RetryAfter float64 `json:"retry_after"`
	}
	if err := json.Unmarshal(body, &rl); err == nil && rl.RetryAfter > 0 {
		return time.Duration(rl.RetryAfter * float64(time.Second)), true
	}
	if secs, err := strconv.ParseFloat(strings.TrimSpace(header), 64); err == nil && secs > 0 {
		return time.Duration(secs * float64(time.Second)), true
	}
	return 0, false
}

// Exchange is one REST attempt. Status and Body describe the reply for a
// completed response; Err is set when the transport failed. A transport that
// surfaces non-2xx replies as errors (the knowledge connector's hardened
// HTTPClient does) sets Err together with the reply's Status and Body, so
// the retry loop can still recognize a 429; RetryAfter carries the reply's
// Retry-After header when the transport exposes one.
type Exchange struct {
	Status     int
	Body       []byte
	RetryAfter string
	Err        error
}

// Options tune Do.
type Options struct {
	// MaxRetries bounds how often a 429 is retried; zero means
	// MaxRateLimitRetries.
	MaxRetries int
	// Wait returns how long to wait out one 429; nil uses RetryAfter with a
	// one-second default and no cap. Wrap RetryAfter to keep a client's own
	// default and cap.
	Wait func(ex Exchange) time.Duration
	// Sleep waits out one 429 wait, returning early when ctx is done; nil
	// uses Sleep.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Do runs attempt under the shared bounded 429 retry: a rate-limited reply
// waits out the Wait the options give and is retried at most MaxRetries
// times. Every other outcome — success, a non-429 reply, a transport error,
// a cancelled wait — is returned as the last exchange.
func Do(ctx context.Context, opts Options, attempt func() Exchange) Exchange {
	maxRetries := opts.MaxRetries
	if maxRetries <= 0 {
		maxRetries = MaxRateLimitRetries
	}
	wait := opts.Wait
	if wait == nil {
		wait = func(ex Exchange) time.Duration {
			d, ok := RetryAfter(ex.Body, ex.RetryAfter)
			if !ok {
				return time.Second
			}
			return d
		}
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = Sleep
	}
	for n := 0; ; n++ {
		ex := attempt()
		if ex.Status != http.StatusTooManyRequests || n >= maxRetries {
			return ex
		}
		if err := sleep(ctx, wait(ex)); err != nil {
			return Exchange{Err: err}
		}
	}
}

// Sleep waits d or until ctx is done.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
