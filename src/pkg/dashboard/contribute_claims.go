package dashboard

import (
	"context"
	"fmt"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
)

// Issue claims on the contribute hub (hivecommons/hive#8380).
//
// Reading: the enumerator decorates each actionable issue with any LIVE claim
// (claimed_by / claim_expires_at / claim_source, pkg/github issue_claims.go).
// The admission ladder reads those fields — through claimFromIssueMap, the one
// reader — and withholds a claimed issue exactly as it withholds one an open
// PR claims. Nothing here fetches from GitHub to decide admission.
//
// Writing: when a relay contributor takes a lease, the hub posts the claim
// comment on the issue through the existing forge seam, but ONLY when the
// contributor's tier sits at a mode that may write issue comments
// (agentmode.CanComment, reached through the pkg/github seam). Below that the claim is recorded on the lease alone,
// so the runs API still shows it while the forge stays untouched.
//
// Everything is gated on governor.claims.enabled; with it off every function
// here is a no-op and no listing carries a claim field.

// claimCommentTimeout bounds the claim comment post so a slow forge cannot
// hold the assignment hostage — the lease is already committed and the
// task_assign is what the relay is waiting for. Same bound as the plan mirror.
const claimCommentTimeout = 15 * time.Second

// claimLabeler is the stage seam: the claim is a fact for the stage engine
// (ADR-0025), which re-reads the issue and leaves exactly one `stage/*`
// label (hivecommons/hive#12512), so a claim landing after the reconciler
// staged the issue replaces that stage.
type claimLabeler interface {
	StageFacts() stageengine.FactSink
	IssueStageRef(repo string, number int) stageengine.Ref
}

// claimsEnabled reports governor.claims.enabled for this hub.
func (h *ContributeWSHub) claimsEnabled() bool {
	return h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil &&
		h.server.deps.Config.Governor.Claims.Enabled
}

// claimTTL is governor.claims.ttl_s with the default applied.
func (h *ContributeWSHub) claimTTL() time.Duration {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return ghpkg.IssueClaimDefaultTTL
	}
	return h.server.deps.Config.Governor.Claims.EffectiveTTL()
}

func (h *ContributeWSHub) claimCommentsEnabled() bool {
	return h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil ||
		h.server.deps.Config.Governor.Claims.CommentEnabled()
}

func (h *ContributeWSHub) claimLabelsEnabled() bool {
	return h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil ||
		h.server.deps.Config.Governor.Claims.LabelEnabled()
}

// claimFromIssueMap reads the enumerator's claim fields off one actionable
// issue and reports the claim if it is live at now. It is the single reader
// for the contribute queue and selectTask, so both surfaces judge liveness
// identically. With claims disabled it never reports a claim, whatever the
// map carries, so turning the feature off releases everything at once.
func (h *ContributeWSHub) claimFromIssueMap(issue map[string]any, now time.Time) (ghpkg.IssueClaimMark, bool) {
	if !h.claimsEnabled() {
		return ghpkg.IssueClaimMark{}, false
	}
	identity, _ := issue["claimed_by"].(string)
	raw, _ := issue["claim_expires_at"].(string)
	if identity == "" || raw == "" {
		return ghpkg.IssueClaimMark{}, false
	}
	expires, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return ghpkg.IssueClaimMark{}, false
	}
	source, _ := issue["claim_source"].(string)
	claim := ghpkg.IssueClaimMark{Identity: identity, ExpiresAt: expires, Source: source}
	if !claim.Live(now) {
		return ghpkg.IssueClaimMark{}, false
	}
	return claim, true
}

// claimCommenterFor returns the forge seam the hub posts claims through: the
// injected recorder (tests) or the wired GitHub client. Nil when neither is
// present, in which case a claim is lease-only.
func (h *ContributeWSHub) claimCommenterFor() planIssueCommenter {
	if h == nil {
		return nil
	}
	if h.claimCommenter != nil {
		return h.claimCommenter
	}
	if h.server != nil && h.server.deps != nil && h.server.deps.GHClient != nil {
		return h.server.deps.GHClient
	}
	return nil
}

