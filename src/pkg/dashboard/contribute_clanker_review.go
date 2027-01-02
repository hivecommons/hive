package dashboard

// Owner-assigned ClankeR reviews (hivecommons/hive#25133).
//
// An owner who picks "Acting as -> reviewer" on a contributor card puts that
// contributor's connected relay on the ClankeR path for the reviewer role
// (SetAssignedAgentRole / the connect path in contribute_ws.go). On its next
// ready such a relay is offered one PR from the hive's review queue as a
// clanker_review_assign frame, modelled on the eval task: no claim on an
// issue, no lease and no GitHub credential travel with it. The relay reviews a
// credential-free checkout and answers with clanker_review_result; the hub
// posts the review itself through SubmitExternalVerdict, as the connection's
// server-verified login, so every review.external_verdicts rule applies.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Frame and capability names for owner-assigned ClankeR reviews.
const (
	clankerReviewAssignType   = "clanker_review_assign"
	clankerReviewResultType   = "clanker_review_result"
	capClankerReviewV1        = "clanker_review_v1" // relay capability (relay_capabilities)
	clankerReviewTaskIDPrefix = "crv-"
	clankerReviewRole         = "reviewer"
	clankerReviewSkipFor      = time.Hour
	clankerReviewOfferTTL     = 2 * time.Hour
	clankerReviewSubmitWait   = 60 * time.Second
)

const (
	clankerReviewTooOldMessage = "this relay is too old to review pull requests; it will take review work after its next automatic update"
	clankerReviewNoWorkMessage = "no review-queue pull request in a repository your external-verdict grant covers"
)

// clankerReviewSignInMarker opens the failure reason a relay sends when its
// review backend cannot sign in (the relay's CLANKER_REVIEW_SIGNIN_PREFIX);
// clankerReviewSignInDecline is the task_declined reason it sends for every
// review after that. Both are matched here so the hub stops handing reviews
// to a login whose relay cannot run one, whatever relay version reports it.
const (
	clankerReviewSignInMarker  = "review backend cannot sign in"
	clankerReviewSignInDecline = "review_backend_sign_in"
	clankerReviewRefusalTTL    = time.Hour
)

type clankerReviewOffer struct {
	TaskID    string
	ConnID    string
	Repo      string
	Number    int
	HeadSHA   string
	Login     string
	OfferedAt time.Time
}

// clankerReviewRefusal is one login the hub offers no review for a while:
// its relay reported the review backend cannot sign in
// (hivecommons/hive#28572). Reason is the relay's own words (already
// token-redacted and truncated before it is stored) and Until when the hub
// starts trusting a fix without one.
type clankerReviewRefusal struct {
	Reason string
	Until  time.Time
}

// clankerReviewSkipKey names one PR head for one login.
func clankerReviewSkipKey(login, repo string, number int, head string) string {
	return fmt.Sprintf("%s|%s#%d@%s", strings.ToLower(strings.TrimSpace(login)), strings.ToLower(strings.TrimSpace(repo)), number, strings.TrimSpace(head))
}

// isClankerReviewer reports whether c is admitted on the ClankeR path for the
// reviewer role, the only connections offerClankerReviewTask serves.
func (h *ContributeWSHub) isClankerReviewer(c *ContributorConnection) bool {
	if h == nil || c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.clankerAgent && normalizeAgentRole(c.role) == clankerReviewRole
}

// clankerReviewQueueEntries is the review queue the offer walks, in rank order.
func (h *ContributeWSHub) clankerReviewQueueEntries(now time.Time) ([]ghpkg.ReviewQueueEntry, error) {
	if h.clankerReviewQueue != nil {
		return h.clankerReviewQueue(now)
	}
	if h.server == nil {
		return nil, fmt.Errorf("no hive server")
	}
	snapshot, err := h.server.reviewQueueSnapshot(now)
	if err != nil {
		return nil, err
	}
	return snapshot.Queue, nil
}

