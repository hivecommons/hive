package dashboard

import (
	"fmt"
	"sort"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The CI lane for the generic Clanker role-work surface
// (clankerLaneCIQueue, hivecommons/hive#25060 follow-up).
//
// CI work is per pull request (a failing check on a specific head), not per
// issue, so it cannot be served by the issue lane. This file is the lane's one
// implementation: it reads the SAME actionable snapshot the review queue ranks,
// shapes each red or unstable PR into the shared clankerRoleWorkItem, and
// exposes the ONE selection function (clankerCIQueueCandidates) that both the
// listing and the claim-time re-check use. Reusing that selection is what makes
// a PR that turns green between listing and claim leave both.

const (
	// GitHub's raw CI status values the CI lane reads. "success" means the
	// head is green and there is no CI work; "failure" with at least one
	// failing check is red.
	clankerCIPRStatusSuccess = "success"
	clankerCIPRStatusFailure = "failure"
	// clankerCIQueueUnstable is GitHub's "unstable" reading folded onto this
	// lane: a check failed but the PR is not blocked, because every failing
	// check lies outside the base branch's required set. It is still CI work
	// (the advisory job is red), just not merge-blocking.
	clankerCIQueueUnstable = "unstable"
	// Log links for a CI item. The per-head checks page survives a run id not
	// being kept (FailingCheckRunIDs is never persisted to last-actionable),
	// so a worker always has somewhere to read the failure.
	clankerCIChecksURLTemplate   = "https://github.com/%s/commit/%s/checks"
	clankerCIPRChecksURLTemplate = "https://github.com/%s/pull/%d/checks"
)

// clankerCIQueuePRState classifies one PR for the CI lane: "red" when a
// required check failed, "unstable" when checks failed but nothing required
// did (GitHub reports such a PR mergeable-unstable), and "" when there is no
// CI work. A PR whose checks have gone green is "" and therefore leaves the
// lane: that is what makes an item disappear instead of being re-offered
// forever.
func clankerCIQueuePRState(pr ghpkg.PullRequest) string {
	if len(pr.FailingChecks) == 0 {
		return ""
	}
	// OnlyNonRequiredChecksFailing is the model's own "unstable" reading: the
	// base branch's required set is known and fully reported, and none of it
	// is failing. Such a PR is red only in an advisory job.
	if pr.OnlyNonRequiredChecksFailing() {
		return clankerCIQueueUnstable
	}
	if pr.CIStatus == clankerCIPRStatusFailure {
		return ghpkg.ReviewQueueCIRed
	}
	// A non-success CI with failing checks that is not red is unstable: work
	// exists, but it does not block a merge.
	if pr.CIStatus != clankerCIPRStatusSuccess {
		return clankerCIQueueUnstable
	}
	return ""
}

// clankerCIChecksURL is the log link carried on a CI item. It prefers the
// per-head checks page, which is stable even when no run id was kept, and
// falls back to the PR's checks page when the head is unknown.
func clankerCIChecksURL(repo, headSHA string, number int) string {
	if repo == "" {
		return ""
	}
	if headSHA != "" {
		return fmt.Sprintf(clankerCIChecksURLTemplate, repo, headSHA)
	}
	if number > 0 {
		return fmt.Sprintf(clankerCIPRChecksURLTemplate, repo, number)
	}
	return ""
}

// clankerCIQueueCandidate is one PR selected for the CI lane, before it is
// shaped into an item.
type clankerCIQueueCandidate struct {
	pr    ghpkg.PullRequest
	repo  string
	state string
}

// clankerCIQueueCandidates reads the actionable snapshot the review queue also
// reads and returns the PRs that currently carry CI work, newest first. It is
// the ONE selection used by both the listing and the claim-time re-check, so a
// PR that turns green between them leaves both.
func (s *Server) clankerCIQueueCandidates() []clankerCIQueueCandidate {
	out := []clankerCIQueueCandidate{}
	if s == nil {
		return out
	}
	actionable := s.lastActionableForPRModels()
	if actionable == nil {
		return out
	}
	org := ""
	if s.deps != nil && s.deps.Config != nil {
		org = s.deps.Config.Project.Org
	}
	for _, pr := range actionable.PRs.Items {
		if pr.Number <= 0 {
			continue
		}
		state := clankerCIQueuePRState(pr)
		if state == "" {
			continue
		}
		// A fork head the hive's App token cannot push, and whose author did
		// not allow maintainer edits, is not repairable here. Listing it
		// would spend a worker's whole session on an unpushable branch
		// (hivecommons/hive#7386).
		if pr.FromFork && !pr.MaintainerCanModify {
			continue
		}
		out = append(out, clankerCIQueueCandidate{
			pr:    pr,
			repo:  ghpkg.ReviewQueueFullRepo(pr.Repo, org),
			state: state,
		})
	}
	// Newest first, then a stable repo/number tie-break so two listings of an
	// unchanged snapshot agree.
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].pr.CreatedAt.Equal(out[j].pr.CreatedAt) {
			return out[i].pr.CreatedAt.After(out[j].pr.CreatedAt)
		}
		if out[i].repo != out[j].repo {
			return out[i].repo < out[j].repo
		}
		return out[i].pr.Number < out[j].pr.Number
	})
	return out
}

// clankerCIQueueStage is the PR's stage-label state, or "" when the engine has
// not seen it. It is carried so a worker can see a PR already in a merge train
// or parked, and choose a different item.
func clankerCIQueueStage(repo string, number int) string {
	store := stagelabels.Shared()
	if store == nil || repo == "" {
		return ""
	}
	rec, ok := store.Get(stagelabels.Key(repo, number))
	if !ok || rec.Stage == stagelabels.None {
		return ""
	}
	return rec.Stage.String()
}

// clankerCIQueueItems lists the CI lane's items and the lane's total depth
// (before the page limit), each marked with its live claim when held.
func (s *Server) clankerCIQueueItems(role string, limit int) ([]clankerRoleWorkItem, int) {
	items := []clankerRoleWorkItem{}
	cands := s.clankerCIQueueCandidates()
	claims := s.clankerLaneClaims()
	for _, c := range cands {
		if len(items) >= limit {
			break
		}
		item := clankerRoleWorkItem{
			Source:             string(clankerLaneCIQueue),
			Role:               role,
			Repo:               c.repo,
			Number:             c.pr.Number,
			HeadSHA:            c.pr.HeadSHA,
			Title:              c.pr.Title,
			URL:                c.pr.URL,
			Author:             c.pr.Author,
			Lane:               string(clankerLaneCIQueue),
			ClaimKey:           clankerLaneClaimKey(role, c.repo, c.pr.Number),
			CIState:            c.state,
			FailingChecks:      c.pr.FailingChecks,
			FailingCheckRunIDs: c.pr.FailingCheckRunIDs,
			ChecksURL:          clankerCIChecksURL(c.repo, c.pr.HeadSHA, c.pr.Number),
			Labels:             c.pr.Labels,
			Stage:              clankerCIQueueStage(c.repo, c.pr.Number),
		}
		if claims != nil {
			if claim, held := claims.liveClaim(role, c.repo, c.pr.Number); held {
				item.ClaimedBy = claim.Holder
				item.ClaimExpiresAt = claim.ExpiresAt
			}
		}
		items = append(items, item)
	}
	return items, len(cands)
}
