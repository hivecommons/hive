package github

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// firstPassPushGrace covers commits pushed together with the PR.
const firstPassPushGrace = 2 * time.Minute

// firstPassRechecksPerPass bounds how many stored first-try results one
// enumeration pass checks again: one or two GitHub calls each, and only while
// the API budget is normal.
const firstPassRechecksPerPass = 10

// errPRCreationUnknown means the check could not run, so the result must not be
// marked as checked.
var errPRCreationUnknown = errors.New("PR creation time unknown")

// fixCommitsWhileReady counts the commits written between the moment the PR
// was first ready and its merge. The review-based counts miss them when they
// came before the first review, for example a repair of failing checks. Merges
// from the base branch and the changelog commits of github-actions are not
// fixes. Author time is used because a rebase keeps it.
func (c *Client) fixCommitsWhileReady(ctx context.Context, pr PullRequest, commits []PRCommit) (int, error) {
	if pr.CreatedAt.IsZero() {
		return 0, errPRCreationUnknown
	}
	count := func(ready time.Time) int {
		n := 0
		for _, commit := range commits {
			if commit.ParentCount > 1 || strings.EqualFold(strings.TrimSuffix(commit.Author, "[bot]"), "github-actions") {
				continue
			}
			if commit.AuthoredAt.After(ready.Add(firstPassPushGrace)) && (pr.MergedAt.IsZero() || !commit.AuthoredAt.After(pr.MergedAt)) {
				n++
			}
		}
		return n
	}
	// Most PRs have no such commit, so they cost no extra GitHub call.
	if count(pr.CreatedAt) == 0 {
		return 0, nil
	}
	ready, err := c.prFirstReadyAt(ctx, pr)
	if err != nil {
		return 0, err
	}
	return count(ready), nil
}

// prFirstReadyAt is when the PR was first ready for review: its creation, or
// the first ready_for_review event of a PR opened as a draft.
func (c *Client) prFirstReadyAt(ctx context.Context, pr PullRequest) (time.Time, error) {
	owner, repo := c.splitRepo(pr.Repo)
	opts := &gh.ListOptions{PerPage: 100}
	for {
		events, resp, err := c.client.Issues.ListIssueEvents(ctx, owner, repo, pr.Number, opts)
		if err != nil {
			return time.Time{}, fmt.Errorf("listing events for %s/%s#%d: %w", owner, repo, pr.Number, err)
		}
		for _, event := range events {
			switch event.GetEvent() {
			case "convert_to_draft":
				// It was opened ready, whatever came later.
				return pr.CreatedAt, nil
			case "ready_for_review":
				return event.GetCreatedAt().Time, nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return pr.CreatedAt, nil
		}
		opts.Page = resp.NextPage
	}
}

// recheckStoredFirstPass applies the rule to results stored before it existed,
// or whose check failed when the PR closed. Only a stored first pass can
// change, so no other PR is read. Each PR is read once; when none is left a
// pass makes no GitHub call.
func (c *Client) recheckStoredFirstPass(ctx context.Context, h *attributedPRHistory, repos []string, now time.Time) {
	ctx = WithPacingClass(ctx, PacingLow)
	checked := map[string]PRReworkStats{}
	for i, pr := range h.firstPassUnchecked(repos, now.Add(-attributedPRBackfillLookback())) {
		if i == firstPassRechecksPerPass || !c.attributedPRBackfillAllowed(ctx) {
			break
		}
		fixes := 0
		commits, err := c.ListPRCommits(ctx, pr.Repo, pr.Number)
		if err == nil {
			fixes, err = c.fixCommitsWhileReady(ctx, pr, commits)
		}
		if err != nil {
			class := classifyAttributedPRBackfillErr(ctx, err)
			if class == attributedPRBackfillErrStop {
				break
			}
			if class == attributedPRBackfillErrTransient {
				continue
			}
			// GitHub does not show this PR any more: keep its result.
		}
		stats := pr.Rework
		stats.FirstPass, stats.FirstPassChecked = fixes == 0, true
		key := ReviewLinkKey(pr.Repo, pr.Number)
		checked[key] = stats
		h.setRework(key, stats, true)
	}
	if len(checked) == 0 {
		return
	}
	// The next upsert copies the cache over the store, so both must agree.
	cache := loadPRReworkCache()
	maps.Copy(cache, checked)
	storePRReworkCache(cache)
}

// firstPassUnchecked lists the stored first-try PRs of repos opened after
// since that the current rule has not checked, newest first.
func (h *attributedPRHistory) firstPassUnchecked(repos []string, since time.Time) []PullRequest {
	want := map[string]bool{}
	for _, repo := range repos {
		want[repo] = true
	}
	h.mu.Lock()
	var out []PullRequest
	for _, rec := range h.file.Records {
		if want[rec.Repo] && !rec.OutsideQueue && rec.closed() && rec.ReworkKnown &&
			rec.Rework.FirstPass && !rec.Rework.FirstPassChecked && rec.CreatedAt.After(since) {
			out = append(out, rec.pullRequest())
		}
	}
	h.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].Number > out[j].Number
	})
	return out
}
