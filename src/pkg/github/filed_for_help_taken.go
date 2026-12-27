package github

import (
	"context"
	"errors"
	"fmt"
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
// or an assignee), or an open pull request other than the gated one that
// references it (the issue timeline's cross-references). The gated pull
// request (skipPR) is skipped only in its own repository (skipRepo): a
// marked issue in another repository can carry a competing pull request of
// the same number, and it is a taker, not the gated PR
// (hivecommons/hive#27005). It is "" when nobody has, which
// lets the merge gates release the filer's own pull request without asking
// the owner (hivecommons/hive#26992): the filed-for-help marker parks that
// pull request for someone else, and when nobody else ever took the issue
// the park is a rubber stamp the owner has to press for nothing.
//
// The filer's own lane is not a taker: a hive/claimed-by-<filer> label (a
// claim that predates the marker) and the filer's other pull requests do not
// hold the PR. A pull request is the filer's only when PROpeningAgent says
// so: the relay's record, or the attribution trailer of a pull request
// appLogin authored. Anyone can write a trailer, so one on another author's
// pull request names nobody. A draft counts: it is open work on the issue.
//
// The answer decides a merge, which cannot be undone, so doubt never reads
// as untaken (hivecommons/hive#27005): a timeline that cannot be read is an
// error, on which the caller must not merge, and a competing pull request
// that cannot be read counts as taken.
func FiledForHelpTakenBy(ctx context.Context, client *gh.Client, owner, repo string, issue *gh.Issue, filer, appLogin, skipRepo string, skipPR int, logger *slog.Logger) (string, error) {
	if client == nil || issue == nil {
		return "", errors.New("filed-for-help taker check: no client or issue to read")
	}
	fullRepo := owner + "/" + repo
	filerBase := claims.ReplicaBase(strings.TrimSpace(filer))
	for _, l := range issue.Labels {
		name := strings.TrimSpace(l.GetName())
		if !claims.IsClaimedByLabel(name) {
			continue
		}
		// Before the lane comparison: a filer lane named "human" must not
		// hide a person's claim.
		if claims.IsClaimedByHumanLabel(name) {
			return "a person holds a claim on it", nil
		}
		// The marker refuses the filer's lane the claim, so a claim in its
		// name is one that predates the marker, not another taker.
		if holder := claims.ReplicaBase(name[len(claims.ClaimedByPrefix):]); strings.EqualFold(holder, filerBase) {
			continue
		}
		return name[len(claims.ClaimedByPrefix):] + " holds a claim on it", nil
	}
	for _, a := range issue.Assignees {
		if login := strings.TrimSpace(a.GetLogin()); login != "" {
			return "it is assigned to @" + login, nil
		}
	}
	opts := &gh.ListOptions{PerPage: filedForHelpTakenPerPage}
	for {
		events, resp, err := client.Issues.ListIssueTimeline(ctx, owner, repo, issue.GetNumber(), opts)
		if err != nil {
			return "", fmt.Errorf("reading the timeline of filed-for-help issue %s#%d: %w", fullRepo, issue.GetNumber(), err)
		}
		for _, event := range events {
			if event == nil || !strings.EqualFold(event.GetEvent(), "cross-referenced") {
				continue
			}
			src := event.GetSource()
			if src == nil || src.Issue == nil || !src.Issue.IsPullRequest() {
				continue
			}
			// GitHub can omit the repository of a same-repository source;
			// dropping one would read a taken issue as untaken.
			if !timelineSourceInRepo(src.Issue, fullRepo) {
				continue
			}
			n := src.Issue.GetNumber()
			// The gated pull request is skipped only in its own repository
			// (skipRepo): the timeline above is the target issue's own, so a
			// source numbered like the gated PR belongs to it only when this
			// is also the gated PR's repository.
			if n <= 0 || (n == skipPR && strings.EqualFold(fullRepo, skipRepo)) {
				continue
			}
			pr, _, err := client.PullRequests.Get(ctx, owner, repo, n)
			if err != nil {
				if logger != nil {
					logger.Warn("filed-for-help taker check: could not read the referencing pull request; counting it as taken",
						slog.String("repo", fullRepo), slog.Int("issue", issue.GetNumber()), slog.Int("pr", n), slog.String("error", err.Error()))
				}
				return "open pull request #" + strconv.Itoa(n) + " references it", nil
			}
			if !strings.EqualFold(pr.GetState(), "open") || pr.GetMerged() || !pr.GetMergedAt().IsZero() {
				continue
			}
			// The filer's own other pull request (a rework, a second
			// attempt) is the filer still being the only one on the issue.
			if agent := PROpeningAgent(fullRepo, n, pr.GetUser().GetLogin(), pr.GetBody(), appLogin); agent != "" && strings.EqualFold(claims.ReplicaBase(agent), filerBase) {
				continue
			}
			who := ""
			if author := strings.TrimSpace(pr.GetUser().GetLogin()); author != "" {
				who = " by @" + author
			}
			return "open pull request #" + strconv.Itoa(n) + who + " references it", nil
		}
		if resp == nil || resp.NextPage == 0 {
			return "", nil
		}
		opts.Page = resp.NextPage
	}
}
