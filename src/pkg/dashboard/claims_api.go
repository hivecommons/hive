package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hooks"
	"github.com/hivecommons/hive/pkg/worksource"
)

// Issue claims (hivecommons/hive#8380).
//
// The worker-claim ledger records who is actively working an issue — a human
// session, a hub-kicked agent, a relay contributor ("clanker"), or an external
// author — ranked human > agent > contributor > external. The dashboard is the
// hub-side seam: it exposes the ledger over HTTP for hivectl and the UI,
// auto-records a contributor claim whenever the relay hands out a task,
// releases it with the lease, excludes claimed items from selectTask, and
// turns a takeover into a targeted yank so the displaced clanker stops and
// picks up different work.

const (
	claimsOwnerFallbackHolder = "owner"
	claimsRepoSep             = "/"
)

// claimsLedger returns the worker-claim ledger or nil when the feature is off.
func (s *Server) claimsLedger() *claims.Ledger {
	if s == nil || s.deps == nil {
		return nil
	}
	return s.deps.IssueClaims
}

// IssueClaims exposes the worker-claim ledger to cmd/hive seams that only
// hold the dashboard (the eval cycle's kick delivery hook). Nil when off.
func (s *Server) IssueClaims() *claims.Ledger { return s.claimsLedger() }

func (h *ContributeWSHub) claimsLedger() *claims.Ledger {
	if h == nil || h.server == nil {
		return nil
	}
	return h.server.claimsLedger()
}

func (s *Server) registerClaimsRoutes() {
	s.mux.HandleFunc("GET /api/claims", s.handleClaimsList)
	s.mux.HandleFunc("GET /api/claims/{owner}/{repo}/{number}", s.handleClaimGet)
	s.mux.HandleFunc("POST /api/claims/{owner}/{repo}/{number}", s.handleClaimCreate)
	s.mux.HandleFunc("DELETE /api/claims/{owner}/{repo}/{number}", s.handleClaimRelease)
	s.registerPRAuthorRoutes() // same caller identity rules
}

// InstallClaimHooks wires the ledger's takeover hook to the relay yank so a
// contributor displaced by a higher-ranked claim is told to stop and is handed
// other work at once. cmd/hive calls it once after the ledger is constructed;
// the GitHub-facing side effects (comments, labels) are chained by the caller.
func (s *Server) InstallClaimHooks(base claims.Hooks) {
	l := s.claimsLedger()
	if l == nil {
		return
	}
	l.SetCommitCheck(s.integrationClaimCommit)
	prevTaken := base.OnTakenOver
	prevClaimed, prevReleased, prevOverride := base.OnClaimed, base.OnReleased, base.OnOwnerOverride
	base.OnClaimed = func(c claims.Claim, outcome claims.Outcome) {
		// An open rework call is accepted by the holder renewing or re-claiming
		// through this same claim path (claims_rework.go), so no new wire
		// mechanism is needed for the acceptance signal.
		s.contributeHub.noteReworkAccepted(c, outcome)
		s.integrationClaimObserved(c)
		if prevClaimed != nil {
			prevClaimed(c, outcome)
		}
	}
	base.OnReleased = func(c claims.Claim, reason string) {
		if reason != claims.ReasonExpired {
			s.contributeHub.noteContributorClaimReleased(c, reason)
		}
		s.integrationRelease(c.Key(), c.Holder, uint64(c.ClaimedAt.UnixNano()), reason)
		if prevReleased != nil {
			prevReleased(c, reason)
		}
		s.contributorReleasedForHumanClaim(c, reason)
	}
	base.OnOwnerOverride = func(c claims.Claim, actor, reason string) {
		if prevOverride != nil {
			prevOverride(c, actor, reason)
		}
		s.auditOwnerUnclaim(c, actor, reason)
	}
	base.OnTakenOver = func(now, previous claims.Claim) {
		s.contributeHub.noteContributorClaimReleased(previous, "claim takeover")
		s.integrationRelease(previous.Key(), previous.Holder, uint64(previous.ClaimedAt.UnixNano()), "claim takeover")
		s.integrationClaimObserved(now)
		if prevTaken != nil {
			prevTaken(now, previous)
		}
		s.preemptDisplacedHolder(now, previous)
	}
	l.SetHooks(base)
}

// auditOwnerUnclaim records a hive owner's `/unclaim` comment releasing a
// claim someone else held (hivecommons/hive#24823) as the same claim_release
// audit row a dashboard or admin MCP release writes, with the owner as the
// actor. Those releases audit in handleClaimRelease; this one has no request.
// The actor arrives through the ledger's OnOwnerOverride hook from the caller
// that read the owner's comment, never from the reason text, which a holder's
// own release can set to anything.
func (s *Server) auditOwnerUnclaim(c claims.Claim, actor, reason string) {
	if actor == "" {
		return
	}
	s.AuditLog(actor, "claim_release", claimReleaseAuditDetail(c, reason), "")
}

