package dashboard

import (
	"context"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Claimed is a short state (hivecommons/hive#26654). claims_evidence.go ends a
// relay's claim that shows no work; this file applies the same window to the two
// other automated holders: a lane worker and one of the hive's own agents.
// claims_person_quiet.go applies it to a person.

// claimReleaseReasonLaneQuiet is the lane release log's reason for it.
const claimReleaseReasonLaneQuiet = "no_evidence"

// workSignBy reports a timeline event that is work by the claim's holder. The
// hive, its own agents and every relay that pushes with the token the hive gave
// it act under one login, so under that login a commit naming the issue and a
// pull-request cross-reference count: a comment may be the hive's own
// bookkeeping. Anything a relay's owner does under their own login counts as
// isWorkSign says. A person's claim is kept only by that person's own activity
// (personWorkSign).
func (h *ContributeWSHub) workSignBy(c claims.Claim, e ghpkg.IssueEvent) bool {
	if c.Kind == claims.KindHuman {
		return personWorkSign(c, e)
	}
	if c.Kind != claims.KindAgent && isWorkSign(e, c.Holder) {
		return true
	}
	// Task-lent GitHub credentials open contributor relay PRs under the App
	// login. A cross-reference is still visible output from the holder's
	// claimed task; unlike a bot comment, it cannot be the claim bookkeeping
	// itself. The timeline event carries no task id to correlate with the
	// claim, so both the pull-request author and the actor that made the
	// cross-reference must be the hive's login, and a reported source
	// repository must be the claim's repository.
	if e.Event == "cross-referenced" && e.SourcePR > 0 &&
		(e.SourceRepo == "" || sameRepoSpelling(e.SourceRepo, c.Repo)) &&
		h.server != nil && h.server.deps != nil && h.server.deps.GHClient != nil {
		author := e.SourceAuthor
		if author == "" {
			author = e.Actor
		}
		if h.server.deps.GHClient.IsHiveAuthorLogin(author) && h.server.deps.GHClient.IsHiveAuthorLogin(e.Actor) {
			return true
		}
	}
	return e.Event == "referenced" && h.server != nil && h.server.deps != nil && h.server.deps.GHClient.IsHiveAuthorLogin(e.Actor)
}

// issueClaim is a lane worker's claim in the shape the evidence rule reads.
func (own clankerLaneClaim) issueClaim() claims.Claim {
	login, _, _ := strings.Cut(own.Holder, "#")
	return claims.Claim{Repo: own.Repo, Issue: own.Number, Holder: login, HolderID: own.Holder, Kind: claims.KindContributor, ClaimedAt: own.ClaimedAt}
}

// laneIssueClaims are the live lane claims, whose remembered signs of work must
// outlive a sweep of the claim ledger.
func (h *ContributeWSHub) laneIssueClaims() []claims.Claim {
	if h == nil || h.server == nil {
		return nil
	}
	var out []claims.Claim
	for _, own := range h.server.clankerLaneClaims().heldClaims() {
		out = append(out, own.issueClaim())
	}
	return out
}

// releaseQuietLaneClaim ends a lane worker's claim on an ISSUE when it renews
// past the window with no sign of work, and reports whether it did. A pull
// request's claim ends with its turn and is not judged here.
func (s *Server) releaseQuietLaneClaim(store *clankerLaneClaimStore, role, repo string, number int, holder string) bool {
	h := s.contributeHub
	if h == nil || resolveClankerLane(s.laneConfig(), role).Kind != clankerLaneIssues || !s.laneItemIsActionableIssue(repo, number) {
		return false
	}
	window, now := h.claimNoEvidenceWindow(), store.now()
	// The record, not liveClaim: a renewal is itself the proof that the worker
	// is there, and this asks about its work.
	own, ok := store.claimRecord(role, repo, number)
	if !ok || window <= 0 || !strings.EqualFold(own.Holder, holder) || now.Sub(own.ClaimedAt) < window {
		return false
	}
	c := own.issueClaim()
	if h.claimWorkEvidence(c) || h.recentWorkSign(c, now, window) {
		return false
	}
	status, _, _ := store.ReleaseWithOutcome(role, repo, number, holder, "abandoned", claimReleaseReasonLaneQuiet, "")
	// The turn was counted when the lane handed the issue out.
	return status == "released"
}

// taskSessionActivityLimit bounds how long changing session output alone can
// keep a claim. Both halves of the signal — the pane snapshot and the
// heartbeat that vouches for it — come from the contributor-operated relay,
// so like the work question's bound (workQuestionLimit, work_question.go) the
// signal cannot hold a claim for longer than this past the claim's ClaimedAt,
// which a renewal does not move: a relay that repaints its output forever (a
// patched relay on purpose, an honest CLI spinner by accident) would otherwise
// reopen the presence-only hold that no_evidence_release_s closed
// (hivecommons/hive#26491, hivecommons/hive#29473). Past the bound the rule
// proceeds as though the pane had gone quiet, and only the work question —
// whose answers carry their own bound — can still keep the claim.
const taskSessionActivityLimit = 3 * time.Hour

// recentTaskSessionActivity reports in-flight relay output, not the progress
// heartbeat by itself. The connection must still be fresh, its task lease
// must be renewing, and its pane snapshot must have changed inside window —
// and, like every keep-alive the relay reports about itself, no later than
// taskSessionActivityLimit past the claim. sessionActivityAt is the same read
// the monitor row makes; the two must not drift.
func (h *ContributeWSHub) recentTaskSessionActivity(c claims.Claim, now time.Time, window time.Duration) bool {
	targets, parked := h.connectionsWorkingClaimItem(c, now)
	if parked || len(targets) == 0 || window <= 0 {
		return false
	}
	for _, target := range targets {
		target.conn.mu.Lock()
		at := target.conn.sessionActivityAt(target.task.TaskID, c.ClaimedAt, now)
		target.conn.mu.Unlock()
		if !at.IsZero() && now.Sub(at) < window {
			return true
		}
	}
	return false
}

// releaseQuietAgentClaim ends one of the hive's own agents' claims on an issue
// once the window passed since the agent last showed work on it: a sign the hive
// saw it make (a claim, a start comment, a pull request), which renews the
// claim, or a commit that names the issue.
func (h *ContributeWSHub) releaseQuietAgentClaim(ledger *claims.Ledger, c claims.Claim, window time.Duration, now time.Time) bool {
	if now.Sub(c.LastRenewed()) < window || h.claimWorkEvidence(c) {
		return false
	}
	if _, covered := h.agentCoveringPR(c); covered || h.recentWorkSign(c, now, window) {
		return false
	}
	// A push to the issue's draft is work even when it has aged past the
	// window: the claim is still released, and the escalation gate does not
	// count it as a claim that moved nothing.
	ctx, cancel := context.WithTimeout(context.Background(), claimEvidenceReadTimeout)
	defer cancel()
	if pushed, err := h.draftCommitAt(ctx, c); err == nil && pushed.After(c.ClaimedAt) {
		ledger.NoteDraftPush(c)
	}
	if !ledger.ForceReleaseClaim(c, "", claimReleaseReasonNoEvidence) {
		return false
	}
	h.logger.Info("[claims] agent claim released: no sign of work on the issue", "issue", c.Key(), "holder", c.Holder, "claimed_for", now.Sub(c.ClaimedAt).String(), "window", window.String())
	h.simpleBookVanishedTurn(c.Key(), now)
	return true
}