// claimIdentityFor names the claimant for a relay assignment: the
// contributor's GitHub login when known, else its hub identity.
func claimIdentityFor(c *ContributorConnection) string {
	if c != nil && c.profile != nil && c.profile.GitHubUsername != "" {
		return c.profile.GitHubUsername
	}
	return identityOf(c)
}

// recordAgentClaim asserts the claim for a task the hub just leased to a
// relay contributor. It always records the claim on the lease (so the runs
// API shows it); it posts the claim comment on the issue only when the
// contributor's tier maps to a mode that may write issue comments and a
// commenter is wired. A failed post is logged and leaves the lease claim
// standing — the assignment is never refused over a comment. It returns the
// recorded claim and whether the comment was posted; the zero claim and false
// when claims are off or the task is not a GitHub issue.
func (h *ContributeWSHub) recordAgentClaim(ctx context.Context, c *ContributorConnection, taskID, repoFull string, number int, now time.Time) (ghpkg.IssueClaimMark, bool) {
	if !h.claimsEnabled() || c == nil || repoFull == "" || number <= 0 {
		return ghpkg.IssueClaimMark{}, false
	}
	// No label recheck here: selectTask's live gate (assignGateRefusal) read
	// the issue BEFORE the lease, claim and mint, and refused a held or
	// untriaged issue there. A recheck at this point could only log while
	// the task_assign went out anyway — the hold-on-assign incident.
	claim := ghpkg.IssueClaimMark{
		Identity:  claimIdentityFor(c),
		StartedAt: now,
		ExpiresAt: now.Add(h.claimTTL()),
		Source:    ghpkg.IssueClaimSourceLease,
	}
	if h.claimsLedger() != nil {
		if h.claimCommentsEnabled() {
			claim.Source = ghpkg.IssueClaimSourceMarker
		}
		h.setLeaseClaim(identityOf(c), taskID, claim, h.claimCommentsEnabled())
		h.logger.Info("[contribute-ws] issue claim mirrored by ranked claim ledger",
			"username", identityOf(c), "task", taskID, "repo", repoFull, "number", number,
			"claim_expires_at", claim.ExpiresAt.UTC().Format(time.RFC3339))
		return claim, false
	}
	tier := ""
	if c.profile != nil {
		tier = c.profile.TrustTier
	}
	canComment, mode := ghpkg.IssueClaimTierCanComment(ghpkg.TokenTier(tier))
	posted := false
	if commenter := h.claimCommenterFor(); commenter != nil && canComment {
		postCtx, cancel := context.WithTimeout(ctx, claimCommentTimeout)
		defer cancel()
		body := ghpkg.IssueClaimCommentBody(claim.Identity, claim.StartedAt, claim.ExpiresAt)
		if err := postClaimComment(postCtx, commenter, repoFull, number, body); err != nil {
			h.logger.Warn("[contribute-ws] issue claim comment failed; claim recorded on the lease only",
				"username", identityOf(c), "task", taskID, "repo", repoFull, "number", number, "error", err)
		} else {
			posted = true
			claim.Source = ghpkg.IssueClaimSourceMarker
			if labeler, ok := commenter.(claimLabeler); ok && h.claimLabelsEnabled() {
				fact := stageengine.ClaimFact{Holder: claim.Identity, Kind: claims.KindContributor, Until: claim.ExpiresAt}
				if err := labeler.StageFacts().Claimed(postCtx, labeler.IssueStageRef(repoFull, number), fact); err != nil {
					h.logger.Warn("[contribute-ws] issue claim label failed; comment remains authoritative",
						"username", identityOf(c), "task", taskID, "repo", repoFull, "number", number, "error", err)
				}
			}
			h.logger.Info("[contribute-ws] issue claim posted",
				"username", identityOf(c), "task", taskID, "repo", repoFull, "number", number,
				"claim_expires_at", claim.ExpiresAt.UTC().Format(time.RFC3339))
		}
	} else {
		h.logger.Info("[contribute-ws] issue claim recorded on the lease only",
			"username", identityOf(c), "task", taskID, "repo", repoFull, "number", number,
			"tier", tier, "mode", mode, "can_comment", canComment)
	}
	h.setLeaseClaim(identityOf(c), taskID, claim, posted)
	return claim, posted
}

