package upstreamwatch

import (
	"context"
	"fmt"
	"time"
)

// ItemKind labels an upstream candidate as either a merged pull request or a
// published release.
type ItemKind string

const (
	// KindPR is a pull request merged on the upstream after the watermark.
	KindPR ItemKind = "pr"
	// KindRelease is a non-draft release published on the upstream after the
	// watermark.
	KindRelease ItemKind = "release"
	// KindCommit is one commit on the watched upstream branch that did not
	// arrive as a merged pull request. It is used by the presence check; the
	// commits source lists them through CommitListSource.
	KindCommit ItemKind = "commit"
)

// RefPR is the stable upstream reference for a merged PR candidate; the
// number is substituted at use. It matches the dedupe key the hub-side
// pieces (hivecommons/hive#9999, #10000) will store.
func RefPR(number int) string { return formatPRRef(number) }

// RefRelease is the stable upstream reference for a release candidate.
func RefRelease(tag string) string { return "release:" + tag }

// RefCommits is the stable upstream reference for one watched branch's
// rolling sync issue.
func RefCommits(branch string) string { return "commits:" + branch }

// BranchCommit is one upstream commit the commits source listed on the
// watched branch. Commits the watch must not surface are returned with Skip
// set to the reason, so the caller can still advance its watermark over
// them.
type BranchCommit struct {
	// SHA is the full upstream commit SHA.
	SHA string
	// Subject is the first line of the commit message.
	Subject string
	// Timestamp is the committer date (the author date when GitHub reports
	// none), the value the commits watermark follows.
	Timestamp time.Time
	// HTMLURL points at the commit on GitHub.
	HTMLURL string
	// Files are the files the commit touched; empty for a skipped commit.
	Files []string
	// Skip is why the commit needs no sync issue entry: it reached the
	// upstream through a merged pull request the prs source handles, or
	// through a pull request opened from the watching fork.
	Skip string
}

// BranchListing is one commits-source listing together with the resolved
// branch name (the upstream's default when the configuration named none).
type BranchListing struct {
	Branch  string
	Commits []BranchCommit
}

// CommitListSource is the commits half of a source: the read-only view of one
// upstream branch plus the ancestry probe the rolling sync issue uses to close
// itself once the fork carries the listed range. A GitHub-backed
// implementation is GitHubSource; tests substitute a fake.
type CommitListSource interface {
	// ResolveBranch returns the upstream branch to watch: branch when it is
	// non-empty, else the upstream's default branch.
	ResolveBranch(ctx context.Context, branch string) (string, error)
	// ListBranchCommits returns the commits on branch after since, oldest
	// first. Commits the watch must not list carry Skip.
	ListBranchCommits(ctx context.Context, branch string, since time.Time) (BranchListing, error)
	// ForkContains reports whether the fork's default branch already
	// contains sha (shared ancestry). A cherry-pick is not detected here;
	// the presence check covers that.
	ForkContains(ctx context.Context, sha string) (bool, error)
}

// Item is one upstream candidate: everything downstream classification and
// applicability need, with no judgement applied yet.
type Item struct {
	// Kind is KindPR or KindRelease.
	Kind ItemKind
	// Ref is the dedupe key: "upstream#<pr>" or "release:<tag>".
	Ref string
	// Title is the PR or release title as it appears upstream.
	Title string
	// Body is the PR or release body.
	Body string
	// HTMLURL points at the PR or release on GitHub.
	HTMLURL string
	// Timestamp is merged_at for PRs and published_at for releases. Results
	// are sorted oldest-first by this field so a caller can advance a
	// watermark incrementally.
	Timestamp time.Time
	// Labels are the labels carried by the upstream PR; always empty for
	// releases.
	Labels []string
	// Files are the files the upstream PR touched; always empty for
	// releases.
	Files []string
	// Additions and Deletions are the PR's totals across all files; always
	// zero for releases.
	Additions int
	Deletions int
	// MergeCommitSHA is the upstream PR's merge_commit_sha, the commit the
	// presence check compares against the fork; a commits-source presence
	// probe puts the commit SHA here. Always empty for releases, whose tag
	// (from Ref) names their commit.
	MergeCommitSHA string
	// Commits lists, for a release, the upstream commits between the
	// previous release and this one that the fork still needs: commits whose
	// upstream pull request came from the watching fork are left out
	// (hivecommons/hive#22490). Nil when the commit list could not be read
	// (no previous release, or the lookup failed); always nil for PRs.
	Commits []ReleaseCommit
	// ForkOriginCommits counts the release commits left out of Commits
	// because the fork itself opened their upstream pull request.
	ForkOriginCommits int
	// CommitsTruncated reports that the release had more commits than the
	// watch reads, so Commits covers only the first ones.
	CommitsTruncated bool
}

// ReleaseCommit is one upstream commit listed under a release item.
type ReleaseCommit struct {
	// SHA is the full upstream commit SHA.
	SHA string
	// Subject is the first line of the commit message.
	Subject string
}

// AllForkOrigin reports whether every commit in a release came from the
// watching fork's own upstream pull requests, so the fork already has the
// whole release and nothing is left to port.
func (it Item) AllForkOrigin() bool {
	return it.Kind == KindRelease && it.ForkOriginCommits > 0 && len(it.Commits) == 0 && !it.CommitsTruncated
}

// Source is the read-only view of a configured upstream the watch needs.
// A GitHub-backed implementation is in github_source.go; tests substitute a
// fake.
type Source interface {
	// List returns every upstream PR merged after since and every non-draft
	// release published after since, filtered by the configured sources and
	// pr_labels, sorted oldest-first by Timestamp. When a page cap is
	// reached before the listing gets back to since, it returns no items and
	// a *TruncatedError, so the caller never moves its watermark past items
	// it was not shown.
	List(ctx context.Context, since time.Time) ([]Item, error)
	// ForkPoint returns the commit date of the fork's last commit in common
	// with its upstream: the merge base of the upstream's default branch and
	// the fork's.
	ForkPoint(ctx context.Context) (time.Time, error)
}

// TruncatedError reports that an upstream listing hit its page cap before
// reaching the watermark, so older items after the watermark were not seen.
type TruncatedError struct {
	// Kind is the listing that was cut short.
	Kind ItemKind
	// Limit is how many items the capped listing covers (pages × page size).
	Limit int
	// Since is the watermark the listing was asked to reach.
	Since time.Time
	// Branch is the watched branch for a commits listing.
	Branch string
}

// Window describes the listing window that was exceeded.
func (e *TruncatedError) Window() string {
	since := "the start"
	if !e.Since.IsZero() {
		since = e.Since.UTC().Format(time.RFC3339)
	}
	switch e.Kind {
	case KindRelease:
		return fmt.Sprintf("more than %d releases since %s", e.Limit, since)
	case KindCommit:
		branch := "the watched branch"
		if e.Branch != "" {
			branch = e.Branch
		}
		return fmt.Sprintf("more than %d commits on %s since %s", e.Limit, branch, since)
	default:
		return fmt.Sprintf("more than %d pull requests updated since %s", e.Limit, since)
	}
}

func (e *TruncatedError) Error() string {
	return "upstream listing truncated: " + e.Window()
}