// pruneClankerReviewLocked drops expired offers (releasing their claims) and
// expired skips. The caller holds clankerReviewMu.
func (h *ContributeWSHub) pruneClankerReviewLocked(now time.Time) []clankerReviewOffer {
	var expired []clankerReviewOffer
	for id, offer := range h.clankerReviewOffers {
		if now.Sub(offer.OfferedAt) > clankerReviewOfferTTL {
			expired = append(expired, offer)
			delete(h.clankerReviewOffers, id)
		}
	}
	for key, until := range h.clankerReviewSkips {
		if !now.Before(until) {
			delete(h.clankerReviewSkips, key)
		}
	}
	for login, refusal := range h.clankerReviewRefusals {
		if !now.Before(refusal.Until) {
			delete(h.clankerReviewRefusals, login)
		}
	}
	return expired
}

// releaseClankerReviewClaim frees the lane claim an offer took.
func (h *ContributeWSHub) releaseClankerReviewClaim(offer clankerReviewOffer) {
	if h.server == nil {
		return
	}
	h.server.clankerLaneClaims().Release(clankerReviewRole, offer.Repo, offer.Number, offer.Login)
}

// clankerReviewsByConn copies the live review offers keyed by connection, a
// read for the fleet snapshot (hivecommons/hive#28572). Taken before the hub
// lock so clankerReviewMu never nests under it.
func (h *ContributeWSHub) clankerReviewsByConn() map[string]clankerReviewOffer {
	if h == nil {
		return nil
	}
	h.clankerReviewMu.Lock()
	defer h.clankerReviewMu.Unlock()
	out := make(map[string]clankerReviewOffer, len(h.clankerReviewOffers))
	for _, offer := range h.clankerReviewOffers {
		if offer.ConnID != "" {
			out[offer.ConnID] = offer
		}
	}
	return out
}

// renewClankerReviewClaims extends the lane claims of the offers this
// connection is working on. The heartbeat calls it, so a claim lives as long
// as its relay is connected and lapses on its own after a disconnect.
func (h *ContributeWSHub) renewClankerReviewClaims(c *ContributorConnection) {
	if h == nil || h.server == nil || c == nil {
		return
	}
	c.mu.Lock()
	connID := c.connID
	c.mu.Unlock()
	if connID == "" {
		return
	}
	var offers []clankerReviewOffer
	h.clankerReviewMu.Lock()
	for _, offer := range h.clankerReviewOffers {
		if offer.ConnID == connID {
			offers = append(offers, offer)
		}
	}
	h.clankerReviewMu.Unlock()
	for _, offer := range offers {
		h.server.clankerLaneClaims().Renew(clankerReviewRole, offer.Repo, offer.Number, offer.Login)
	}
}

// releaseClankerReviewOffer forgets an offer and releases its claim. Used
// when the assign frame cannot be sent and when the relay declines it.
func (h *ContributeWSHub) releaseClankerReviewOffer(taskID string) {
	if h == nil || taskID == "" {
		return
	}
	h.clankerReviewMu.Lock()
	offer, ok := h.clankerReviewOffers[taskID]
	if ok {
		delete(h.clankerReviewOffers, taskID)
	}
	h.clankerReviewMu.Unlock()
	if ok {
		h.releaseClankerReviewClaim(offer)
	}
}

// skipClankerReview keeps one PR head away from one login for
// clankerReviewSkipFor, after that login failed to review it.
func (h *ContributeWSHub) skipClankerReview(offer clankerReviewOffer, now time.Time) {
	h.clankerReviewMu.Lock()
	if h.clankerReviewSkips == nil {
		h.clankerReviewSkips = map[string]time.Time{}
	}
	h.clankerReviewSkips[clankerReviewSkipKey(offer.Login, offer.Repo, offer.Number, offer.HeadSHA)] = now.Add(clankerReviewSkipFor)
	h.clankerReviewMu.Unlock()
}

func newClankerReviewTaskID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return clankerReviewTaskIDPrefix + fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	return clankerReviewTaskIDPrefix + hex.EncodeToString(b[:])
}

