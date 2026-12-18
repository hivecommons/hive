package dashboard

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// ContributorAbandonRecord is one PR of a contributor the hive adopted
// (hivecommons/hive#15782). AdoptedIntoPR is the hive's superseding PR, 0
// while the adoption is in place on the contributor's own branch.
type ContributorAbandonRecord struct {
	Repo          string `json:"repo"`
	PR            int    `json:"pr"`
	AdoptedIntoPR int    `json:"adopted_into_pr"`
	Reason        string `json:"reason"`
	At            string `json:"at"`
}

func contributorAbandonKey(repo string, pr int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(pr)
}

// applyContributorAbandon adds rec to p once per PR. A later adoption of an
// already-counted PR (an in-place adoption re-homed onto hive/adopt-<n>, a
// re-adoption after an orphaned copy) only fills in the superseding PR the
// first record lacked; it never counts again. changed reports whether p
// needs saving, counted whether the counter moved.
func applyContributorAbandon(p *ContributorProfile, rec ContributorAbandonRecord) (changed, counted bool) {
	key := contributorAbandonKey(rec.Repo, rec.PR)
	for i := range p.AbandonedPRs {
		if contributorAbandonKey(p.AbandonedPRs[i].Repo, p.AbandonedPRs[i].PR) != key {
			continue
		}
		if p.AbandonedPRs[i].AdoptedIntoPR == 0 && rec.AdoptedIntoPR > 0 {
			p.AbandonedPRs[i].AdoptedIntoPR = rec.AdoptedIntoPR
			return true, false
		}
		return false, false
	}
	p.AbandonedPRs = append(p.AbandonedPRs, rec)
	p.Abandoned = len(p.AbandonedPRs)
	return true, true
}

// mergeContributorAbandons is the save-time reconcile: every record on disk
// survives, plus the incoming ones not already there (deduped per PR).
func mergeContributorAbandons(disk, incoming []ContributorAbandonRecord) []ContributorAbandonRecord {
	if len(disk) == 0 && len(incoming) == 0 {
		return nil
	}
	merged := &ContributorProfile{AbandonedPRs: append([]ContributorAbandonRecord(nil), disk...)}
	for _, rec := range incoming {
		applyContributorAbandon(merged, rec)
	}
	return merged.AbandonedPRs
}

// recordContributorAbandon persists one adoption against the author's
// contributor profile. Authors without a profile on this hive (people,
// other hives' clankers, bots) are not recorded.
func recordContributorAbandon(a automerge.ContributorAbandon) (counted bool, err error) {
	login := strings.TrimSpace(strings.TrimPrefix(a.Author, "@"))
	repo := strings.TrimSpace(a.Repo)
	if login == "" || repo == "" || a.PR <= 0 {
		return false, nil
	}
	at := a.At
	if at.IsZero() {
		at = time.Now()
	}
	rec := ContributorAbandonRecord{Repo: repo, PR: a.PR, AdoptedIntoPR: a.AdoptedIntoPR, Reason: a.Reason, At: at.UTC().Format(time.RFC3339)}
	for attempt := 0; attempt < 3; attempt++ {
		p := findContributor(login)
		if p == nil || !strings.EqualFold(p.GitHubUsername, login) {
			return false, nil
		}
		changed, counted := applyContributorAbandon(p, rec)
		if !changed {
			return false, nil
		}
		err = saveContributorProfile(p)
		if errors.Is(err, errProfileConflict) {
			continue
		}
		return counted, err
	}
	return false, err
}

// Abandoned implements automerge.ContributorAbandonSink.
func (h *ContributeWSHub) Abandoned(_ context.Context, a automerge.ContributorAbandon) {
	counted, err := recordContributorAbandon(a)
	if h != nil && h.server != nil {
		// An adopted PR is the hive's to finish: it leaves the clanker's
		// MTTR and is counted with its closed PRs (hivecommons/hive#20604).
		h.server.clankerLedger().Resolve(a.Repo, a.PR, clankerPRStateAbandoned, a.At)
	}
	h.releaseClaimsForAdoptedPR(a)
	if h == nil || h.logger == nil {
		return
	}
	if err != nil {
		h.logger.Warn("[contribute-ws] abandoned PR not recorded", "username", a.Author, "repo", a.Repo, "pr", a.PR, "error", err)
		return
	}
	if counted {
		h.logger.Info("[contribute-ws] abandoned PR recorded", "username", a.Author, "repo", a.Repo, "pr", a.PR, "adopted_into_pr", a.AdoptedIntoPR, "reason", a.Reason)
	}
}

