package github

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// Is this issue blocked, and by what (hivecommons/hive#29179).
//
// The `blocked` label only says "look for what it waits for". Whether the issue
// is blocked is read from GitHub each time somebody asks: it is while an item it
// names is open. Nothing remembers the answer, so a restart loses nothing, and a
// blocker that closes frees the issue at the next listing, before any sweep has
// taken the label off.

// blockedNow returns why issue, which wears `blocked`, cannot be worked, in the
// words of the enumeration's filtered reason, or "" when nothing holds it. The
// listing (fetchIssues), a webhook's row and the claim gate all ask it.
// nativeOpen is GitHub's count of open "blocked by" links, -1 when unknown.
//
// What cannot be read is never "not blocked": then the answer is what the body
// says, or the bare `blocked`.
func (c *Client) blockedNow(ctx context.Context, repo string, issue *gh.Issue, nativeOpen int) string {
	body, number := issue.GetBody(), issue.GetNumber()
	said := blockedFilterReason(body)
	if c == nil || c.client == nil {
		return said
	}
	scan, err := c.blockedSweepComments(ctx, repo, number, time.Time{})
	if err != nil {
		return said
	}
	due, tracking := blockedRecheck(body)
	if scan.outside && !scan.outsideRecheck.IsZero() {
		due = scan.outsideRecheck
	}
	passed := !due.IsZero() && !blockedSweepNow().Before(due) && !tracking
	refs, _ := scan.namedBlockers(body)
	switch {
	case scan.artifact != "" && scan.artifactLanded, scan.outside && passed:
		return ""
	case scan.artifact != "":
		return blockedArtifactReasonPrefix + scan.artifact
	case scan.owner:
		return blockedOwnerFilterReason(scan.ownerReason)
	case scan.outside:
		return blockedOutsideFilterReason(blockedOutsideDated(scan.outsideReason, scan.outsideRecheck))
	case len(refs) > 0:
	case said != blockedFilterReasonPrefix:
		// The body waits for a date, an event, a file or a person.
		if _, owner := ParseBlockedOwnerReason(said); passed && !owner {
			return ""
		}
		return said
	case nativeOpen == 0:
		return ""
	default:
		owner, name := c.splitRepo(repo)
		links, err := c.fetchBlockedBy(ctx, owner, name, number)
		var refused *gh.ErrorResponse
		if errors.As(err, &refused) && refused.Response != nil && refused.Response.StatusCode == http.StatusNotFound {
			return "" // a GitHub server without issue dependencies
		}
		if err != nil {
			return said
		}
		for _, link := range links {
			if link.State != "closed" {
				refs = append(refs, blockedOnRef{repo: link.Owner + "/" + link.Repo, number: link.Number, issue: true})
			}
		}
	}
	for _, ref := range refs {
		cur, holds, _, err := c.blockedOnRefState(ctx, blockedIssueTarget{repo: repo, number: number}, ref)
		if err != nil || holds {
			return blockedFilterReasonPrefix + " on " + cur.reasonRef()
		}
	}
	return ""
}

// blockedRow is the listed row of an issue blockedNow holds, or nil. rest is
// labels, without `blocked` when nothing holds the issue, so that everything
// reading the row agrees with the answer.
func (c *Client) blockedRow(ctx context.Context, repo string, issue *gh.Issue, labels []string, nativeOpen int) (row *RepoWorkIssue, rest []string) {
	if !hasBlockedLabel(labels) {
		return nil, labels
	}
	reason := c.blockedNow(ctx, repo, issue, nativeOpen)
	if reason == "" {
		return nil, withoutLabels(labels, []string{BlockedLabel})
	}
	work := c.workIssue(repo, issue, labels, "filtered", reason)
	setBlockedRowFacts(&work, issue.GetBody(), nativeOpen)
	return &work, labels
}

// blocksNothing reports an open issue that cannot hold t: it does not exist, or
// it is t itself, t's parent or t's child. A parent closes only after its
// children, so either way both would wait for ever (hivecommons/hive#29166).
func (c *Client) blocksNothing(ctx context.Context, t blockedIssueTarget, ref blockedOnRef) (bool, error) {
	key := func(repo string, number int) string {
		owner, name := c.splitRepo(repo)
		return owner + "/" + name + "#" + strconv.Itoa(number)
	}
	self, blocker := key(t.repo, t.number), key(ref.repo, ref.number)
	if strings.EqualFold(self, blocker) {
		return true, nil
	}
	parent, found, err := c.issueParentOf(ctx, ref.repo, ref.number)
	if err != nil {
		return false, err
	}
	if !found || strings.EqualFold(parent, self) {
		return true, nil
	}
	parent, _, err = c.issueParentOf(ctx, t.repo, t.number)
	return strings.EqualFold(parent, blocker), err
}

// issueParentOf returns the parent of repo#number as "owner/repo#N", "" for
// none; found is false when the issue does not exist.
func (c *Client) issueParentOf(ctx context.Context, repo string, number int) (parent string, found bool, err error) {
	owner, name := c.splitRepo(repo)
	req, err := c.client.NewRequest(http.MethodGet, "repos/"+owner+"/"+name+"/issues/"+strconv.Itoa(number), nil)
	if err != nil {
		return "", false, err
	}
	var issue issueWithDependencies
	if _, err := c.client.Do(ctx, req, &issue); err != nil {
		if githubStatusError(err, http.StatusNotFound) || githubStatusError(err, http.StatusGone) {
			return "", false, nil
		}
		return "", false, err
	}
	return issueActivityParent(owner+"/"+name, issue.ParentIssueURL, issue.GetBody()), true, nil
}

// IsBareBlockedReason reports a blocked reason that names nothing: the label
// alone.
func IsBareBlockedReason(reason string) bool {
	return reason == blockedFilterReasonPrefix
}
