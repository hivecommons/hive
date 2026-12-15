package upstreamwatch

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	// githubPerPage is the page size for every list call (GitHub's maximum).
	githubPerPage = 100
	// maxPRPages bounds the merged-PR scan. PRs come back sorted by
	// updated_at desc, so once a whole page's updated_at falls at or below
	// the watermark we stop early; reaching this ceiling first is reported
	// as a *TruncatedError rather than scanning the upstream forever.
	maxPRPages = 10
	// maxReleasePages bounds the release scan. Releases are listed newest
	// first and stop early the same way; reaching this ceiling first is
	// reported as a *TruncatedError.
	maxReleasePages = 5
	// maxFilePages bounds the per-PR touched-files scan. One PR with more
	// than this many files is almost always a bulk vendor sync a port
	// would ignore anyway; a hard cap keeps a pathological PR from pulling
	// an entire upstream list run into a long request chain.
	maxFilePages = 10
	// maxFilesPerItem caps the number of filenames stored on one Item.
	// The additions/deletions totals still reflect every file reported by
	// the API — this bound is purely about the slice we keep for the
	// classifier downstream.
	maxFilesPerItem = 300
	// maxReleaseCommits bounds how many commits of one release the watch
	// reads and checks for fork origin: the 250 an unpaginated compare
	// returns. Each checked commit costs one commit-to-PR lookup.
	maxReleaseCommits = 250
	// maxCommitPages bounds the commits-source scan of the watched branch.
	// Commits are listed newest first, so reaching this ceiling before the
	// end is reported as a *TruncatedError rather than scanning forever.
	maxCommitPages = 10

	// prStateClosed, prSortUpdated and prDirectionDesc list recently
	// closed PRs newest first so the allOlder early-exit (which compares
	// updated_at against the watermark) is sound.
	prStateClosed   = "closed"
	prSortUpdated   = "updated"
	prDirectionDesc = "desc"
)

// GitHubSource implements Source over the GitHub REST API. It only reads.
type GitHubSource struct {
	client *gh.Client
	// fork is the configured repo (owner/name of this project's fork). Its
	// parent is resolved on first use when cfg.Upstream is empty.
	fork repoRef
	cfg  config.UpstreamWatchRepo
	// upstream is the resolved upstream repo. Set either from cfg.Upstream
	// in the constructor or from the fork's parent on first List call.
	upstream *repoRef
}

type repoRef struct {
	owner string
	repo  string
}

// NewGitHubSource returns a Source for the fork at forkOwner/forkRepo. The
// upstream is taken from cfg.Upstream when present, else resolved from the
// fork's parent on the first call.
func NewGitHubSource(client *gh.Client, forkOwner, forkRepo string, cfg config.UpstreamWatchRepo) *GitHubSource {
	s := &GitHubSource{
		client: client,
		fork:   repoRef{owner: forkOwner, repo: forkRepo},
		cfg:    cfg,
	}
	if o, r, ok := SplitRepo(cfg.Upstream); ok {
		s.upstream = &repoRef{owner: o, repo: r}
	}
	return s
}

// SplitRepo splits "owner/name" into its halves.
func SplitRepo(full string) (owner, repo string, ok bool) {
	owner, repo, ok = strings.Cut(strings.TrimSpace(full), "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", false
	}
	return owner, repo, true
}

// List implements Source.
func (s *GitHubSource) List(ctx context.Context, since time.Time) ([]Item, error) {
	up, err := s.resolveUpstream(ctx)
	if err != nil {
		return nil, err
	}
	var items []Item
	if s.wantsSource(config.UpstreamSourcePRs) {
		prs, err := s.mergedPRs(ctx, up, since)
		if err != nil {
			return nil, err
		}
		items = append(items, prs...)
	}
	if s.wantsSource(config.UpstreamSourceReleases) {
		rels, err := s.releases(ctx, up, since)
		if err != nil {
			return nil, err
		}
		items = append(items, rels...)
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].Timestamp.Before(items[j].Timestamp)
	})
	return items, nil
}