// recordClankerReviewRefusal parks one login off the review lane: its relay
// reported (in its result frame or its task_declined) that its review backend
// cannot sign in, so a review handed to it would claim a pull request, hold
// it for a minute and die with no verdict. Reason is stored redacted and
// bounded, exactly as it is shown.
func (h *ContributeWSHub) recordClankerReviewRefusal(login, reason string, now time.Time) {
	if h == nil {
		return
	}
	login = strings.ToLower(strings.TrimSpace(login))
	if login == "" {
		return
	}
	if reason == "" {
		reason = clankerReviewSignInMarker
	}
	reason = truncateFailureReason(redactTokens(reason))
	h.clankerReviewMu.Lock()
	if h.clankerReviewRefusals == nil {
		h.clankerReviewRefusals = map[string]clankerReviewRefusal{}
	}
	h.clankerReviewRefusals[login] = clankerReviewRefusal{Reason: reason, Until: now.Add(clankerReviewRefusalTTL)}
	h.clankerReviewMu.Unlock()
	h.logger.Info("[contribute-ws] clanker review backend cannot sign in; offering no reviews to this login",
		"username", login, "until", now.Add(clankerReviewRefusalTTL).UTC().Format(time.RFC3339), "reason", reason)
}

// clankerReviewRefusalFor returns the live sign-in refusal for login, if any.
func (h *ContributeWSHub) clankerReviewRefusalFor(login string) (clankerReviewRefusal, bool) {
	if h == nil {
		return clankerReviewRefusal{}, false
	}
	login = strings.ToLower(strings.TrimSpace(login))
	if login == "" {
		return clankerReviewRefusal{}, false
	}
	now := time.Now()
	h.clankerReviewMu.Lock()
	defer h.clankerReviewMu.Unlock()
	refusal, ok := h.clankerReviewRefusals[login]
	if ok && !now.Before(refusal.Until) {
		delete(h.clankerReviewRefusals, login)
		return clankerReviewRefusal{}, false
	}
	return refusal, ok
}

// clankerReviewRefusalMessage is what a refused login is told: the relay's own
// reason (how to fix the sign-in) and that no review is coming until then.
func clankerReviewRefusalMessage(refusal clankerReviewRefusal) string {
	return fmt.Sprintf("no review work: your relay reported \"%s\"; reviews resume after the sign-in is fixed and the relay restarted, or in less than an hour", refusal.Reason)
}

// offerClankerReviewTask picks the first review-queue PR this reviewer
// ClankeR may review and returns its clanker_review_assign frame, or a
// task_unavailable saying why there is none. It never falls through to issue
// selection or eval.
//
// The contributor round-robin (hivecommons/hive#26271) follows the offer as it
// follows selectTask: the relay asks once the connection-level gates passed,
// a head that is another reviewer's turn is passed over, the offer books the
// hand-out, and the settle step undoes it when no assign frame came of it.
func (h *ContributeWSHub) offerClankerReviewTask(c *ContributorConnection, now time.Time) *WSMessage {
	turn := h.rotationRelayBegin(c)
	return h.rotationRelaySettle(c, turn, h.offerClankerReviewTaskInTurn(c, now), now)
}