// preemptDisplacedHolder is the "stop work and move on" signal for a relay
// contributor whose claim was taken over. Agents and humans are told via the
// GitHub comment; only a relay session has a live channel the hub can yank.
func (s *Server) preemptDisplacedHolder(now, previous claims.Claim) {
	if previous.Kind != claims.KindContributor || s.contributeHub == nil {
		return
	}
	reason := fmt.Sprintf("preempted: %s claimed by %s (%s)", previous.Key(), now.Holder, now.Kind)
	released, assigned := s.contributeHub.PreemptContributorIssue(previous.HolderID, previous.Repo, previous.Issue, reason)
	if released == 0 {
		// No live socket to yank (#4260 resumable-lease case): revoke the lease
		// itself so a reconnecting relay cannot resume the item it lost.
		if s.contributeHub.revokeLeaseForKey(previous.HolderID, previous.Key()) {
			s.logger.Info("[claims] revoked lease of a disconnected contributor after claim takeover",
				"issue", previous.Key(), "holder_id", previous.HolderID)
		}
	}
	next := ""
	if assigned != nil && assigned.Type == "task_assign" {
		next = assigned.TaskKey
		if next == "" {
			next = claims.Key(assigned.Repo, assigned.Number)
		}
	}
	s.logger.Info("[claims] contributor preempted by claim takeover",
		"issue", previous.Key(), "holder", previous.Holder, "holder_id", previous.HolderID,
		"by", now.Holder, "by_kind", now.Kind, "released", released, "reassigned_to", next)
	s.AuditLog(now.Holder, "claim_preempt", fmt.Sprintf("%s taken from %s (%s); released=%d next=%s",
		previous.Key(), previous.Holder, previous.Kind, released, next), "")
}

// contributorReleasedForHumanClaim is the "a person claimed it" half of the
// precedence rule (hivecommons/hive#18899). The admission check refuses a
// contributor on an issue an owner or maintainer claimed outside the ledger
// (assignee, `/claim` comment, hand-applied hive/claimed-by-human), the
// release tick or the next lease renewal then drops the contributor claim
// with claims.HumanClaimReason, and this hook does what a takeover does for
// a displaced contributor: yank the relay task (or revoke a disconnected
// relay's lease) so the lane stops, and record the person's claim in the
// ledger so every other producer sees it and the history says who. Any other
// release reason is not this hook's.
func (s *Server) contributorReleasedForHumanClaim(c claims.Claim, reason string) {
	login, ok := claims.ParseHumanClaimReason(reason)
	if !ok || c.Kind != claims.KindContributor {
		return
	}
	released := 0
	if s.contributeHub != nil && c.HolderID != "" {
		released, _ = s.contributeHub.PreemptContributorIssue(c.HolderID, c.Repo, c.Issue, "preempted: "+reason)
		if released == 0 {
			s.contributeHub.revokeLeaseForKey(c.HolderID, c.Key())
		}
	}
	if l := s.claimsLedger(); l != nil {
		if _, err := l.Claim(claims.Request{Repo: c.Repo, Issue: c.Issue, Holder: login, Kind: claims.KindHuman}); err != nil {
			s.logger.Warn("[claims] human claim not recorded after releasing a contributor", "issue", c.Key(), "by", login, "error", err)
		}
	}
	s.logger.Info("[claims] contributor lease released: a person claimed the issue",
		"issue", c.Key(), "holder", c.Holder, "holder_id", c.HolderID, "by", login, "reason", reason, "yanked", released)
	s.AuditLog(login, "claim_preempt", fmt.Sprintf("%s released from %s (%s): %s; yanked=%d", c.Key(), c.Holder, c.Kind, reason, released), "")
}

// claimIssueForContributor records a contributor claim for a leased item.
// The caller decides whether an absent ledger or a refused claim is fatal.
func (h *ContributeWSHub) claimIssueForContributor(c *ContributorConnection, repoFull string, number int) (claims.Result, error) {
	return h.recordContributorClaim(c, repoFull, number, false)
}

// recordContributorClaim records the claim; readmit marks a re-record under a
// live lease (claims.Request.Readmit) so admission treats it as a renewal.
func (h *ContributeWSHub) recordContributorClaim(c *ContributorConnection, repoFull string, number int, readmit bool) (claims.Result, error) {
	l := h.claimsLedger()
	if l == nil || c == nil || c.profile == nil || number <= 0 || repoFull == "" {
		return claims.Result{}, fmt.Errorf("contributor claim unavailable")
	}
	holder := c.profile.GitHubUsername
	if holder == "" {
		holder = c.profile.ContributorID
	}
	// GitHub verification proves the relay's GitHub identity, not ownership
	// of an identically named account on another forge.
	verified := c.profile.GitHubUsername != "" && c.profile.GitHubVerifiedAt != ""
	if h.server != nil && h.server.deps != nil && h.server.deps.Config != nil && !h.server.deps.Config.RepoOnGitHub(repoFull) {
		verified = false
	}
	req := claims.Request{
		Repo: repoFull, Issue: number,
		Holder: holder, HolderID: identityOf(c), Kind: claims.KindContributor,
		Session:  c.session,
		Tier:     c.profile.TrustTier,
		Verified: verified,
		Readmit:  readmit,
	}
	res, err := l.Claim(req)
	if err != nil && readmit && res.Outcome == "" {
		// hivecommons/hive#28202: the admission check could not read the
		// forge. A re-record under a live lease must not fail for that: the
		// lease was admitted already, and a restart hands tasks over without
		// their claims. Record it unchecked; the next renewal that reaches the
		// forge runs the full check, so a person's claim still preempts.
		// Ledger.Claim invariant this guard rests on: a zero Outcome with an
		// error is a failure before any decision — the admission check
		// errored, or the request was invalid (ErrInvalid) — while a refusal
		// comes back as err == nil with OutcomeRefused and never takes this
		// path.
		h.logger.Warn("[claims] contributor claim recorded without admission check", "repo", repoFull, "number", number, "holder", holder, "error", err)
		req.SkipAdmission = true
		res, err = l.Claim(req)
	}
	if err != nil {
		h.logger.Warn("[claims] contributor claim not recorded", "repo", repoFull, "number", number, "holder", holder, "error", err)
		return res, err
	}
	if res.Outcome.Changed() {
		h.forgetContributorClaimRelease(identityOf(c), claims.Key(repoFull, number))
	} else if _, human := claims.ParseHumanClaimReason(res.Reason); human {
		// hivecommons/hive#23019: a person's claim on the forge (assignee,
		// /claim comment, claimed-by-human label) is the admission check
		// working as designed, not a runtime fault. Logged at Warn it fed the
		// unclassified_error_repeated self-report every time selection offered
		// the issue again.
		h.logger.Info("[claims] contributor claim refused: a person holds the issue",
			"repo", repoFull, "number", number, "holder", holder, "reason", res.Reason)
	} else {
		// Another holder or the live admission check refused the claim.
		h.logger.Warn("[claims] contributor claim refused",
			"repo", repoFull, "number", number, "holder", holder, "held_by", res.Claim.Holder, "held_kind", res.Claim.Kind, "reason", res.Reason)
	}
	return res, nil
}

