package automerge

// Closing-link gates (hivecommons/hive#15025). GitHub closes every issue or
// pull request a merged PR names after a closing keyword, in the PR body and
// in the commit messages that land. Two shapes closed the wrong thing:
//
//   - a body that says an issue stays open (`Refs #1023 — partial`) and also
//     `Closes #1023` (projectbluefin/testsuite#1057);
//   - a commit message that reads "Apply the same fix #1036 makes", which
//     closed the open PR #1036 when #1054 squash-merged.
//
// The contradiction gate reads only the body, so every lane runs it early and
// a PR never reaches 090/095. The PR-target gate needs the commit messages and
// one issue read per number, so it runs with the linked-issue gate, for a head
// that is about to merge. Neither keeps state the author has to clear: a body
// edit or a reworded commit lets the next sweep merge.

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

const (
	// closingLinkCacheMax bounds each closing-link cache; past it the cache
	// starts over rather than growing with every head the hive ever saw.
	closingLinkCacheMax = 4096
	// closingMissingTTL bounds how long a 404/410 answer is trusted: a
	// number that does not resolve now can be allocated to a pull request
	// later, and a 404 can be a transient or masked read.
	closingMissingTTL = 10 * time.Minute
)

// closingKeywordsApply reports whether GitHub would act on the PR's closing
// keywords at merge: it closes the named issues only when the PR's base is
// the repository's default branch. A PR into another branch (a v5→v6
// forward-merge carrying upstream commit messages, say) closes nothing, so
// neither gate holds it. When the payload does not name the default branch
// the base is taken to be it, so a partial read fails toward the gate.
func closingKeywordsApply(pr *gh.PullRequest) bool {
	base := pr.GetBase()
	defaultBranch := base.GetRepo().GetDefaultBranch()
	return base.GetRef() == "" || defaultBranch == "" || strings.EqualFold(base.GetRef(), defaultBranch)
}

// closingContradictionGate refuses a PR whose body both closes a repo issue
// and says that issue stays open or is partial
// (`closing-contradiction:#N`). It costs no API call: the lanes run it right
// after their label checks, before admission, CI or soak.
func (c *Engine) closingContradictionGate(owner, repo string, pr *gh.PullRequest) string {
	if !closingKeywordsApply(pr) {
		return ""
	}
	fullRepo := owner + "/" + repo
	issues := hgithub.ClosingContradictions(pr.GetBody(), fullRepo)
	if len(issues) == 0 {
		return ""
	}
	reason := prstage.ClosingContradictionReason(issues[0])
	c.debug("automerge: PR body closes an issue it says stays open", "repo", fullRepo, "pr", pr.GetNumber(), "issue", issues[0], "reason", reason)
	return reason
}

// closingKeywordPRGate refuses a merge while a closing keyword in the PR body,
// or (with Options.ScanCommitClosingKeywords) in a commit message on the
// head, names an open pull request in the same repository
// (`closing-keyword-targets-pr:#N`). A pull request is never the intended
// target of a closing keyword, but GitHub's close of an already-closed PR
// is a no-op, so a body that mentions "closed #N" about a merged PR passes.
// An issue that is not a pull request never becomes one, so that answer is
// kept for the process; a number GitHub reports missing is trusted only for
// closingMissingTTL, since it may be allocated to a pull request later. A pull request's state changes, so it is read
// again on every tick. The commit messages are read once per head.
// readThisTick carries the issues the caller read for this tick (number →
// open pull request), so none is read twice. A read error other than
// 404/410 fails closed with linkedIssueReasonCheck. A PR whose base is not
// the default branch closes nothing on merge, so it passes without a read.
func (c *Engine) closingKeywordPRGate(ctx context.Context, owner, repo string, pr *gh.PullRequest, readThisTick map[int]bool) (string, error) {
	if !closingKeywordsApply(pr) {
		return "", nil
	}
	fullRepo := owner + "/" + repo
	targets := hgithub.GitHubClosingRefs(pr.GetBody(), fullRepo)
	if c.scanCommitClosingKeywords {
		fromCommits, err := c.commitClosingRefs(ctx, owner, repo, pr)
		if err != nil {
			return linkedIssueReasonCheck, err
		}
		// A commit message that closes an issue the PR body says stays open
		// would close it on merge (hivecommons/hive#26452). The body is
		// compared on every tick, so a body edit releases the same head.
		if issues := hgithub.CommitClosingContradictions(pr.GetBody(), fullRepo, fromCommits); len(issues) > 0 {
			reason := prstage.ClosingContradictionCommitReason(issues[0])
			c.info("automerge: a commit message closes an issue the PR body says stays open", "repo", fullRepo, "pr", pr.GetNumber(), "issue", issues[0], "reason", reason)
			return reason, nil
		}
		targets = append(targets, fromCommits...)
	}
	seen := map[int]bool{}
	for _, n := range targets {
		if n == pr.GetNumber() || seen[n] {
			continue
		}
		seen[n] = true
		isOpenPR, ok := readThisTick[n]
		if !ok {
			var err error
			isOpenPR, err = c.numberIsOpenPullRequest(ctx, owner, repo, n)
			if err != nil {
				return linkedIssueReasonCheck, err
			}
		}
		if isOpenPR {
			reason := prstage.ClosingKeywordTargetsPRReason(n)
			c.info("automerge: closing keyword targets an open pull request", "repo", fullRepo, "pr", pr.GetNumber(), "target", n, "reason", reason)
			return reason, nil
		}
	}
	return "", nil
}

