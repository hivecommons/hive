package github

import (
	"time"

	"github.com/hivecommons/hive/pkg/evidence"
)

// Decisions made on the forge, read from deliveries the hive already
// receives (hivecommons/hive#28820). The adjudicator's track record counts a
// merge, a close and a maintainer command on the forge as that person's
// decision; the parsing of a GitHub delivery stays here, in the forge
// adapter, and what leaves this file is forge-neutral: a repository, an
// item number, a login and an instant, compared opaquely by the record.

// webhookRevertTargets reports the same-repository pull requests a merged
// pull request's title and body name as reverted (`Reverts #N`, GitHub's
// Revert button quoting the original, `This reverts commit` alone never
// naming a number). nil when the merged text reverts nothing this delivery
// can name — the accepted limit, as on the review-evidence linker (#13241).
func webhookRevertTargets(merged MergedPRText) *WebhookRevert {
	if !evidence.LooksLikeRevert(merged.Title, merged.Body) {
		return nil
	}
	targets := evidence.ParseRevertTargets(merged.Repo, merged.Number, merged.Title, merged.Body)
	if len(targets.PRs) == 0 {
		return nil
	}
	return &WebhookRevert{Repo: merged.Repo, Number: merged.Number, Targets: targets.PRs, At: merged.MergedAt}
}

// webhookClosedByPerson reads who closed an item on the forge from the
// delivery that reported the close: a `pull_request` delivery that closed
// without merging, or an `issues` delivery that closed an issue (an issue
// number that belongs to a pull request is left to the pull_request
// delivery). Only a person's close is reported: the hive's own identities
// closing an item, and any other automation, decided nothing a person agreed
// with. nil for every other delivery, an anonymous close, or a merge — the
// merged ledger, not the delivery, carries the merge's attribution.
func (c *Client) webhookClosedByPerson(event string, p webhookEventPayload) *WebhookClosed {
	var number int
	isPR := false
	var at time.Time
	switch event {
	case "pull_request":
		if p.Action != "closed" || p.PullRequest == nil || p.PullRequest.Merged || p.PullRequest.Number <= 0 {
			return nil
		}
		number, isPR = p.PullRequest.Number, true
		if p.PullRequest.ClosedAt != nil {
			at = p.PullRequest.ClosedAt.Time
		}
	case "issues":
		if p.Action != "closed" || p.Issue == nil || p.Issue.PullRequest != nil || p.Issue.Number <= 0 {
			return nil
		}
		number = p.Issue.Number
		if p.Issue.ClosedAt != nil {
			at = p.Issue.ClosedAt.Time
		}
	default:
		return nil
	}
	by := ""
	if p.Sender != nil {
		by = p.Sender.Login
	}
	if prTerminalMergeAttribution(by, c.getHiveIdentity(), c.appBotLogin) != "human" {
		return nil
	}
	if at.IsZero() {
		at = sharedWebhookTracker().now()
	}
	return &WebhookClosed{Repo: p.Repository.FullName, Number: number, IsPR: isPR, By: by, At: at.UTC()}
}
