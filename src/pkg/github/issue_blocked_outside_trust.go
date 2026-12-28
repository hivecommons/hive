package github

import (
	gh "github.com/google/go-github/v72/github"
)

// Who may say an issue waits on an outside event (hivecommons/hive#27558).
//
// The marker's recheck date lifts `blocked` and answers a worker's "blocked"
// report, and the newest marker overrides an older owner-action one. A comment
// anyone can write must not do that, so the sweep reads the marker only from:
//
//   - this hive's own accounts;
//   - authors the reporter-trust predicate trusts (authorTrusted);
//   - contributors the embedder knows (SetParkTextContributor): a relay worker
//     comments from the contributor's own account, often with no write access.
//
// A hive that cannot name any of its own accounts reads every author's marker,
// as its other marker readers do (markerAuthorTrusted).

func (c *Client) outsideEventAuthorTrusted(cm *gh.IssueComment) bool {
	user := cm.GetUser()
	return c.authorTrusted(user, cm.GetAuthorAssociation()) || c.isParkTextContributor(user.GetLogin()) || c.markerAuthorTrusted(user)
}

// dropUntrustedOutsideEvents returns comments with the outside-event markers of
// untrusted authors taken out of the text. The rest of such a comment stays: a
// file it links still counts for an artifact wait. The input is not changed.
func (c *Client) dropUntrustedOutsideEvents(repo string, number int, comments []*gh.IssueComment) []*gh.IssueComment {
	out := make([]*gh.IssueComment, 0, len(comments))
	for _, cm := range comments {
		if cm != nil && blockedOutsideMarkerRE.MatchString(cm.GetBody()) && !c.outsideEventAuthorTrusted(cm) {
			if c.logger != nil {
				c.logger.Debug("blocked sweep: outside-event marker from an untrusted author ignored", "repo", repo, "issue", number, "login", cm.GetUser().GetLogin(), "association", cm.GetAuthorAssociation())
			}
			stripped := *cm
			stripped.Body = gh.Ptr(blockedOutsideMarkerRE.ReplaceAllString(cm.GetBody(), " "))
			cm = &stripped
		}
		out = append(out, cm)
	}
	return out
}
