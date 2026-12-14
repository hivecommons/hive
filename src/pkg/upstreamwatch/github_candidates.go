package upstreamwatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

const (
	// searchLag keeps the merged-PR search window this far behind now,
	// because the search index trails a merge by a little.
	searchLag = 15 * time.Minute
	// searchResultCap is the most results GitHub search returns for one
	// query; a wider window is halved until it fits.
	searchResultCap = 1000
	// maxWindowHalvings bounds the window halving.
	maxWindowHalvings = 20
	// searchTimeLayout is the date-time form GitHub search accepts in a
	// range qualifier.
	searchTimeLayout = "2006-01-02T15:04:05+00:00"
	// maxOriginPRPages bounds the scan of recently updated upstream PRs
	// for ones opened from the fork.
	maxOriginPRPages = 3
	// maxOriginPRFiles bounds how many of those PRs have their files read
	// for patch-id matching.
	maxOriginPRFiles = 30
)

// errUncheckablePath is returned for a path the contents API refuses to read.
var errUncheckablePath = errors.New("path cannot be read through the GitHub contents API")

// MergedForkPRs implements CandidateSource. It searches the fork's PRs merged
// from since up to a little before now, halving the window while it holds
// more PRs than one search can return.
func (s *GitHubSource) MergedForkPRs(ctx context.Context, since time.Time) (MergedListing, error) {
	since = since.UTC().Truncate(time.Second)
	until := time.Now().UTC().Add(-searchLag).Truncate(time.Second)
	if !until.After(since) {
		return MergedListing{Through: since}, nil
	}
	fork := s.fork.owner + "/" + s.fork.repo
	for range maxWindowHalvings {
		query := fmt.Sprintf("repo:%s is:pr is:merged merged:%s..%s", fork, since.Format(searchTimeLayout), until.Format(searchTimeLayout))
		prs, total, err := s.searchMerged(ctx, query)
		if err != nil {
			return MergedListing{}, err
		}
		if total <= searchResultCap {
			sort.SliceStable(prs, func(i, j int) bool {
				if prs[i].MergedAt.Equal(prs[j].MergedAt) {
					return prs[i].Number < prs[j].Number
				}
				return prs[i].MergedAt.Before(prs[j].MergedAt)
			})
			return MergedListing{PRs: prs, Through: until}, nil
		}
		half := until.Sub(since) / 2
		if half < time.Second {
			break
		}
		until = since.Add(half).Truncate(time.Second)
	}
	return MergedListing{}, &TruncatedError{Kind: KindPR, Limit: searchResultCap, Since: since}
}

// searchMerged runs one merged-PR search and returns its PRs and the total
// GitHub reports. When the total is over searchResultCap only the first page
// is read: the caller narrows the window and searches again.
func (s *GitHubSource) searchMerged(ctx context.Context, query string) ([]ForkPR, int, error) {
	opts := &gh.SearchOptions{ListOptions: gh.ListOptions{PerPage: githubPerPage}}
	var out []ForkPR
	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		res, resp, err := s.client.Search.Issues(ctx, query, opts)
		if err != nil {
			return nil, 0, fmt.Errorf("search %q: %w", query, err)
		}
		if res.GetIncompleteResults() {
			return nil, 0, fmt.Errorf("search %q: GitHub returned incomplete results", query)
		}
		total := res.GetTotal()
		if total > searchResultCap {
			return nil, total, nil
		}
		for _, is := range res.Issues {
			if is == nil || is.PullRequestLinks == nil {
				continue
			}
			merged := is.GetPullRequestLinks().GetMergedAt().Time
			if merged.IsZero() {
				merged = is.GetClosedAt().Time
			}
			out = append(out, ForkPR{
				Number:   is.GetNumber(),
				Title:    is.GetTitle(),
				URL:      is.GetHTMLURL(),
				Body:     is.GetBody(),
				Author:   is.GetUser().GetLogin(),
				Labels:   labelNames(is.Labels),
				MergedAt: merged.UTC(),
			})
		}
		if resp == nil || resp.NextPage == 0 {
			return out, total, nil
		}
		opts.Page = resp.NextPage
	}
}

