package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

const (
	clankerReviewAssignType   = "clanker_review_assign"
	clankerReviewResultType   = "clanker_review_result"
	capClankerReviewV1        = "clanker_review_v1"
	clankerReviewTaskIDPrefix = "crv-"
	clankerReviewRole         = "reviewer"
	clankerReviewSkipFor      = time.Hour
	clankerReviewDeclineFor   = time.Minute
	clankerReviewOfferTTL     = clankerLaneClaimTTL // an offer is useless once its lane claim has lapsed
)

type clankerReviewOffer struct {
	TaskID     string
	Repo       string
	Number     int
	HeadSHA    string
	Title      string
	Login      string
	OfferedAt  time.Time
	Submitting bool
}

func (h *ContributeWSHub) isClankerReviewer(c *ContributorConnection) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.clankerAgent && normalizeAgentRole(c.role) == clankerReviewRole
}

func (h *ContributeWSHub) offerClankerReviewTask(c *ContributorConnection, now time.Time) *WSMessage {
	c.mu.Lock()
	supported := c.capabilities != nil && c.capabilities.DeclaresCapability(capClankerReviewV1)
	idle := c.currentTask == nil && !c.quotaHeld && !c.loginHeld && !c.busyElsewhere && !c.standbyDeclared
	backend := c.cliBackend
	c.mu.Unlock()
	if !supported {
		msg := h.taskUnavailable(taskUnavailableNoMatchingWork)
		msg.Message = clankerReviewUnsupportedMessage(backend)
		return msg
	}
	if !idle {
		return h.taskUnavailable(taskUnavailableNoMatchingWork)
	}
	if reason := repoScopeGateReason(c); reason != "" {
		return h.taskUnavailable(reason)
	}
	if msg := h.modelPendingGate(c); msg != nil {
		return msg
	}
	if reason := h.resumeGateReason(c); reason != "" {
		return h.taskUnavailable(reason)
	}
	if ok, _ := h.roleClaimAllowedForRunner(c, clankerReviewRole, true); !ok {
		return h.taskUnavailable(taskUnavailableRoleNotPermitted)
	}
	if _, held := h.contributorQuotaHoldActive(identityOf(c), now); held {
		return h.taskUnavailable(taskUnavailableNoMatchingWork)
	}
	snapshot, err := h.server.reviewQueueSnapshot(now)
	if err != nil {
		return h.taskUnavailable(taskUnavailableHubNotReady)
	}
	return h.claimClankerReview(c, snapshot.Queue, now)
}

// clankerReviewUnsupportedMessage explains why a reviewer relay that does not
// advertise clanker_review_v1 gets no review work. A current relay withholds
// the capability when its backend has no one-shot mode or no model login that
// survives the review sandbox, so "too old" alone would send the operator to
// wait for an update that never fixes it.
func clankerReviewUnsupportedMessage(backend string) string {
	b := strings.TrimSpace(backend)
	if b == "" {
		b = "its configured backend"
	} else {
		b = "backend " + b
	}
	return fmt.Sprintf("this relay does not support pull request review: either it predates review support (it updates automatically), or %s has no one-shot mode or no model credential the review sandbox keeps; switch to a backend that supports review", b)
}

// clankerReviewInFlight reports whether c's login holds a live review offer:
// the relay is running a review and is not idle for coverage or fix dispatch.
func (h *ContributeWSHub) clankerReviewInFlight(c *ContributorConnection, now time.Time) bool {
	login := decisionUsername(c)
	if login == "" {
		return false
	}
	h.clankerReviewMu.Lock()
	defer h.clankerReviewMu.Unlock()
	for _, offer := range h.clankerReviewOffers {
		if strings.EqualFold(offer.Login, login) && (offer.Submitting || now.Sub(offer.OfferedAt) < clankerReviewOfferTTL) {
			return true
		}
	}
	return false
}

// activeClankerReviewTasks projects the login-owned offers into task summaries
// for dispatch and the fleet. Reviews survive socket reconnects without issue
// leases, so the offer remains the source of truth until it finishes or expires.
func (h *ContributeWSHub) activeClankerReviewTasks(now time.Time) map[string]*WSTaskAssign {
	h.clankerReviewMu.Lock()
	defer h.clankerReviewMu.Unlock()
	tasks := make(map[string]*WSTaskAssign, len(h.clankerReviewOffers))
	for _, offer := range h.clankerReviewOffers {
		if offer.Submitting || now.Sub(offer.OfferedAt) < clankerReviewOfferTTL {
			tasks[strings.ToLower(offer.Login)] = &WSTaskAssign{
				TaskID: offer.TaskID, Kind: "clanker-review", Role: clankerReviewRole,
				Repo: offer.Repo, Number: offer.Number, Title: offer.Title,
				URL: fmt.Sprintf("https://github.com/%s/pull/%d", offer.Repo, offer.Number),
			}
		}
	}
	return tasks
}