// removeContributorAbandon drops the in-place record of repo#pr from p and
// reports whether p changed. A record the hive's superseding PR filled in
// (AdoptedIntoPR > 0) is a real re-home and stays.
func removeContributorAbandon(p *ContributorProfile, repo string, pr int) bool {
	key := contributorAbandonKey(repo, pr)
	for i := range p.AbandonedPRs {
		if contributorAbandonKey(p.AbandonedPRs[i].Repo, p.AbandonedPRs[i].PR) != key || p.AbandonedPRs[i].AdoptedIntoPR != 0 {
			continue
		}
		p.AbandonedPRs = append(p.AbandonedPRs[:i:i], p.AbandonedPRs[i+1:]...)
		p.Abandoned = len(p.AbandonedPRs)
		return true
	}
	return false
}

// revokeContributorAbandon takes one in-place adoption back off the
// author's profile (hivecommons/hive#25037).
func revokeContributorAbandon(a automerge.ContributorAbandon) error {
	login := strings.TrimSpace(strings.TrimPrefix(a.Author, "@"))
	repo := strings.TrimSpace(a.Repo)
	if login == "" || repo == "" || a.PR <= 0 {
		return nil
	}
	// Profile files are keyed by the stored casing; resolve it the way
	// recordContributorAbandon does so a lowercased author still finds it.
	cur := findContributor(login)
	if cur == nil || !strings.EqualFold(cur.GitHubUsername, login) {
		return nil
	}
	login = cur.GitHubUsername
	// Load, remove and save under the save lock, and save without merging the
	// disk copy back in: the merge is append-only and would restore the record.
	_, err := updateContributorProfileOpts(login, true, func(p *ContributorProfile) bool {
		return strings.EqualFold(p.GitHubUsername, login) && removeContributorAbandon(p, repo, a.PR)
	})
	return err
}

// AbandonRevoked implements automerge.ContributorAbandonRevokeSink.
func (h *ContributeWSHub) AbandonRevoked(_ context.Context, a automerge.ContributorAbandon) {
	err := revokeContributorAbandon(a)
	if h != nil && h.server != nil {
		h.server.clankerLedger().Reopen(a.Repo, a.PR)
	}
	if h == nil || h.logger == nil {
		return
	}
	if err != nil {
		h.logger.Warn("[contribute-ws] abandoned PR not revoked", "username", a.Author, "repo", a.Repo, "pr", a.PR, "error", err)
		return
	}
	h.logger.Info("[contribute-ws] abandoned PR revoked", "username", a.Author, "repo", a.Repo, "pr", a.PR)
}

// releaseClaimsForAdoptedPR frees the author's claim that was pinned to the PR
// the hive just adopted (hivecommons/hive#24824). The hive closed that PR and
// moved the work to its own copy, so the closed-unmerged hold of the #24247
// rule would otherwise keep the issue for the rest of its 24h TTL. Once the
// hive's copy merges, the normal partial-issue rules apply.
func (h *ContributeWSHub) releaseClaimsForAdoptedPR(a automerge.ContributorAbandon) {
	if h == nil || a.PR <= 0 {
		return
	}
	l := h.claimsLedger()
	if l == nil {
		return
	}
	login := strings.TrimSpace(strings.TrimPrefix(a.Author, "@"))
	for _, c := range l.List() {
		if c.Kind != claims.KindContributor || c.HolderID == "" || c.PRNumber != a.PR ||
			!strings.EqualFold(c.Holder, login) || !strings.EqualFold(c.PRRepo, strings.TrimSpace(a.Repo)) {
			continue
		}
		for _, r := range l.ReleaseByHolderID(c.HolderID, claims.ReasonPRAdopted, c.Key()) {
			if h.logger != nil {
				h.logger.Info("[claims] PR-held contributor claim released: PR adopted", "issue", r.Key(), "holder", r.Holder, "pr", r.PRNumber, "adopted_into_pr", a.AdoptedIntoPR)
			}
		}
	}
}

var (
	_ automerge.ContributorAbandonSink       = (*ContributeWSHub)(nil)
	_ automerge.ContributorAbandonRevokeSink = (*ContributeWSHub)(nil)
)
