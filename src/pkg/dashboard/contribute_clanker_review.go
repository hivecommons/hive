package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

const (
	clankerReviewAssignType   = "clanker_review_assign"
	clankerReviewResultType   = "clanker_review_result"
	capClankerReviewV1        = "clanker_review_v1"
	clankerReviewTaskIDPrefix = "crv-"
	clankerReviewRole         = scheduler.RoleReviewer
	clankerReviewSkipFor      = time.Hour
	clankerReviewDeclineFor   = time.Minute
	// clankerReviewOfferTTL bounds how long an unanswered offer fences its PR
	// and login. It is deliberately independent of the lane claim lifetime
	// (hub.clanker_lane_claim_ttl_s, default 60 s): a review runs far longer
	// than one claim period, and the claim is retaken when the result lands.
	clankerReviewOfferTTL = 2 * time.Hour
)

// clankerReviewDisconnectGrace is how long an offer outlives the last
// connection of the relay session it was made to. It outlasts the relay's
// longest reconnect backoff (MAX_RECONNECT_DELAY_MS, 60 s), so a socket blip
// does not throw away a review whose result is still coming, while a relay
// that crashed or was stopped stops fencing the PR well before the offer TTL.
// A variable so tests can shorten it.
var clankerReviewDisconnectGrace = 2 * time.Minute

type clankerReviewOffer struct {
	TaskID  string
	Repo    string
	Number  int
	HeadSHA string
	Title   string
	Login   string
	// Identity is identityOf the connection the offer was made to (login plus
	// relay session label), so disconnect and restart handling release only
	// that relay's review.
	Identity   string
	OfferedAt  time.Time
	Submitting bool
}

// live reports whether the offer still holds its PR and its login: it is
// being submitted, or it is inside the offer TTL.
func (o clankerReviewOffer) live(now time.Time) bool {
	return o.Submitting || now.Sub(o.OfferedAt) < clankerReviewOfferTTL
}

func (h *ContributeWSHub) isClankerReviewer(c *ContributorConnection) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return clankerReviewerLocked(c)
}