// renewClaimForLease extends the contributor claim alongside a lease renewal.
// Same holder → OutcomeRenewed; if someone else has since claimed the item the
// ledger keeps their claim (the relay will be preempted or refused on its own).
//
// hivecommons/hive#22701: the renewal's admission check reads the issue from
// GitHub, and a rate limit or outage longer than the contributor TTL used to
// let the claim of a live task lapse. A failed check now extends the claim
// without it (the holder was admitted already; the next renewal that reaches
// GitHub runs the full check, so a person's claim still preempts), and a live
// lease whose claim is missing is re-recorded through the normal claim path.
func (h *ContributeWSHub) renewClaimForLease(identity, repo string, number int) {
	l := h.claimsLedger()
	if l == nil || identity == "" || number <= 0 {
		return
	}
	c, ok := l.LookupKey(claims.Key(repo, number))
	if !ok {
		h.rerecordClaimForLease(identity, repo, number)
		return
	}
	if c.HolderID != identity {
		return
	}
	// Lease upkeep is automatic, so it must not read as the holder accepting an
	// open rework call (claims_rework.go).
	var res claims.Result
	var err error
	h.withoutReworkAcceptance(c.Key(), func() {
		res, err = l.Claim(claims.Request{Repo: c.Repo, Issue: c.Issue, Holder: c.Holder, HolderID: c.HolderID,
			Kind: c.Kind, Session: c.Session, Tier: c.Tier, Verified: c.Verified})
	})
	if err != nil {
		if extended, ok := l.ExtendHeld(c.Key(), c.HolderID); ok {
			h.logger.Warn("[claims] contributor claim extended without admission check", "issue", c.Key(), "holder", c.Holder,
				"expires_at", extended.ExpiresAt, "error", err)
			return
		}
		h.logger.Warn("[claims] contributor claim not renewed", "issue", c.Key(), "holder", c.Holder, "error", err)
		return
	}
	h.preemptForHumanClaimRefusal(res, c)
}

// preemptForHumanClaimRefusal releases the contributor when a renewal's
// admission check found a person's claim (hivecommons/hive#18899) rather than
// wait for the release tick. Off this goroutine: renewal runs inside the
// progress handler and the yank takes the connection locks.
func (h *ContributeWSHub) preemptForHumanClaimRefusal(res claims.Result, c claims.Claim) {
	if res.Outcome != claims.OutcomeRefused {
		return
	}
	if _, human := claims.ParseHumanClaimReason(res.Reason); !human {
		return
	}
	l := h.claimsLedger()
	reason, holderID, key := res.Reason, c.HolderID, c.Key()
	if _, held := l.LookupKey(key); held {
		go l.ReleaseByHolderID(holderID, reason, key)
		return
	}
	// No claim left to release (it lapsed while GitHub was unreachable,
	// hivecommons/hive#22701): run the release hook's preemption directly so
	// the person's claim still stops the relay and is recorded.
	if h.server != nil {
		go h.server.contributorReleasedForHumanClaim(c, reason)
	}
}

// rerecordClaimForLease re-records the contributor claim of a live lease that
// has none (hivecommons/hive#22701): it lapsed, for example, while GitHub was
// rate-limited, and nothing else would put it back while the task runs. Only a
// connected relay whose current task is the leased issue is re-claimed; other
// lease holders (the spektacular hub executor) never had a contributor claim.
//
// A claim that ended any other way than by lapsing (a person released it
// through DELETE /api/claims, a takeover, a human-claim preemption) is not
// re-recorded: the renewal would otherwise silently undo that decision.
func (h *ContributeWSHub) rerecordClaimForLease(identity, repo string, number int) {
	key := claims.Key(repo, number)
	if h.contributorClaimReleased(identity, key) {
		return
	}
	conn := h.liveConnectionForTask(identity, repo, number)
	if conn == nil {
		return
	}
	// Readmit: the lease proves the relay was admitted, so the re-record
	// takes the renewal path; the fresh-dispatch gate would refuse the
	// relay's own open PR on every progress tick.
	res, err := h.recordContributorClaim(conn, repo, number, true)
	if err != nil {
		// recordContributorClaim logged the failure naming the issue; the
		// next renewal retries.
		return
	}
	if res.Outcome == claims.OutcomeClaimed || res.Outcome == claims.OutcomeTakenOver {
		h.logger.Info("[claims] contributor claim restored for live lease", "issue", key, "holder_id", identity)
	}
	holder := ""
	if conn.profile != nil {
		holder = conn.profile.GitHubUsername
		if holder == "" {
			holder = conn.profile.ContributorID
		}
	}
	h.preemptForHumanClaimRefusal(res, claims.Claim{Repo: repo, Issue: number, Holder: holder, HolderID: identity, Kind: claims.KindContributor})
}

