package dashboard

import (
	"context"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/github"
)

// The hub's own GitHub check of whether a rework run pushed
// (hivecommons/hive#25017). The relay's terminal frame self-reports the push
// state, and three of its paths (parallel fix session, rework subagent,
// preempt mode) say nothing at all; its prAttributionEvidence also refuses
// credit for a PR someone else opened, which since the shared queue (#24702)
// is most rework. So the hub asks GitHub itself when the run ends, and only a
// checked answer enters the rework factor (fix_push_checked on the record).

const (
	// fixPushCheckRESTCaller tags the GitHub reads one rework run's push
	// check makes.
	fixPushCheckRESTCaller = "hive:contribute_fix_push_check"
	// fixPushClockSkew widens the window a run's push is looked for in, for
	// clock differences between the hive and GitHub. The relay allows the
	// same five minutes (PR_ATTRIBUTION_CLOCK_SKEW_MS in
	// bin/contributor-relay.js). The window also reaches back into an earlier
	// run's time, so a commit already on the PR at the head the task was
	// handed is never counted (hivecommons/hive#28094).
	fixPushClockSkew = 5 * time.Minute
	// fixPushCommitListCap is the most commits GitHub lists for one PR. A PR
	// at the cap cannot be read completely, so its push state is unknown
	// rather than guessed from the newest commits alone.
	fixPushCommitListCap = 250
)

// fixPushFromGitHub asks GitHub whether login pushed to any of prs since the
// task was handed out. state is fixPushPushed, fixPushNone or "" (unknown).
// checked is true only when GitHub gave a clear answer, that is for
// fixPushPushed and fixPushNone; every other outcome keeps the relay's own
// report and is never charged (#25017).
//
// Nothing to ask with — no GitHub client (a hub built without one, as in
// unit tests), an empty login or a zero dispatchedAt — returns unknown
// without reading. The whole call runs under one fixPRStateTimeout deadline:
// a PR not read in time is unknown. The login is reliable because a clanker
// commits as <id>+<login>@users.noreply.github.com (bin/lib/git-identity.sh),
// which GitHub matches to the account; a contributor whose git email GitHub
// cannot match gives a commit with no login, and that run is unknown, never
// "pushed nothing".
func (h *ContributeWSHub) fixPushFromGitHub(ctx context.Context, login string, prs []WSFixPR, dispatchedAt time.Time) (state string, checked bool) {
	if h != nil && h.fixPushCheckHook != nil {
		return h.fixPushCheckHook(login, prs, dispatchedAt)
	}
	login = strings.TrimSpace(login)
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil ||
		login == "" || dispatchedAt.IsZero() || len(prs) == 0 {
		return "", false
	}
	api := h.server.deps.GHClient.GoGitHub()
	if api == nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(github.WithRESTCaller(ctx, fixPushCheckRESTCaller), fixPRStateTimeout)
	defer cancel()
	anyUnknown := false
	for _, pr := range prs {
		switch h.fixPushStateOfPR(ctx, api, login, pr, dispatchedAt) {
		case fixPushPushed:
			// One pushed-to PR settles the whole task.
			return fixPushPushed, true
		case fixPushNone:
		default:
			anyUnknown = true
		}
	}
	if anyUnknown {
		return "", false
	}
	return fixPushNone, true
}

