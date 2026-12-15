package upstreamwatch

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/patchid"
)

const (
	// presenceSlack is how far before the upstream commit's earliest date
	// the fork's commits are listed, to absorb clock skew.
	presenceSlack = 24 * time.Hour
	// presenceWindow is how far after the upstream commit's latest date (or
	// the item's merged_at / published_at, when later) the fork's commits
	// are listed. A rewritten history keeps the upstream dates; a fork that
	// takes the change later than this is not recognised and gets the issue.
	presenceWindow = 7 * 24 * time.Hour
	// presenceMaxCommits bounds the fork commits listed per item.
	presenceMaxCommits = 3 * githubPerPage
	// presenceMaxCandidates bounds the fork commits whose diff is fetched
	// per item.
	presenceMaxCandidates = 5
	// presenceRechecksPerRun bounds the open filed refs a pass checks
	// again for the upstream-port kick, least recently checked first.
	presenceRechecksPerRun = 5
	// shortSHALen is how many hex digits of a commit SHA a reason shows.
	shortSHALen = 7
)

// Commit is one commit as the presence check sees it. Files is nil when the
// commit came from a listing, which carries no diff.
type Commit struct {
	SHA string
	// Subject is the first line of the commit message.
	Subject    string
	AuthorDate time.Time
	CommitDate time.Time
	Files      []*gh.CommitFile
}