// clankerReviewerLocked reports whether c is an owner-assigned reviewer. The
// caller holds c.mu; isClankerReviewer is the locking form.
func clankerReviewerLocked(c *ContributorConnection) bool {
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
		if strings.EqualFold(offer.Login, login) && offer.live(now) {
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
		if offer.live(now) {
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
		if !offer.live(now) {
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
		h.clankerReviewOffers[taskID] = clankerReviewOffer{TaskID: taskID, Repo: entry.Repo, Number: entry.Number, HeadSHA: entry.HeadSHA, Title: entry.Title, Login: login, Identity: identityOf(c), OfferedAt: now}
		h.logger.Info("[contribute-ws] clanker review offered", "username", login, "task", taskID, "repo", entry.Repo, "number", entry.Number, "head", entry.HeadSHA)
		return &WSMessage{Type: clankerReviewAssignType, Seq: h.nextSeq(), Kind: "clanker-review", TaskID: taskID, Repo: entry.Repo, Number: entry.Number, HeadSHA: entry.HeadSHA, BaseBranch: entry.BaseRef, Title: entry.Title,
			URL: fmt.Sprintf("https://github.com/%s/pull/%d", entry.Repo, entry.Number), Forge: config.ForgeGitHub, Host: "github.com",
			Prompt: clankerReviewPrompt(entry)}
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

// abandonClankerReviews releases, without a cooldown, every offer that match
// selects and that is not already being submitted: its relay is gone, never
// started it, or lost the reviewer assignment. The PR goes back to the shared
// reviewer lane and the login back to ordinary dispatch at once instead of
// waiting out the offer TTL. A result that arrives later matches no offer
// and is refused.
func (h *ContributeWSHub) abandonClankerReviews(match func(clankerReviewOffer) bool, why string) int {
	h.clankerReviewMu.Lock()
	var dropped []clankerReviewOffer
	for _, offer := range h.clankerReviewOffers {
		if offer.Submitting || !match(offer) {
			continue
		}
		h.finishClankerReviewLocked(offer, 0)
		dropped = append(dropped, offer)
	}
	h.clankerReviewMu.Unlock()
	for _, offer := range dropped {
		h.logger.Info("[contribute-ws] clanker review offer released", "task", offer.TaskID, "username", offer.Login, "repo", offer.Repo, "number", offer.Number, "head", offer.HeadSHA, "reason", why)
	}
	return len(dropped)
}

// abandonClankerReviewsForIdentity releases the offers made to one relay
// session (identityOf).
func (h *ContributeWSHub) abandonClankerReviewsForIdentity(identity, why string) int {
	if identity == "" {
		return 0
	}
	return h.abandonClankerReviews(func(o clankerReviewOffer) bool { return strings.EqualFold(o.Identity, identity) }, why)
}

// clankerReviewReadyGrace keeps a `ready` that crossed a just-sent offer on
// the wire from releasing it: only an offer older than this is treated as
// lost when its relay session asks for new work.
const clankerReviewReadyGrace = 30 * time.Second

// abandonClankerReviewsOnReady releases the offers of a relay session that
// asked for ordinary work: a relay running a review never does, so it no
// longer has the review (it restarted or lost it).
func (h *ContributeWSHub) abandonClankerReviewsOnReady(identity string, now time.Time) int {
	if identity == "" {
		return 0
	}
	return h.abandonClankerReviews(func(o clankerReviewOffer) bool {
		return strings.EqualFold(o.Identity, identity) && now.Sub(o.OfferedAt) >= clankerReviewReadyGrace
	}, "the relay session asked for new work while holding the offer")
}

// abandonClankerReviewsForLogin releases every offer held by a GitHub login,
// whichever of its relay sessions it was made to.
func (h *ContributeWSHub) abandonClankerReviewsForLogin(login, why string) int {
	if strings.TrimSpace(login) == "" {
		return 0
	}
	return h.abandonClankerReviews(func(o clankerReviewOffer) bool { return strings.EqualFold(o.Login, login) }, why)
}

// identityConnected reports whether any registered connection carries identity.
func (h *ContributeWSHub) identityConnected(identity string) bool {
	h.mu.RLock()
	conns := make([]*ContributorConnection, 0, len(h.connections))
	for _, c := range h.connections {
		conns = append(conns, c)
	}
	h.mu.RUnlock()
	for _, c := range conns {
		c.mu.Lock()
		id := identityOf(c)
		c.mu.Unlock()
		if strings.EqualFold(id, identity) {
			return true
		}
	}
	return false
}

// releaseClankerReviewsAfterDisconnect runs when a connection is deregistered.
// A review holds no issue lease, so the ordinary disconnect release never
// reaches it: once no connection of that relay session has come back within
// clankerReviewDisconnectGrace, its offer is released instead of fencing the
// PR and the login until the offer TTL (a relay crash or restart mid-review).
func (h *ContributeWSHub) releaseClankerReviewsAfterDisconnect(identity string) {
	if h == nil || identity == "" || h.identityConnected(identity) {
		return
	}
	h.clankerReviewMu.Lock()
	held := false
	for _, offer := range h.clankerReviewOffers {
		if strings.EqualFold(offer.Identity, identity) {
			held = true
			break
		}
	}
	h.clankerReviewMu.Unlock()
	if !held {
		return
	}
	time.AfterFunc(clankerReviewDisconnectGrace, func() {
		select {
		case <-h.stopCh:
			return
		default:
		}
		if h.identityConnected(identity) {
			return
		}
		h.abandonClankerReviewsForIdentity(identity, "relay did not reconnect after a disconnect")
	})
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
	failure := ""
	switch {
	case msg.Result != "completed":
		failure = "relay reported the review failed"
		if msg.Reason != "" {
			failure += ": " + msg.Reason
		}
	case !offer.live(time.Now()):
		failure = "result arrived after the offer expired"
	default:
		if err := json.Unmarshal([]byte(msg.ReviewReport), &report); err != nil {
			failure = "review report is not valid JSON: " + err.Error()
		} else if report.Perspective != review.PerspectiveCorrectness {
			failure = fmt.Sprintf("review report perspective is %q, want %q", report.Perspective, review.PerspectiveCorrectness)
		}
	}
	if failure != "" {
		h.finishClankerReviewLocked(offer, clankerReviewSkipFor)
		h.clankerReviewMu.Unlock()
		h.logger.Info("[contribute-ws] clanker review failed", "task", msg.TaskID, "username", login, "repo", offer.Repo, "number", offer.Number, "head", offer.HeadSHA, "reason", failure)
		h.recordDecision(login, decisionRefused, msg.TaskID, offer.Repo, offer.Number, "clanker review not submitted: "+failure+"; head skipped for this contributor for "+clankerReviewSkipFor.String())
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
		// The configured claim lifetime is usually shorter than a review, so the
		// claim taken at offer time has normally lapsed by now. Retake it: this
		// succeeds when the claim is still ours or nobody else took the PR, and
		// refuses only when another worker legitimately holds it.
		if _, status, _ := h.server.clankerLaneClaims().Claim(clankerReviewRole, offer.Repo, offer.Number, string(clankerLaneReviewQueue), login); status != "claimed" && status != "renewed" {
			dropped("lane claim held elsewhere: " + status)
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