func clankerReviewSkipKey(login, repo string, number int, head string) string {
	return fmt.Sprintf("%s|%s#%d@%s", strings.ToLower(login), strings.ToLower(repo), number, head)
}

// claimClankerReview serializes selection with result handling so one login
// cannot dispatch concurrent reviews through multiple ready frames.
func (h *ContributeWSHub) claimClankerReview(c *ContributorConnection, queue []ghpkg.ReviewQueueEntry, now time.Time) *WSMessage {
	cfg := h.server.deps.Config
	login := decisionUsername(c)
	scope := acknowledgedRepoScope(c)
	claims := h.server.clankerLaneClaims()
	h.clankerReviewMu.Lock()
	defer h.clankerReviewMu.Unlock()
	if h.clankerReviewOffers == nil {
		h.clankerReviewOffers = make(map[string]clankerReviewOffer)
	}
	for id, offer := range h.clankerReviewOffers {
		if !offer.Submitting && now.Sub(offer.OfferedAt) >= clankerReviewOfferTTL {
			delete(h.clankerReviewOffers, id)
			claims.Release(clankerReviewRole, offer.Repo, offer.Number, offer.Login)
		}
	}
	for key, until := range h.clankerReviewSkips {
		if !now.Before(until) {
			delete(h.clankerReviewSkips, key)
		}
	}
	for _, offer := range h.clankerReviewOffers {
		if strings.EqualFold(offer.Login, login) {
			return h.taskUnavailable(taskUnavailableNoMatchingWork)
		}
	}
	skippedForCooldown := false
	for _, entry := range queue {
		if entry.Reviewed || !entry.PendingSince.IsZero() || entry.Held || entry.HeadSHA == "" || entry.BaseRef == "" || strings.EqualFold(entry.Author, login) {
			continue
		}
		if !scope.allows(repoScopeID("github", "github.com", entry.Repo)) {
			continue
		}
		if ok, _ := cfg.Review.ExternalVerdicts.Allowed(login, entry.Repo); !ok {
			continue
		}
		if now.Before(h.clankerReviewSkips[clankerReviewSkipKey(login, entry.Repo, entry.Number, entry.HeadSHA)]) {
			skippedForCooldown = true
			continue
		}
		// An outstanding offer also fences the PR if its shared claim
		// expired while the relay was disconnected.
		inFlight := false
		for _, offer := range h.clankerReviewOffers {
			if strings.EqualFold(offer.Repo, entry.Repo) && offer.Number == entry.Number {
				inFlight = true
				break
			}
		}
		if inFlight {
			continue
		}
		_, status, _ := claims.Claim(clankerReviewRole, entry.Repo, entry.Number, string(clankerLaneReviewQueue), login)
		if status != "claimed" && status != "renewed" {
			continue
		}
		taskID := clankerReviewTaskIDPrefix + randomHex(8)
		h.clankerReviewOffers[taskID] = clankerReviewOffer{TaskID: taskID, Repo: entry.Repo, Number: entry.Number, HeadSHA: entry.HeadSHA, Title: entry.Title, Login: login, OfferedAt: now}
		h.logger.Info("[contribute-ws] clanker review offered", "username", login, "task", taskID, "repo", entry.Repo, "number", entry.Number, "head", entry.HeadSHA)
		return &WSMessage{Type: clankerReviewAssignType, Seq: h.nextSeq(), Kind: "clanker-review", TaskID: taskID, Repo: entry.Repo, Number: entry.Number, HeadSHA: entry.HeadSHA, BaseBranch: entry.BaseRef, Title: entry.Title, Prompt: clankerReviewPrompt(entry)}
	}
	msg := h.taskUnavailable(taskUnavailableNoMatchingWork)
	msg.Message = "no eligible review-queue pull request in a repository your external-verdict grant covers"
	if skippedForCooldown {
		msg.Message = "review work is unavailable; matching pull requests are temporarily on cooldown after a recent review attempt"
	}
	return msg
}

func clankerReviewPrompt(entry ghpkg.ReviewQueueEntry) string {
	return fmt.Sprintf(`You are reviewing exactly one pull request for a hive: %s#%d %q at head %s.
The checkout at the path given below is already at that head. Read the change with git (git log refs/hive/review-base..HEAD, git diff refs/hive/review-base...HEAD). Do not pick other work.

Hard rules:
- Do not push, comment, approve, request changes, merge, close, or edit labels, and do not read credential files. Your environment carries no GitHub credential; the hive posts your review.
- Judge correctness: does the change do what its title and commits say, without breaking anything? If you cannot verify a finding, drop it. Do not invent evidence.
- Write exactly one JSON object to the verdict file named below, shaped like:
  {"lane":"review-swarm","kind":"review","perspective":"correctness","verdict":"approve","repo":%q,"number":%d,"head_sha":%q,"summary":"one paragraph: the judgement and why","findings":[{"title":"short title","severity":"high","summary":"mechanism and consequence","file":"path/to/file","line":1}],"prs_opened":[],"beads_filed":[]}
  verdict is one of approve, changes_requested, requires_human, reject. repo, number and head_sha must be exactly the values above.
- Write the review comment for the PR, in Markdown, to the comment file named below.
When both files are written, exit.`, entry.Repo, entry.Number, entry.Title, entry.HeadSHA, entry.Repo, entry.Number, entry.HeadSHA)
}

