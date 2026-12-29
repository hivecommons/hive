package github

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/reviewgate"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A listing does not show a pull request's CI, review or author trust, so the
// upgrade sweep reads them before it asks the rule about one
// (hivecommons/hive#27747). Anything it cannot read, or cannot place, keeps
// the label: releasing a pull request can let a lane merge it.

// The reason a parked pull request carries in its stage record names the park
// itself, which is what the sweep is re-evaluating, so it states no fact.
const sweepParkOwnReason = "label:" + issueNeedsHumanLabel

// sweepPRFacts states what the rule needs to know about a parked pull
// request. A non-empty verdict keeps the label without asking the rule.
func (c *Client) sweepPRFacts(ctx context.Context, owner, name string, item HiveHoldMigrationItem, comments []*gh.IssueComment, opts OneRuleSweepOptions) (askpolicy.Facts, string) {
	none := askpolicy.Facts{}
	if c.isHeld(item.Labels) || slices.ContainsFunc(item.Labels, sweepHoldLabel) {
		return none, OneRuleSweepKeptHold
	}
	// A trust hold is recorded in the hive's own notice, not in a fact
	// GitHub lists.
	if hasReporterTrustNotice(comments, c.appBotLogin) || hasSelfAuthorizationNotice(comments, c.appBotLogin) {
		return none, OneRuleSweepKeptHold
	}
	pr, _, err := c.client.PullRequests.Get(ctx, owner, name, item.Number)
	if err != nil || pr == nil || pr.GetState() != "open" || pr.GetHead().GetSHA() == "" {
		return none, OneRuleSweepKeptUnread
	}
	if !c.authorTrusted(pr.GetUser(), pr.GetAuthorAssociation()) {
		return none, OneRuleSweepKeptOutside
	}
	repo, head := owner+"/"+name, pr.GetHead().GetSHA()
	facts := askpolicy.Facts{
		Kind:        askpolicy.KindPR,
		Author:      askpolicy.TrustTrusted,
		Draft:       pr.GetDraft(),
		Conflicting: pr.GetMergeableState() == "dirty",
		BehindBase:  pr.GetMergeableState() == "behind",
	}
	if c.isHiveAccount(pr.GetUser()) {
		facts.Author = askpolicy.TrustHive
	}

	artifact, err := review.LoadArtifact(opts.ReviewArtifactPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return none, OneRuleSweepKeptUnread
	}
	if _, held := artifact.VerdictHoldFor(repo, item.Number); held {
		return none, OneRuleSweepKeptReview
	}
	if agg, ok := artifact.AggregateFor(repo, item.Number, head); ok {
		if strings.TrimSpace(agg.DecisionQuestion) != "" {
			return none, OneRuleSweepKeptReview
		}
		facts.ChangesRequested = agg.Verdict == review.VerdictChangesRequested
	}
	facts.ReviewFinished = artifact.HasAggregateApproval(repo, item.Number, head)

	requested, pushed, err := c.sweepPersonChangeRequest(ctx, owner, name, item.Number, head)
	if err != nil {
		return none, OneRuleSweepKeptUnread
	}
	facts.PersonChangeRequest, facts.PushedSinceChangeRequest = requested, pushed

	target := PullRequest{Repo: item.Repo, Number: item.Number, HeadSHA: head}
	if c.enrichPRCI(ctx, &target) == nil {
		return none, OneRuleSweepKeptUnread
	}
	switch target.CIStatus {
	case "success":
		facts.CI = askpolicy.CIGreen
	case "failure":
		facts.CI = askpolicy.CIRed
	default:
		facts.CI = askpolicy.CIPending
	}

	// What a merge lane already saw on this head: the merge kind it may not
	// merge, a security gate, an unreadable file list.
	store := opts.Records
	if store == nil {
		store = stagelabels.Shared()
	}
	if rec, ok := store.Get(stagelabels.Key(repo, item.Number)); ok {
		facts.MergeKind = askpolicy.MergeKind(rec.MergeKindFor(head))
		current := rec.ActivityHead == "" || strings.EqualFold(rec.ActivityHead, head)
		if current && !strings.EqualFold(strings.TrimSpace(rec.Reason), sweepParkOwnReason) {
			facts = askpolicy.ApplyReason(facts, rec.Reason)
		}
	}
	return facts, ""
}

// sweepHoldLabel reports a label other than a hold that keeps a pull request
// from merging until a person decides.
func sweepHoldLabel(label string) bool {
	if decision := DecisionNeededLabelName(); decision != "" && strings.EqualFold(label, decision) {
		return true
	}
	return slices.ContainsFunc(PermanentExemptLabels, func(exempt string) bool { return strings.EqualFold(label, exempt) })
}

// sweepPersonChangeRequest reports a person's standing change request on the
// pull request, and whether head is newer than every such request.
func (c *Client) sweepPersonChangeRequest(ctx context.Context, owner, name string, number int, head string) (requested, pushedSince bool, err error) {
	var reviews []reviewgate.Review
	opts := &gh.ListOptions{PerPage: 100}
	for {
		page, resp, err := c.client.PullRequests.ListReviews(ctx, owner, name, number, opts)
		if err != nil {
			return false, false, err
		}
		for _, rv := range page {
			user := rv.GetUser()
			if user == nil || isBotUser(user) || c.isHiveAccount(user) {
				continue
			}
			reviews = append(reviews, reviewgate.Review{ID: rv.GetID(), Reviewer: user.GetLogin(), State: rv.GetState(), CommitID: rv.GetCommitID(), SubmittedAt: rv.GetSubmittedAt().Time})
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	pushedSince = true
	for _, rv := range reviewgate.Standing(reviews) {
		if rv.State == reviewgate.StateChangesRequested {
			requested = true
			pushedSince = pushedSince && !strings.EqualFold(rv.CommitID, head)
		}
	}
	return requested, requested && pushedSince, nil
}
