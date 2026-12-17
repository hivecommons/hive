package github

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/issueclaim"
)

// SetContributorTaskActive supplies the hub's live task and lease check.
// The forge marker's expiry is fixed when it is written, even as a live
// contributor renews the task and claim.
func (c *Client) SetContributorTaskActive(fn func(repo string, number int, now time.Time) bool) {
	if c != nil {
		c.contributorTaskActive = fn
	}
}

// ContributorTaskActive reports whether this hub still holds work on the issue.
func (c *Client) ContributorTaskActive(repo string, number int, now time.Time) bool {
	return c != nil && c.contributorTaskActive != nil && c.contributorTaskActive(repo, number, now)
}

// reconcileExpiredContributorClaim repairs an orphan left by a missed release
// hook. The marker and the label's timeline entry must both identify this
// hive's App. A person's label with the same name is a separate claim signal.
func (c *Client) reconcileExpiredContributorClaim(ctx context.Context, in IssueStageInput, now time.Time, logger *slog.Logger) bool {
	if c.contributorTaskActive == nil || c.issueClaimLedgerHive == nil || c.appBotLogin == "" ||
		in.ClaimedBy != "" || !issueHasLabel(in.Labels, claims.ClaimedByHumanLabel) {
		return false
	}
	hive := c.issueClaimLedgerHive()
	if hive == "" {
		return false
	}
	owner, repo := c.splitRepo(in.Repo)
	active := func() bool {
		_, held := c.ledgerClaimFor(owner, repo, in.Number, now)
		return held || c.ContributorTaskActive(in.Repo, in.Number, now)
	}
	if active() {
		return false
	}
	comments, err := c.listIssueComments(ctx, owner, repo, in.Number)
	if err != nil {
		return false
	}
	var trusted []string
	var ledgerBody string
	for _, comment := range comments {
		if c.isTrustedAppBotCommentAuthor(comment) {
			body := comment.GetBody()
			trusted = append(trusted, body)
			if strings.Contains(body, claims.LedgerMarker) {
				if ledgerBody != "" {
					return false
				}
				ledgerBody = body
			}
		}
	}
	marker, ok := issueclaim.ParseMarker(ledgerBody)
	if !ok || marker.Kind != string(claims.KindContributor) || marker.Hive != hive ||
		marker.StartedAt.IsZero() || marker.ExpiresAt.After(now) {
		return false
	}
	if latest, ok := issueclaim.Latest(trusted, 0); !ok || latest.Live(now) ||
		latest.Identity != marker.Identity || !latest.StartedAt.Equal(marker.StartedAt) {
		return false
	}
	if who, _ := c.humanClaimCommenter(comments, ""); who != "" {
		return false
	}
	issue, _, err := c.client.Issues.Get(ctx, owner, repo, in.Number)
	if err != nil || issue.IsPullRequest() || issue.GetState() != "open" || len(issue.Assignees) != 0 ||
		!issueHasLabel(extractLabels(issue.Labels), claims.ClaimedByHumanLabel) {
		return false
	}
	actors, err := c.timelineClaimActors(ctx, owner, repo, in.Number, nil, true)
	if err != nil || !strings.EqualFold(actors.labeled.actor, c.appBotLogin) ||
		actors.labeled.at.Before(marker.StartedAt) || actors.labeled.at.After(marker.ExpiresAt) || active() {
		return false
	}
	if err := c.RemoveLabelsFresh(ctx, in.Repo, in.Number, claims.ClaimedByHumanLabel); err != nil { // writeback:gated — uses the stage labeler
		if logger != nil {
			logger.Warn("expired contributor claim: removing label failed", "repo", in.Repo, "issue", in.Number, "error", err)
		}
		return false
	}
	claim := claims.Claim{Holder: marker.Identity, Kind: claims.KindContributor}
	_, err = c.EditIssueMarkerComment(ctx, in.Repo, in.Number, claims.LedgerMarker, func(previous string) string {
		if previous != ledgerBody {
			return ""
		}
		return claims.LedgerComment(previous, claims.LedgerEvent{Claim: claim, Released: true, Reason: claims.ReasonExpired, At: marker.ExpiresAt})
	})
	if err != nil && logger != nil {
		logger.Warn("expired contributor claim: editing ledger failed", "repo", in.Repo, "issue", in.Number, "error", err)
	}
	return true
}
