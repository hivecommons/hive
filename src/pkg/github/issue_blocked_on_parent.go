package github

// A block on the issue's own parent.
//
// A worker on a sub-issue often waits for one part of the parent: "#28901
// slice 1 is not merged yet". The marker then names the parent, and the parent
// closes only after its sub-issues, this one included, so a block that ends
// when the parent closes never ends. hivecommons/hive#28900 stayed blocked on
// #28901 after the slice it needed had merged through #28917.
//
// Such a block waits for the parent's next part instead: it ends when a pull
// request that says it belongs to the parent ("Refs #N", "Part of #N") merges
// after `blocked` went on. Which part the worker meant is prose; when it was
// another one, the next worker reports the block again and it waits for the
// part after that.
//
// The evidence is trusted on both ends. The parent is GitHub's native
// sub-issue link only, not a marker in the issue's own body, which its author
// could edit in to name any blocker as the parent. And the part must be a
// pull request in a repository the hive manages: there merging went through
// that repository's own review, while anyone can merge a "Refs #N" pull
// request in a repository they control and so lift the block themselves.

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// issueParentIs reports whether parentRepo#parent is the parent of
// repo#number: GitHub's native sub-issue link. A parent marker in the issue's
// own body does not count (see the file comment). An issue that does not
// exist has no parent.
func (c *Client) issueParentIs(ctx context.Context, repo string, number int, parentRepo string, parent int) (bool, error) {
	owner, name := c.splitRepo(repo)
	req, err := c.client.NewRequest(http.MethodGet, fmt.Sprintf("repos/%s/%s/issues/%d", owner, name, number), nil)
	if err != nil {
		return false, err
	}
	var issue issueWithDependencies
	if _, err := c.client.Do(ctx, req, &issue); err != nil {
		if githubStatusError(err, http.StatusNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("reading the parent of %s/%s#%d: %w", owner, name, number, err)
	}
	m := issueActivityParentURL.FindStringSubmatch(issue.ParentIssueURL)
	if m == nil {
		return false, nil
	}
	pOwner, pName := c.splitRepo(parentRepo)
	return strings.EqualFold(m[1]+"#"+m[2], pOwner+"/"+pName+"#"+strconv.Itoa(parent)), nil
}

// parentPartMergedSince returns the first pull request that merged after since
// and whose body says it belongs to parentRepo#parent. Only a pull request in
// a repository the hive manages counts (see the file comment). ok is false
// when there is none.
func (c *Client) parentPartMergedSince(ctx context.Context, parentRepo string, parent int, since time.Time) (part parkRef, ok bool, err error) {
	owner, name := c.splitRepo(parentRepo)
	events, err := collectPages(
		func(opts *gh.ListOptions) ([]*gh.Timeline, *gh.Response, error) {
			return c.client.Issues.ListIssueTimeline(ctx, owner, name, parent, opts)
		},
		func(ev *gh.Timeline) (*gh.Timeline, bool) { return ev, ev != nil },
	)
	if err != nil {
		return parkRef{}, false, fmt.Errorf("reading the timeline of %s/%s#%d: %w", owner, name, parent, err)
	}
	for _, ref := range parkRefsFromTimeline(events) {
		if !ref.isPR || !ref.mergedAt.After(since) || !c.isManagedRepo(ref.repo) || !parkRefersTo(ref.body, ref.repo, owner+"/"+name, parent) {
			continue
		}
		if !ok || ref.mergedAt.Before(part.mergedAt) {
			part, ok = ref, true
		}
	}
	return part, ok, nil
}

// blockedOnParentPart reports the part of the open issue repo#number that ends
// t's block on it. ok is false when repo#number is not t's parent, or no part
// of it has merged since `blocked` went on.
func (c *Client) blockedOnParentPart(ctx context.Context, t blockedIssueTarget, repo string, number int) (part parkRef, ok bool, err error) {
	if isParent, err := c.issueParentIs(ctx, t.repo, t.number, repo, number); err != nil || !isParent {
		return parkRef{}, false, err
	}
	applied, found, err := c.blockedLabelApplied(ctx, t.repo, t.number)
	if err != nil || !found {
		return parkRef{}, false, err
	}
	return c.parentPartMergedSince(ctx, repo, number, applied.At)
}

// liftBlockedOnParentPart lifts t's block on its own open parent once a part
// of the parent has merged. True when the pass is done with t: it was lifted,
// or a read or the lift failed and the block stays for the next pass.
func liftBlockedOnParentPart(ctx context.Context, c *Client, t blockedIssueTarget, repo string, number int, res *BlockedIssueResult, logger *slog.Logger) bool {
	ref := repo + "#" + strconv.Itoa(number)
	part, ok, err := c.blockedOnParentPart(ctx, t, repo, number)
	if err != nil {
		res.Errors++
		logger.Warn("blocked sweep: could not tell whether the blocker is the issue's parent; block kept", "repo", t.repo, "issue", t.number, "blocker", ref, "error", err)
		return true
	}
	if !ok {
		return false
	}
	// The worker's report is from before the part landed, so it is answered.
	c.noteBlockerClosedAt(t.repo, t.number, part.mergedAt)
	if err := c.unblockIssue(ctx, t.repo, t.number); err != nil {
		res.Errors++
		logger.Warn("blocked sweep: unblock failed", "repo", t.repo, "issue", t.number, "error", err)
		return true
	}
	partRef := part.repo + "#" + strconv.Itoa(part.number)
	c.postUnblockedNote(ctx, t.repo, t.number, blockedUnblockedMarker+"\nUnblocked: "+partRef+", a part of "+ref+", has merged. "+ref+" is the parent of this issue and closes only after it, so this issue does not wait for the rest. This issue is actionable again.", logger)
	res.Unblocked++
	logger.Info("blocked sweep: issue unblocked; a part of its parent merged", "repo", t.repo, "issue", t.number, "blocker", ref, "part", partRef)
	return true
}