// PresenceVerdict is Present's answer for a filed ref, recorded in the watch
// state so the upstream-port kick hands the agent that closes the issue the
// same verdict the filing used (hivecommons/hive#20911). ForkSHA and How are
// set only when Present is true.
type PresenceVerdict struct {
	Present   bool      `json:"present"`
	ForkSHA   string    `json:"fork_sha,omitempty"`
	How       string    `json:"how,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

// CommitHistory is the slice of the GitHub commits API the presence check
// needs: no checkout, a bounded number of calls per item. A GitHub-backed
// implementation is GitHubCommitHistory; tests substitute a fake.
type CommitHistory interface {
	// UpstreamCommit returns the upstream commit ref (a SHA or a tag) names,
	// with its files. found is false when the upstream has no such commit;
	// only a transport or API fault returns a non-nil error.
	UpstreamCommit(ctx context.Context, ref string) (c Commit, found bool, err error)
	// ForkCommits lists the fork's default-branch commits committed between
	// since and until, newest first, at most limit, without their files.
	ForkCommits(ctx context.Context, since, until time.Time, limit int) ([]Commit, error)
	// ForkCommit returns one fork commit with its files.
	ForkCommit(ctx context.Context, sha string) (Commit, error)
}

// Present reports whether the fork's default branch already carries item's
// upstream change, so the watch never files an issue for a change the fork
// has (hivecommons/hive#20911). forkSHA is the fork commit carrying it and how
// says what matched.
//
// The upstream change is one commit: a PR's merge commit (for a squash merge
// the whole PR, for a rebase merge its last commit) or the commit a release's
// tag points to. The rule:
//
//   - The fork's branch holding that very commit (shared history) is present.
//   - Otherwise the fork's commits around the upstream commit's dates
//     (presenceSlack before, presenceWindow after, at most presenceMaxCommits)
//     are candidates when they share its subject or its author date, both of
//     which a history rewrite or a cherry-pick keeps. At most
//     presenceMaxCandidates candidates are fetched.
//   - A candidate is present when its patch-id (pkg/patchid: the added and
//     removed lines per file, line numbers and whitespace ignored) equals the
//     upstream commit's. A subject match whose patch differs is not present:
//     subjects collide, as every "chore: bumping version" does.
//   - When either patch cannot be digested (a binary without a blob SHA, a
//     patch GitHub omits as too large, 300 or more files) nothing proves the
//     content is the same, so the candidate is not present: the subject and
//     author date only select candidates, they never decide.
//   - An upstream commit with an empty diff needs a subject match as well.
//
// Nothing to compare (no history, a PR without a merge commit SHA, an
// upstream commit GitHub no longer has) and no matching candidate are both
// "not present", so the item is filed as before. An API error is returned as
// an error, never as present.
func Present(ctx context.Context, h CommitHistory, item Item) (present bool, forkSHA, how string, err error) {
	return presentUntil(ctx, h, item, time.Time{})
}

// presentUntil is Present with the fork window reaching at least to until: a
// recheck of a filed ref passes now, so a fork that takes the change long
// after it was filed is still found among its newest presenceMaxCommits
// commits. Filing passes zero.
func presentUntil(ctx context.Context, h CommitHistory, item Item, until time.Time) (bool, string, string, error) {
	ref := upstreamCommitRef(item)
	if h == nil || ref == "" {
		return false, "", "", nil
	}
	up, found, err := h.UpstreamCommit(ctx, ref)
	if err != nil {
		return false, "", "", fmt.Errorf("read upstream commit %s: %w", ref, err)
	}
	if !found {
		return false, "", "", nil
	}
	since, end, ok := presenceRange(up, item)
	if !ok {
		return false, "", "", nil
	}
	if until.After(end) {
		end = until
	}
	commits, err := h.ForkCommits(ctx, since, end, presenceMaxCommits)
	if err != nil {
		return false, "", "", fmt.Errorf("list fork commits: %w", err)
	}
	for _, c := range commits {
		if c.SHA != "" && strings.EqualFold(c.SHA, up.SHA) {
			return true, c.SHA, "same commit", nil
		}
	}
	upID, upOK := patchid.FromFiles(up.Files)
	subject := strings.TrimSpace(up.Subject)
	fetched := 0
	for _, c := range commits {
		bySubject := subject != "" && strings.TrimSpace(c.Subject) == subject
		byDate := !up.AuthorDate.IsZero() && c.AuthorDate.Equal(up.AuthorDate)
		if !bySubject && !byDate {
			continue
		}
		if fetched == presenceMaxCandidates {
			break
		}
		fetched++
		full, err := h.ForkCommit(ctx, c.SHA)
		if err != nil {
			return false, "", "", fmt.Errorf("read fork commit %s: %w", shortSHA(c.SHA), err)
		}
		if match := sameChange(upID, upOK, len(up.Files) == 0, full, bySubject); match != "" {
			return true, c.SHA, match, nil
		}
	}
	return false, "", "", nil
}

// upstreamCommitRef names the upstream commit carrying item's change: a PR's
// merge commit SHA, a release's tag, or a commits-source commit SHA.
func upstreamCommitRef(item Item) string {
	switch item.Kind {
	case KindPR, KindCommit:
		return strings.TrimSpace(item.MergeCommitSHA)
	case KindRelease:
		return strings.TrimPrefix(item.Ref, releaseRefPrefix)
	default:
		return ""
	}
}

// presenceRange is the fork commit window for up: presenceSlack before its
// earliest date, presenceWindow after its latest one or the item's
// timestamp. ok is false when none of them is known.
func presenceRange(up Commit, item Item) (since, until time.Time, ok bool) {
	var earliest, latest time.Time
	for _, t := range []time.Time{up.AuthorDate, up.CommitDate, item.Timestamp} {
		if t.IsZero() {
			continue
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
		if t.After(latest) {
			latest = t
		}
	}
	if earliest.IsZero() {
		return time.Time{}, time.Time{}, false
	}
	return earliest.Add(-presenceSlack), latest.Add(presenceWindow), true
}

// sameChange applies Present's content rule to one fetched fork candidate
// and returns how it matched, or "" when it does not carry the change or the
// content cannot prove it does.
func sameChange(upID string, upOK, upEmpty bool, fork Commit, bySubject bool) string {
	forkID, forkOK := patchid.FromFiles(fork.Files)
	switch {
	case !upOK || !forkOK || forkID != upID:
		return ""
	case bySubject:
		return "same patch, matched by subject"
	case upEmpty:
		return ""
	default:
		return "same patch, matched by author date"
	}
}

// recheckItem rebuilds, from a filed ref's record, the Item Present needs.
// ok is false when the record cannot name its upstream commit (a PR filed
// before the commit was recorded).
func recheckItem(rec *RefRecord) (Item, bool) {
	var item Item
	switch {
	case strings.HasPrefix(rec.Ref, prRefPrefix):
		item = Item{Kind: KindPR, Ref: rec.Ref, MergeCommitSHA: rec.UpstreamCommit}
	case strings.HasPrefix(rec.Ref, releaseRefPrefix):
		item = Item{Kind: KindRelease, Ref: rec.Ref}
	default:
		return Item{}, false
	}
	return item, upstreamCommitRef(item) != ""
}

// PresenceFor returns the presence verdict recorded for the fork issue
// numbered issue, filed for markerRef (the upstream-qualified ref its hidden
// marker carries, as ParseMarkerRef returns it). ok is false unless the
// marker names this repo's upstream, the ref is still filed as that very
// issue, and a verdict is recorded.
func (r *RepoState) PresenceFor(markerRef string, issue int) (PresenceVerdict, bool) {
	upstream, ref, ok := MarkerStoredRef(markerRef)
	if r == nil || !ok || issue == 0 || !strings.EqualFold(upstream, strings.TrimSpace(r.Upstream)) {
		return PresenceVerdict{}, false
	}
	rec, ok := r.Record(ref)
	if !ok || rec.Status != StatusFiled || rec.IssueNumber != issue || rec.Presence == nil {
		return PresenceVerdict{}, false
	}
	return *rec.Presence, true
}

func shortSHA(sha string) string {
	if len(sha) > shortSHALen {
		return sha[:shortSHALen]
	}
	return sha
}

// GitHubCommitHistory implements CommitHistory over the GitHub REST API: the
// upstream's commits and the fork's default branch. It only reads.
type GitHubCommitHistory struct {
	client   *gh.Client
	fork     repoRef
	upstream repoRef
	upOK     bool
}

// NewGitHubCommitHistory returns a CommitHistory for the fork at
// forkOwner/forkRepo and its upstream ("owner/repo"). A listing with no sha
// walks the fork's default branch.
func NewGitHubCommitHistory(client *gh.Client, forkOwner, forkRepo, upstream string) *GitHubCommitHistory {
	g := &GitHubCommitHistory{client: client, fork: repoRef{owner: forkOwner, repo: forkRepo}}
	if o, r, ok := SplitRepo(upstream); ok {
		g.upstream, g.upOK = repoRef{owner: o, repo: r}, true
	}
	return g
}

// UpstreamCommit implements CommitHistory. GitHub answers an unknown SHA or
// ref with 404 or 422; both mean not found.
func (g *GitHubCommitHistory) UpstreamCommit(ctx context.Context, ref string) (Commit, bool, error) {
	if !g.upOK {
		return Commit{}, false, fmt.Errorf("upstream of %s/%s is not owner/repo", g.fork.owner, g.fork.repo)
	}
	rc, resp, err := g.client.Repositories.GetCommit(ctx, g.upstream.owner, g.upstream.repo, ref, nil)
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnprocessableEntity) {
			return Commit{}, false, nil
		}
		return Commit{}, false, fmt.Errorf("get %s/%s commit %s: %w", g.upstream.owner, g.upstream.repo, ref, err)
	}
	return commitFrom(rc), true, nil
}

// ForkCommits implements CommitHistory.
func (g *GitHubCommitHistory) ForkCommits(ctx context.Context, since, until time.Time, limit int) ([]Commit, error) {
	opts := &gh.CommitsListOptions{Since: since, Until: until, ListOptions: gh.ListOptions{PerPage: githubPerPage}}
	var out []Commit
	for len(out) < limit {
		page, resp, err := g.client.Repositories.ListCommits(ctx, g.fork.owner, g.fork.repo, opts)
		if err != nil {
			return nil, fmt.Errorf("list %s/%s commits: %w", g.fork.owner, g.fork.repo, err)
		}
		for _, rc := range page {
			if rc != nil {
				out = append(out, commitFrom(rc))
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ForkCommit implements CommitHistory.
func (g *GitHubCommitHistory) ForkCommit(ctx context.Context, sha string) (Commit, error) {
	rc, _, err := g.client.Repositories.GetCommit(ctx, g.fork.owner, g.fork.repo, sha, nil)
	if err != nil {
		return Commit{}, fmt.Errorf("get %s/%s commit %s: %w", g.fork.owner, g.fork.repo, shortSHA(sha), err)
	}
	return commitFrom(rc), nil
}

func commitFrom(rc *gh.RepositoryCommit) Commit {
	subject, _, _ := strings.Cut(rc.GetCommit().GetMessage(), "\n")
	return Commit{
		SHA:        rc.GetSHA(),
		Subject:    strings.TrimSpace(subject),
		AuthorDate: rc.GetCommit().GetAuthor().GetDate().Time,
		CommitDate: rc.GetCommit().GetCommitter().GetDate().Time,
		Files:      rc.Files,
	}
}
