package rest

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAuthorizeSetsBotTokenAndUserAgent(t *testing.T) {
	h := http.Header{}
	Authorize(h, "tok")
	if got := h.Get("Authorization"); got != "Bot tok" {
		t.Errorf("Authorization = %q, want %q", got, "Bot tok")
	}
	if got := h.Get("User-Agent"); got != UserAgent {
		t.Errorf("User-Agent = %q, want %q", got, UserAgent)
	}
	if !strings.HasPrefix(UserAgent, "DiscordBot (") {
		t.Errorf("User-Agent %q does not follow the format Discord requires of bots", UserAgent)
	}
}

func TestRetryAfterPrefersJSONBody(t *testing.T) {
	body := []byte(`{"message":"rate limited","retry_after":1.5}`)
	if d := RetryAfter(body, "3", 0, 0); d != 1500*time.Millisecond {
		t.Errorf("retry_after from body = %v, want 1.5s", d)
	}
}

func TestRetryAfterFallsBackToHeader(t *testing.T) {
	if d := RetryAfter([]byte(`not json`), "2.25", 0, 0); d != 2250*time.Millisecond {
		t.Errorf("retry_after from header = %v, want 2.25s", d)
	}
}

func TestRetryAfterDefaultAndCap(t *testing.T) {
	if d := RetryAfter([]byte(`{}`), "", time.Second, 60*time.Second); d != time.Second {
		t.Errorf("no-hint default = %v, want 1s", d)
	}
	if d := RetryAfter([]byte(`{"retry_after":120}`), "", time.Second, 60*time.Second); d != 60*time.Second {
		t.Errorf("capped = %v, want 60s", d)
	}
	if d := RetryAfter([]byte(`{"retry_after":-1}`), "-2", 0, 0); d != 0 {
		t.Errorf("negative hint = %v, want 0", d)
	}
}

func TestDoRetries429ThenSucceeds(t *testing.T) {
	calls := 0
	var slept []time.Duration
	a := Do(RateLimit{Retries: 3, DefaultWait: time.Second, MaxWait: 15 * time.Second},
		func() Attempt {
			calls++
			if calls < 3 {
				return Attempt{Status: http.StatusTooManyRequests, Body: []byte(`{"retry_after":0.25}`)}
			}
			return Attempt{Status: http.StatusOK, Body: []byte("ok")}
		},
		func(d time.Duration) error { slept = append(slept, d); return nil })
	if a.Err != nil || a.Status != http.StatusOK {
		t.Fatalf("result = %+v, want success", a)
	}
	if calls != 3 {
		t.Errorf("calls = %d, want 3", calls)
	}
	if len(slept) != 2 || slept[0] != 250*time.Millisecond {
		t.Errorf("slept %v, want two 250ms waits", slept)
	}
}

func TestDoGivesUpAfterRetries(t *testing.T) {
	calls := 0
	a := Do(RateLimit{Retries: 3, DefaultWait: time.Second, MaxWait: 15 * time.Second},
		func() Attempt {
			calls++
			return Attempt{Status: http.StatusTooManyRequests, Body: []byte(`{"retry_after":0.01}`)}
		},
		func(time.Duration) error { return nil })
	if a.Status != http.StatusTooManyRequests {
		t.Fatalf("result = %+v, want the last 429", a)
	}
	if calls != 4 {
		t.Errorf("calls = %d, want 4 (first attempt plus 3 retries)", calls)
	}
}

func TestDoRetries429CarriedAsError(t *testing.T) {
	// A caller whose HTTP client turns non-2xx responses into errors (the
	// knowledge connector's StatusError) still gets the retry: the 429 is
	// in Status, and Err carries the client's error for the final attempt.
	calls := 0
	a := Do(RateLimit{Retries: 2, DefaultWait: time.Second},
		func() Attempt {
			calls++
			if calls < 2 {
				return Attempt{Status: http.StatusTooManyRequests, Body: []byte(`{"retry_after":0.01}`), Err: errors.New("HTTP 429 from https://discord.com")}
			}
			return Attempt{Status: http.StatusOK}
		},
		func(time.Duration) error { return nil })
	if a.Err != nil || a.Status != http.StatusOK {
		t.Fatalf("result = %+v, want success after one retry", a)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
}

func TestDoDoesNotRetryTransportError(t *testing.T) {
	calls := 0
	a := Do(RateLimit{Retries: 3, DefaultWait: time.Second},
		func() Attempt {
			calls++
			return Attempt{Err: errors.New("boom")}
		},
		func(time.Duration) error { t.Fatal("sleep must not run"); return nil })
	if a.Err == nil {
		t.Fatalf("result = %+v, want the transport error", a)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
}

func TestDoAbortsOnSleepError(t *testing.T) {
	interrupted := errors.New("context done")
	a := Do(RateLimit{Retries: 3, DefaultWait: time.Second},
		func() Attempt { return Attempt{Status: http.StatusTooManyRequests, Body: []byte(`{}`)} },
		func(time.Duration) error { return interrupted })
	if !errors.Is(a.Err, interrupted) {
		t.Fatalf("result = %+v, want the sleep error", a)
	}
}