// ForkPRFiles implements CandidateSource.
func (s *GitHubSource) ForkPRFiles(ctx context.Context, number int) ([]ChangedFile, error) {
	return s.listPRFiles(ctx, s.fork, number)
}

// listPRFiles lists one PR's files with their patches.
func (s *GitHubSource) listPRFiles(ctx context.Context, r repoRef, number int) ([]ChangedFile, error) {
	opts := &gh.ListOptions{PerPage: githubPerPage}
	var out []ChangedFile
	for page := 0; page < maxFilePages; page++ {
		batch, resp, err := s.client.PullRequests.ListFiles(ctx, r.owner, r.repo, number, opts)
		if err != nil {
			return nil, fmt.Errorf("list files for %s/%s#%d: %w", r.owner, r.repo, number, err)
		}
		for _, f := range batch {
			if f == nil || f.GetFilename() == "" {
				continue
			}
			out = append(out, ChangedFile{
				Path:         f.GetFilename(),
				PreviousPath: f.GetPreviousFilename(),
				Status:       f.GetStatus(),
				Patch:        f.GetPatch(),
				Changes:      f.GetChanges(),
				SHA:          f.GetSHA(),
			})
		}
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
	return nil, fmt.Errorf("list files for %s/%s#%d: more than %d files", r.owner, r.repo, number, maxFilePages*githubPerPage)
}

// UpstreamHead implements CandidateSource.
func (s *GitHubSource) UpstreamHead(ctx context.Context) (UpstreamHead, error) {
	up, err := s.resolveUpstream(ctx)
	if err != nil {
		return UpstreamHead{}, err
	}
	branch, err := s.defaultBranch(ctx, up)
	if err != nil {
		return UpstreamHead{}, err
	}
	sha, _, err := s.client.Repositories.GetCommitSHA1(ctx, up.owner, up.repo, branch, "")
	if err != nil {
		return UpstreamHead{}, fmt.Errorf("read head of %s/%s@%s: %w", up.owner, up.repo, branch, err)
	}
	return UpstreamHead{Branch: branch, SHA: sha}, nil
}

// UpstreamFile implements CandidateSource. A directory at path counts as
// present with no content; a file over the contents API's 1 MB inline limit
// is read as a raw blob.
func (s *GitHubSource) UpstreamFile(ctx context.Context, sha, path string) (string, bool, error) {
	up, err := s.resolveUpstream(ctx)
	if err != nil {
		return "", false, err
	}
	fc, dir, resp, err := s.client.Repositories.GetContents(ctx, up.owner, up.repo, path, &gh.RepositoryContentGetOptions{Ref: sha})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return "", false, nil
		}
		if errors.Is(err, gh.ErrPathForbidden) {
			return "", false, fmt.Errorf("%s: %w", path, errUncheckablePath)
		}
		return "", false, fmt.Errorf("read %s/%s:%s@%s: %w", up.owner, up.repo, path, shortSHA(sha), err)
	}
	if fc == nil {
		return "", dir != nil, nil
	}
	if fc.GetEncoding() == "none" && fc.GetSHA() != "" {
		raw, _, err := s.client.Git.GetBlobRaw(ctx, up.owner, up.repo, fc.GetSHA())
		if err != nil {
			return "", false, fmt.Errorf("read blob %s of %s/%s:%s: %w", shortSHA(fc.GetSHA()), up.owner, up.repo, path, err)
		}
		return string(raw), true, nil
	}
	content, err := fc.GetContent()
	if err != nil {
		return "", false, fmt.Errorf("decode %s/%s:%s@%s: %w", up.owner, up.repo, path, shortSHA(sha), err)
	}
	return content, true, nil
}

