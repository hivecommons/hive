package dashboard

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// #7430: while the quota was exhausted, the status builder retried the
// stable-tip compare on every build (~1/s), each attempt a doomed request
// and a warning line against the very limit the hive was waiting out. A
// failed compare is now remembered and not retried for commitBehindRetryAfter.
func TestCommitsBehindStableTip_FailureIsNotRetriedEveryBuild(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		// Any failure will do (the live one was a rate-limit 403); a 502 is
		// used here so the shared post-rate-limit pacing is not engaged for
		// the rest of this package's tests.
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"message":"bad gateway"}`))
	}))
	defer srv.Close()

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	s := NewServer(0, logger)
	s.deps = &Dependencies{
		GHClient: github.NewClientForTest(srv.URL, "hivecommons", []string{"hive"}, logger),
		Ctx:      context.Background(),
		Logger:   logger,
	}

	for i := 0; i < 5; i++ {
		if n, ok := s.commitsBehindStableTip("5e7d2a9aaaaaaa", "1620526bbbbbbb"); ok || n != 0 {
			t.Fatalf("build %d: compare reported (%d, %v) against a failing API", i, n, ok)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("GitHub was asked %d times in 5 status builds, want 1: a failed compare must wait out commitBehindRetryAfter", got)
	}

	// Once the retry window has passed, it is asked again.
	s.versionMu.Lock()
	for k := range s.commitBehindFailedAt {
		s.commitBehindFailedAt[k] = time.Now().Add(-commitBehindRetryAfter - time.Second)
	}
	s.versionMu.Unlock()
	s.commitsBehindStableTip("5e7d2a9aaaaaaa", "1620526bbbbbbb")
	if got := calls.Load(); got != 2 {
		t.Fatalf("after the retry window GitHub was asked %d times total, want 2", got)
	}
}

// #29593: a 404 on the stable-tip compare (a sha GitHub does not know, e.g. a
// locally built commit) is expected for a cosmetic badge and must not log at
// Warn, while any other failure still does. Both are negatively cached.
func TestCommitsBehindStableTip_NotFoundLogsQuietly(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		wantWarn bool
	}{
		{"not found", http.StatusNotFound, false},
		{"bad gateway", http.StatusBadGateway, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"message":"x"}`))
			}))
			defer srv.Close()

			var buf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
			s := NewServer(0, logger)
			s.deps = &Dependencies{
				GHClient: github.NewClientForTest(srv.URL, "hivecommons", []string{"hive"}, logger),
				Ctx:      context.Background(),
				Logger:   logger,
			}
			if n, ok := s.commitsBehindStableTip("5e7d2a9aaaaaaa", "1620526bbbbbbb"); ok || n != 0 {
				t.Fatalf("compare reported (%d, %v) against a failing API", n, ok)
			}
			s.versionMu.RLock()
			cached := len(s.commitBehindFailedAt)
			s.versionMu.RUnlock()
			if cached != 1 {
				t.Fatalf("negative cache entries = %d, want 1", cached)
			}
			gotWarn := strings.Contains(buf.String(), "level=WARN") && strings.Contains(buf.String(), "failed to compare commits behind stable tip")
			if gotWarn != tc.wantWarn {
				t.Fatalf("warn logged = %v, want %v; log:\n%s", gotWarn, tc.wantWarn, buf.String())
			}
		})
	}
}
