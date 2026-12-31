package rest

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAuthorizeSetsBotHeaders(t *testing.T) {
	h := http.Header{}
	Authorize(h, "tok")
	if got := h.Get("Authorization"); got != "Bot tok" {
		t.Errorf("Authorization = %q, want %q", got, "Bot tok")
	}
	if got := h.Get("User-Agent"); got != UserAgent {
		t.Errorf("User-Agent = %q, want %q", got, UserAgent)
	}
	if !strings.HasPrefix(UserAgent, "DiscordBot (") {
		t.Errorf("UserAgent = %q, must follow the DiscordBot format", UserAgent)
	}
}

func TestRetryAfterBodyThenHeader(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		header string
		want   time.Duration
		ok     bool
	}{
		{"body wins", `{"retry_after":2.5}`, "7", 2500 * time.Millisecond, true},
		{"header fallback", `not json`, " 4 ", 4 * time.Second, true},
		{"fractional body", `{"retry_after":0.25}`, "", 250 * time.Millisecond, true},
		{"no hint", ``, "", 0, false},
		{"negative hints ignored", `{"retry_after":-1}`, "-2", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := RetryAfter([]byte(tc.body), tc.header)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("RetryAfter(%q, %q) = %v, %v; want %v, %v", tc.body, tc.header, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestDoRetries429WithinBudget(t *testing.T) {
	var attempts, waits int
	var waited []time.Duration
	ex := Do(context.Background(), Options{
		MaxRetries: 2,
		Wait:       func(Exchange) time.Duration { return 10 * time.Millisecond },
		Sleep: func(_ context.Context, d time.Duration) error {
			waits++
			waited = append(waited, d)
			return nil
		},
	}, func() Exchange {
		attempts++
		if attempts <= 2 {
			return Exchange{Status: http.StatusTooManyRequests, Body: []byte(`{"retry_after":0.25}`)}
		}
		return Exchange{Status: http.StatusOK, Body: []byte("ok")}
	})
	if ex.Err != nil || ex.Status != http.StatusOK || string(ex.Body) != "ok" {
		t.Fatalf("exchange = %+v, want the final success", ex)
	}
	if attempts != 3 || waits != 2 {
		t.Fatalf("attempts = %d, waits = %d; want 3 attempts and 2 waits", attempts, waits)
	}
	if len(waited) == 0 || waited[0] != 10*time.Millisecond {
		t.Fatalf("waited = %v, want the Wait policy's delay", waited)
	}
}

func TestDoGivesUpAfterBudgetAndKeepsLastExchange(t *testing.T) {
	var attempts int
	ex := Do(context.Background(), Options{
		Wait:  func(Exchange) time.Duration { return time.Millisecond },
		Sleep: func(context.Context, time.Duration) error { return nil },
	}, func() Exchange {
		attempts++
		return Exchange{Status: http.StatusTooManyRequests, Body: []byte("limited")}
	})
	if ex.Err != nil || ex.Status != http.StatusTooManyRequests || string(ex.Body) != "limited" {
		t.Fatalf("exchange = %+v, want the last 429 with its body", ex)
	}
	if attempts != MaxRateLimitRetries+1 {
		t.Fatalf("attempts = %d, want %d", attempts, MaxRateLimitRetries+1)
	}
}

func TestDoSurfacesErrored429AndCancelledWait(t *testing.T) {
	// A transport that reports non-2xx replies as errors still gets the
	// retry: the connector's hardened HTTPClient shape.
	var attempts int
	ex := Do(context.Background(), Options{
		Wait:  func(Exchange) time.Duration { return time.Millisecond },
		Sleep: func(context.Context, time.Duration) error { return nil },
	}, func() Exchange {
		attempts++
		return Exchange{Status: http.StatusTooManyRequests, Err: errLimited, Body: []byte("limited")}
	})
	if ex.Err != errLimited || ex.Status != http.StatusTooManyRequests {
		t.Fatalf("exchange = %+v, want the last errored 429", ex)
	}
	if attempts != MaxRateLimitRetries+1 {
		t.Fatalf("attempts = %d, want %d", attempts, MaxRateLimitRetries+1)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	ex = Do(cancelled, Options{
		Wait:  func(Exchange) time.Duration { return time.Hour },
		Sleep: Sleep,
	}, func() Exchange { return Exchange{Status: http.StatusTooManyRequests} })
	if !errors.Is(ex.Err, context.Canceled) {
		t.Fatalf("cancelled wait: ex.Err = %v, want context.Canceled", ex.Err)
	}
}

func TestDoDefaultWaitUsesRetryAfterThenOneSecond(t *testing.T) {
	// No Wait option: the default policy must read the reply's
	// retry_after and, when neither body nor header carries a hint,
	// fall back to the one-second default.
	var waits int
	var waited []time.Duration
	ex := Do(context.Background(), Options{
		MaxRetries: 2,
		Sleep: func(_ context.Context, d time.Duration) error {
			waits++
			waited = append(waited, d)
			return nil
		},
	}, func() Exchange {
		switch waits {
		case 0:
			return Exchange{Status: http.StatusTooManyRequests, Body: []byte(`{"retry_after":0.5}`), RetryAfter: "9"}
		case 1:
			return Exchange{Status: http.StatusTooManyRequests, Body: []byte(`not json`), RetryAfter: ""}
		default:
			return Exchange{Status: http.StatusOK, Body: []byte("ok")}
		}
	})
	if ex.Err != nil || ex.Status != http.StatusOK {
		t.Fatalf("exchange = %+v, want the final success", ex)
	}
	if waits != 2 || len(waited) != 2 {
		t.Fatalf("waits = %d (%v), want 2", waits, waited)
	}
	if waited[0] != 500*time.Millisecond {
		t.Fatalf("first wait = %v, want the body's 0.5s retry_after", waited[0])
	}
	if waited[1] != time.Second {
		t.Fatalf("second wait = %v, want the one-second default without a hint", waited[1])
	}
}

func TestSleepWaitsOutDurationAndHonoursContext(t *testing.T) {
	if err := Sleep(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("Sleep(background, 1ms) = %v, want nil", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("Sleep(cancelled, 1h) = %v, want context.Canceled", err)
	}
}

func TestDoReturnsNon429Immediately(t *testing.T) {
	var attempts int
	ex := Do(context.Background(), Options{
		Sleep: func(context.Context, time.Duration) error { return errors.New("must not sleep") },
	}, func() Exchange {
		attempts++
		return Exchange{Status: http.StatusForbidden, Err: errLimited, Body: []byte("no")}
	})
	if ex.Err != errLimited || attempts != 1 {
		t.Fatalf("exchange = %+v after %d attempts, want one non-429 pass-through", ex, attempts)
	}
}

var errLimited = errors.New("limited")
