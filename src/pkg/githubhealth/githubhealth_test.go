package githubhealth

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
	testHost  = "github.ibm.com"
	testToken = "ghs_" + "abcdefghijklmnopqrstuvwxyz0123456789"
)

func tokenStepErr(cause error) error {
	return fmt.Errorf("all 2 repos failed to enumerate (last error: getting app token: creating installation token: %w)", cause)
}

func refused() error {
	return &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
}

func newTestTracker(threshold int) (*Tracker, *bytes.Buffer) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return NewTracker(threshold, logger), &buf
}

func TestTrackerThresholdAndClear(t *testing.T) {
	tr, logs := newTestTracker(3)
	clock := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	tr.now = func() time.Time { return clock }

	tr.Observe(testHost, nil)
	for i := 0; i < 2; i++ {
		tr.Observe(testHost, tokenStepErr(refused()))
		clock = clock.Add(2 * time.Minute)
		if st := tr.Status(testHost); st != nil {
			t.Fatalf("tick %d: status %+v before threshold", i+1, st)
		}
	}
	tr.Observe(testHost, tokenStepErr(refused()))
	st := tr.Status(testHost)
	if st == nil || st.State != StateUnreachable || st.ConsecutiveFailures != 3 {
		t.Fatalf("status = %+v, want unreachable after 3 failures", st)
	}
	if st.Classification != string(ClassConnectionRefused) || st.Host != testHost {
		t.Fatalf("status = %+v", st)
	}
	if st.FirstFailedAt != "2026-12-04T10:00:00Z" || st.LastSuccessAt != "2026-12-04T10:00:00Z" {
		t.Fatalf("timestamps = first %q last-success %q", st.FirstFailedAt, st.LastSuccessAt)
	}

	// More failures stay in the state without logging again.
	tr.Observe(testHost, tokenStepErr(refused()))
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Fatalf("WARN count = %d, want 1\n%s", n, logs)
	}

	tr.Observe(testHost, nil)
	if st := tr.Status(testHost); st != nil {
		t.Fatalf("status after success = %+v, want nil", st)
	}
	if n := strings.Count(logs.String(), "level=INFO"); n != 1 {
		t.Fatalf("INFO count = %d, want 1\n%s", n, logs)
	}
	tr.Observe(testHost, nil)
	if n := strings.Count(logs.String(), "level=INFO"); n != 1 {
		t.Fatalf("a success while reachable must not log: %d", n)
	}
}

func TestTrackerNonConsecutiveFailuresNeverTrip(t *testing.T) {
	tr, _ := newTestTracker(3)
	for i := 0; i < 5; i++ {
		tr.Observe(testHost, tokenStepErr(refused()))
		tr.Observe(testHost, tokenStepErr(refused()))
		tr.Observe(testHost, nil)
	}
	if st := tr.Status(testHost); st != nil {
		t.Fatalf("status = %+v", st)
	}
}

func TestTrackerIgnoresNonReachabilityErrors(t *testing.T) {
	tr, _ := newTestTracker(1)
	for _, err := range []error{
		errors.New("all 1 repos failed to enumerate (last error: 403 Resource not accessible by integration)"),
		errors.New("GET https://github.ibm.com/api/v3/repos/o/r/issues: 502 Bad Gateway"),
		context.Canceled,
	} {
		tr.Observe(testHost, err)
		if st := tr.Status(testHost); st != nil {
			t.Fatalf("%v counted as unreachable: %+v", err, st)
		}
	}
}

func TestTrackerNilSafe(t *testing.T) {
	var tr *Tracker
	tr.Observe(testHost, errors.New("x"))
	if tr.Status(testHost) != nil {
		t.Fatal("nil tracker has status")
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want Classification
	}{
		{"dns typed", &net.DNSError{Err: "no such host", Name: testHost, IsNotFound: true}, ClassDNS},
		{"dns string", errors.New("dial tcp: lookup github.ibm.com: no such host"), ClassDNS},
		{"refused typed", tokenStepErr(refused()), ClassConnectionRefused},
		{"refused string", errors.New("dial tcp 129.34.104.21:443: connect: connection refused"), ClassConnectionRefused},
		{"timeout deadline", fmt.Errorf("post: %w", context.DeadlineExceeded), ClassTimeout},
		{"timeout string", errors.New("dial tcp 1.2.3.4:443: i/o timeout"), ClassTimeout},
		{"tls string", errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority"), ClassTLS},
		{"auth 401", tokenStepErr(errors.New("POST https://h/api/v3/app/installations/1/access_tokens: 401 Bad credentials []")), ClassAuth},
		{"auth 403", tokenStepErr(errors.New("403 Forbidden")), ClassAuth},
		{"other", errors.New("something odd"), ClassOther},
	}
	for _, c := range cases {
		if got := Classify(c.err); got != c.want {
			t.Errorf("%s: Classify = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTrackerCountsAuthAndOtherOnlyAtTokenStep(t *testing.T) {
	tr, _ := newTestTracker(1)
	tr.Observe(testHost, errors.New("403 Forbidden on issues"))
	if tr.Status(testHost) != nil {
		t.Fatal("repo-level 403 must not trip")
	}
	tr.Observe(testHost, tokenStepErr(errors.New("401 Bad credentials")))
	if st := tr.Status(testHost); st == nil || st.Classification != string(ClassAuth) {
		t.Fatalf("token-step 401 status = %+v", st)
	}
}

func TestSanitizeNeverLeaksCredentials(t *testing.T) {
	err := fmt.Errorf("Post \"https://user:hunter2@%s/api/v3/app/installations/9/access_tokens?access_token=%s\": Authorization: Bearer %s token %s: %w",
		testHost, testToken, testToken, testToken, refused())
	got := Sanitize(err)
	for _, secret := range []string{testToken, "hunter2", "access_token="} {
		if strings.Contains(got, secret) {
			t.Fatalf("sanitized error leaks %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "connection refused") {
		t.Fatalf("sanitized error lost the cause: %s", got)
	}

	tr, _ := newTestTracker(1)
	tr.Observe(testHost, tokenStepErr(err))
	st := tr.Status(testHost)
	if st == nil || strings.Contains(st.LastError, testToken) {
		t.Fatalf("status leaks token: %+v", st)
	}
}

func TestSanitizeBoundsLength(t *testing.T) {
	got := Sanitize(errors.New(strings.Repeat("a", MaxErrorLen*3)))
	if n := len([]rune(got)); n > MaxErrorLen+1 {
		t.Fatalf("length = %d", n)
	}
}

func TestHostOf(t *testing.T) {
	if got := HostOf("https://github.ibm.com/api/v3"); got != testHost {
		t.Fatalf("HostOf = %q", got)
	}
}