// offerClankerReviewTaskInTurn is the offer itself.
func (h *ContributeWSHub) offerClankerReviewTaskInTurn(c *ContributorConnection, now time.Time) *WSMessage {
	c.mu.Lock()
	capable := c.capabilities != nil && c.capabilities.DeclaresCapability(capClankerReviewV1)
	busy := c.currentTask != nil || c.quotaHeld || c.loginHeld
	login := ""
	if c.profile != nil {
		login = c.profile.GitHubUsername
	}
	connID := c.connID
	c.mu.Unlock()
	if !capable {
		msg := h.taskUnavailable(taskUnavailableNoMatchingWork)
		msg.Message = clankerReviewTooOldMessage
		return msg
	}
	if busy || login == "" {
		return h.taskUnavailable(taskUnavailableNoMatchingWork)
	}
	// A relay that reported its review backend cannot sign in gets no review:
	// every one would claim a pull request it cannot review
	// (hivecommons/hive#28572). The message is the relay's own how-to-fix.
	if refusal, refused := h.clankerReviewRefusalFor(login); refused {
		msg := h.taskUnavailable(taskUnavailableNoMatchingWork)
		msg.Message = clankerReviewRefusalMessage(refusal)
		return msg
	}
	// The connection-level gates of selectTask apply to reviews too.
	if msg := h.selectionAdmissionGate(c); msg != nil {
		return msg
	}
	if msg := h.modelPendingGate(c); msg != nil {
		return msg
	}

	// A relay asks for work only when it holds none, so an offer still booked
	// for this connection was lost on the relay side: free its claim.
	h.clankerReviewMu.Lock()
	if h.clankerReviewOffers == nil {
		h.clankerReviewOffers = map[string]clankerReviewOffer{}
	}
	stale := h.pruneClankerReviewLocked(now)
	for id, offer := range h.clankerReviewOffers {
		if connID != "" && offer.ConnID == connID {
			stale = append(stale, offer)
			delete(h.clankerReviewOffers, id)
		}
	}
	skips := make(map[string]bool, len(h.clankerReviewSkips))
	for key := range h.clankerReviewSkips {
		skips[key] = true
	}
	h.clankerReviewMu.Unlock()
	for _, offer := range stale {
		h.releaseClankerReviewClaim(offer)
	}

	queue, err := h.clankerReviewQueueEntries(now)
	if err != nil {
		h.logger.Warn("[contribute-ws] clanker review queue unavailable", "username", login, "error", err)
		return h.taskUnavailable(taskUnavailableHubNotReady)
	}
	var cfg *config.Config
	if h.server != nil && h.server.deps != nil {
		cfg = h.server.deps.Config
	}
	if cfg == nil || h.server == nil {
		return h.taskUnavailable(taskUnavailableHubNotReady)
	}
	if cfg.HubView().ContributeSuspended {
		return h.taskUnavailable(taskUnavailableContributionSuspended)
	}
	repoScope := acknowledgedRepoScope(c)
	claims := h.server.clankerLaneClaims()
	// The relay is an idle reviewer that passed every connection-level gate:
	// it waits for heads in repositories its scope and its verdict grant
	// cover, the same test the REST reviewer lane asks with.
	h.rotationRelayAskReview(c, func(repo string) bool {
		if !repoScope.allows(repoScopeID(repoScopeDefaultForge, repoScopeDefaultHost, repo)) {
			return false
		}
		ok, _ := cfg.Review.ExternalVerdicts.Allowed(login, repo, cfg.ManagedRepos())
		return ok
	}, now)
	var prio *ghpkg.PriorityItemClassifier
	if rot, _ := h.rotationOn(c); rot != nil {
		prio = h.server.priorityClassifier()
	}
	waitForChecks := h.server.reviewWaitsForChecks()
	withheld := 0
	var chosen *ghpkg.ReviewQueueEntry
	for i := range queue {
		entry := queue[i]
		if entry.Reviewed || reviewerLaneDispatchPending(entry) || entry.Held || entry.HeadSHA == "" {
			continue
		}
		// Red heads are rework, and a head whose checks are running waits
		// for them (hivecommons/hive#27819).
		if entry.ReworkRequired() || (waitForChecks && entry.ChecksRunning) {
			continue
		}
		if strings.EqualFold(entry.Author, login) {
			continue
		}
		if !repoScope.allows(repoScopeID(repoScopeDefaultForge, repoScopeDefaultHost, entry.Repo)) {
			continue
		}
		// The same grant scopes the verdict route enforces decide which PRs
		// this login's owner-assigned ClankeR may pick up, so an @managed or
		// owner/* grant covers the review lane too.
		if ok, _ := cfg.Review.ExternalVerdicts.Allowed(login, entry.Repo, cfg.ManagedRepos()); !ok {
			continue
		}
		if skips[clankerReviewSkipKey(login, entry.Repo, entry.Number, entry.HeadSHA)] {
			continue
		}
		// A live claim means someone is reviewing this PR, also when the
		// holder is another relay of this login.
		if _, held := claims.liveClaim(clankerReviewRole, entry.Repo, entry.Number); held {
			continue
		}
		// A head kept for another reviewer whose worker is waiting is
		// passed over; it is still on offer to that reviewer.
		item := h.server.reviewRotationItem(prio, entry.Repo, entry.Number)
		v := h.rotationRelayVerdict(c, item, now)
		if v.Withheld {
			withheld++
			continue
		}
		if !h.server.claimRelayReview(entry.Repo, entry.Number, login) {
			continue
		}
		chosen = &entry
		h.rotationRelayGrant(c, item, v.Continuity, now)
		break
	}
	if chosen == nil {
		msg := h.taskUnavailable(taskUnavailableNoMatchingWork)
		if withheld == 0 {
			// Otherwise the settle step says whose turn kept it.
			msg.Message = clankerReviewNoWorkMessage
		}
		return msg
	}
	taskID := newClankerReviewTaskID()
	h.clankerReviewMu.Lock()
	h.clankerReviewOffers[taskID] = clankerReviewOffer{
		TaskID:    taskID,
		ConnID:    connID,
		Repo:      chosen.Repo,
		Number:    chosen.Number,
		HeadSHA:   chosen.HeadSHA,
		Login:     login,
		OfferedAt: now,
	}
	h.clankerReviewMu.Unlock()
	h.logger.Info("[contribute-ws] clanker review offered",
		"username", login, "task", taskID, "repo", chosen.Repo, "number", chosen.Number, "head", chosen.HeadSHA)
	url := chosen.URL
	if url == "" {
		url = fmt.Sprintf("https://github.com/%s/pull/%d", chosen.Repo, chosen.Number)
	}
	return &WSMessage{
		Type:    clankerReviewAssignType,
		Seq:     h.nextSeq(),
		Kind:    "clanker-review",
		TaskID:  taskID,
		Repo:    chosen.Repo,
		Number:  chosen.Number,
		HeadSHA: chosen.HeadSHA,
		Title:   chosen.Title,
		URL:     url,
		// The relay's repository-scope check identifies the repository by
		// forge and host; the review route is GitHub only.
		Forge:  config.ForgeGitHub,
		Host:   "github.com",
		Prompt: clankerReviewPrompt(*chosen),
	}
}