// releasedClaimRetention bounds how long a deliberate contributor-claim
// release is remembered; far longer than any lease outlives its claim.
const releasedClaimRetention = 24 * time.Hour

// releasedClaim is one entry of ContributeWSHub.releasedClaims. Withdrawn means
// someone took the claim away, rather than the hub clearing up after a lease,
// a connection or a task that ended.
type releasedClaim struct {
	At        time.Time
	Withdrawn bool
}

// releaseWithdrawsClaim reports whether a release reason is a decision to take
// the claim from its worker. A reason not known to be the hub's own clearing up
// counts as one.
func releaseWithdrawsClaim(reason string) bool {
	switch reason = strings.TrimSpace(reason); reason {
	case claims.ReasonExpired, claims.ReasonLeaseExpired, leaseRevokedReason, claimReleaseReasonDisconnect,
		claimReleaseReasonHolderGone, claimReleaseReasonHolderIdle, claimReleaseReasonNoEvidence:
		return false
	}
	return !strings.HasPrefix(reason, completionReleaseReasonPrefix)
}

func releasedClaimKey(holderID, key string) string { return holderID + "\x00" + key }

// noteContributorClaimReleased records that a contributor claim ended other
// than by lapsing, so rerecordClaimForLease leaves it released, and whether it
// was withdrawn (releaseWithdrawsClaim).
func (h *ContributeWSHub) noteContributorClaimReleased(c claims.Claim, reason string) {
	if h == nil || c.Kind != claims.KindContributor || c.HolderID == "" {
		return
	}
	now := time.Now()
	h.releasedClaimsMu.Lock()
	defer h.releasedClaimsMu.Unlock()
	if h.releasedClaims == nil {
		h.releasedClaims = map[string]releasedClaim{}
	}
	for k, r := range h.releasedClaims {
		if now.Sub(r.At) > releasedClaimRetention {
			delete(h.releasedClaims, k)
		}
	}
	key := releasedClaimKey(c.HolderID, c.Key())
	// The hub may clear up after a withdrawal; that does not undo it.
	h.releasedClaims[key] = releasedClaim{At: now, Withdrawn: h.releasedClaims[key].Withdrawn || releaseWithdrawsClaim(reason)}
}

// forgetContributorClaimRelease clears the mark once the holder is granted
// the claim again (a fresh assignment of the same issue).
func (h *ContributeWSHub) forgetContributorClaimRelease(holderID, key string) {
	if h == nil {
		return
	}
	h.releasedClaimsMu.Lock()
	delete(h.releasedClaims, releasedClaimKey(holderID, key))
	h.releasedClaimsMu.Unlock()
}

// contributorClaimReleased reports whether the holder's claim on key was
// released on purpose within releasedClaimRetention.
func (h *ContributeWSHub) contributorClaimReleased(holderID, key string) bool {
	if h == nil {
		return false
	}
	h.releasedClaimsMu.Lock()
	defer h.releasedClaimsMu.Unlock()
	r, ok := h.releasedClaims[releasedClaimKey(holderID, key)]
	return ok && time.Since(r.At) <= releasedClaimRetention
}

// contributorClaimWithdrawn reports whether c's claim on the issue was taken
// from it on purpose within releasedClaimRetention, so the hive opens no pull
// request for its work. It is narrower than contributorClaimReleased: a claim
// the hub itself cleared up is the case the pushed branch is rescued for
// (hivecommons/hive#27695).
func (h *ContributeWSHub) contributorClaimWithdrawn(c *ContributorConnection, repo string, number int) bool {
	key := releasedClaimKey(identityOf(c), claims.Key(h.canonicalRepoKey(repo), number))
	h.releasedClaimsMu.Lock()
	defer h.releasedClaimsMu.Unlock()
	r, ok := h.releasedClaims[key]
	return ok && r.Withdrawn && time.Since(r.At) <= releasedClaimRetention
}

