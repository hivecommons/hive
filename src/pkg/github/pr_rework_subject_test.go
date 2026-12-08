package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestCachedPRReworkReadsTheAuthorOnACacheMiss pins #22347: a merged PR the
// rework cache has not seen yet must be measured with its author, or the
// maintainer-edit column is unknown for every PR the observer caches first.
func TestCachedPRReworkReadsTheAuthorOnACacheMiss(t *testing.T) {
	isolateReworkState(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"number":7,"user":{"login":"alice"},"created_at":"2026-12-01T10:00:00Z"}`))
	})
	mux.HandleFunc("/repos/o/r/pulls/7/reviews", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("/repos/o/r/issues/7/comments", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("/repos/o/r/pulls/7/commits", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[
 {"sha":"a1","author":{"login":"alice"},"commit":{"message":"feat","author":{"name":"alice","date":"2026-12-01T09:00:00Z"}},"parents":[{"sha":"p0"}]},
 {"sha":"b2","author":{"login":"bob"},"commit":{"message":"tweak","author":{"name":"bob","date":"2026-12-01T11:00:00Z"}},"parents":[{"sha":"a1"}]}
]`))
	})
	mux.HandleFunc("/", http.NotFound)
	server := httptest.NewServer(mux)
	defer server.Close()
	c := newTestClient(t, server, "o", []string{"r"})

	got, err := c.cachedPRRework(context.Background(), "o/r", 7, time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("cachedPRRework: %v", err)
	}
	if !got.MaintainerCommitsKnown || got.MaintainerCommits != 1 {
		t.Fatalf("maintainer commits = %d known=%v, want 1 known (author read on the cache miss)", got.MaintainerCommits, got.MaintainerCommitsKnown)
	}
}