// Upstream returns the resolved upstream as "owner/name", resolving the fork
// parent on first use exactly as List does.
func (s *GitHubSource) Upstream(ctx context.Context) (string, error) {
	up, err := s.resolveUpstream(ctx)
	if err != nil {
		return "", err
	}
	return up.owner + "/" + up.repo, nil
}

// ForkPoint implements Source: it compares the upstream's default branch
// with the fork's and returns the merge-base commit's committer date (the
// author date when GitHub reports no committer date).
func (s *GitHubSource) ForkPoint(ctx context.Context) (time.Time, error) {
	up, err := s.resolveUpstream(ctx)
	if err != nil {
		return time.Time{}, err
	}
	upBranch, err := s.defaultBranch(ctx, up)
	if err != nil {
		return time.Time{}, err
	}
	forkBranch, err := s.defaultBranch(ctx, s.fork)
	if err != nil {
		return time.Time{}, err
	}
	head := s.fork.owner + ":" + forkBranch
	cmp, _, err := s.client.Repositories.CompareCommits(ctx, up.owner, up.repo, upBranch, head, &gh.ListOptions{PerPage: 1})
	if err != nil {
		return time.Time{}, fmt.Errorf("compare %s/%s %s...%s: %w", up.owner, up.repo, upBranch, head, err)
	}
	base := cmp.GetMergeBaseCommit()
	if base.GetSHA() == "" {
		return time.Time{}, fmt.Errorf("compare %s/%s %s...%s: GitHub returned no merge base", up.owner, up.repo, upBranch, head)
	}
	at := base.GetCommit().GetCommitter().GetDate().Time
	if at.IsZero() {
		at = base.GetCommit().GetAuthor().GetDate().Time
	}
	if at.IsZero() {
		return time.Time{}, fmt.Errorf("compare %s/%s %s...%s: merge base %s has no commit date", up.owner, up.repo, upBranch, head, base.GetSHA())
	}
	return at, nil
}

// defaultBranch returns the default branch of r.
func (s *GitHubSource) defaultBranch(ctx context.Context, r repoRef) (string, error) {
	repo, _, err := s.client.Repositories.Get(ctx, r.owner, r.repo)
	if err != nil {
		return "", fmt.Errorf("read default branch of %s/%s: %w", r.owner, r.repo, err)
	}
	branch := repo.GetDefaultBranch()
	if branch == "" {
		return "", fmt.Errorf("read default branch of %s/%s: GitHub returned none", r.owner, r.repo)
	}
	return branch, nil
}

// resolveUpstream returns the upstream owner/name, falling back to the fork
// parent when cfg.Upstream was empty. An explicit cfg.Upstream always wins.
func (s *GitHubSource) resolveUpstream(ctx context.Context) (repoRef, error) {
	if s.upstream != nil {
		return *s.upstream, nil
	}
	repo, _, err := s.client.Repositories.Get(ctx, s.fork.owner, s.fork.repo)
	if err != nil {
		return repoRef{}, fmt.Errorf("resolve upstream for %s/%s: %w", s.fork.owner, s.fork.repo, err)
	}
	parent := repo.GetParent()
	if parent == nil {
		return repoRef{}, fmt.Errorf("resolve upstream for %s/%s: repo has no parent (not a fork)", s.fork.owner, s.fork.repo)
	}
	o, r, ok := SplitRepo(parent.GetFullName())
	if !ok {
		return repoRef{}, fmt.Errorf("resolve upstream for %s/%s: parent full_name %q is not owner/repo", s.fork.owner, s.fork.repo, parent.GetFullName())
	}
	ref := repoRef{owner: o, repo: r}
	s.upstream = &ref
	return ref, nil
}

// wantsSource reports whether name is enabled. An empty cfg.Sources enables
// releases and prs, matching config.applyUpstreamWatchDefaults; commits is
// opt-in.
func (s *GitHubSource) wantsSource(name string) bool {
	return s.cfg.WantsSource(name)
}

