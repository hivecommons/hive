package dashboard

import (
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/worksource"
)

// One draft, one worker, whichever way it was offered.
//
// The draft pull request an ended hive task left behind is offered twice: as
// rework, from the fix queue or the role-work lane (workflow_simple_own_draft.go),
// and as its issue, with the job of finishing that draft
// (contribute_unfinished_draft.go). The one-fixer rule (fixer_exclusivity.go)
// compares pull request numbers and the one-issue rule
// (issue_worker_exclusivity.go) issue numbers, so neither saw the other offer.
// Each side asks here, and decides under the lock those two rules share.

// draftFixStores reads, before any lock is taken, what draftFixHolder needs
// from disk.
func (h *ContributeWSHub) draftFixStores(now time.Time) *fixerEvidence {
	return h.fixerStores(fixerAsker{forIssue: true}, now)
}

// draftFixHolder returns who is fixing draft pull request repo#number now: a
// relay from the fix queue, or a role-work lane worker. e is draftFixStores.
func (h *ContributeWSHub) draftFixHolder(e *fixerEvidence, repo string, number int) (clankerLaneClaim, bool) {
	var holder clankerLaneClaim
	d, own := h.liveFixDispatchFor(repo, number, e.now)
	if own {
		holder = h.fixDispatchHolderClaim(d, repo, number)
	} else {
		holder, own = laneFixClaimOn(h.liveLaneFixClaims(), repo, number)
	}
	e.readLive()
	hold, held := e.whoIsFixing(repo, number, "")
	if h.server.takesFixerHold(fixerCallerDraft, repo, number, own, hold, held) {
		return hold.claim, held
	}
	return holder, own
}

// draftIssueWorker returns the relay whose current task is the issue that
// draft pull request repo#number covers.
func (h *ContributeWSHub) draftIssueWorker(repo string, number int) (clankerLaneClaim, bool) {
	if h == nil || number <= 0 {
		return clankerLaneClaim{}, false
	}
	for _, d := range h.draftIssueWorkers() {
		if d.number == number && sameRepoSpelling(d.repo, repo) {
			return d.worker, true
		}
	}
	return clankerLaneClaim{}, false
}

// draftOfferedAsIssue reports that draft pull request repo#number can also be
// had as its issue: an issue on offer has the draft as its never-merge claim.
// That is how a relay with no role is handed such a draft
// (contribute_unfinished_draft.go). A pull request with a stage record is no
// draft and is left to the fix queue.
func (h *ContributeWSHub) draftOfferedAsIssue(repo string, number int) bool {
	if h == nil || h.server == nil || number <= 0 {
		return false
	}
	if _, recorded := h.stageStoreOrShared().Get(stagelabels.Key(repo, number)); recorded {
		return false
	}
	h.server.statusMu.RLock()
	status := h.server.status
	h.server.statusMu.RUnlock()
	if status == nil {
		return false
	}
	found := false
	for _, r := range status.Repos {
		if !sameLaneRepo(r.Full, repo) {
			continue
		}
		forEachActionableIssue(nil, "", r.Full, r.ActionableIssues, func(_ map[string]any, ref worksource.Ref) {
			if found {
				return
			}
			claim, ok := h.neverMergePRClaim(r.Full, ref.Number)
			found = ok && claim.PRNumber == number
		})
	}
	return found
}

// neverMergePRClaim returns the ledger's claim on issue repoFull#number when
// it is an open pull request of the same repository that will not merge as it
// stands, which is how a draft is recorded.
func (h *ContributeWSHub) neverMergePRClaim(repoFull string, number int) (ghpkg.IssueClaim, bool) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.IssueClaimed == nil || number <= 0 {
		return ghpkg.IssueClaim{}, false
	}
	claim, ok := h.server.deps.IssueClaimed(repoFull, number)
	if !ok {
		if bare := repoNameOnly(repoFull); bare != "" && bare != repoFull {
			claim, ok = h.server.deps.IssueClaimed(bare, number)
		}
	}
	if !ok || !claim.NeverMerges || claim.MergedPR || claim.PRNumber <= 0 {
		return ghpkg.IssueClaim{}, false
	}
	if claim.PRRepo != "" && !sameRepoSpelling(claim.PRRepo, repoFull) {
		return ghpkg.IssueClaim{}, false
	}
	return claim, true
}
