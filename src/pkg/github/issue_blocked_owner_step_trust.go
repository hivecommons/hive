package github

import (
	gh "github.com/google/go-github/v72/github"

	itemblocker "github.com/hivecommons/hive/pkg/blocker"
)

// Who may ask the hive for a step in a comment (hivecommons/hive#27719).
//
// A step request makes the hive act — re-run a head's failed jobs, update a
// branch, open a pull request — where an outside-event marker only re-triages
// on a date. A comment anyone can write must not do that, so the sweep reads
// the `<!-- hive:request step=… -->` marker only from the authors the
// outside-event trust rule already admits (issue_blocked_outside_trust.go,
// hivecommons/hive#27558), and never from every author: this hive's own accounts, authors the
// reporter-trust predicate trusts, and contributors the embedder knows — a
// relay worker comments from the contributor's own account, often with no
// write access. The rest of such a comment stays; only the ask is dropped.

// stepRequestAuthorTrusted reports whether a comment's author may make the
// hive take a step. It is outsideEventAuthorTrusted without that rule's
// any-author fallback: a hive that cannot name its own accounts trusts only
// the authors the other two rules admit.
func (c *Client) stepRequestAuthorTrusted(cm *gh.IssueComment) bool {
	// Resolves the hive's own login, which authorTrusted then matches.
	c.knowsOwnAccounts()
	return c.stepAuthorTrusted(cm.GetUser(), cm.GetAuthorAssociation())
}

// stepAuthorTrusted is the same rule for any authored item.
func (c *Client) stepAuthorTrusted(user *gh.User, association string) bool {
	return c.authorTrusted(user, association) || c.isParkTextContributor(user.GetLogin())
}

// dropUntrustedStepRequests returns comments with the step request markers of
// untrusted authors taken out of the text. The rest of such a comment stays.
// The input is not changed.
func (c *Client) dropUntrustedStepRequests(repo string, number int, comments []*gh.IssueComment) []*gh.IssueComment {
	keep := make([]*gh.IssueComment, 0, len(comments))
	for _, cm := range comments {
		if cm == nil || !itemblocker.HasStepRequest(cm.GetBody()) || c.stepRequestAuthorTrusted(cm) {
			keep = append(keep, cm)
			continue
		}
		if c.logger != nil {
			c.logger.Debug("blocked sweep: step request from an untrusted author ignored",
				"repo", repo, "issue", number, "login", cm.GetUser().GetLogin(), "association", cm.GetAuthorAssociation())
		}
		redacted := *cm
		redacted.Body = gh.Ptr(itemblocker.StripStepRequests(cm.GetBody()))
		keep = append(keep, &redacted)
	}
	return keep
}
