package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	reachTestHost  = "github.ibm.com"
	reachTestToken = "ghs_" + "abcdefghijklmnopqrstuvwxyz0123456789"
)

func reachTokenStepErr(cause error) error {
	return fmt.Errorf("all 2 repos failed to enumerate (last error: getting app token: creating installation token: %w)", cause)
}

func reachDialErr(errno syscall.Errno) error {
	return &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", errno)}
}

func reachRefused() error {
	return reachDialErr(syscall.ECONNREFUSED)
}

func newReachTestTracker(threshold int) (*ReachabilityTracker, *bytes.Buffer) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return NewReachabilityTracker(threshold, logger), &buf
}

func TestTrackerThresholdAndClear(t *testing.T) {
	tr, logs := newReachTestTracker(3)
	clock := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	tr.now = func() time.Time { return clock }

	tr.Observe(reachTestHost, nil)
	for i := 0; i < 2; i++ {
		tr.Observe(reachTestHost, reachTokenStepErr(reachRefused()))
		clock = clock.Add(2 * time.Minute)
		if st := tr.Status(reachTestHost); st != nil {
			t.Fatalf("tick %d: status %+v before threshold", i+1, st)
		}
	}
	tr.Observe(reachTestHost, reachTokenStepErr(reachRefused()))
	st := tr.Status(reachTestHost)
	if st == nil || st.State != ReachabilityStateUnreachable || st.ConsecutiveFailures != 3 {
		t.Fatalf("status = %+v, want unreachable after 3 failures", st)
	}
	if st.Classification != string(ReachClassConnectionRefused) || st.Host != reachTestHost {
		t.Fatalf("status = %+v", st)
	}
	if st.FirstFailedAt != "2026-12-04T10:00:00Z" || st.LastSuccessAt != "2026-12-04T10:00:00Z" {
		t.Fatalf("timestamps = first %q last-success %q", st.FirstFailedAt, st.LastSuccessAt)
	}

	// More failures stay in the state without logging again.
	tr.Observe(reachTestHost, reachTokenStepErr(reachRefused()))
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Fatalf("WARN count = %d, want 1\n%s", n, logs)
	}

	tr.Observe(reachTestHost, nil)
	if st := tr.Status(reachTestHost); st != nil {
		t.Fatalf("status after success = %+v, want nil", st)
	}
	if n := strings.Count(logs.String(), "level=INFO"); n != 1 {
		t.Fatalf("INFO count = %d, want 1\n%s", n, logs)
	}
	tr.Observe(reachTestHost, nil)
	if n := strings.Count(logs.String(), "level=INFO"); n != 1 {
		t.Fatalf("a success while reachable must not log: %d", n)
	}
}

func TestTrackerNonConsecutiveFailuresNeverTrip(t *testing.T) {
	tr, _ := newReachTestTracker(3)
	for i := 0; i < 5; i++ {
		tr.Observe(reachTestHost, reachTokenStepErr(reachRefused()))
		tr.Observe(reachTestHost, reachTokenStepErr(reachRefused()))
		tr.Observe(reachTestHost, nil)
	}
	if st := tr.Status(reachTestHost); st != nil {
		t.Fatalf("status = %+v", st)
	}
}

func TestTrackerIgnoresNonReachabilityErrors(t *testing.T) {
	tr, _ := newReachTestTracker(1)
	for _, err := range []error{
		errors.New("all 1 repos failed to enumerate (last error: 403 Resource not accessible by integration)"),
		errors.New("GET https://github.ibm.com/api/v3/repos/o/r/issues: 502 Bad Gateway"),
		context.Canceled,
	} {
		tr.Observe(reachTestHost, err)
		if st := tr.Status(reachTestHost); st != nil {
			t.Fatalf("%v counted as unreachable: %+v", err, st)
		}
	}
}

// TestTrackerCountsNoRoute pins that a routing failure counts as unreachable
// outside the App-token step too: GitHub never answered.
func TestTrackerCountsNoRoute(t *testing.T) {
	tr, _ := newReachTestTracker(1)
	tr.Observe(reachTestHost, fmt.Errorf("listing issues: %w", reachDialErr(syscall.EHOSTUNREACH)))
	st := tr.Status(reachTestHost)
	if st == nil || st.Classification != string(ReachClassNoRoute) {
		t.Fatalf("status = %+v, want unreachable with class %q", st, ReachClassNoRoute)
	}
}

