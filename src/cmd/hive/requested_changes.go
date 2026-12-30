package main

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/review"
)

// The review planner reads the change request only for a head that is
// about to be reviewed. A settled head or an in-flight review already
// has its own snapshot. No GitHub reads are made by the tracker.
func requestedChangesForReview(ctx context.Context, reader reviewPlannerGitHub, pr github.PullRequest, repo string, artifact review.Artifact, state review.DispatchState, logger *slog.Logger) review.RequestedChanges {
	if agg, ok := artifact.AggregateForBody(repo, pr.Number, pr.HeadSHA, pr.BodyDigest); ok && agg.BodyDigest == pr.BodyDigest && len(agg.RequestedChanges) != 0 {
		return agg.RequestedChanges
	}
	for _, pending := range state.Pending {
		if pending.Repo == repo && pending.Number == pr.Number && pending.HeadSHA == pr.HeadSHA && pending.BodyDigest == pr.BodyDigest && len(pending.RequestedChanges) > 0 {
			return pending.RequestedChanges
		}
	}
	source, ok := reader.(interface {
		RequestedChanges(context.Context, github.PullRequest) (review.RequestedChanges, error)
	})
	if !ok {
		return nil
	}
	pr.Repo = repo
	points, err := source.RequestedChanges(ctx, pr)
	if err != nil && logger != nil {
		logger.Warn("Could not read the maintainer's requested changes", "repo", repo, "pr", pr.Number, "error", err)
	}
	return points
}

// The planner is read-only. Only the cycle that actually owns GitHub
// writes may try to clear the reviews, and only from the durable artifact.
func dismissCheckedChangeRequests(ctx context.Context, cfg *config.Config, client *github.Client, actionable *github.ActionableResult, logger *slog.Logger) {
	if client == nil || actionable == nil || cfg.Decisions.OneRuleMode() != config.OneRuleModeEnforce || !cfg.Decisions.OneRuleSettings().DismissStaleChangeRequest {
		return
	}
	artifact, err := review.LoadArtifact("")
	if err != nil {
		if logger != nil && !errors.Is(err, os.ErrNotExist) {
			logger.Warn("Could not read the review verdicts; no checked change request is dismissed", "error", err)
		}
		return
	}
	for _, pr := range actionable.PRs.Items {
		if !pr.HasOlderChangeRequest() || !reviewMergeReady(pr) || !cfg.Review.AdmitsPRLabels(pr.Labels) {
			continue
		}
		pr.Repo = fullRepoName(pr.Repo, cfg.Project.Org)
		agg, ok := artifact.AggregateForBody(pr.Repo, pr.Number, pr.HeadSHA, pr.BodyDigest)
		if !ok || len(agg.RequestedChanges) == 0 {
			continue
		}
		if err := client.DismissCheckedChangeRequests(ctx, pr, agg, automerge.NewMergerAuthorizer(cfg)); err != nil && logger != nil {
			logger.Warn("Could not dismiss the checked change request", "repo", pr.Repo, "pr", pr.Number, "head", pr.HeadSHA, "error", err)
		}
	}
}