func (h *ContributeWSHub) releaseClankerReviewOffer(taskID, login string, cooldown time.Duration) {
	h.clankerReviewMu.Lock()
	defer h.clankerReviewMu.Unlock()
	offer, ok := h.clankerReviewOffers[taskID]
	if !ok || offer.Submitting || !strings.EqualFold(offer.Login, login) {
		return
	}
	h.finishClankerReviewLocked(offer, cooldown)
}

func (h *ContributeWSHub) finishClankerReviewLocked(offer clankerReviewOffer, cooldown time.Duration) {
	if cooldown > 0 {
		if h.clankerReviewSkips == nil {
			h.clankerReviewSkips = make(map[string]time.Time)
		}
		h.clankerReviewSkips[clankerReviewSkipKey(offer.Login, offer.Repo, offer.Number, offer.HeadSHA)] = time.Now().Add(cooldown)
	}
	delete(h.clankerReviewOffers, offer.TaskID)
	h.server.clankerLaneClaims().Release(clankerReviewRole, offer.Repo, offer.Number, offer.Login)
}

func (s *wsSession) handleClankerReviewResult(msg WSMessage) {
	h := s.h
	login := decisionUsername(s.contributor)
	h.clankerReviewMu.Lock()
	offer, ok := h.clankerReviewOffers[msg.TaskID]
	if !ok || offer.Submitting || !strings.EqualFold(offer.Login, login) || msg.Repo != offer.Repo || msg.Number != offer.Number || msg.HeadSHA != offer.HeadSHA {
		h.clankerReviewMu.Unlock()
		h.recordDecision(login, decisionRefused, msg.TaskID, "", 0, "clanker_review_result matches no offer for this contributor")
		return
	}
	var report review.PerspectiveReport
	if msg.Result != "completed" || json.Unmarshal([]byte(msg.ReviewReport), &report) != nil || report.Perspective != review.PerspectiveCorrectness || time.Since(offer.OfferedAt) >= clankerReviewOfferTTL {
		h.finishClankerReviewLocked(offer, clankerReviewSkipFor)
		h.clankerReviewMu.Unlock()
		h.logger.Info("[contribute-ws] clanker review failed", "task", msg.TaskID, "reason", msg.Reason)
		return
	}
	if !strings.EqualFold(report.Repo, offer.Repo) || report.Number != offer.Number || !strings.EqualFold(report.HeadSHA, offer.HeadSHA) {
		h.finishClankerReviewLocked(offer, clankerReviewDeclineFor)
		h.clankerReviewMu.Unlock()
		h.recordDecision(login, decisionRefused, msg.TaskID, offer.Repo, offer.Number, "clanker review report target does not match offer; eligible to retry after cooldown")
		return
	}
	offer.Submitting = true
	h.clankerReviewOffers[msg.TaskID] = offer
	h.clankerReviewMu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cooldown := clankerReviewSkipFor
		defer func() {
			h.clankerReviewMu.Lock()
			defer h.clankerReviewMu.Unlock()
			h.finishClankerReviewLocked(offer, cooldown)
		}()
		dropped := func(why string) {
			h.logger.Warn("[contribute-ws] clanker review result not submitted", "task", msg.TaskID, "username", login, "repo", offer.Repo, "number", offer.Number, "head", offer.HeadSHA, "reason", why)
		}
		if reason := h.resumeGateReason(s.contributor); reason != "" {
			dropped("resume gate: " + reason)
			return
		}
		if ok, reason := h.roleClaimAllowedForRunner(s.contributor, clankerReviewRole, true); !ok {
			dropped("reviewer admission no longer allowed: " + reason)
			return
		}
		// A delayed result must still own the shared lane claim.
		if _, status, _ := h.server.clankerLaneClaims().Renew(clankerReviewRole, offer.Repo, offer.Number, login); status != "renewed" {
			dropped("lane claim not renewed: " + status)
			return
		}
		submit := h.clankerReviewSubmit
		if submit == nil {
			if h.server.deps == nil || h.server.deps.GHClient == nil {
				dropped("no GitHub client configured")
				return
			}
			h.server.installExternalReviewerGrant()
			submit = h.server.deps.GHClient.SubmitExternalVerdict
		}
		out, err := submit(ctx, ghpkg.ExternalVerdictRequest{Repo: offer.Repo, Number: offer.Number, HeadSHA: offer.HeadSHA, Login: login, Body: msg.ReviewBody, Report: msg.ReviewReport})
		if out.OK && err == nil {
			cooldown = 0
		}
		h.logger.Info("[contribute-ws] clanker review submitted", "task", msg.TaskID, "ok", out.OK, "status", out.Status, "reason", out.Reason, "error", err)
	}()
}