func TestTrackerNilSafe(t *testing.T) {
	var tr *ReachabilityTracker
	tr.Observe(reachTestHost, errors.New("x"))
	if tr.Status(reachTestHost) != nil {
		t.Fatal("nil tracker has status")
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want ReachabilityClass
	}{
		{"dns typed", &net.DNSError{Err: "no such host", Name: reachTestHost, IsNotFound: true}, ReachClassDNS},
		{"dns string", errors.New("dial tcp: lookup github.ibm.com: no such host"), ReachClassDNS},
		{"refused typed", reachTokenStepErr(reachRefused()), ReachClassConnectionRefused},
		{"refused string", errors.New("dial tcp 129.34.104.21:443: connect: connection refused"), ReachClassConnectionRefused},
		{"no route typed", reachTokenStepErr(reachDialErr(syscall.EHOSTUNREACH)), ReachClassNoRoute},
		{"no route string", errors.New("dial tcp 4.249.131.166:443: connect: no route to host"), ReachClassNoRoute},
		{"network unreachable typed", reachDialErr(syscall.ENETUNREACH), ReachClassNoRoute},
		{"network unreachable string", errors.New("dial tcp 4.249.131.166:443: connect: network is unreachable"), ReachClassNoRoute},
		{"timeout deadline", fmt.Errorf("post: %w", context.DeadlineExceeded), ReachClassTimeout},
		{"timeout string", errors.New("dial tcp 1.2.3.4:443: i/o timeout"), ReachClassTimeout},
		{"tls string", errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority"), ReachClassTLS},
		{"auth 401", reachTokenStepErr(errors.New("POST https://h/api/v3/app/installations/1/access_tokens: 401 Bad credentials []")), ReachClassAuth},
		{"auth 403", reachTokenStepErr(errors.New("403 Forbidden")), ReachClassAuth},
		{"other", errors.New("something odd"), ReachClassOther},
	}
	for _, c := range cases {
		if got := ClassifyReachability(c.err); got != c.want {
			t.Errorf("%s: ClassifyReachability = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTrackerCountsAuthAndOtherOnlyAtTokenStep(t *testing.T) {
	tr, _ := newReachTestTracker(1)
	tr.Observe(reachTestHost, errors.New("403 Forbidden on issues"))
	if tr.Status(reachTestHost) != nil {
		t.Fatal("repo-level 403 must not trip")
	}
	tr.Observe(reachTestHost, reachTokenStepErr(errors.New("401 Bad credentials")))
	if st := tr.Status(reachTestHost); st == nil || st.Classification != string(ReachClassAuth) {
		t.Fatalf("token-step 401 status = %+v", st)
	}
}

func TestSanitizeNeverLeaksCredentials(t *testing.T) {
	err := fmt.Errorf("Post \"https://user:hunter2@%s/api/v3/app/installations/9/access_tokens?access_token=%s\": Authorization: Bearer %s token %s: %w",
		reachTestHost, reachTestToken, reachTestToken, reachTestToken, reachRefused())
	got := SanitizeReachabilityError(err)
	for _, secret := range []string{reachTestToken, "hunter2", "access_token="} {
		if strings.Contains(got, secret) {
			t.Fatalf("sanitized error leaks %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "connection refused") {
		t.Fatalf("sanitized error lost the cause: %s", got)
	}

	tr, _ := newReachTestTracker(1)
	tr.Observe(reachTestHost, reachTokenStepErr(err))
	st := tr.Status(reachTestHost)
	if st == nil || strings.Contains(st.LastError, reachTestToken) {
		t.Fatalf("status leaks token: %+v", st)
	}
}

func TestSanitizeBoundsLength(t *testing.T) {
	got := SanitizeReachabilityError(errors.New(strings.Repeat("a", MaxReachabilityErrorLen*3)))
	if n := len([]rune(got)); n > MaxReachabilityErrorLen+1 {
		t.Fatalf("length = %d", n)
	}
}

func TestHostOf(t *testing.T) {
	if got := ReachabilityHostOf("https://github.ibm.com/api/v3"); got != reachTestHost {
		t.Fatalf("ReachabilityHostOf = %q", got)
	}
}
