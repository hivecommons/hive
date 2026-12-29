package github

import (
	"sort"
)

// WithNewerPRs returns base with every pull request the webhook path has read
// since base was listed (hivecommons/hive#28079).
//
// Two copies of the board exist. The governor's (live) is patched seconds
// after a delivery; the scheduler's (base), which carries the cycle's check
// results, is replaced only when an evaluation cycle ends. A reader of base
// alone misses a draft marked ready, a new pull request and a new head until
// then. When live comes from a newer listing it is returned as it is.
//
// A re-read is one GET and knows nothing about checks, so a pull request whose
// head did not move keeps base's check facts. base and live are not modified.
func WithNewerPRs(base, live *ActionableResult) *ActionableResult {
	if live == nil || base == live {
		return base
	}
	if base == nil || live.GeneratedAt.After(base.GeneratedAt) {
		return live
	}
	keys := make([]string, 0, len(live.WebhookPatches))
	for key, snap := range live.WebhookPatches {
		if snap.IsPR && snap.FetchedAt.After(base.GeneratedAt) {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return base
	}
	sort.Strings(keys)
	out := base.Clone()
	for _, key := range keys {
		snap := live.WebhookPatches[key]
		held, listed := out.listedUpdatedAt(snap.Repo, snap.Number, true)
		if !listed && !snap.Open() {
			continue
		}
		if listed && snap.Open() && !held.IsZero() && !snap.UpdatedAt.IsZero() && !held.Before(snap.UpdatedAt) {
			continue
		}
		prior := out.reviewablePR(snap.Repo, snap.Number)
		var known PullRequest
		if prior != nil {
			known = *prior
		}
		if !out.ApplyWebhookItem(snap) {
			continue
		}
		if row := out.reviewablePR(snap.Repo, snap.Number); row != nil && known.HeadSHA != "" && known.HeadSHA == row.HeadSHA {
			*row = known.withRereadFields(*row)
		}
	}
	return out
}

// reviewablePR is the pull request's row in the actionable or held list.
func (r *ActionableResult) reviewablePR(repo string, number int) *PullRequest {
	for _, list := range [][]PullRequest{r.PRs.Items, r.PRs.Held} {
		for i := range list {
			if sameItem(list[i].Repo, list[i].Number, repo, number) {
				return &list[i]
			}
		}
	}
	return nil
}

// withRereadFields is pr with the fields a re-read of the same head can
// change; everything the listing learned about the head stays.
func (pr PullRequest) withRereadFields(read PullRequest) PullRequest {
	pr.Title, pr.Labels, pr.ReviewClass = read.Title, read.Labels, read.ReviewClass
	pr.Draft, pr.State, pr.UpdatedAt = read.Draft, read.State, read.UpdatedAt
	pr.BaseRef, pr.BaseSHA, pr.BodyDigest = read.BaseRef, read.BaseSHA, read.BodyDigest
	pr.HoldSources = read.HoldSources
	pr.RequestedReviewers, pr.RequestedTeams = read.RequestedReviewers, read.RequestedTeams
	return pr
}