// fixPushStateOfPR reads one task PR and reports whether the run pushed to
// it: fixPushPushed, fixPushNone, or "" when GitHub gave no clear answer.
// since is dispatchedAt less fixPushClockSkew. A commit already on the PR at
// the handed-out HeadSHA (that commit and its ancestors) was there before the
// task, so it is neither this run's nor anyone's new one (#28094). The rules
// stop at the first that fits:
//
//  1. read the PR and list its commits; a read that fails is unknown;
//  2. a commit of this run (dated at or after since, by login as GitHub
//     author or committer) is a push;
//  3. such a commit dated before dispatchedAt is unknown when the head was
//     not read at hand-out: it may be an earlier task's;
//  4. a merged or closed PR is unknown: it was settled without a push from
//     this run, so the run is not charged for it;
//  5. a commit dated at or after since that is not this run's is unknown:
//     someone else pushed during the run, or GitHub knows no login for it;
//  6. a remembered HeadSHA that is no longer the PR's head is unknown: the
//     head moved without a new commit, for example a force-push that dropped
//     commits;
//  7. 250 commits, the most GitHub lists for one PR, is unknown;
//  8. otherwise the PR looks untouched, and that is confirmed on the branch
//     itself (a PR can show its old head for a few seconds after a push):
//     the branch ref equal to the PR's head is nothing pushed; a ref at a
//     newer commit of this run's is a push; anything else is unknown.
func (h *ContributeWSHub) fixPushStateOfPR(ctx context.Context, api *gh.Client, login string, pr WSFixPR, dispatchedAt time.Time) string {
	repo := h.canonicalRepoKey(pr.Repo)
	owner, name, ok := strings.Cut(strings.TrimSpace(repo), "/")
	if !ok || owner == "" || name == "" || pr.Number <= 0 {
		return ""
	}
	pull, _, err := api.PullRequests.Get(ctx, owner, name, pr.Number)
	if err != nil || pull == nil {
		return ""
	}
	var listed []*gh.RepositoryCommit
	opts := &gh.ListOptions{PerPage: 100}
	for page := 1; ; page++ {
		opts.Page = page
		commits, resp, err := api.PullRequests.ListCommits(ctx, owner, name, pr.Number, opts)
		if err != nil {
			return ""
		}
		listed = append(listed, commits...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
	}
	since := dispatchedAt.Add(-fixPushClockSkew)
	atHandOut := fixPushCommitsAt(listed, pr.HeadSHA)
	headUnread := pr.headUnread || strings.TrimSpace(pr.HeadSHA) == ""
	// mayBeEarlier is a commit that could be an earlier task's: dated before
	// the hand-out, with no head read then to tell.
	mayBeEarlier := func(c *gh.RepositoryCommit) bool {
		return headUnread && !fixPushCommitDatedSince(c, dispatchedAt)
	}
	thisRun, unsure, otherNew := false, false, false
	for _, c := range listed {
		switch {
		case atHandOut[strings.ToLower(c.GetSHA())]:
		case !fixPushCommitIsRun(c, login, since):
			otherNew = otherNew || fixPushCommitDatedSince(c, since)
		case mayBeEarlier(c):
			unsure = true
		default:
			thisRun = true
		}
	}
	if thisRun {
		return fixPushPushed
	}
	if unsure {
		return ""
	}
	if pull.GetMerged() || !pull.GetMergedAt().Time.IsZero() || !strings.EqualFold(pull.GetState(), "open") {
		return ""
	}
	if otherNew {
		return ""
	}
	headSHA := pull.GetHead().GetSHA()
	if pr.HeadSHA != "" && headSHA != "" && !strings.EqualFold(strings.TrimSpace(pr.HeadSHA), headSHA) {
		return ""
	}
	if len(listed) >= fixPushCommitListCap {
		return ""
	}
	// The PR looks untouched; confirm it on the branch itself.
	head := pull.GetHead()
	headOwner, headRepo, headRef := head.GetRepo().GetOwner().GetLogin(), head.GetRepo().GetName(), head.GetRef()
	if headOwner == "" || headRepo == "" || headRef == "" || headSHA == "" {
		return ""
	}
	ref, _, err := api.Git.GetRef(ctx, headOwner, headRepo, "heads/"+headRef)
	if err != nil || ref == nil {
		return ""
	}
	refSHA := ref.GetObject().GetSHA()
	if refSHA == "" {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(refSHA), headSHA) {
		return fixPushNone
	}
	commit, _, err := api.Repositories.GetCommit(ctx, headOwner, headRepo, refSHA, nil)
	if err != nil || commit == nil {
		return ""
	}
	if !atHandOut[strings.ToLower(refSHA)] && fixPushCommitIsRun(commit, login, since) && !mayBeEarlier(commit) {
		return fixPushPushed
	}
	return ""
}

// fixPushCommitsAt returns the SHAs (lower case) of head and of those of
// commits reachable from it through parents: what the PR already had when it
// was at head. It is empty when head is not among commits, as after a rebase.
func fixPushCommitsAt(commits []*gh.RepositoryCommit, head string) map[string]bool {
	parents := make(map[string][]*gh.Commit, len(commits))
	for _, c := range commits {
		parents[strings.ToLower(c.GetSHA())] = c.Parents
	}
	at := map[string]bool{}
	todo := []string{strings.ToLower(strings.TrimSpace(head))}
	for len(todo) > 0 {
		sha := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		next, listed := parents[sha]
		if !listed || at[sha] {
			continue
		}
		at[sha] = true
		for _, p := range next {
			todo = append(todo, strings.ToLower(p.GetSHA()))
		}
	}
	return at
}

// fixPushCommitIsRun reports whether c is a commit of this run: its committer
// date is at or after since, and its GitHub author or committer login equals
// login, ignoring case. Both logins are checked because after a rebase or an
// amend the author is still the original contributor while the committer is
// the one who pushed. A commit whose email GitHub cannot match to an account
// has no login and is never this run's.
func fixPushCommitIsRun(c *gh.RepositoryCommit, login string, since time.Time) bool {
	if c == nil {
		return false
	}
	if !fixPushCommitDatedSince(c, since) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(c.GetAuthor().GetLogin()), login) ||
		strings.EqualFold(strings.TrimSpace(c.GetCommitter().GetLogin()), login)
}

// fixPushCommitDatedSince reports whether c's committer date is at or after
// since. A commit with no committer date is never dated since.
func fixPushCommitDatedSince(c *gh.RepositoryCommit, since time.Time) bool {
	if c == nil {
		return false
	}
	date := c.GetCommit().GetCommitter().GetDate().Time
	return !date.IsZero() && !date.Before(since)
}
