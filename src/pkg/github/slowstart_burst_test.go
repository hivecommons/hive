package github

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func okResponse() *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(nil)), Header: make(http.Header)}
}

func tripSecondary(t *testing.T, retryAfter string) *slowStartState {
	t.Helper()
	tr := newSlowStartTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		h := make(http.Header)
		if retryAfter != "" {
			h.Set("Retry-After", retryAfter)
		}
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Header:     h,
			Body:       io.NopCloser(bytes.NewBufferString(`{"message":"API secondary rate limit exceeded"}`)),
		}, nil
	}))
	req, _ := http.NewRequest(http.MethodGet, "https://api.github.test/repos/o/r/pulls", nil)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return tr.state
}

// A secondary 403 with no Retry-After used to assume a full hour (+10m tail),
// darkening the activity monitor for 70 minutes.
func TestSlowStart_SecondaryWindowIsBounded(t *testing.T) {
	for name, retryAfter := range map[string]string{"no header": "", "huge header": strconv.Itoa(7200), "honoured": "30"} {
		st := tripSecondary(t, retryAfter)
		st.mu.Lock()
		remaining := time.Until(st.cautiousUntil)
		st.mu.Unlock()
		limit := st.maxRetryAfter + st.secondaryWindow
		if retryAfter == "30" {
			limit = 30*time.Second + st.secondaryWindow
		}
		if remaining <= 0 || remaining > limit {
			t.Errorf("%s: caution window %v, want within (0, %v]", name, remaining, limit)
		}
	}
	if st := tripSecondary(t, "30"); time.Until(st.cautiousUntil) > 30*time.Second+st.secondaryWindow {
		t.Error("Retry-After was not honoured")
	}
}

func TestSlowStart_SearchRequestsAreSerialAndSpaced(t *testing.T) {
	var inflight, maxInflight atomic.Int32
	tr := newSlowStartTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		n := inflight.Add(1)
		for {
			m := maxInflight.Load()
			if n <= m || maxInflight.CompareAndSwap(m, n) {
				break
			}
		}
		inflight.Add(-1)
		return okResponse(), nil
	}))
	tr.state.searchGap = 50 * time.Millisecond
	const calls = 4
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < calls; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, "https://api.github.test/search/issues?q=x", nil)
			if resp, err := tr.RoundTrip(req); err == nil {
				resp.Body.Close()
			}
		}()
	}
	wg.Wait()
	if elapsed, want := time.Since(start), (calls-1)*tr.state.searchGap; elapsed < want {
		t.Errorf("%d search calls took %v, want >= %v", calls, elapsed, want)
	}
	if maxInflight.Load() > 1 {
		t.Errorf("search calls overlapped: %d in flight", maxInflight.Load())
	}
}

func TestSlowStart_ListReadsHonourConcurrencyCap(t *testing.T) {
	const limit, callers = 2, 6
	var inflight, maxInflight atomic.Int32
	entered := make(chan struct{}, callers)
	release := make(chan struct{})
	tr := newSlowStartTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
		n := inflight.Add(1)
		for {
			m := maxInflight.Load()
			if n <= m || maxInflight.CompareAndSwap(m, n) {
				break
			}
		}
		entered <- struct{}{}
		<-release
		inflight.Add(-1)
		return okResponse(), nil
	}))
	tr.state.listSem = make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, "https://api.github.test/repos/o/r/issues?state=all", nil)
			if resp, err := tr.RoundTrip(req); err == nil {
				resp.Body.Close()
			}
		}()
	}
	for i := 0; i < limit; i++ {
		<-entered
	}
	for i := 0; i < callers; i++ {
		release <- struct{}{}
		if i < callers-limit {
			<-entered
		}
	}
	wg.Wait()
	if got := maxInflight.Load(); got > limit {
		t.Errorf("max in-flight list reads = %d, want <= %d", got, limit)
	}
}

// During a caution window the monitor's open PR / issue lists (low priority)
// stay served with spacing, while other low-priority work is still shed.
func TestSlowStart_LowPriorityListReadsServedDuringCaution(t *testing.T) {
	tr := newSlowStartTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { return okResponse(), nil }))
	tr.state.gap = time.Millisecond
	tr.state.jitter = 0
	now := time.Now()
	tr.state.cautiousUntil = now.Add(time.Hour)
	// Queue is ~10s deep: past the 5s low budget, inside the monitor budget.
	tr.state.nextSlot = now.Add(10 * time.Second)
	tr.state.monitorListMaxQueue = 30 * time.Second
	tr.state.deadlineMargin = time.Millisecond

	ctx := WithPacingClass(t.Context(), PacingLow)
	other, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/o/r/commits", nil)
	if _, err := tr.RoundTrip(other); !errors.Is(err, ErrPacingShed) {
		t.Fatalf("non-list low-priority request: err = %v, want ErrPacingShed", err)
	}

	c, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	list, _ := http.NewRequestWithContext(c, http.MethodGet, "https://api.github.test/repos/o/r/pulls?state=open", nil)
	// The 10s slot misses the 100ms deadline, so the request fails fast with a
	// deadline error: what matters is that it was queued, not shed.
	_, err := tr.RoundTrip(list)
	if errors.Is(err, ErrPacingShed) {
		t.Fatalf("low-priority list read was shed: %v", err)
	}
}