// ForkOriginPRs implements CandidateSource. It reads recently updated
// upstream PRs and keeps the open or merged ones that come from the fork or
// name it in their title or body. The files of the ones from the fork are
// read for patch-id matching.
func (s *GitHubSource) ForkOriginPRs(ctx context.Context) ([]UpstreamPR, error) {
	up, err := s.resolveUpstream(ctx)
	if err != nil {
		return nil, err
	}
	fork := strings.ToLower(s.fork.owner + "/" + s.fork.repo)
	opts := &gh.PullRequestListOptions{
		State:       "all",
		Sort:        prSortUpdated,
		Direction:   prDirectionDesc,
		ListOptions: gh.ListOptions{PerPage: githubPerPage},
	}
	var out []UpstreamPR
	withFiles := 0
	for page := 0; page < maxOriginPRPages; page++ {
		prs, resp, err := s.client.PullRequests.List(ctx, up.owner, up.repo, opts)
		if err != nil {
			return nil, fmt.Errorf("list pull requests for %s/%s: %w", up.owner, up.repo, err)
		}
		for _, pr := range prs {
			if pr == nil {
				continue
			}
			merged := pr.MergedAt != nil
			if !merged && pr.GetState() != "open" {
				continue
			}
			fromFork := s.fromFork(pr)
			if !fromFork && !strings.Contains(strings.ToLower(pr.GetTitle()+"\n"+pr.GetBody()), fork) {
				continue
			}
			u := UpstreamPR{Number: pr.GetNumber(), Title: pr.GetTitle(), Body: pr.GetBody(), Merged: merged}
			if fromFork && withFiles < maxOriginPRFiles {
				withFiles++
				files, err := s.listPRFiles(ctx, up, pr.GetNumber())
				if err != nil {
					return nil, err
				}
				u.Files = files
			}
			out = append(out, u)
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return out, nil
}

// GitHubCandidateLabeler implements CandidateLabeler on the fork's own PRs.
// It is built for the fork repo only; nothing it does reaches the upstream.
type GitHubCandidateLabeler struct {
	client *gh.Client
	owner  string
	repo   string
}

// NewGitHubCandidateLabeler returns a labeler for PRs of owner/repo.
func NewGitHubCandidateLabeler(client *gh.Client, owner, repo string) *GitHubCandidateLabeler {
	return &GitHubCandidateLabeler{client: client, owner: owner, repo: repo}
}

// AddLabel implements CandidateLabeler.
func (l *GitHubCandidateLabeler) AddLabel(ctx context.Context, number int, label string) error {
	if _, _, err := l.client.Issues.AddLabelsToIssue(ctx, l.owner, l.repo, number, []string{label}); err != nil { // writeback:solicited the operator opted this fork into upstream_watch candidates; the hive's own merged fork PR
		return fmt.Errorf("label %s/%s#%d: %w", l.owner, l.repo, number, err)
	}
	return nil
}

// RemoveLabel implements CandidateLabeler. A label already gone is not an
// error.
func (l *GitHubCandidateLabeler) RemoveLabel(ctx context.Context, number int, label string) error {
	resp, err := l.client.Issues.RemoveLabelForIssue(ctx, l.owner, l.repo, number, label) // writeback:solicited the operator opted this fork into upstream_watch candidates; the hive's own merged fork PR
	if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
		return fmt.Errorf("unlabel %s/%s#%d: %w", l.owner, l.repo, number, err)
	}
	return nil
}

// Comment implements CandidateLabeler.
func (l *GitHubCandidateLabeler) Comment(ctx context.Context, number int, body string) error {
	if _, _, err := l.client.Issues.CreateComment(ctx, l.owner, l.repo, number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil { // writeback:solicited the operator opted this fork into upstream_watch candidates; the hive's own merged fork PR
		return fmt.Errorf("comment on %s/%s#%d: %w", l.owner, l.repo, number, err)
	}
	return nil
}
