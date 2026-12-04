package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

func etagCacheCheck(t *testing.T, srv *Server) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	srv.handleHealthDeep(w, httptest.NewRequest(http.MethodGet, "/api/health/deep", nil))
	var result struct {
		Checks map[string]any `json:"checks"`
	}
	if err := json.NewDecoder(w.Body).Decode(&result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	c, _ := result.Checks["etag_cache"].(map[string]any)
	return c
}

func TestHandleHealthDeep_ETagCachePinnedWarnsEveryPoller(t *testing.T) {
	srv := newFullServer(t)
	srv.MarkReady()
	srv.UpdateStatus(minimalPayload())

	restore := github.SetSharedETagCacheStateForTest(4, 10)
	defer restore()

	if c := etagCacheCheck(t, srv); c != nil {
		t.Fatalf("first probe only sets the baseline, got %v", c)
	}
	restore2 := github.SetSharedETagCacheStateForTest(4, 25)
	defer restore2()

	for i := 0; i < 2; i++ {
		c := etagCacheCheck(t, srv)
		if c == nil || c["status"] != "warn" || !strings.Contains(c["detail"].(string), "github.etag_cache_max_entries") {
			t.Fatalf("poller %d: want etag_cache warn, got %v", i, c)
		}
	}
}

func TestHandleHealthDeep_ETagCacheQuietWhenNotEvicting(t *testing.T) {
	srv := newFullServer(t)
	srv.MarkReady()
	srv.UpdateStatus(minimalPayload())

	restore := github.SetSharedETagCacheStateForTest(4, 10)
	defer restore()
	etagCacheCheck(t, srv)
	if c := etagCacheCheck(t, srv); c != nil {
		t.Fatalf("no new evictions: got %v", c)
	}
}
