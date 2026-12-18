package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// Tests for the shared open-issue listing scope (#25075): under
// WithIssueScanScope, dedupe lookups over one repository list it once;
// without a scope every lookup lists again, exactly as before.

// scanScopeServer serves the open-issue listing of org/repo, optionally
// paginated, and counts the listing requests.
type scanScopeServer struct {
	*httptest.Server
	mu    sync.Mutex
	calls int
	pages int // pages per listing; 1 when pagination is off
}

func newScanScopeServer(t *testing.T, org, repo string, pages int) *scanScopeServer {
	t.Helper()
	s := &scanScopeServer{pages: pages}
	mux := http.NewServeMux()
	mux.HandleFunc(fmt.Sprintf("/repos/%s/%s/issues", org, repo), func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Query().Get("state") != "open" {
			http.NotFound(w, r)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.calls++
		page := 1
		fmt.Sscanf(r.URL.Query().Get("page"), "%d", &page)
		if page < s.pages {
			w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?page=%d>; rel="next"`, r.Host, r.URL.Path, page+1))
		}
		w.Header().Set("Content-Type", "application/json")
		// Distinct titles per page so an exact-title match on page 1 does
		// not apply to every lookup.
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"number": 100*page + 1, "title": fmt.Sprintf("existing page %d title A", page), "state": "open"},
			{"number": 100*page + 2, "title": fmt.Sprintf("existing page %d title B", page), "state": "open"},
		})
	})
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func (s *scanScopeServer) listingCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func scanScopePreview(ctx context.Context, c *Client, org, repo, title string) error {
	_, err := c.PreviewIssue(ctx, CreateIssueRequest{
		Repo: org + "/" + repo, Title: title, Body: "preview body for " + title,
		Origin: config.OriginSourceDashboard, ConsolidateOpen: true,
	})
	return err
}

func TestIssueScanScopeListsRepositoryOnce(t *testing.T) {
	org, repo := "testorg", "testrepo"
	srv := newScanScopeServer(t, org, repo, 1)
	c := newTestClient(t, srv.Server, org, []string{repo})

	ctx := WithIssueScanScope(context.Background())
	for _, title := range []string{"[ACMM L2] Add One", "[ACMM L2] Add Two", "[ACMM L2] Add Three"} {
		if err := scanScopePreview(ctx, c, org, repo, title); err != nil {
			t.Fatalf("PreviewIssue(%q): %v", title, err)
		}
	}
	if n := srv.listingCalls(); n != 1 {
		t.Fatalf("3 lookups under one scope listed the repository %d time(s), want 1", n)
	}

	// A fresh scope starts over: the shared listing dies with its context.
	fresh := WithIssueScanScope(context.Background())
	if err := scanScopePreview(fresh, c, org, repo, "[ACMM L2] Add Four"); err != nil {
		t.Fatalf("PreviewIssue under a fresh scope: %v", err)
	}
	if n := srv.listingCalls(); n != 2 {
		t.Fatalf("a fresh scope reused the dead scope's listing: %d call(s), want 2", n)
	}

	// Without a scope, every lookup lists again, exactly as before.
	for _, title := range []string{"[ACMM L2] Add Five", "[ACMM L2] Add Six"} {
		if err := scanScopePreview(context.Background(), c, org, repo, title); err != nil {
			t.Fatalf("PreviewIssue(%q) without a scope: %v", title, err)
		}
	}
	if n := srv.listingCalls(); n != 4 {
		t.Fatalf("lookups without a scope made %d listing call(s), want 4 (one per lookup)", n)
	}
}

// A listing that spans pages is fetched page by page, once per page, and a
// lookup that stops early (exact-title match on page 1) leaves the later
// pages for a lookup that needs them.
func TestIssueScanScopeFetchesEachPageOnce(t *testing.T) {
	org, repo := "testorg", "testrepo"
	srv := newScanScopeServer(t, org, repo, 3)
	c := newTestClient(t, srv.Server, org, []string{repo})

	ctx := WithIssueScanScope(context.Background())
	// No exact match anywhere: the first lookup walks all three pages.
	if err := scanScopePreview(ctx, c, org, repo, "[ACMM L2] Add Nothing"); err != nil {
		t.Fatalf("PreviewIssue(full scan): %v", err)
	}
	if n := srv.listingCalls(); n != 3 {
		t.Fatalf("full scan fetched %d page(s), want 3", n)
	}
	// The second lookup reuses all of them.
	if err := scanScopePreview(ctx, c, org, repo, "[ACMM L2] Add Nothing Else"); err != nil {
		t.Fatalf("PreviewIssue(cached scan): %v", err)
	}
	if n := srv.listingCalls(); n != 3 {
		t.Fatalf("second lookup fetched %d more page(s), want 0 (3 total)", n)
	}

	// A scope whose first lookup matches exactly on page 1 fetches only that
	// page; a second lookup that needs page 2 fetches it then.
	srv2 := newScanScopeServer(t, org, repo, 3)
	c2 := newTestClient(t, srv2.Server, org, []string{repo})
	ctx2 := WithIssueScanScope(context.Background())
	if _, err := c2.PreviewIssue(ctx2, CreateIssueRequest{
		Repo: org + "/" + repo, Title: "existing page 1 title A", Body: "exact twin",
		Origin: config.OriginSourceDashboard, ConsolidateOpen: true,
	}); err != nil {
		t.Fatalf("PreviewIssue(exact match): %v", err)
	}
	if n := srv2.listingCalls(); n != 1 {
		t.Fatalf("exact match on page 1 fetched %d page(s), want 1", n)
	}
	if err := scanScopePreview(ctx2, c2, org, repo, "[ACMM L2] Add Nothing"); err != nil {
		t.Fatalf("PreviewIssue(second lookup): %v", err)
	}
	if n := srv2.listingCalls(); n != 3 {
		t.Fatalf("second lookup fetched to %d page(s) total, want 3", n)
	}
}

// A cached page reports whether a page after IT exists, not whether the
// listing is exhausted: after one lookup walks a listing to its end, a
// second lookup must still walk the cached pages and find a twin sitting
// on a later page (regression: the cached page reported the listing's
// done flag as its own, so the second lookup stopped after page 1 and
// missed the twin while making zero extra calls).
func TestIssueScanScopeCachedPageReportsFurtherPages(t *testing.T) {
	org, repo := "testorg", "testrepo"
	srv := newScanScopeServer(t, org, repo, 3)
	c := newTestClient(t, srv.Server, org, []string{repo})

	ctx := WithIssueScanScope(context.Background())
	// No match anywhere: the first lookup walks all three pages, so the
	// scope caches them and marks the listing exhausted.
	if err := scanScopePreview(ctx, c, org, repo, "[ACMM L2] Add Nothing"); err != nil {
		t.Fatalf("PreviewIssue(full scan): %v", err)
	}
	if n := srv.listingCalls(); n != 3 {
		t.Fatalf("full scan fetched %d page(s), want 3", n)
	}
	// The twin sits on page 2, already cached: the second lookup must reach
	// it and reuse the issue without a single further listing call.
	res, err := c.PreviewIssue(ctx, CreateIssueRequest{
		Repo: org + "/" + repo, Title: "existing page 2 title A", Body: "exact twin",
		Origin: config.OriginSourceDashboard, ConsolidateOpen: true,
	})
	if err != nil {
		t.Fatalf("PreviewIssue(twin on cached page 2): %v", err)
	}
	if !res.AlreadyExisted || res.Number != 201 {
		t.Fatalf("twin on cached page 2: AlreadyExisted=%v Number=%d, want true/201", res.AlreadyExisted, res.Number)
	}
	if n := srv.listingCalls(); n != 3 {
		t.Fatalf("second lookup made %d listing call(s) total, want 3 (every page cached)", n)
	}
}
