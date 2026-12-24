package github

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/prgate"
)

// limitRoundTripper answers the first refuse requests with a rate-limit 403
// carrying h, then 200.
type limitRoundTripper struct {
	h      http.Header
	refuse int32
	calls  atomic.Int32
}

func (r *limitRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if r.calls.Add(1) <= r.refuse {
		return &http.Response{StatusCode: http.StatusForbidden, Header: r.h.Clone(), Request: req,
			Body: http.NoBody, ContentLength: 0}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: http.Header{}, Request: req}, nil
}

func pacedState(gap, tail time.Duration) *slowStartState {
	st := newSlowStartState()
	st.gap, st.jitter, st.secondaryWindow, st.window = gap, 0, tail, tail
	return st
}

func pacedGet(t *testing.T, tr *slowStartTransport) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://x/repos/o/r/commits/abc/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
}

// The pacer's health names the mode, the limit that engaged the window, when
// it ends and how deep the queue is; and the window ends by itself, after
// which requests are not spaced (hivecommons/hive#26208: "is the pacer stuck"
// must be answerable from /api/health, and the answer after the window is no).
func TestPacingHealthReportsTheWindowAndItsRecovery(t *testing.T) {
	const gap, tail = 30 * time.Millisecond, 150 * time.Millisecond
	st := pacedState(gap, tail)
	if got := st.health(time.Now()); got != (PacingHealth{Mode: PacingModeNormal}) {
		t.Fatalf("health before any limit = %+v", got)
	}

	inner := &limitRoundTripper{h: http.Header{"Retry-After": {"0"}}, refuse: 1}
	tr := &slowStartTransport{inner: inner, state: st}
	pacedGet(t, tr) // the 403 that engages the window
	engaged := time.Now()
	h := st.health(engaged)
	if h.Mode != PacingModeCautious || h.Reason != "secondary" || h.GapMs != gap.Milliseconds() {
		t.Fatalf("health after a secondary limit = %+v", h)
	}
	if until := h.CautionUntil.Sub(engaged); until <= 0 || until > tail {
		t.Fatalf("caution ends %v from now, want within the %v tail", until, tail)
	}

	// Two paced requests claim two slots: the next one would wait about a gap.
	pacedGet(t, tr)
	pacedGet(t, tr)
	if eta := st.health(time.Now()).QueueETAMs; eta <= 0 || eta > gap.Milliseconds() {
		t.Fatalf("queue eta = %dms, want within one %v gap", eta, gap)
	}

	// Recovery: once the window has ended the mode is normal again and a
	// burst is not spaced. health reports exactly the zero normal struct
	// once the window is over (queue ETA and gap are zeroed with it), so
	// waiting for it also covers the burst below.
	testutil.Eventually(t, 5*time.Second, func() bool {
		return st.health(time.Now()) == (PacingHealth{Mode: PacingModeNormal})
	}, "health never returned to normal after the caution window ended")
	started := time.Now()
	const burst = 20
	for i := 0; i < burst; i++ {
		pacedGet(t, tr)
	}
	if took := time.Since(started); took >= burst*gap/2 {
		t.Fatalf("%d requests after recovery took %v: they are still being spaced", burst, took)
	}
}

// A primary-limit refusal is named as such.
func TestPacingHealthNamesAPrimaryLimit(t *testing.T) {
	st := pacedState(time.Millisecond, time.Minute)
	reset := time.Now().Add(30 * time.Second)
	inner := &limitRoundTripper{refuse: 1, h: http.Header{
		"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(reset.Unix(), 10)}}}
	pacedGet(t, &slowStartTransport{inner: inner, state: st})
	h := st.health(time.Now())
	if h.Mode != PacingModeCautious || h.Reason != "primary" {
		t.Fatalf("health after a primary limit = %+v", h)
	}
	if !h.CautionUntil.After(reset) {
		t.Fatalf("caution ends %v, want past the reset %v", h.CautionUntil, reset)
	}
}

// Cold-start pacing is named too, and the shared snapshot reads the shared
// ledger.
func TestPacingHealthNamesColdStartAndReadsTheSharedPacer(t *testing.T) {
	now := time.Now()
	resetRESTAccountingForTest(t, now)
	armAPIBudgetFloorsForTest(t, 800, 250)
	inner := &headerRoundTripper{h: coreRateLimitHeader(1600, 7200, now.Add(44*time.Minute))}
	tr := ownBucketTransport(restAccountingWrap(inner))
	req, _ := http.NewRequestWithContext(WithRESTCaller(context.Background(), "hive:eval_cycle"), http.MethodGet, "http://x/repos/o/r/issues", nil)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if h := tr.state.health(time.Now()); h.Mode != PacingModeCautious || h.Reason != pacingReasonColdStart {
		t.Fatalf("health after cold-start pacing = %+v", h)
	}

	if got := PacingHealthSnapshot(); got.Mode != PacingModeNormal {
		t.Fatalf("shared pacer before a caution window = %+v", got)
	}
	t.Cleanup(EngageRateLimitCautionForTest(3*time.Second, time.Millisecond))
	got := PacingHealthSnapshot()
	if got.Mode != PacingModeCautious || got.QueueETAMs < 2000 || got.QueueETAMs > 3000 || got.GapMs != 1 {
		t.Fatalf("shared pacer in a caution window = %+v", got)
	}
}

// The backstop's list follows full pages up to its limit, so a repository
// with more than one page of open PRs is swept whole; a short page ends it.
func TestListPRGateOpenPRsFollowsFullPagesUpToTheLimit(t *testing.T) {
	page := func(from, n int) string {
		var b strings.Builder
		b.WriteString("[")
		for i := 0; i < n; i++ {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"number":%d,"title":"✨ x","draft":false,"head":{"sha":"%040x"}}`, from+i, from+i)
		}
		b.WriteString("]")
		return b.String()
	}
	var requests []string
	failPage := ""
	c := prGateTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Query().Get("page")
		requests = append(requests, p)
		if p != "" && p == failPage {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		switch p {
		case "", "1":
			_, _ = w.Write([]byte(page(1000, 100)))
		case "2":
			_, _ = w.Write([]byte(page(2000, 100)))
		default:
			_, _ = w.Write([]byte(page(3000, 30)))
		}
	})

	prs, err := c.ListPRGateOpenPRs(t.Context(), "example-org/example-repo", prgate.MaxBackstopPRsPerRepo)
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 230 || prs[0].Number != 1000 || prs[229].Number != 3029 {
		t.Fatalf("listed %d PRs (first %d), want 230 from three pages", len(prs), prs[0].Number)
	}
	if fmt.Sprint(requests) != "[ 2 3]" {
		t.Fatalf("pages requested = %q, want the first, 2 and 3", requests)
	}

	// The limit stops the listing mid-page and saves the next request.
	requests = nil
	prs, err = c.ListPRGateOpenPRs(t.Context(), "example-org/example-repo", 150)
	if err != nil || len(prs) != 150 || prs[149].Number != 2049 {
		t.Fatalf("limit 150 listed %d PRs, err %v", len(prs), err)
	}
	if len(requests) != 2 {
		t.Fatalf("limit 150 made %d requests, want 2", len(requests))
	}

	// A later page that fails fails the listing: the sweep counts the
	// repository as an error instead of working a partial list as if whole.
	failPage = "2"
	if _, err := c.ListPRGateOpenPRs(t.Context(), "example-org/example-repo", prgate.MaxBackstopPRsPerRepo); err == nil {
		t.Fatal("a failed page must fail the listing")
	}
}