// liveConnectionForTask returns the registered relay connection with the
// given identity whose current task is repo#number, or nil.
func (h *ContributeWSHub) liveConnectionForTask(identity, repo string, number int) *ContributorConnection {
	if h == nil || identity == "" {
		return nil
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, c := range h.connections {
		if identityOf(c) != identity {
			continue
		}
		c.mu.Lock()
		match := c.currentTask != nil && c.currentTask.Number == number && sameRepoSpelling(c.currentTask.Repo, repo)
		c.mu.Unlock()
		if match {
			return c
		}
	}
	return nil
}

// expiredClaimNames renders released claims as "owner/repo#N (holder, kind)"
// for the release tick's log line (hivecommons/hive#22701).
func expiredClaimNames(dropped []claims.Claim) []string {
	out := make([]string, 0, len(dropped))
	for _, c := range dropped {
		out = append(out, fmt.Sprintf("%s (%s, %s)", c.Key(), c.Holder, c.Kind))
	}
	return out
}

// releaseClaimForLease drops the contributor claim that travelled with a lease
// when the lease is revoked (task done, abandoned, yanked, or expired). When
// the holder's own open PR already covers the issue the claim is converted to
// a PR-held claim instead (hivecommons/hive#17300): the work is not abandoned,
// and dropping the claim made every ledger-only reader see the issue as free.
func (h *ContributeWSHub) releaseClaimForLease(identity, key, reason string) {
	h.releaseClaimForLeaseRevision(identity, key, reason, nil)
}

// releaseClaimForLeaseRevision is releaseClaimForLease with an optional
// observed-claim snapshot. When revision is non-nil only that exact claim
// revision may be released: a renewal (ExpiresAt moved), a takeover (holder or
// kind changed) or a PR hold (PRNumber set) that landed after the caller
// observed it leaves the successor in place. The liveness reaper
// (claims_reaper.go) passes one so a claim a relay re-asserted inside its grace
// window survives. Returns how many claims were released.
func (h *ContributeWSHub) releaseClaimForLeaseRevision(identity, key, reason string, revision *claims.Claim) int {
	l := h.claimsLedger()
	if l == nil || identity == "" {
		if l == nil && identity != "" {
			h.removeLegacyClaimLabelForLease(identity, key)
		}
		return 0
	}
	if c, ok := l.LookupKey(key); ok && c.HolderID == identity && c.Kind == claims.KindContributor {
		if revision != nil && c != *revision {
			h.logger.Info("[claims] contributor claim release skipped: claim renewed or replaced since it was observed",
				"issue", c.Key(), "holder", c.Holder, "reason", reason)
			return 0
		}
		if pr, covered := h.coveringPRByHolder(c); covered {
			var held claims.Claim
			var ok bool
			h.withoutReworkAcceptance(key, func() {
				held, ok = l.HoldForPR(identity, key, coveringPRRepo(pr), pr.PRNumber)
			})
			if ok {
				h.logger.Info("[claims] contributor claim kept for covering PR", "issue", held.Key(), "holder", held.Holder,
					"pr", pr.PRNumber, "pr_url", pr.PRURL, "lease_reason", reason)
				return 0
			}
		}
	}
	// A no_work_needed completion is a guess, not the end of the work: the
	// claim stays (hivecommons/hive#24247, #24200).
	if completionKeepsClaim(reason) {
		if c, ok := l.LookupKey(key); ok && c.HolderID == identity {
			h.logger.Info("[claims] claim kept on a no_work_needed completion", "issue", c.Key(), "holder", c.Holder, "lease_reason", reason)
		}
		return 0
	}
	if revision != nil {
		if l.ReleaseClaimRevision(*revision, reason) {
			return 1
		}
		return 0
	}
	released := 0
	for _, c := range l.ReleaseByHolderID(identity, reason, key) {
		released++
		h.logger.Info("[claims] contributor claim released with lease", "issue", c.Key(), "holder", c.Holder, "reason", reason)
	}
	return released
}

// coveringPRByHolder reports the open pull request, authored by the claim's
// holder, that the duplicate-PR claim ledger (Dependencies.IssueClaimed)
// records as covering the claimed issue. Only a claim FilterClaimedIssues
// would suppress the issue for counts (IssueClaim.CoversOpenIssue): a merged
// or closed PR no longer holds anything. Both repo spellings are tried, as in
// issueClaimedByOpenPR.
func (h *ContributeWSHub) coveringPRByHolder(c claims.Claim) (ghpkg.IssueClaim, bool) {
	if c.Holder == "" {
		return ghpkg.IssueClaim{}, false
	}
	name := c.Repo
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	pr, ok := h.issueClaimedByOpenPR(c.Repo, name, c.Issue)
	if !ok || !pr.CoversOpenIssue() || !strings.EqualFold(strings.TrimSpace(pr.PRAuthor), c.Holder) {
		return ghpkg.IssueClaim{}, false
	}
	return pr, true
}

// coveringPRRepo is the repository the covering PR lives in.
func coveringPRRepo(pr ghpkg.IssueClaim) string {
	if pr.PRRepo != "" {
		return pr.PRRepo
	}
	return pr.Repo
}

// recordCompletionPRClaim writes the PR a task_complete reported into the
// duplicate-PR ledger IssueClaimed reads, once verifyReportedPRDetail has
// confirmed it exists on the assigned repo and is this contributor's
// (hivecommons/hive#17300). The ledger is otherwise only refreshed by the
// eval-cycle scan and by PRs the hive's own client opens, so a PR the relay
// opened with its own token minutes ago is usually missing from it — and the
// lease revoke that follows the completion would then release the claim the
// PR covers. Merged PRs are skipped: they hold nothing.
func (h *ContributeWSHub) recordCompletionPRClaim(task *WSTaskAssign, prURL, username string, pr ghpkg.PRVerification) {
	if task == nil || !pr.Verified || pr.Merged || task.Kind != "issue" || task.Number <= 0 || username == "" {
		return
	}
	if task.SourceType != "" && task.SourceType != "github" {
		return
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.RecordIssueClaim == nil {
		return
	}
	// #28829: the PR a fix-repository task opens lives in the repository the
	// fix belongs to. The claim it backs is still on the ISSUE (task.Repo,
	// task.Number); only the PR's own repository is compared and recorded as
	// the fix target's, so a correctly-opened fix-repo PR is not dropped here
	// (review on hivecommons/hive#28886).
	targetRepo, _ := task.taskCredentialTarget()
	ref, err := ghpkg.ParsePRURL(prURL)
	if err != nil || !strings.EqualFold(ref.FullName(), targetRepo) {
		return
	}
	claim := ghpkg.IssueClaim{Repo: task.Repo, Issue: task.Number, PRRepo: ref.FullName(), PRNumber: ref.Number,
		PRURL: prURL, PRAuthor: username, PRState: ghpkg.PRStateOpen, ExternalAuthor: true, NeverMerges: pr.NeverMerges}
	if err := h.server.deps.RecordIssueClaim(claim); err != nil {
		h.logger.Warn("[claims] recording completion PR claim failed",
			"repo", task.Repo, "issue", task.Number, "pr_url", prURL, "error", err.Error())
	}
}

// sweepPRHeldClaims re-checks every contributor claim kept for a covering PR
// (releaseClaimForLease, hivecommons/hive#17300): while the same PR still
// covers the issue the hold is renewed; once it merged, closed, or stopped
// covering the issue the claim is released. Without the duplicate-PR ledger
// wired there is nothing to re-check against, so the holds are left to their
// own TTL. A hive agent's claim is renewed the same way while an open hive
// PR covers its issue, in any managed repo (sweepAgentPRHeldClaim,
// hivecommons/hive#18676). Returns how many claims were released.
func (h *ContributeWSHub) sweepPRHeldClaims() int {
	l := h.claimsLedger()
	if l == nil || h.server == nil || h.server.deps == nil || h.server.deps.IssueClaimed == nil {
		return 0
	}
	released := 0
	for _, c := range l.List() {
		if c.Kind == claims.KindAgent && c.HolderID != "" {
			released += h.sweepAgentPRHeldClaim(l, c)
			continue
		}
		if c.Kind != claims.KindContributor || c.PRNumber <= 0 || c.HolderID == "" {
			continue
		}
		// Any open PR by the holder that covers the issue keeps the hold, so
		// closing PR A for a replacement PR B re-holds the claim for B.
		if pr, ok := h.coveringPRByHolder(c); ok {
			h.withoutReworkAcceptance(c.Key(), func() {
				l.HoldForPR(c.HolderID, c.Key(), coveringPRRepo(pr), pr.PRNumber)
			})
			continue
		}
		if release, held := h.claimReleaseVerdictFor(c); !release && !h.simpleEndsPartialHold(held, func() bool { return h.claimHolderWorking(c, time.Now()) }) {
			h.logger.Info("[claims] PR-held contributor claim kept", "issue", c.Key(), "holder", c.Holder, "reason", string(held))
			continue
		}
		for _, r := range l.ReleaseByHolderID(c.HolderID, claims.ReasonCoveringPRDone, c.Key()) {
			released++
			h.logger.Info("[claims] PR-held contributor claim released", "issue", r.Key(), "holder", r.Holder, "pr", r.PRNumber)
		}
	}
	return released
}

// sweepAgentPRHeldClaim keeps a hive agent's claim alive while an open PR
// the hive authored covers the issue, in whatever managed repo that PR lives
// (hivecommons/hive#18676): the scanner claimed hivecommons/hive#18660 and
// opened hivecommons/quorum-companion#3 with `Refs hivecommons/hive#18660`;
// nothing renewed the claim once the agent's session ended, so it lapsed
// two hours later while the PR waited on a decision and the issue read as
// abandoned. A claim held this way (Claim.PRNumber set) is released once no
// open hive PR covers the issue any more. A claim the sweep never held is
// left to its own TTL. Returns 1 when it released the claim.
func (h *ContributeWSHub) sweepAgentPRHeldClaim(l *claims.Ledger, c claims.Claim) int {
	if pr, ok := h.agentCoveringPR(c); ok {
		h.withoutReworkAcceptance(c.Key(), func() {
			l.HoldForPR(c.HolderID, c.Key(), coveringPRRepo(pr), pr.PRNumber)
		})
		return 0
	}
	if c.PRNumber <= 0 {
		return 0
	}
	if release, held := h.claimReleaseVerdictFor(c); !release && !h.claimPRReauthored(c) {
		h.logger.Info("[claims] PR-held agent claim kept", "issue", c.Key(), "holder", c.Holder, "reason", string(held))
		return 0
	}
	released := 0
	for _, r := range l.ReleaseByHolderID(c.HolderID, claims.ReasonCoveringPRDone, c.Key()) {
		released++
		h.logger.Info("[claims] PR-held agent claim released", "issue", r.Key(), "holder", r.Holder, "pr", r.PRNumber, "pr_repo", r.PRRepo)
	}
	return released
}

// agentCoveringPR reports the open, hive-authored pull request the
// duplicate-PR claim ledger records against an agent claim's issue —
// closing or a non-closing `Refs`, same repo or another managed repo (the
// ledger keys a cross-repo `Refs owner/repo#N` under the issue's repo).
func (h *ContributeWSHub) agentCoveringPR(c claims.Claim) (ghpkg.IssueClaim, bool) {
	name := c.Repo
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	pr, ok := h.issueClaimedByOpenPR(c.Repo, name, c.Issue)
	if !ok || pr.PRNumber <= 0 || pr.MergedPR || pr.ExternalAuthor {
		return ghpkg.IssueClaim{}, false
	}
	if state := strings.TrimSpace(pr.PRState); state != "" && state != ghpkg.PRStateOpen {
		return ghpkg.IssueClaim{}, false
	}
	return pr, true
}

// removeLegacyClaimLabelForLease tells the stage engine the contributor
// claim that travelled with a lease is gone (a ClaimReleased fact, ADR-0025)
// so the issue's stage/020-claimed comes off; the engine re-reads the issue
// and re-stages it from what GitHub holds now.
func (h *ContributeWSHub) removeLegacyClaimLabelForLease(identity, key string) {
	if !h.claimLabelsEnabled() {
		return
	}
	ref, ok := worksource.ParseKey(key)
	if !ok || !ref.IsGitHubIssue() || ref.Repo == "" || ref.Number <= 0 {
		return
	}
	var labeler claimLabeler
	if h.claimCommenter != nil {
		labeler, _ = h.claimCommenter.(claimLabeler)
	}
	if labeler == nil && h.server != nil && h.server.deps != nil && h.server.deps.GHClient != nil {
		labeler = h.server.deps.GHClient
	}
	if labeler == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), claimCommentTimeout)
	defer cancel()
	if err := labeler.StageFacts().ClaimReleased(ctx, labeler.IssueStageRef(ref.Repo, ref.Number), identity); err != nil {
		h.logger.Warn("[claims] legacy claim label not removed after lease release", "issue", key, "error", err)
	}
}

