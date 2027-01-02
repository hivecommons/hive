package github

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A truncated response on the tree listing is retried instead of failing the
// approval (hivecommons/hive#29513).
func TestReadOwnersTreeRetriesUnexpectedEOF(t *testing.T) {
	old := ownersReadRetryDelay
	ownersReadRetryDelay = time.Millisecond
	defer func() { ownersReadRetryDelay = old }()

	var treeCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/git/ref"):
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"abc","type":"commit"}}`)
		case strings.Contains(r.URL.Path, "/git/trees/"):
			if treeCalls.Add(1) == 1 {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_ = conn.Close()
				return
			}
			_, _ = io.WriteString(w, `{"sha":"abc","tree":[],"truncated":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClientForTest(srv.URL, "acme", []string{"flux"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := c.readOwnersTree(context.Background(), "acme", "flux", "main", []string{"a.go"}); err != nil {
		t.Fatalf("readOwnersTree: %v", err)
	}
	if got := treeCalls.Load(); got != 2 {
		t.Fatalf("tree listed %d times, want 2", got)
	}
}