// isOpenPullRequest reports whether an issue read is an open pull request;
// nil stands for a number GitHub reported missing.
func isOpenPullRequest(issue *gh.Issue) bool {
	return issue != nil && issue.IsPullRequest() && strings.EqualFold(issue.GetState(), "open")
}

// noteClosingTarget records, from an issue read the caller already made,
// that repo#n is not a pull request. An existing issue never changes, so
// later ticks skip the read. A number GitHub reported missing (nil) is
// remembered only until closingMissingTTL passes. A pull request is not
// recorded: whether it is still open has to be read again.
func (c *Engine) noteClosingTarget(owner, repo string, n int, issue *gh.Issue) {
	if issue != nil && issue.IsPullRequest() {
		return
	}
	key := strings.ToLower(owner+"/"+repo) + "#" + strconv.Itoa(n)
	c.closingLinkMu.Lock()
	defer c.closingLinkMu.Unlock()
	if c.closingNonPRTargets == nil || len(c.closingNonPRTargets) >= closingLinkCacheMax {
		c.closingNonPRTargets = map[string]time.Time{}
	}
	var expires time.Time
	if issue == nil {
		expires = c.clock().Add(closingMissingTTL)
	}
	c.closingNonPRTargets[key] = expires
}

// numberIsOpenPullRequest reports whether repo#n is an open pull request. A
// number GitHub reports missing (404/410) is not one for now.
func (c *Engine) numberIsOpenPullRequest(ctx context.Context, owner, repo string, n int) (bool, error) {
	key := strings.ToLower(owner+"/"+repo) + "#" + strconv.Itoa(n)
	c.closingLinkMu.Lock()
	expires, notPR := c.closingNonPRTargets[key]
	c.closingLinkMu.Unlock()
	if notPR && (expires.IsZero() || c.clock().Before(expires)) {
		return false, nil
	}
	issue, _, err := c.gh.Issues.Get(hgithub.WithRESTCaller(ctx, "hive:automerge_closing_link"), owner, repo, n)
	if err != nil {
		if isGitHubStatus(err, http.StatusNotFound) || isGitHubStatus(err, http.StatusGone) {
			c.noteClosingTarget(owner, repo, n, nil)
			return false, nil
		}
		return false, fmt.Errorf("reading closing-keyword target %s/%s#%d: %w", owner, repo, n, err)
	}
	c.noteClosingTarget(owner, repo, n, issue)
	return isOpenPullRequest(issue), nil
}

// commitClosingRefs returns the repo numbers the commit messages on the PR's
// head close the way GitHub does. With a squash merge GitHub's default
// message is built from these messages, and with a merge or rebase they land
// on the base as they are, so every method carries them.
func (c *Engine) commitClosingRefs(ctx context.Context, owner, repo string, pr *gh.PullRequest) ([]int, error) {
	fullRepo := owner + "/" + repo
	key := strings.ToLower(fullRepo) + "#" + strconv.Itoa(pr.GetNumber()) + "@" + pr.GetHead().GetSHA()
	c.closingLinkMu.Lock()
	refs, ok := c.closingCommitRefs[key]
	c.closingLinkMu.Unlock()
	if ok {
		return refs, nil
	}
	caller := hgithub.WithRESTCaller(ctx, "hive:automerge_closing_link")
	commits, _, err := hgithub.ListPRRepositoryCommits(caller, c.gh, owner, repo, pr.GetNumber())
	if err != nil {
		return nil, err
	}
	var messages strings.Builder
	for _, commit := range commits {
		messages.WriteString(commit.GetCommit().GetMessage())
		messages.WriteString("\n\n")
	}
	refs = hgithub.GitHubClosingRefs(messages.String(), fullRepo)
	c.closingLinkMu.Lock()
	if c.closingCommitRefs == nil || len(c.closingCommitRefs) >= closingLinkCacheMax {
		c.closingCommitRefs = map[string][]int{}
	}
	c.closingCommitRefs[key] = refs
	c.closingLinkMu.Unlock()
	return refs, nil
}