// ---- HTTP ----

type claimRequestBody struct {
	Force   bool   `json:"force"`
	TTLS    int    `json:"ttl_s"`
	Session string `json:"session"`
	Reason  string `json:"reason"`
}

// claimCaller resolves the server-verified identity behind a claim mutation.
// A signed-in / hub-proxied / GitHub-token caller is a human under their own
// login. A shared-token operator (verified owner role, no login) claims as the
// owner. Anonymous callers get "".
func (s *Server) claimCaller(r *http.Request) (holder string, owner bool) {
	owner = isOwnerRole(r.Header.Get("X-Hive-Role")) && r.Header.Get(ownerRoleVerifiedHeader) == "true"
	if u := s.resolveContributeCaller(r); u != "" {
		return u, owner
	}
	if owner {
		if u := strings.TrimSpace(r.Header.Get("X-Hive-User")); u != "" {
			return u, true
		}
		return claimsOwnerFallbackHolder, true
	}
	return "", false
}

func claimPathRef(r *http.Request) (repo string, number int, err error) {
	owner, name := strings.TrimSpace(r.PathValue("owner")), strings.TrimSpace(r.PathValue("repo"))
	number, convErr := strconv.Atoi(strings.TrimSpace(r.PathValue("number")))
	if owner == "" || name == "" || convErr != nil || number <= 0 {
		return "", 0, fmt.Errorf("path must be /api/claims/{owner}/{repo}/{number}")
	}
	return owner + claimsRepoSep + name, number, nil
}

