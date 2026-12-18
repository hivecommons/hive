package github

import (
	"context"
	"strings"
	"sync"

	gh "github.com/google/go-github/v72/github"
)

// The read-only batch preview's shared open-issue listing (#25075).
//
// The ACMM gap-issue preview plans a whole batch of criteria against one
// repository, and every criterion's dedupe lookup listed that repository's
// open issues again: up to scanOpenIssuesMaxPages pages each, so a preview
// over the recommended criteria spent 100–200 REST calls on listings that
// cannot differ — the request is read-only and lives seconds. A scope
// fetches each page once and hands it to every lookup sharing the context.
//
// Only raw pages are cached, never a decision: every match (exact title,
// canonical subject, file-set twin, component stream) is computed per lookup
// against the shared pages exactly as it would be against a fresh read, and
// a page a lookup never reaches is never fetched, so an exact-title match
// still stops the scan after page one. Lookups made outside a scope (no
// cache on ctx) always go to GitHub. The scope lives in the context, so it
// dies with the request; write paths must not install one — an issue
// created between two lookups must be visible to the second.

// issueScanScope holds the open-issue pages fetched so far, per repository,
// for every lookup sharing one context.
type issueScanScope struct {
	mu    sync.Mutex
	pages map[string][][]*gh.Issue
	done  map[string]bool
}

type issueScanScopeKey struct{}

// WithIssueScanScope returns a context under which issue dedupe lookups
// (scanOpenIssues) share one open-issue listing per repository. Create one
// per read-only batch request; lookups on any other context are unaffected.
func WithIssueScanScope(ctx context.Context) context.Context {
	return context.WithValue(ctx, issueScanScopeKey{}, &issueScanScope{
		pages: map[string][][]*gh.Issue{}, done: map[string]bool{},
	})
}

func issueScanScopeFrom(ctx context.Context) *issueScanScope {
	if ctx == nil {
		return nil
	}
	scope, _ := ctx.Value(issueScanScopeKey{}).(*issueScanScope)
	return scope
}

// listOpenIssuePage returns page (1-based, opts.ListOptions.Page already set)
// of owner/repo's open issues, and whether a further page exists. A nil
// scope fetches the page straight from GitHub; otherwise the page is fetched
// once and shared with every other lookup under the scope.
func (c *Client) listOpenIssuePage(ctx context.Context, owner, repo string, opts *gh.IssueListByRepoOptions, scope *issueScanScope) ([]*gh.Issue, bool, error) {
	if scope == nil {
		issues, resp, err := c.client.Issues.ListByRepo(ctx, owner, repo, opts)
		if err != nil {
			return nil, false, err
		}
		return issues, resp != nil && resp.NextPage != 0, nil
	}
	return scope.openIssuePage(ctx, c, owner, repo, opts)
}

// openIssuePage serves one page of the shared listing, fetching it when the
// scope has not fetched it yet. Pages are fetched one at a time so a lookup
// that stops early — an exact-title match — leaves the later pages
// unfetched for the next lookup to fetch only if it needs them.
func (s *issueScanScope) openIssuePage(ctx context.Context, c *Client, owner, repo string, opts *gh.IssueListByRepoOptions) ([]*gh.Issue, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.ToLower(owner + "/" + repo)
	if page := opts.ListOptions.Page; page <= len(s.pages[key]) {
		// more means "a page after this one exists": a cached page followed
		// by other cached pages has one even when the listing is exhausted,
		// so done (set by the LAST fetched page) must not speak for it.
		more := page < len(s.pages[key]) || !s.done[key]
		return s.pages[key][page-1], more, nil
	} else if page > len(s.pages[key])+1 {
		// Unreachable from scanOpenIssues, which advances pages one at a
		// time; fetch without caching rather than store a hole.
		issues, resp, err := c.client.Issues.ListByRepo(ctx, owner, repo, opts)
		if err != nil {
			return nil, false, err
		}
		return issues, resp != nil && resp.NextPage != 0, nil
	}
	issues, resp, err := c.client.Issues.ListByRepo(ctx, owner, repo, opts)
	if err != nil {
		return nil, false, err
	}
	more := resp != nil && resp.NextPage != 0
	s.pages[key] = append(s.pages[key], issues)
	s.done[key] = !more
	return issues, more, nil
}