// clankerReviewPrompt is the one-PR, correctness-only review brief.
func clankerReviewPrompt(entry ghpkg.ReviewQueueEntry) string {
	ref := fmt.Sprintf("%s#%d", entry.Repo, entry.Number)
	return fmt.Sprintf(`You are reviewing exactly one pull request for a hive: %s %q at head %s.
The checkout at the path given below is already at that head. Read the change with git (git log origin/HEAD..HEAD, git diff origin/HEAD...HEAD). Do not pick other work.

Hard rules:
- Do not push, comment, approve, request changes, merge, close, or edit labels. You have no GitHub credential; the hive posts your review.
- Judge correctness: does the change do what its title and commits say, without breaking anything? If you cannot verify a finding, drop it. Do not invent evidence.
- Write exactly one JSON object to the verdict file named below, shaped like:
  {"lane":"review-swarm","kind":"review","perspective":"correctness","verdict":"approve","repo":"%s","number":%d,"head_sha":"%s","summary":"one paragraph: the judgement and why","findings":[{"title":"short title","severity":"high","summary":"mechanism and consequence","file":"path/to/file","line":1}],"prs_opened":[],"beads_filed":[]}
  verdict is one of approve, changes_requested, requires_human, reject. repo, number and head_sha must be exactly the values above.
- Write the review comment for the PR, in Markdown, to the comment file named below.
When both files are written, exit.
`, ref, entry.Title, entry.HeadSHA, entry.Repo, entry.Number, entry.HeadSHA)
}

