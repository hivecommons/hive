package dashboard

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Claimed is a short state (hivecommons/hive#26654): a claim is kept by work on
// THAT issue, not by a worker that is merely connected. This file reads the two
// signs the hub has beside a pull request: the worker's own progress reports for
// the task, and the holder's activity on the issue's timeline.

const (
	// claimWorkReadInterval bounds how often one claim's timeline is read again
	// after a read that failed.
	claimWorkReadInterval = 5 * time.Minute
	// claimWorkReadTimeout bounds one read; the sweep runs on a shared tick.
	claimWorkReadTimeout = 10 * time.Second
	// claimReleaseReasonLaneQuiet is recorded when a lane worker's renewal is
	// refused for the same rule.
	claimReleaseReasonLaneQuiet = "no_evidence"
	// claimWorkCommitEvent is a commit whose message names the issue.
	claimWorkCommitEvent = "referenced"
)

// claimWorkEvents are the timeline events that are work when the holder made
// them: a progress comment, a commit or a pull request that names the issue.
var claimWorkEvents = []string{"commented", claimWorkCommitEvent, "cross-referenced"}

// claimTimelineRead reads an issue's timeline; tests replace it.
var claimTimelineRead = func(ctx context.Context, s *Server, repo string, number int, since time.Time) ([]ghpkg.IssueEvent, error) {
	if s == nil || s.deps == nil || s.deps.GHClient == nil {
		return nil, nil
	}
	return s.deps.GHClient.IssueTimelineSince(ctx, repo, number, since)
}

// claimWorkerSilent reports that every session on the task stopped sending
// progress for it. A session whose last report is unknown is not silent.
func claimWorkerSilent(targets []evidencelessTarget, now time.Time) bool {
	return !slices.ContainsFunc(targets, func(t evidencelessTarget) bool {
		return t.heard.IsZero() || now.Sub(t.heard) < config.ClaimNoHeartbeatRelease
	})
}

// claimForgeWork reports work by the claim's holder on the issue inside the
// last window. It costs one read per window and claim. An unreadable timeline
// keeps the claim: unknown is not a verdict.
func (h *ContributeWSHub) claimForgeWork(c claims.Claim, window time.Duration, now time.Time) bool {
	key := releasedClaimKey(c.HolderID, c.Key())
	h.reaperMu.Lock()
	if h.workSeen == nil {
		h.workSeen, h.workRead = map[string]time.Time{}, map[string]time.Time{}
	}
	for k, at := range h.workRead {
		if now.Sub(at) > releasedClaimRetention {
			delete(h.workRead, k)
			delete(h.workSeen, k)
		}
	}
	seen, read := h.workSeen[key], h.workRead[key]
	h.reaperMu.Unlock()
	if now.Sub(seen) < window || (read.After(seen) && now.Sub(read) < claimWorkReadInterval) {
		return true
	}
	since := now.Add(-window)
	if c.ClaimedAt.After(since) {
		since = c.ClaimedAt
	}
	ctx, cancel := context.WithTimeout(context.Background(), claimWorkReadTimeout)
	defer cancel()
	events, err := claimTimelineRead(ctx, h.server, c.Repo, c.Issue, since)
	h.reaperMu.Lock()
	defer h.reaperMu.Unlock()
	if err != nil {
		h.workRead[key] = now
		h.logger.Warn("[claims] could not read the issue's timeline for signs of work; the claim is kept for now", "issue", c.Key(), "holder", c.Holder, "error", err)
		return true
	}
	delete(h.workRead, key)
	delete(h.workSeen, key)
	for _, ev := range events {
		if h.claimWorkBy(c, ev) && ev.At.After(h.workSeen[key]) {
			h.workSeen[key] = ev.At
			h.workRead[key] = ev.At
		}
	}
	return now.Sub(h.workSeen[key]) < window
}

// claimWorkBy reports a timeline event that is work by the claim's holder. The
// hive's own agents and the hive itself post under one login, so for an agent
// only a commit that names the issue counts here: a comment or a link may be
// the hive's own bookkeeping.
func (h *ContributeWSHub) claimWorkBy(c claims.Claim, ev ghpkg.IssueEvent) bool {
	if c.Kind == claims.KindAgent {
		return ev.Event == claimWorkCommitEvent && h.server != nil && h.server.deps != nil && h.server.deps.GHClient.IsHiveAuthorLogin(ev.Actor)
	}
	return strings.EqualFold(ev.Actor, c.Holder) && slices.Contains(claimWorkEvents, ev.Event)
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
	login, _, _ := strings.Cut(holder, "#")
	c := claims.Claim{Repo: repo, Issue: number, Holder: login, HolderID: holder, Kind: claims.KindContributor, ClaimedAt: own.ClaimedAt}
	if h.claimWorkEvidence(c) || h.claimForgeWork(c, window, now) {
		return false
	}
	status, _, _ := store.ReleaseWithOutcome(role, repo, number, holder, "abandoned", claimReleaseReasonLaneQuiet, "")
	if status != "released" {
		return false
	}
	h.simpleBookVanishedTurn(c.Key(), now)
	return true
}

// releaseQuietAgentClaim ends one of the hive's own agents' claims on an issue
// once the window passed since the agent last showed work on it: a sign the hive
// saw it make (a claim, a start comment, a pull request), which renews the
// claim, or a commit that names the issue.
func (h *ContributeWSHub) releaseQuietAgentClaim(ledger *claims.Ledger, c claims.Claim, window time.Duration, now time.Time) bool {
	if now.Sub(ledger.LastRenewed(c)) < window || h.claimWorkEvidence(c) {
		return false
	}
	if _, covered := h.agentCoveringPR(c); covered || h.claimForgeWork(c, window, now) || !ledger.ForceReleaseClaim(c, "", claimReleaseReasonNoEvidence) {
		return false
	}
	h.logger.Info("[claims] agent claim released: no sign of work on the issue", "issue", c.Key(), "holder", c.Holder, "claimed_for", now.Sub(c.ClaimedAt).String(), "window", window.String())
	h.simpleBookVanishedTurn(c.Key(), now)
	return true
}
