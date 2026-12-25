package github

import (
	"context"
	"log/slog"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/claims"
)

// filedForHelpTakenPerPage bounds one page of the issue timeline read.
const filedForHelpTakenPerPage = 100

// FiledForHelpTakenBy names who other than filer has taken the issue: the
// holder of a claim on it (a hive/claimed-by-* label the claim writers set,
// or an assignee), or an open pull request other than skipPR that references
// it (the issue timeline's cross-references). It is "" when nobody has, which
// lets the merge gates release the filer's own pull request without asking
// the owner (hivecommons/hive#26992): the filed-for-help marker parks that
// pull request for someone else, and when nobody else ever took the issue
// the park is a rubber stamp the owner has to press for nothing.
//
// The filer's own lane is not a taker: a hive/claimed-by-<filer> label (a
// claim that predates the marker) and the filer's other pull requests —
// named by their attribution trailer — do not hold the PR. A read that
// fails is logged and read as nobody, the way prFiledForHelpHeldOverlap
// fails: this check releases a park the claim gates already guard, and it
// must not hold the pull request when GitHub cannot be read. A competing
// pull request that cannot be read counts as taken, so a read failure can
// only keep today's park, never bypass it.
func FiledForHelpTakenBy(ctx context.Context, client *gh.Client, owner, repo string, issue *gh.Issue, filer string, skipPR int, logger *slog.Logger) string {
	if client == nil || issue == nil {
		return ""
	}
	fullRepo := owner + "/" + repo
	filerBase := claims.ReplicaBase(strings.TrimSpace(filer))
	for _, l := range issue.Labels {
		name := strings.TrimSpace(l.GetName())
		if !claims.IsClaimedByLabel(name) {
			continue
		}
		// The marker refuses the filer's lane the claim, so a claim in its
		// name is one that predates the marker, not another taker.
		if holder := claims.ReplicaBase(name[len(claims.ClaimedByPrefix):]); strings.EqualFold(holder, filerBase) {
			continue
		}
		if claims.IsClaimedByHumanLabel(name) {
			return "a person holds a claim on it"
		}
		return name[len(claims.ClaimedByPrefix):] + " holds a claim on it"
	}
	for _, a := range issue.Assignees {
		if login := strings.TrimSpace(a.GetLogin()); login != "" {
			return "it is assigned to @" + login
		}
	}
	opts := &gh.ListOptions{PerPage: filedForHelpTakenPerPage}
	for {
		events, resp, err := client.Issues.ListIssueTimeline(ctx, owner, repo, issue.GetNumber(), opts)
		if err != nil {
			if logger != nil {
				logger.Warn("filed-for-help taker check: could not read the issue timeline; reading it as untaken",
					slog.String("repo", fullRepo), slog.Int("issue", issue.GetNumber()), slog.String("error", err.Error()))
			}
			return ""
		}
		for _, event := range events {
			if event == nil || !strings.EqualFold(event.GetEvent(), "cross-referenced") {
				continue
			}
			src := event.GetSource()
			if src == nil || src.Issue == nil || !src.Issue.IsPullRequest() {
				continue
			}
			if !strings.EqualFold(src.Issue.GetRepository().GetFullName(), fullRepo) {
				continue
			}
			n := src.Issue.GetNumber()
			if n <= 0 || n == skipPR {
				continue
			}
			pr, _, err := client.PullRequests.Get(ctx, owner, repo, n)
			if err != nil {
				if logger != nil {
					logger.Warn("filed-for-help taker check: could not read the referencing pull request; counting it as taken",
						slog.String("repo", fullRepo), slog.Int("issue", issue.GetNumber()), slog.Int("pr", n), slog.String("error", err.Error()))
				}
				return "open pull request #" + strconv.Itoa(n) + " references it"
			}
			if pr.GetDraft() || !strings.EqualFold(pr.GetState(), "open") || pr.GetMerged() || !pr.GetMergedAt().IsZero() {
				continue
			}
			// The filer's own other pull request (a rework, a second
			// attempt) is the filer still being the only one on the issue.
			if meta, ok := ParseAttributionTrailer(pr.GetBody()); ok && strings.EqualFold(claims.ReplicaBase(meta.Agent), filerBase) {
				continue
			}
			who := ""
			if author := strings.TrimSpace(pr.GetUser().GetLogin()); author != "" {
				who = " by @" + author
			}
			return "open pull request #" + strconv.Itoa(n) + who + " references it"
		}
		if resp == nil || resp.NextPage == 0 {
			return ""
		}
		opts.Page = resp.NextPage
	}
}