func (s *Server) handleClaimsList(w http.ResponseWriter, r *http.Request) {
	l := s.claimsLedger()
	if l == nil {
		writeClaimsJSON(w, http.StatusOK, map[string]any{"enabled": false, "claims": []claims.Claim{}})
		return
	}
	list := l.List()
	if list == nil {
		list = []claims.Claim{}
	}
	payload := map[string]any{"enabled": true, "claims": list}
	s.addReworkOffersToClaimsPayload(payload)
	writeClaimsJSON(w, http.StatusOK, payload)
}

// addReworkOffersToClaimsPayload makes the rework call inspectable next to the
// claims it is made against (claims_rework.go): "rework offered to @x, 43s
// left", plus the number of claims the rule has released since start. The
// offers are added only when the hub holds some, so a hive that never has a
// rework call keeps today's payload byte-for-byte.
func (s *Server) addReworkOffersToClaimsPayload(payload map[string]any) {
	hub := s.contributeHub
	if hub == nil {
		return
	}
	if offers := hub.reworkOffersForView(time.Now()); len(offers) > 0 {
		payload["rework_offers"] = offers
	}
	if n := hub.reworkUnclaimedCount(); n > 0 {
		payload["rework_unclaimed_total"] = n
	}
}

func (s *Server) handleClaimGet(w http.ResponseWriter, r *http.Request) {
	repo, number, err := claimPathRef(r)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	l := s.claimsLedger()
	if l == nil {
		jsonError(w, "issue claims are not enabled on this hive", http.StatusNotFound)
		return
	}
	c, ok := l.Lookup(repo, number)
	if !ok {
		writeClaimsJSON(w, http.StatusOK, map[string]any{"held": false})
		return
	}
	payload := map[string]any{"held": true, "claim": c}
	if hub := s.contributeHub; hub != nil {
		if offer, offered := hub.reworkOfferForKey(c.Key(), time.Now()); offered {
			payload["rework_offer"] = offer
		}
	}
	writeClaimsJSON(w, http.StatusOK, payload)
}