// submitClankerReviewVerdict posts one review through the external-verdict
// route. Tests replace it with clankerReviewSubmit.
func (h *ContributeWSHub) submitClankerReviewVerdict(ctx context.Context, req ghpkg.ExternalVerdictRequest) (ghpkg.ExternalVerdictResult, error) {
	if h.clankerReviewSubmit != nil {
		return h.clankerReviewSubmit(ctx, req)
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return ghpkg.ExternalVerdictResult{Reason: "review verdict recording is not available on this hive"}, nil
	}
	h.server.installExternalReviewerGrant()
	return h.server.deps.GHClient.SubmitExternalVerdict(ctx, req)
}

// handleClankerReviewResult takes a relay's clanker_review_result. Only the
// connection's own login can answer its own offer, for the PR it was
// offered; the hub then submits the verdict as that login, off the read loop.
func (s *wsSession) handleClankerReviewResult(msg WSMessage) {
	h := s.h
	if s.contributor == nil {
		return
	}
	login := decisionUsername(s.contributor)
	h.clankerReviewMu.Lock()
	offer, ok := h.clankerReviewOffers[msg.TaskID]
	matches := ok && strings.EqualFold(offer.Login, login) &&
		strings.EqualFold(strings.TrimSpace(msg.Repo), offer.Repo) && msg.Number == offer.Number
	if matches {
		delete(h.clankerReviewOffers, msg.TaskID)
	}
	h.clankerReviewMu.Unlock()
	if !matches {
		h.logger.Warn("[contribute-ws] clanker_review_result matches no offer",
			"username", login, "task", msg.TaskID, "repo", msg.Repo, "number", msg.Number)
		h.recordDecision(login, decisionRefused, msg.TaskID, "", 0,
			"clanker_review_result matches no offer for this contributor")
		return
	}
	now := time.Now()
	if msg.Result == "failed" || strings.TrimSpace(msg.ReviewReport) == "" {
		h.skipClankerReview(offer, now)
		h.releaseClankerReviewClaim(offer)
		h.logger.Info("[contribute-ws] clanker review failed",
			"username", login, "task", offer.TaskID, "repo", offer.Repo, "number", offer.Number,
			"reason", truncateFailureReason(msg.Reason))
		// A sign-in failure is the relay's, not the pull request's: record it
		// so the hub offers this login no review until the sign-in is fixed,
		// and surface it on the connection like a task failure
		// (hivecommons/hive#28572).
		if strings.Contains(strings.ToLower(msg.Reason), clankerReviewSignInMarker) {
			h.recordClankerReviewRefusal(offer.Login, msg.Reason, now)
			s.contributor.mu.Lock()
			s.contributor.lastFailure = &ContributorFailure{
				TaskID:    offer.TaskID,
				Repo:      offer.Repo,
				Number:    offer.Number,
				Reason:    truncateFailureReason(redactTokens(msg.Reason)),
				Permanent: true,
				At:        now.UTC().Format(time.RFC3339),
			}
			s.contributor.mu.Unlock()
		}
		return
	}
	s.contributor.mu.Lock()
	model := s.contributor.model
	s.contributor.mu.Unlock()
	req := ghpkg.ExternalVerdictRequest{
		Repo:        offer.Repo,
		Number:      offer.Number,
		HeadSHA:     offer.HeadSHA,
		Login:       offer.Login,
		Body:        msg.ReviewBody,
		Report:      msg.ReviewReport,
		ReviewModel: model,
	}
	submit := func() {
		ctx, cancel := context.WithTimeout(context.Background(), clankerReviewSubmitWait)
		defer cancel()
		defer h.releaseClankerReviewClaim(offer)
		out, err := h.submitClankerReviewVerdict(ctx, req)
		reason := out.Reason
		if err != nil && reason == "" {
			reason = err.Error()
		}
		h.logger.Info("[contribute-ws] clanker review submitted",
			"username", offer.Login, "task", offer.TaskID, "repo", offer.Repo, "number", offer.Number,
			"ok", out.OK, "status", out.Status, "reason", reason)
		if !out.OK {
			h.skipClankerReview(offer, time.Now())
		}
	}
	if h.clankerReviewRun != nil {
		h.clankerReviewRun(submit)
		return
	}
	go submit()
}