// claimNoteFolder is the optional seam a commenter offers to deliver a note
// as a section of the item's single hive status comment in quiet
// notification mode (*ghpkg.Client.PostClaimNote). Claim readers scan
// every hive comment body for the `<!-- hive:claim … -->` marker, so the
// marker inside a status section is as authoritative as its own comment.
type claimNoteFolder interface {
	PostClaimNote(ctx context.Context, repo string, number int, body string) error
}

// postClaimComment posts the claim marker comment, folding it into the
// status comment when the commenter can and quiet mode asks for it.
func postClaimComment(ctx context.Context, commenter planIssueCommenter, repo string, number int, body string) error {
	if folder, ok := commenter.(claimNoteFolder); ok {
		return folder.PostClaimNote(ctx, repo, number, body)
	}
	return commenter.CreateIssueComment(ctx, repo, number, body)
}

// mergedClaimStaleDetail is the #8003 question put to a maintainer: which PR
// fixed it, how long ago, and what the two possible answers are. The age is
// in whole days because the point is "days, not hours" — the hold has already
// outlasted every automatic bound.
func mergedClaimStaleDetail(claim ghpkg.IssueClaim, now time.Time) string {
	days := int(now.Sub(claim.SettledAt()).Hours() / 24)
	unit := "days"
	if days == 1 {
		unit = "day"
	}
	return fmt.Sprintf("Fixed by %s %d %s ago; the issue is still open — close it or say what remains", mergedClaimBy(claim), days, unit)
}

// mergedClaimBy names what a merged claim says fixed the issue, for the
// merged_pr_claim and merged_claim_stale details: the merged PR, or the
// verified no_work_needed verdict and the PR it cited.
func mergedClaimBy(claim ghpkg.IssueClaim) string {
	// "merged" is said only when the claim records a merge. Only a merged
	// or settled claim reaches these reasons, and a verdict citing an open
	// PR is not settled, but the prose must never assert a merge the ledger
	// lacks.
	pr := "PR"
	if claim.MergedPR {
		pr = "merged PR"
	}
	by := "a merged pull request"
	if claim.PRNumber > 0 {
		by = fmt.Sprintf("%s #%d", pr, claim.PRNumber)
	}
	if claim.Source == ghpkg.ClaimSourceVerdict {
		by = "a verified no_work_needed verdict"
		if claim.PRNumber > 0 {
			by = fmt.Sprintf("a verified no_work_needed verdict citing %s #%d", pr, claim.PRNumber)
		}
	}
	return by
}

// mergedPRClaimDetail is the merged_pr_claim sentence: what fixed the issue,
// how long ago it merged, and that the hold waits for the issue to close.
// The pull request is merged, so it never says "open" or "existing" the way
// the open_pr_claim detail does. A settled claim also says when a maintainer
// will be asked (merged_claim_stale); an unsettled one (an external author's
// merged PR) never reaches that reason, so it does not promise it.
func mergedPRClaimDetail(claim ghpkg.IssueClaim, now time.Time) string {
	detail := "Fixed by " + mergedClaimBy(claim)
	at := claim.MergedAt
	if at.IsZero() {
		at = claim.SettledAt()
	}
	if !at.IsZero() {
		switch days := int(now.Sub(at).Hours() / 24); {
		case days < 1:
			detail += " less than a day ago"
		case days == 1:
			detail += " 1 day ago"
		default:
			detail += fmt.Sprintf(" %d days ago", days)
		}
	}
	detail += "; waiting for the issue to be closed"
	if claim.Settled() {
		detail += fmt.Sprintf(". After %d days a maintainer is asked to close it or say what remains", int(ghpkg.SettledClaimStaleAfter.Hours()/24))
	}
	return detail
}