func (s *Server) handleClaimCreate(w http.ResponseWriter, r *http.Request) {
	repo, number, err := claimPathRef(r)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	l := s.claimsLedger()
	if l == nil {
		jsonError(w, "issue claims are not enabled on this hive", http.StatusNotFound)
		return
	}
	holder, _ := s.claimCaller(r)
	if holder == "" {
		jsonError(w, "Sign in with GitHub (or use an owner token) to claim an issue.", http.StatusUnauthorized)
		return
	}
	var body claimRequestBody
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	res, err := l.Claim(claims.Request{
		Repo: repo, Issue: number, Holder: holder, Kind: claims.KindHuman,
		Session: strings.TrimSpace(body.Session), Force: body.Force,
		TTL: time.Duration(body.TTLS) * time.Second,
	})
	if err != nil {
		jsonError(w, "claim failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	status := http.StatusOK
	if !res.Outcome.Changed() {
		status = http.StatusConflict
	} else {
		s.AuditLog(holder, "claim_"+string(res.Outcome), res.Claim.Key(), "")
		s.fireClaimHook(r, hooks.TransitionIssueClaimed, res.Claim, holder)
	}
	writeClaimsJSON(w, status, claimResultJSON(res))
}

func (s *Server) handleClaimRelease(w http.ResponseWriter, r *http.Request) {
	repo, number, err := claimPathRef(r)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	l := s.claimsLedger()
	if l == nil {
		jsonError(w, "issue claims are not enabled on this hive", http.StatusNotFound)
		return
	}
	holder, owner := s.claimCaller(r)
	if holder == "" {
		jsonError(w, "Sign in with GitHub (or use an owner token) to release a claim.", http.StatusUnauthorized)
		return
	}
	var body claimRequestBody
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	reason := strings.TrimSpace(body.Reason)
	// Only the server marks a release as an owner override.
	reason = claims.StripOwnerOverride(reason)
	if reason == "" {
		reason = "released by " + holder
	}
	// Releasing another person's claim is an owner override
	// (hivecommons/hive#24823). Authorize it before touching the ledger: a
	// human's plain release already drops a contributor's claim, so a
	// non-owner's request must be refused before that release can happen,
	// and an owner goes straight to the override instead of through it.
	var (
		c        claims.Claim
		ok       bool
		rerr     error
		override bool
	)
	if cur, held := l.Lookup(repo, number); held && cur.Holder != holder && body.Force {
		if !owner {
			writeClaimsJSON(w, http.StatusForbidden, map[string]any{"released": false, "claim": cur, "error": claimOwnerOnlyRelease})
			return
		}
		reason = claims.OwnerOverrideReason(reason)
		// Release exactly the claim checked above: a takeover or renewal
		// that landed since is left alone. No actor: this handler writes
		// the claim_release audit row itself.
		c, ok = cur, l.ForceReleaseClaim(cur, "", reason)
		override = ok
	} else {
		c, ok, rerr = l.Release(repo, number, holder, claims.KindHuman, reason)
	}
	switch {
	case rerr != nil:
		writeClaimsJSON(w, http.StatusConflict, map[string]any{"released": false, "claim": c, "error": rerr.Error()})
	case !ok:
		writeClaimsJSON(w, http.StatusOK, map[string]any{"released": false})
	default:
		s.AuditLog(holder, "claim_release", claimReleaseAuditDetail(c, reason), "")
		s.recordClaimRelease(c, repo, number, holder, strings.TrimSpace(body.Reason))
		l.NoteHandedBack(c)
		s.fireClaimHook(r, hooks.TransitionIssueReleased, c, holder)
		writeClaimsJSON(w, http.StatusOK, map[string]any{"released": true, "claim": c, "owner_override": override, "reason": reason})
	}
}

// claimOwnerOnlyRelease is the refusal a non-owner gets for a forced release
// of a claim someone else holds.
const claimOwnerOnlyRelease = "only a hive owner can release a claim another person holds"

// claimReleaseAuditDetail is the claim_release audit row: the issue, the
// previous holder and kind, and the reason, so an owner override can be
// traced to who was released and why (hivecommons/hive#24823).
func claimReleaseAuditDetail(c claims.Claim, reason string) string {
	return fmt.Sprintf("%s from %s (%s): %s", c.Key(), c.Holder, c.Kind, reason)
}

func (s *Server) fireClaimHook(r *http.Request, transition hooks.Transition, c claims.Claim, actor string) {
	if s.deps == nil || s.deps.HookFire == nil {
		return
	}
	s.deps.HookFire(r.Context(), hooks.Payload{
		Transition: transition,
		Repo:       c.Repo,
		Actor:      actor,
		Attrs:      map[string]string{"issue": strconv.Itoa(c.Issue), "holder": c.Holder, "kind": string(c.Kind)},
	})
}

// writeClaimsJSON is the JSON responder for the /api/claims routes.
func writeClaimsJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func claimResultJSON(res claims.Result) map[string]any {
	out := map[string]any{"outcome": res.Outcome, "changed": res.Outcome.Changed(), "claim": res.Claim}
	if res.Previous != nil {
		out["previous"] = *res.Previous
	}
	switch res.Outcome {
	case claims.OutcomeHeld:
		out["hint"] = fmt.Sprintf("held by %s (%s) at the same rank — re-run with force to take it over", res.Claim.Holder, res.Claim.Kind)
	case claims.OutcomeRefused:
		out["hint"] = fmt.Sprintf("held by %s (%s), which outranks you", res.Claim.Holder, res.Claim.Kind)
	}
	return out
}
