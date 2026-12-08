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
)

// RefPR is the stable upstream reference for a merged PR candidate; the
// number is substituted at use. It matches the dedupe key the hub-side
// pieces (hivecommons/hive#9999, #10000) will store.
func RefPR(number int) string { return formatPRRef(number) }

// RefRelease is the stable upstream reference for a release candidate.
func RefRelease(tag string) string { return "release:" + tag }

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
	// presence check compares against the fork; always empty for releases,
	// whose tag (from Ref) names their commit.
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
	default:
		return fmt.Sprintf("more than %d pull requests updated since %s", e.Limit, since)
	}
}

func (e *TruncatedError) Error() string {
	return "upstream listing truncated: " + e.Window()
}
