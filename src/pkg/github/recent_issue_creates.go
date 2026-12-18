package github

import (
	"context"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// The consolidator's memory of the issues it just created (#25187).
//
// Two identical agent requests written seconds apart land in the same
// watcher pass. The first creates its issue; the second's dedupe lookup
// lists the repository's open issues and does not find it — the listing
// lags the create by seconds (GitHub's own replication, or a revalidated
// ETag that still reflects the pre-create listing) — so it creates again.
// Duplicates are filed exactly when they are most likely: a burst of the
// same finding in one pass.
//
// Waiting on GitHub would hold every request in the pass behind a timer
// and still race. Instead the pass remembers what it created, and
// scanOpenIssues treats those issues as the newest entries of the listing,
// so every match (exact title, canonical subject, file-set twin, component
// stream) is computed against them exactly as it would be once the listing
// catches up.
//
// The memory lives in the pass's context (withRecentIssueCreates), not on
// the client: it dies with the pass, so a lookup outside a watcher pass —
// a direct CreateIssue from the reviewer, forge or dashboard — sees only
// the listing, and an issue closed after its pass is never offered as a
// fold target. Entries still age out after recentIssueCreateTTL and the set
// is bounded, so a long pass or a filing storm cannot grow it without limit.

const (
	// recentIssueCreateTTL is how long a created issue is remembered. The
	// observed lag is seconds; minutes leaves ample margin without keeping a
	// second copy of the listing alive.
	recentIssueCreateTTL = 10 * time.Minute
	// recentIssueCreateMax bounds remembered creates per repository; the
	// oldest are dropped first.
	recentIssueCreateMax = 100
)

type recentIssueCreate struct {
	issue *gh.Issue
	at    time.Time
}

// recentIssueCreateSet remembers, per repository, the open issues one
// watcher pass created. The zero value is ready to use.
type recentIssueCreateSet struct {
	mu    sync.Mutex
	byRep map[string][]recentIssueCreate
}

type recentIssueCreatesKey struct{}

// withRecentIssueCreates returns a context whose issue creates are
// remembered for later dedupe lookups under the same context. A context
// that already carries a memory is returned unchanged.
func withRecentIssueCreates(ctx context.Context) context.Context {
	if recentIssueCreatesFrom(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, recentIssueCreatesKey{}, &recentIssueCreateSet{})
}

// recentIssueCreatesFrom returns the context's create memory, or nil when
// the context carries none; a nil set remembers nothing and recalls nothing.
func recentIssueCreatesFrom(ctx context.Context) *recentIssueCreateSet {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(recentIssueCreatesKey{}).(*recentIssueCreateSet)
	return s
}

func recentIssueCreateKey(owner, repo string) string {
	return strings.ToLower(owner + "/" + repo)
}

// add remembers an issue just created in owner/repo.
func (s *recentIssueCreateSet) add(owner, repo string, issue *gh.Issue, now time.Time) {
	if s == nil || issue == nil || issue.GetNumber() == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byRep == nil {
		s.byRep = map[string][]recentIssueCreate{}
	}
	key := recentIssueCreateKey(owner, repo)
	live := s.pruneLocked(key, now)
	live = append(live, recentIssueCreate{issue: issue, at: now})
	if excess := len(live) - recentIssueCreateMax; excess > 0 {
		live = live[excess:]
	}
	s.byRep[key] = live
}

// recent returns the remembered issues for owner/repo, newest first — the
// order the open-issue listing serves — dropping any that aged out.
func (s *recentIssueCreateSet) recent(owner, repo string, now time.Time) []*gh.Issue {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byRep == nil {
		return nil
	}
	live := s.pruneLocked(recentIssueCreateKey(owner, repo), now)
	if len(live) == 0 {
		return nil
	}
	out := make([]*gh.Issue, 0, len(live))
	for i := len(live) - 1; i >= 0; i-- {
		out = append(out, live[i].issue)
	}
	return out
}

// pruneLocked drops aged-out entries for key and returns what remains,
// oldest first. The caller holds s.mu.
func (s *recentIssueCreateSet) pruneLocked(key string, now time.Time) []recentIssueCreate {
	entries := s.byRep[key]
	kept := entries[:0]
	for _, e := range entries {
		if now.Sub(e.at) < recentIssueCreateTTL {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 {
		delete(s.byRep, key)
		return nil
	}
	s.byRep[key] = kept
	return kept
}

// rememberCreatedIssue records a create's result in the context's memory
// (none outside a watcher pass) so the next dedupe lookup in the same pass
// sees it before the listing does. The API response is the
// source of truth; the request fills whatever a sparse response left out
// (title, body, labels, and the filer's login), so the remembered issue
// matches the way the listing will present it.
func (c *Client) rememberCreatedIssue(ctx context.Context, owner, repo string, created *gh.Issue, title, body string, labels []string, now time.Time) {
	set := recentIssueCreatesFrom(ctx)
	if set == nil || created == nil || created.GetNumber() == 0 {
		return
	}
	is := *created
	if is.Title == nil {
		is.Title = gh.Ptr(title)
	}
	if is.Body == nil {
		is.Body = gh.Ptr(body)
	}
	if is.State == nil {
		is.State = gh.Ptr("open")
	}
	if is.User == nil || is.User.GetLogin() == "" {
		if logins := c.hiveBotLogins(); len(logins) > 0 {
			is.User = &gh.User{Login: gh.Ptr(logins[0])}
		}
	}
	if len(is.Labels) == 0 && len(labels) > 0 {
		is.Labels = make([]*gh.Label, 0, len(labels))
		for _, l := range labels {
			is.Labels = append(is.Labels, &gh.Label{Name: gh.Ptr(l)})
		}
	}
	if is.CreatedAt == nil {
		is.CreatedAt = &gh.Timestamp{Time: now}
	}
	set.add(owner, repo, &is, now)
}