// ResolveBranch implements CommitListSource. An empty branch means the
// upstream's default branch, resolved on use.
func (s *GitHubSource) ResolveBranch(ctx context.Context, branch string) (string, error) {
	if b := strings.TrimSpace(branch); b != "" {
		return b, nil
	}
	up, err := s.resolveUpstream(ctx)
	if err != nil {
		return "", err
	}
	return s.defaultBranch(ctx, up)
}

// ListBranchCommits implements CommitListSource. It lists the upstream
// branch's commits after since, oldest first, and marks the ones the watch
// must not surface: commits whose merged pull request the prs source handles
// (when prs is enabled and the PR passes pr_labels), and commits that reached
// the upstream through a pull request opened from the watching fork.
func (s *GitHubSource) ListBranchCommits(ctx context.Context, branch string, since time.Time) (BranchListing, error) {
	up, err := s.resolveUpstream(ctx)
	if err != nil {
		return BranchListing{}, err
	}
	branch = strings.TrimSpace(branch)
	if branch == "" {
		if branch, err = s.defaultBranch(ctx, up); err != nil {
			return BranchListing{}, err
		}
	}
	opts := &gh.CommitsListOptions{
		SHA:         branch,
		Since:       since,
		ListOptions: gh.ListOptions{PerPage: githubPerPage},
	}
	var raw []*gh.RepositoryCommit
	for page := 0; ; page++ {
		if err := ctx.Err(); err != nil {
			return BranchListing{}, err
		}
		commits, resp, err := s.client.Repositories.ListCommits(ctx, up.owner, up.repo, opts)
		if err != nil {
			return BranchListing{}, fmt.Errorf("list commits on %s/%s@%s: %w", up.owner, up.repo, branch, err)
		}
		raw = append(raw, commits...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		if page+1 >= maxCommitPages {
			return BranchListing{}, &TruncatedError{Kind: KindCommit, Limit: maxCommitPages * githubPerPage, Since: since, Branch: branch}
		}
		opts.Page = resp.NextPage
	}
	sort.SliceStable(raw, func(i, j int) bool {
		return commitTimestamp(raw[i]).Before(commitTimestamp(raw[j]))
	})
	out := BranchListing{Branch: branch, Commits: make([]BranchCommit, 0, len(raw))}
	for _, rc := range raw {
		if err := ctx.Err(); err != nil {
			return BranchListing{}, err
		}
		if rc == nil || rc.GetSHA() == "" {
			continue
		}
		commit := BranchCommit{
			SHA:       rc.GetSHA(),
			Subject:   commitSubject(rc),
			Timestamp: commitTimestamp(rc),
			HTMLURL:   rc.GetHTMLURL(),
		}
		if skip, err := s.commitSkip(ctx, up, rc.GetSHA()); err != nil {
			return BranchListing{}, err
		} else if skip != "" {
			commit.Skip = skip
			out.Commits = append(out.Commits, commit)
			continue
		}
		files, err := s.commitFiles(ctx, up, rc.GetSHA())
		if err != nil {
			return BranchListing{}, err
		}
		commit.Files = files
		out.Commits = append(out.Commits, commit)
	}
	return out, nil
}

// commitSkip returns why the watch must not surface sha, or "" when it must.
// A merged pull request from the watching fork always excludes the commit;
// a merged pull request the prs source handles excludes it too, provided the
// PR passes the configured pr_labels filter.
func (s *GitHubSource) commitSkip(ctx context.Context, up repoRef, sha string) (string, error) {
	prs, _, err := s.client.PullRequests.ListPullRequestsWithCommit(ctx, up.owner, up.repo, sha, &gh.ListOptions{PerPage: githubPerPage})
	if err != nil {
		return "", fmt.Errorf("list pull requests for %s/%s@%s: %w", up.owner, up.repo, sha, err)
	}
	prsEnabled := s.wantsSource(config.UpstreamSourcePRs)
	labelFilter := labelSet(s.cfg.PRLabels)
	for _, pr := range prs {
		if pr == nil || pr.MergedAt == nil {
			continue
		}
		if s.fromFork(pr) {
			return "merged pull request came from the watching fork", nil
		}
		if prsEnabled && (labelFilter == nil || anyLabel(labelNames(pr.Labels), labelFilter)) {
			return "merged pull request handled by the prs source", nil
		}
	}
	return "", nil
}

// commitFiles returns the files sha touched, bounded by maxFilesPerItem.
func (s *GitHubSource) commitFiles(ctx context.Context, up repoRef, sha string) ([]string, error) {
	rc, _, err := s.client.Repositories.GetCommit(ctx, up.owner, up.repo, sha, nil)
	if err != nil {
		return nil, fmt.Errorf("get %s/%s commit %s: %w", up.owner, up.repo, sha, err)
	}
	var files []string
	for _, f := range rc.Files {
		if f == nil {
			continue
		}
		if name := f.GetFilename(); name != "" && len(files) < maxFilesPerItem {
			files = append(files, name)
		}
	}
	return files, nil
}

// ForkContains implements CommitListSource: it compares the upstream commit
// (the base) with the fork's default branch (the head, in a fork of that
// base) and reports whether the fork branch is ahead of or identical to the
// commit, which means it carries it.
func (s *GitHubSource) ForkContains(ctx context.Context, sha string) (bool, error) {
	sha = strings.TrimSpace(sha)
	if sha == "" {
		return false, nil
	}
	up, err := s.resolveUpstream(ctx)
	if err != nil {
		return false, err
	}
	forkBranch, err := s.defaultBranch(ctx, s.fork)
	if err != nil {
		return false, err
	}
	head := s.fork.owner + ":" + forkBranch
	cmp, resp, err := s.client.Repositories.CompareCommits(ctx, up.owner, up.repo, sha, head, &gh.ListOptions{PerPage: 1})
	if err != nil {
		if resp != nil && (resp.StatusCode == 404 || resp.StatusCode == 422) {
			return false, nil
		}
		return false, fmt.Errorf("compare %s/%s %s...%s: %w", up.owner, up.repo, sha, head, err)
	}
	switch cmp.GetStatus() {
	case "ahead", "identical":
		return true, nil
	default:
		return false, nil
	}
}

// commitTimestamp is the committer date GitHub orders and filters commits by,
// falling back to the author date.
func commitTimestamp(rc *gh.RepositoryCommit) time.Time {
	if rc == nil {
		return time.Time{}
	}
	if at := rc.GetCommit().GetCommitter().GetDate().Time; !at.IsZero() {
		return at
	}
	return rc.GetCommit().GetAuthor().GetDate().Time
}

func commitSubject(rc *gh.RepositoryCommit) string {
	subject, _, _ := strings.Cut(rc.GetCommit().GetMessage(), "\n")
	return strings.TrimSpace(subject)
}

// mergedPRs lists upstream PRs merged after since, filtered by the configured
// pr_labels. It walks pages of closed PRs sorted by updated_at desc and stops
// when a whole page is older than the watermark. Reaching maxPRPages before
// that returns a *TruncatedError, and the touched-files lookups are only made
// once the listing is known to be complete.
func (s *GitHubSource) mergedPRs(ctx context.Context, up repoRef, since time.Time) ([]Item, error) {
	labelFilter := labelSet(s.cfg.PRLabels)
	opts := &gh.PullRequestListOptions{
		State:       prStateClosed,
		Sort:        prSortUpdated,
		Direction:   prDirectionDesc,
		ListOptions: gh.ListOptions{PerPage: githubPerPage},
	}
	var kept []*gh.PullRequest
	for page := 0; ; page++ {
		prs, resp, err := s.client.PullRequests.List(ctx, up.owner, up.repo, opts)
		if err != nil {
			return nil, fmt.Errorf("list merged PRs for %s/%s: %w", up.owner, up.repo, err)
		}
		allOlder := len(prs) > 0
		for _, pr := range prs {
			if pr == nil {
				continue
			}
			if pr.GetUpdatedAt().Time.After(since) {
				allOlder = false
			}
			if pr.MergedAt == nil {
				continue
			}
			if !pr.GetMergedAt().Time.After(since) {
				continue
			}
			if s.fromFork(pr) {
				continue
			}
			labels := labelNames(pr.Labels)
			if labelFilter != nil && !anyLabel(labels, labelFilter) {
				continue
			}
			kept = append(kept, pr)
		}
		if resp == nil || resp.NextPage == 0 || allOlder {
			break
		}
		if page+1 >= maxPRPages {
			return nil, &TruncatedError{Kind: KindPR, Limit: maxPRPages * githubPerPage, Since: since}
		}
		opts.Page = resp.NextPage
	}
	out := make([]Item, 0, len(kept))
	for _, pr := range kept {
		files, adds, dels, err := s.prFiles(ctx, up, pr.GetNumber())
		if err != nil {
			return nil, err
		}
		out = append(out, Item{
			Kind:           KindPR,
			Ref:            formatPRRef(pr.GetNumber()),
			Title:          pr.GetTitle(),
			Body:           pr.GetBody(),
			HTMLURL:        pr.GetHTMLURL(),
			Timestamp:      pr.GetMergedAt().Time,
			Labels:         labelNames(pr.Labels),
			Files:          files,
			Additions:      adds,
			Deletions:      dels,
			MergeCommitSHA: pr.GetMergeCommitSHA(),
		})
	}
	return out, nil
}

// fromFork reports whether pr was opened from the watching fork itself, so
// the fork already has the change and must not be asked to port it back.
func (s *GitHubSource) fromFork(pr *gh.PullRequest) bool {
	head := pr.GetHead().GetRepo().GetFullName()
	return strings.EqualFold(head, s.fork.owner+"/"+s.fork.repo)
}

// prFiles lists one PR's touched files and sums its line changes. The
// filename slice is bounded by maxFilesPerItem; the additions/deletions
// counts cover every file the API reported.
func (s *GitHubSource) prFiles(ctx context.Context, up repoRef, number int) ([]string, int, int, error) {
	opts := &gh.ListOptions{PerPage: githubPerPage}
	var files []string
	adds, dels := 0, 0
	for page := 0; page < maxFilePages; page++ {
		batch, resp, err := s.client.PullRequests.ListFiles(ctx, up.owner, up.repo, number, opts)
		if err != nil {
			return nil, 0, 0, fmt.Errorf("list files for %s/%s#%d: %w", up.owner, up.repo, number, err)
		}
		for _, f := range batch {
			if f == nil {
				continue
			}
			if name := f.GetFilename(); name != "" && len(files) < maxFilesPerItem {
				files = append(files, name)
			}
			adds += f.GetAdditions()
			dels += f.GetDeletions()
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return files, adds, dels, nil
}

// releases lists upstream releases published after since. Drafts are
// skipped: a draft is not something a fork can port. GitHub lists releases
// newest first, so the walk stops once a whole page was both created and
// published at or before the watermark; reaching maxReleasePages before that
// returns a *TruncatedError.
func (s *GitHubSource) releases(ctx context.Context, up repoRef, since time.Time) ([]Item, error) {
	opts := &gh.ListOptions{PerPage: githubPerPage}
	var out []Item
	// published holds every non-draft published release seen. GitHub orders
	// the list by tag creation, not publish time, so it is sorted by
	// publish time below before each release looks for the one before it.
	type pubRelease struct {
		tag string
		at  time.Time
	}
	var published []pubRelease
	for page := 0; ; page++ {
		rels, resp, err := s.client.Repositories.ListReleases(ctx, up.owner, up.repo, opts)
		if err != nil {
			return nil, fmt.Errorf("list releases for %s/%s: %w", up.owner, up.repo, err)
		}
		allOlder := len(rels) > 0
		for _, rel := range rels {
			if rel == nil {
				continue
			}
			if rel.GetCreatedAt().Time.After(since) || rel.GetPublishedAt().Time.After(since) {
				allOlder = false
			}
			if rel.GetDraft() || rel.PublishedAt == nil {
				continue
			}
			publishedAt := rel.GetPublishedAt().Time
			published = append(published, pubRelease{tag: rel.GetTagName(), at: publishedAt})
			if !publishedAt.After(since) {
				continue
			}
			title := rel.GetName()
			if title == "" {
				title = rel.GetTagName()
			}
			out = append(out, Item{
				Kind:      KindRelease,
				Ref:       "release:" + rel.GetTagName(),
				Title:     title,
				Body:      rel.GetBody(),
				HTMLURL:   rel.GetHTMLURL(),
				Timestamp: publishedAt,
			})
		}
		if resp == nil || resp.NextPage == 0 || allOlder {
			break
		}
		if page+1 >= maxReleasePages {
			return nil, &TruncatedError{Kind: KindRelease, Limit: maxReleasePages * githubPerPage, Since: since}
		}
		opts.Page = resp.NextPage
	}
	sort.SliceStable(published, func(i, j int) bool {
		if !published[i].at.Equal(published[j].at) {
			return published[i].at.After(published[j].at)
		}
		return published[i].tag > published[j].tag
	})
	for i := range out {
		tag := strings.TrimPrefix(out[i].Ref, "release:")
		for at, p := range published {
			if p.tag != tag {
				continue
			}
			if at+1 < len(published) { // else the oldest release seen: nothing to compare against
				s.releaseCommits(ctx, up, published[at+1].tag, tag, &out[i])
			}
			break
		}
	}
	return out, nil
}

// releaseCommits fills item's commit list with the upstream commits between
// prevTag and tag, leaving out those whose upstream pull request came from
// the watching fork, which already has them (hivecommons/hive#22490, the
// release counterpart of the fromFork PR check). Any lookup failure leaves
// the list nil, so the release is filed as before rather than with a list
// that may still name the fork's own changes.
func (s *GitHubSource) releaseCommits(ctx context.Context, up repoRef, prevTag, tag string, item *Item) {
	if prevTag == "" || tag == "" {
		return
	}
	cmp, _, err := s.client.Repositories.CompareCommits(ctx, up.owner, up.repo, prevTag, tag, nil)
	if err != nil || cmp == nil {
		return
	}
	commits := cmp.Commits
	truncated := cmp.GetTotalCommits() > len(commits)
	if len(commits) > maxReleaseCommits {
		commits, truncated = commits[:maxReleaseCommits], true
	}
	kept := []ReleaseCommit{}
	dropped := 0
	for _, c := range commits {
		sha := c.GetSHA()
		if sha == "" {
			continue
		}
		fork, err := s.commitFromFork(ctx, up, sha)
		if err != nil {
			return
		}
		if fork {
			dropped++
			continue
		}
		subject, _, _ := strings.Cut(c.GetCommit().GetMessage(), "\n")
		kept = append(kept, ReleaseCommit{SHA: sha, Subject: strings.TrimSpace(subject)})
	}
	item.Commits = kept
	item.ForkOriginCommits = dropped
	item.CommitsTruncated = truncated
}

// commitFromFork reports whether sha reached the upstream through a merged
// upstream pull request opened from the watching fork.
func (s *GitHubSource) commitFromFork(ctx context.Context, up repoRef, sha string) (bool, error) {
	prs, _, err := s.client.PullRequests.ListPullRequestsWithCommit(ctx, up.owner, up.repo, sha, &gh.ListOptions{PerPage: githubPerPage})
	if err != nil {
		return false, fmt.Errorf("list pull requests for %s/%s@%s: %w", up.owner, up.repo, sha, err)
	}
	for _, pr := range prs {
		if pr != nil && pr.MergedAt != nil && s.fromFork(pr) {
			return true, nil
		}
	}
	return false, nil
}

func formatPRRef(number int) string { return fmt.Sprintf("upstream#%d", number) }

func labelSet(labels []string) map[string]bool {
	if len(labels) == 0 {
		return nil
	}
	out := make(map[string]bool, len(labels))
	for _, l := range labels {
		if l = strings.TrimSpace(l); l != "" {
			out[strings.ToLower(l)] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func labelNames(labels []*gh.Label) []string {
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		if l == nil {
			continue
		}
		if n := l.GetName(); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func anyLabel(have []string, want map[string]bool) bool {
	for _, l := range have {
		if want[strings.ToLower(l)] {
			return true
		}
	}
	return false
}
