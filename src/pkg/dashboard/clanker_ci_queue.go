package dashboard

import (
	"fmt"
	"sort"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/review"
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
	// Log links for a CI item on GitHub. The per-head checks page survives a
	// run id not being kept (FailingCheckRunIDs is never persisted to
	// last-actionable), so a worker always has somewhere to read the failure.
	// The /checks paths are GitHub's; a PR on another forge links its own PR
	// page instead (clankerCIChecksURL).
	clankerCIGitHubHost          = "github.com"
	clankerCIChecksURLTemplate   = "https://%s/%s/commit/%s/checks"
	clankerCIPRChecksURLTemplate = "https://%s/%s/pull/%d/checks"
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

// Why a red or unstable PR is kept OFF the CI lane even though a check is
// failing. These are the hive's own "this red is not worth a repair session"
// readings (the dependency-bot red-CI rule, cmd/hive fixLoopStallSettledRed,
// PullRequest.AllFailuresBaseRed): a worker who took
// such a PR would spend the session and push nothing, the same waste the fork
// exclusion prevents (hivecommons/hive#7386).
const (
	// clankerCIExcludedChecksRunning: CI has not settled; the remaining shards
	// may still turn the head green or change which checks are red.
	clankerCIExcludedChecksRunning = "checks_running"
	// clankerCIExcludedExternal: every failing check was triaged as external
	// to the repository; no change on this branch can fix it.
	clankerCIExcludedExternal = "external_ci"
	// clankerCIExcludedTransient: every failing check was triaged as
	// transient; the fix is a re-run, not a commit.
	clankerCIExcludedTransient = "transient_ci"
	// clankerCIExcludedSharedIncident: the red is deferred to an open
	// [shared-ci] incident the repository is already tracking.
	clankerCIExcludedSharedIncident = "shared_ci_incident"
	// clankerCIExcludedBaseRed: every failing check is also red on the base
	// branch; the red is the base branch's, not this PR's.
	clankerCIExcludedBaseRed = "base_branch_red"
)

// clankerCIQueueExclusion names why pr, although red or unstable, is not CI
// work the lane should hand out; "" when it is.
func clankerCIQueueExclusion(pr ghpkg.PullRequest) string {
	switch {
	case pr.CIChecksRunning:
		return clankerCIExcludedChecksRunning
	case pr.ExternalCIDeferred:
		return clankerCIExcludedExternal
	case pr.TransientCITriaged:
		return clankerCIExcludedTransient
	case pr.SharedCIIncident != 0:
		return clankerCIExcludedSharedIncident
	case pr.AllFailuresBaseRed():
		return clankerCIExcludedBaseRed
	}
	return ""
}

// clankerCIChecksURL is the log link carried on a CI item. The host comes
// from the PR's own web URL, never assumed: on a mixed-forge hive a PR that
// lives on Gitea or Forgejo must not be linked to a same-named repository on
// github.com. On GitHub it prefers the per-head checks page, which is stable
// even when no run id was kept, and falls back to the PR's checks page when
// the head is unknown. On any other forge the /checks paths do not exist, so
// the PR's own page, where that forge shows its statuses, is the link.
func clankerCIChecksURL(repo, headSHA, prURL string, number int) string {
	if repo == "" {
		return ""
	}
	host := ghpkg.DependencyBotRedURLHost(prURL)
	switch {
	case host == "":
		// No readable URL on the record: the snapshot came from the GitHub
		// enumerator, whose records always carry one, so a blank means a
		// hand-built or legacy record and github.com is the only reading.
		host = clankerCIGitHubHost
	case !strings.EqualFold(host, clankerCIGitHubHost):
		return strings.TrimSpace(prURL)
	}
	if headSHA != "" {
		return fmt.Sprintf(clankerCIChecksURLTemplate, host, repo, headSHA)
	}
	if number > 0 {
		return fmt.Sprintf(clankerCIPRChecksURLTemplate, host, repo, number)
	}
	return ""
}

// clankerCIQueueCandidate is one PR selected for the CI lane, before it is
// shaped into an item.
type clankerCIQueueCandidate struct {
	pr    ghpkg.PullRequest
	repo  string
	state string
	// held is true when the PR came from the snapshot's held list (a
	// hold-gated PR whose CI was still enriched, hivecommons/hive#7438).
	held bool
	// fixer is the hive fix dispatcher's standing on this PR: queued behind
	// other fixes (position and count ahead) but not yet kicked.
	fixer governor.FixerQueueStatus
}

// clankerCIDispatchState is the fix dispatcher's record, read best-effort: a
// missing or unreadable file reads as "no fix pending", which only means the
// lane cannot see a hive fixer and the claim store alone keeps workers apart.
func clankerCIDispatchState() review.DispatchState {
	state, err := review.LoadDispatchState("")
	if err != nil {
		return review.DispatchState{}
	}
	return state
}

// clankerCIQueueCandidates reads the actionable snapshot the review queue also
// reads and returns the PRs that currently carry CI work, newest first. It is
// the ONE selection used by both the listing and the claim-time re-check, so a
// PR that turns green between them leaves both.
func (s *Server) clankerCIQueueCandidates() []clankerCIQueueCandidate {
	if s == nil {
		return []clankerCIQueueCandidate{}
	}
	return s.clankerCIQueueCandidatesFrom(s.lastActionableForPRModels())
}

// clankerCIQueueCandidatesFrom builds the lane from one already-read snapshot,
// so a caller that also reports the snapshot's staleness reads it once.
func (s *Server) clankerCIQueueCandidatesFrom(actionable *ghpkg.ActionableResult) []clankerCIQueueCandidate {
	out := []clankerCIQueueCandidate{}
	if s == nil || actionable == nil {
		return out
	}
	org := ""
	if s.deps != nil && s.deps.Config != nil {
		org = s.deps.Config.Project.Org
	}
	dispatch := clankerCIDispatchState()
	fixers := s.governorFixerQueue()
	// Items and Held together: a hold-gated PR keeps its CI enrichment on
	// Held precisely so a red held PR can still be repaired
	// (hivecommons/hive#7438), and every other CI-repair consumer reads both.
	consider := func(prs []ghpkg.PullRequest, held bool) {
		for _, pr := range prs {
			if pr.Number <= 0 {
				continue
			}
			state := clankerCIQueuePRState(pr)
			if state == "" {
				continue
			}
			// A fork head nobody but its author and the fork's owner can
			// push (maintainer edits off) is not repairable by a claimant
			// pushing with their own login. Listing it would spend a worker's
			// whole session on an unpushable branch (hivecommons/hive#7386).
			if pr.FromFork && !pr.MaintainerCanModify {
				continue
			}
			// A forward-merge sync branch (sync/v5-to-v6, a namespaced
			// variant, topup/…) is carried by its workflow and a maintainer,
			// not a repair push: a worker "fixing" one signs off other
			// people's commits (hivecommons/hive#29094). The same canonical
			// classifier every fix-lane path uses decides.
			if ghpkg.IsForwardMergeHead(pr.HeadRef) {
				continue
			}
			// A held PR a person opened is the person's: the hold keeps this
			// lane off it (hivecommons/hive#29094). The hive's own held PRs
			// stay offered — a hold-gated PR keeps its CI enrichment on Held
			// precisely so a red held PR can still be repaired
			// (hivecommons/hive#7438). A PR the relay opened on a person's
			// credentials is recognised by the relay's own record, the same
			// verified source the ci-failing.json stamp reads; the PR-body
			// attribution trailer decides nothing here (#29437).
			repo := ghpkg.ReviewQueueFullRepo(pr.Repo, org)
			relayOpened := held && s.deps != nil && s.deps.GHClient != nil && s.deps.GHClient.RelayOpenedPR(repo, pr.Number)
			if held && clankerCIQueuePersonAuthored(pr, repo, relayOpened) {
				continue
			}
			// A red the hive has already triaged as not fixable by a push
			// (still running, external, transient, shared incident, base
			// branch red) is the same session waste.
			if clankerCIQueueExclusion(pr) != "" {
				continue
			}
			// The hive's own fixer already holds a pending fix on this head:
			// offering it would let a Clanker and the hive push competing
			// fixes to one branch. The claim store cannot see the hive
			// fixer, so the lane must.
			if review.FixDispatchStatusFor(dispatch, repo, pr.Number, pr.HeadSHA).Active {
				continue
			}
			out = append(out, clankerCIQueueCandidate{
				pr:    pr,
				repo:  repo,
				state: state,
				held:  held,
				fixer: fixers[ghpkg.ReviewQueueKey(repo, pr.Number)],
			})
		}
	}
	consider(actionable.PRs.Items, false)
	consider(actionable.PRs.Held, true)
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

// clankerCIQueuePersonAuthored reports whether pr was opened by a person
// rather than the hive or a bot account: not App-authored, not authored by
// a non-human account (every bot login, this hive's included), not opened
// by the relay on a person's credentials, and not adopted in place (stage
// 074: the hive's fix lane owns that branch). It mirrors the ci-failing.json
// producer's PersonAuthored stamp (!adopted && !hiveAuthoredPR &&
// !AuthorNonHuman in merge_eligibility.go), whose hive-authorship half is
// verified — the GitHub author identity or the relay's agent_pr_created
// audit record, never the PR-body attribution trailer
// (hivecommons/hive#29437) — so this lane and the FIX-BEFORE-NEW block
// agree on whose held PR is whose (hivecommons/hive#29094). relayOpened is
// the relay-record answer for repo#number the caller read through the
// client's installed lookup; false when no record is installed, which
// leaves the PR the person's. repo is the canonical owner/name the stage
// store is keyed by.
func clankerCIQueuePersonAuthored(pr ghpkg.PullRequest, repo string, relayOpened bool) bool {
	if store := stagelabels.Shared(); store != nil && repo != "" {
		if rec, ok := store.Get(stagelabels.Key(repo, pr.Number)); ok && rec.AdoptedInPlace() {
			return false
		}
	}
	if pr.AppAuthored || pr.AuthorNonHuman || relayOpened {
		return false
	}
	return !strings.HasPrefix(strings.ToLower(strings.TrimSpace(pr.Author)), "app/")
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

// clankerLaneSnapshotMeta says how current the snapshot a lane page was built
// from is. The CI lane is served from the last stored enumeration, which can
// be a last-good copy for repos GitHub refused transiently or the copy
// restored from disk at startup; without this a worker reads a stale red as
// live and spends a session on a PR that is already green.
type clankerLaneSnapshotMeta struct {
	// SnapshotGeneratedAt is when the enumeration the page was built from
	// ran. Zero when no snapshot exists yet.
	SnapshotGeneratedAt time.Time `json:"snapshot_generated_at,omitzero"`
	// SnapshotStaleRepos lists repos whose share of the page is the previous
	// successful enumeration rather than this one (ActionableResult.StaleRepos).
	SnapshotStaleRepos []string `json:"snapshot_stale_repos,omitempty"`
	// SnapshotStaleSince is when that stale share was last read for real.
	SnapshotStaleSince time.Time `json:"snapshot_stale_since,omitzero"`
	// SnapshotRestoredAt is set while the page is built from the snapshot a
	// restarted process read back from disk, before its first enumeration.
	SnapshotRestoredAt time.Time `json:"snapshot_restored_at,omitzero"`
	// SnapshotStale is true when any of the above makes the page older than
	// the last enumeration cycle: a worker must re-check the head and the
	// checks on the forge before pushing.
	SnapshotStale bool `json:"snapshot_stale,omitempty"`
}

// clankerCISnapshotMeta reads the staleness markers off the actionable
// snapshot the CI lane is built from.
func clankerCISnapshotMeta(actionable *ghpkg.ActionableResult) clankerLaneSnapshotMeta {
	meta := clankerLaneSnapshotMeta{}
	if actionable == nil {
		return meta
	}
	meta.SnapshotGeneratedAt = actionable.GeneratedAt
	meta.SnapshotStaleRepos = actionable.StaleRepos
	meta.SnapshotStaleSince = actionable.StaleSince
	meta.SnapshotRestoredAt = actionable.RestoredAt
	meta.SnapshotStale = len(actionable.StaleRepos) > 0 || !actionable.StaleSince.IsZero() || !actionable.RestoredAt.IsZero()
	return meta
}

// clankerCIQueueItems lists the CI lane's offerable items (before the page
// limit), the rows a worker's nothing-to-push report withholds, and how
// current the snapshot they came from is. Offerable is the count a scaler or
// lane_total reads: candidates minus settled and withheld rows, pre-limit.
func (s *Server) clankerCIQueueItems(role string, limit int) ([]clankerRoleWorkItem, []clankerRoleWorkWithheld, int, clankerLaneSnapshotMeta) {
	items := []clankerRoleWorkItem{}
	withheld := []clankerRoleWorkWithheld{}
	actionable := s.lastActionableForPRModels()
	meta := clankerCISnapshotMeta(actionable)
	cands := s.clankerCIQueueCandidatesFrom(actionable)
	claims := s.clankerLaneClaims()
	if claims != nil {
		// A worker that released after a push settled the item: the claim
		// handler refuses it until the head moves or the window lapses, so
		// the lane must not advertise it. Passing the item's current head
		// lets a moved head clear the settlement, as on the fix lane.
		open := make([]clankerCIQueueCandidate, 0, len(cands))
		for _, c := range cands {
			if claims.settledFor(role, c.repo, c.pr.Number, c.pr.HeadSHA) {
				continue
			}
			open = append(open, c)
		}
		cands = open
	}
	offerable := 0
	for _, c := range cands {
		// A worker that already found nothing to push on this head
		// (not_writable, or a red no push can fix) is named, not offered
		// again — the same reading the fix lanes give a reported head, and
		// the only thing that stops a CI Clanker without push rights from
		// being handed the same red pull request every cycle.
		if row, held := s.laneNoWorkWithheld(claims, c.repo, c.pr.Number, c.pr.HeadSHA, c.pr.Title, c.pr.URL); held {
			withheld = append(withheld, row)
			continue
		}
		offerable++
		if len(items) >= limit {
			continue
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
			ChecksURL:          clankerCIChecksURL(c.repo, c.pr.HeadSHA, c.pr.URL, c.pr.Number),
			Labels:             c.pr.Labels,
			Stage:              clankerCIQueueStage(c.repo, c.pr.Number),
			Held:               c.held,
			FixerQueueStatus:   c.fixer,
		}
		if claims != nil {
			if claim, ok := claims.claimRecord(role, c.repo, c.pr.Number); ok {
				item.ClaimedBy = claim.Holder
				item.ClaimedSince = laneClaimWireTime(claim.ClaimedAt)
				item.ClaimExpiresAt = laneClaimWireTime(claim.ExpiresAt)
			} else if claim, held := claims.LiveFixClaim(c.repo, c.pr.Number); held {
				// A fixing claim is exclusive per PR across roles AND lanes
				// (takeLaneClaim routes a CI claim on a 070 row through
				// ClaimFixingExclusive too), so a ci-maintainer reading this
				// lane sees the scanner that holds the fix instead of a free
				// row its claim would be refused on — the same reading the
				// fixing lane gives every other issue-lane role.
				item.ClaimedBy = claim.Holder
				item.ClaimExpiresAt = claim.ExpiresAt
			}
		}
		items = append(items, item)
	}
	return items, withheld, offerable, meta
}
