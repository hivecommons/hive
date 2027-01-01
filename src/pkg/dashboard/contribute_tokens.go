package dashboard

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/forgejwt"
	"github.com/hivecommons/hive/pkg/agentaudit"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// auditRelay records one relay lifecycle row in the existing audit log
// (hivecommons/hive#13441): user is the contributor's GitHub login, agent the
// contributor session identity, repo/target the task's repository and number.
// kv is alternating key/value detail pairs; callers must never pass token
// material. Client-supplied text must be sanitized with auditRelayText first.
func (h *ContributeWSHub) auditRelay(c *ContributorConnection, action string, task *WSTaskAssign, kv ...any) {
	if c == nil || c.profile == nil {
		return
	}
	h.auditRelayAs(c.profile.GitHubUsername, identityOf(c), action, task, kv...)
}

// auditRelayAs is auditRelay for rows recorded before a connection exists
// (relay_rejected), where only the profile is known.
func (h *ContributeWSHub) auditRelayAs(user, agent, action string, task *WSTaskAssign, kv ...any) {
	if h == nil || h.server == nil || h.server.audit == nil || user == "" {
		return
	}
	repo, number := "", 0
	if task != nil {
		repo, number = task.Repo, task.Number
		kv = append([]any{"task", task.TaskID}, kv...)
	}
	h.server.AuditLogRecord(user, action, agentaudit.FormatAuditDetail(agentaudit.Fields(kv...)), agent, repo, number)
}

// auditTierChange writes the contributor-tier-changed audit event for a tier
// the hub itself moved (auto-promotion); the operator handlers write theirs
// through Server.auditContributorTierChange.
func (h *ContributeWSHub) auditTierChange(username string, change ContributorTierChange) {
	if h == nil || h.server == nil || h.server.audit == nil || username == "" || change.Tier == "" {
		return
	}
	h.server.audit.Log(change.By, auditActionContributorTierChanged, tierChangeAuditDetail(username, change), "")
}

// auditRelayText bounds relay-supplied free text before it lands in a detail.
func auditRelayText(s string) string {
	return sanitizeCapabilityField(sanitizeString(s))
}

// maybeRefreshToken re-mints a scoped GitHub token and pushes a token_refresh to
// the relay once wsTokenRefreshPeriod has elapsed since the current task's token
// was minted, provided a task is still active. This keeps long, human-steered
// sessions from silently losing push access when the original token expires at
// wsTokenTTL. The relay's token_refresh handler consumes github_token +
// token_expires_at (bin/contributor-relay.js). See #2393 item 2.
func (h *ContributeWSHub) maybeRefreshToken(c *ContributorConnection) {
	tier, fence, due := tokenRefreshSnapshot(c, time.Now())
	if !due {
		return
	}

	tok, err := h.mintTaskToken(fence.forge, tier, fence.repo, c.profile.GitHubUsername)
	if err != nil {
		h.logger.Warn("[contribute-ws] token refresh: mint failed, will retry next heartbeat",
			"username", c.profile.GitHubUsername, "tier", tier, "error", err)
		h.sendTokenRefreshFailed(c, "mint failed, will retry on the next heartbeat")
		return
	}
	if tok == "" {
		// No new token available (no App auth / no cache): leave the relay's
		// existing token in place and try again next heartbeat.
		return
	}

	if err := h.sendTokenRefresh(c, tok, fence); err != nil {
		h.logger.Info("[contribute-ws] token refresh: send failed", "username", c.profile.GitHubUsername, "error", err)
		return
	}

	h.logger.Info("[contribute-ws] token refreshed for active task",
		"username", c.profile.GitHubUsername, "tier", tier)
}

// resumeTaskToken re-mints a scoped GitHub token for a task that has just been
// re-asserted over a reconnect (task_progress rebuilt currentTask) and pushes it
// to the relay, which re-arms the heartbeat refresh cycle: sendTokenRefresh
// records tokenMintedAt on success, so the subsequent maybeRefreshToken calls see
// a non-zero mint time and fire again. Without this the resumed session's
// tokenMintedAt stays zero (cleared by the disconnect defer) and refresh never
// fires again for the life of the connection (#2610 finding 3). A mint failure or
// an empty token (no App auth / no cache) leaves the relay's existing token in
// place — the same lenient policy maybeRefreshToken uses — and tokenMintedAt stays
// zero, so the next reconnect (or a later mint success) can still arm it.
func (h *ContributeWSHub) resumeTaskToken(c *ContributorConnection, lease *taskLease) {
	// Only a server-issued lease can authorize a refresh.
	if lease == nil || lease.repo == "" {
		return
	}
	// #28829: a task whose fix belongs in another managed repository keeps
	// its credential scoped to THAT repository across the resume, exactly as
	// at assignment, so a reconnect cannot quietly hand the session a
	// credential for the issue's repository instead.
	tier := lease.tier
	repo, forge := lease.leaseCredentialTarget()
	tok, err := h.mintTaskToken(forge, tier, repo, c.profile.GitHubUsername)
	if err != nil {
		h.logger.Warn("[contribute-ws] resume token refresh: mint failed, refresh will re-arm on next resume/heartbeat",
			"username", c.profile.GitHubUsername, "tier", tier, "error", err)
		h.sendTokenRefreshFailed(c, "mint failed on task resume, refresh will re-arm on the next resume or heartbeat")
		return
	}
	if tok == "" {
		// No new token available: leave the relay's existing token in place.
		return
	}
	fence := taskCredentialFence{taskID: lease.taskID, generation: lease.gen, repo: repo, forge: forge}
	if err := h.sendTokenRefresh(c, tok, fence); err != nil {
		h.logger.Info("[contribute-ws] resume token refresh: send failed", "username", c.profile.GitHubUsername, "error", err)
		return
	}
	h.logger.Info("[contribute-ws] token refreshed on task resume (re-armed refresh cycle)",
		"username", c.profile.GitHubUsername, "tier", tier)
}

// tokenRefreshDue reports whether the connection has an active task whose scoped
// token was minted at least wsTokenRefreshPeriod ago, meaning it is time to
// re-mint before wsTokenTTL. It returns the trust tier and the current task's repo
// to mint a repository-scoped token for (C4). Pure and clock-injectable so the
// timing can be tested without a real clock.
func tokenRefreshDue(c *ContributorConnection, now time.Time) (tier, repo string, due bool) {
	tier, repo, _, due = tokenRefreshTask(c, now)
	return
}

func tokenRefreshTask(c *ContributorConnection, now time.Time) (tier, repo, forge string, due bool) {
	tier, fence, due := tokenRefreshSnapshot(c, now)
	return tier, fence.repo, fence.forge, due
}

type taskCredentialFence struct {
	taskID     string
	generation uint64
	repo       string
	forge      string
	pending    bool
}

func tokenRefreshSnapshot(c *ContributorConnection, now time.Time) (tier string, fence taskCredentialFence, due bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.currentTask == nil || c.tokenMintedAt.IsZero() || now.Sub(c.tokenMintedAt) < wsTokenRefreshPeriod {
		return "", taskCredentialFence{}, false
	}
	if c.profile != nil {
		tier = c.profile.TrustTier
	}
	t := c.currentTask
	// #28829: the fence names the repository the credential is scoped to —
	// the declared fix repository when the task carries one — so the
	// heartbeat re-mint targets the same repository the assignment minted
	// for, and a task that moved targets cannot be refreshed with a token
	// for the wrong one.
	repo, forge := t.taskCredentialTarget()
	return tier, taskCredentialFence{taskID: t.TaskID, generation: c.currentTaskGen, repo: repo, forge: forge}, true
}

// sendTokenRefreshFailed tells the relay that a mid-task re-mint FAILED, so the
// credential it is holding is the OLD one and will expire at the token_expires_at
// it was last given (#5447).
//
// Before this, a failed mint was recorded only in the hub's log. The relay's first
// evidence was a push that started failing roughly an hour into a long task, which
// the agent saw as a generic auth error — the same misleading-symptom class as
// #5343, where a credential problem was reported as "the branch doesn't exist on
// the remote".
//
// It deliberately carries NO token material: only a type and a human-readable
// reason. The reason is a fixed, caller-supplied string, never the mint error
// itself, because that error can quote GitHub App responses and we do not want
// hub-internal auth detail crossing to a contributor-controlled process.
//
// Advisory only, and it changes NOTHING about the refresh contract: the old token
// stays installed, tokenMintedAt is untouched (so tokenRefreshDue keeps firing),
// and the next heartbeat retries exactly as before. A send failure is swallowed —
// this is a notification about a degraded credential, and failing the refresh path
// because the notification could not be delivered would turn a warning into an
// outage. The heartbeat's own ping remains the authority on whether the socket is
// alive.
//
// Concurrency: goes through c.send, which takes writeMu, and takes no other lock.
// Both callers (maybeRefreshToken, resumeTaskToken) hold neither c.mu nor c.writeMu
// at the call site — tokenRefreshDue releases c.mu before returning — so there is
// no re-entrancy here.
func (h *ContributeWSHub) sendTokenRefreshFailed(c *ContributorConnection, reason string) {
	if c == nil {
		return
	}
	if err := c.send(WSMessage{
		Type:   "token_refresh_failed",
		Seq:    h.nextSeq(),
		Reason: reason,
	}); err != nil {
		h.logger.Debug("[contribute-ws] token refresh: could not notify relay of mint failure",
			"username", c.profile.GitHubUsername, "error", err)
	}
}

// sendTokenRefresh writes a token_refresh message carrying the new token and its
// expiry, then records the new mint time. The field names (github_token,
// token_expires_at) match exactly what the relay's token_refresh handler
// consumes in bin/contributor-relay.js. See #2393 item 2.
//
// A fenced delivery checks the fence while it holds writeMu, so a frame that
// passes the check reaches the wire before any later task_assign for another
// task: the relay applies the credential to the task it was minted for. c.mu is
// taken only briefly, for the check and for the stamp after the write, and is
// never held across the write itself (the writeMu invariant in contribute_ws.go),
// so a stalled peer cannot hold c.mu for wsWriteDeadline.
func (h *ContributeWSHub) sendTokenRefresh(c *ContributorConnection, tok string, fences ...taskCredentialFence) error {
	msg := WSMessage{
		Type:           "token_refresh",
		Seq:            h.nextSeq(),
		GitHubToken:    tok,
		TokenExpiresAt: time.Now().Add(wsTokenTTL).UTC().Format(time.RFC3339),
	}
	var fence *taskCredentialFence
	if len(fences) != 0 {
		fence = &fences[0]
	}
	c.writeMu.Lock()
	c.mu.Lock()
	ok := fence == nil || credentialFenceMatches(c, *fence, tok)
	c.mu.Unlock()
	if !ok {
		c.writeMu.Unlock()
		return errors.New("task changed before credential delivery")
	}
	err := c.sendLocked(msg)
	c.writeMu.Unlock()
	if err != nil {
		return err
	}
	c.mu.Lock()
	if fence != nil && !credentialFenceMatches(c, *fence, tok) {
		// The task moved on after the frame was written. The relay already
		// applied it to the earlier task; do not re-arm the new task's refresh
		// or mark its credential delivered.
		c.mu.Unlock()
		return errors.New("task changed during credential delivery")
	}
	c.tokenMintedAt = time.Now()
	task := c.currentTask
	if fence != nil && fence.pending {
		c.credentialDelivered = true
		c.pendingToken = ""
	}
	c.mu.Unlock()
	h.auditTokenMinted(c, task, msg.TokenExpiresAt)
	return nil
}

// credentialFenceMatches reports whether c's current task is still the one f
// names and, for a pending credential, that tok is still undelivered. The
// caller holds c.mu.
func credentialFenceMatches(c *ContributorConnection, f taskCredentialFence, tok string) bool {
	t := c.currentTask
	if t == nil || t.TaskID != f.taskID || c.currentTaskGen != f.generation {
		return false
	}
	// #28829: compare the CREDENTIAL target, not the issue's repository —
	// a fix-repository task fences on the repository its token is scoped to.
	repo, forge := t.taskCredentialTarget()
	if repo != f.repo || forge != f.forge {
		return false
	}
	return !f.pending || (!c.credentialDelivered && c.pendingToken == tok)
}

// auditTokenMinted records that an installation token was issued or re-minted
// for a task and delivered to the relay. The row carries the expiry, the
// installation id (the join key to GitHub's installation-token audit) and the
// tier's permission scopes — never the token.
func (h *ContributeWSHub) auditTokenMinted(c *ContributorConnection, task *WSTaskAssign, expiresAt string) {
	if task == nil || c.profile == nil {
		return
	}
	kv := []any{"expires_at", expiresAt, "scopes", strings.Join(relayTierPermissions(c.profile.TrustTier), "|")}
	if h.server != nil && h.server.deps != nil && h.server.deps.GHAppAuth != nil {
		if id := h.server.deps.GHAppAuth.InstallationID(); id != 0 {
			kv = append(kv, "installation", id)
		}
	}
	h.auditRelay(c, agentaudit.AuditRelayTokenMinted, task, kv...)
}

// requireExplicitAccept reports whether this hive is in the opt-in EXPLICIT
// (human/manual) acceptance mode (#2537). A hub without a Config (direct-in-test
// construction) or an unset toggle resolves to FALSE — the trusted-source
// auto-accept default — so existing deployments keep delivering credentials to
// admitted tasks without a wait state.
func (h *ContributeWSHub) requireExplicitAccept() bool {
	if h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return false
	}
	return h.server.deps.Config.HubView().IsContributeRequireExplicitAccept()
}

// deliverTaskCredential ships the scoped credential the hub minted for the
// connection's current task but deliberately withheld from task_assign (#2537).
// It is the single post-acceptance delivery point: both the auto-accept path (in
// the ready handler, right after task_assign is sent) and the explicit-accept path
// (the task_accepted handler) funnel through here, so the credential provably
// leaves the hub only AFTER an acceptance decision was recorded — never bundled
// with the task metadata.
//
// It reuses the token_refresh wire shape (github_token + token_expires_at) that
// every existing relay already understands, so an old client that never learned a
// new "credential" message still ends up holding a working token: it processes
// task_assign (metadata) then a token_refresh (credential) exactly as it already
// handles a mid-task re-mint. The token itself is unchanged — the same per-tier
// scoped, wsTokenTTL-expiring token selectTask minted — only its timing moved.
//
// It is idempotent and safe to call more than once: it delivers only while a
// pending token is held and not yet delivered, then sets credentialDelivered and
// clears pendingToken. A task_accepted that arrives in auto-accept mode after the
// credential already went out is therefore a no-op, and a duplicate acceptance
// cannot double-send. It NEVER logs the token value. Returns true when it actually
// delivered (an assignment→acceptance→credential ordering point for tests/audit).
func (h *ContributeWSHub) deliverTaskCredential(c *ContributorConnection, reason string, expectedTaskID ...string) bool {
	c.mu.Lock()
	if c.currentTask == nil || c.credentialDelivered || c.pendingToken == "" || (len(expectedTaskID) != 0 && c.currentTask.TaskID != expectedTaskID[0]) {
		c.mu.Unlock()
		return false
	}
	tok := c.pendingToken
	taskID := c.currentTask.TaskID
	credRepo, credForge := c.currentTask.taskCredentialTarget()
	fence := taskCredentialFence{taskID: taskID, generation: c.currentTaskGen, repo: credRepo, forge: credForge, pending: true}
	username := ""
	if c.profile != nil {
		username = c.profile.GitHubUsername
	}
	c.mu.Unlock()

	// sendTokenRefresh writes the github_token + token_expires_at frame and
	// re-stamps tokenMintedAt on success, anchoring the #2393 refresh cycle on when
	// the relay actually received the credential.
	if err := h.sendTokenRefresh(c, tok, fence); err != nil {
		// Delivery failed (socket gone): leave the token PENDING and undelivered so
		// a reconnect/resume or a retried acceptance can deliver it. Never log the
		// token value.
		h.logger.Info("[contribute-ws] task credential delivery failed, will retry",
			"username", username, "task", taskID, "accept_reason", reason, "error", err)
		return false
	}

	h.logger.Info("[contribute-ws] task credential delivered after acceptance",
		"username", username, "task", taskID, "accept_reason", reason)
	return true
}

// acceptTaskCredential is the explicit-acceptance entry point (#2537): a client
// task_accepted for taskID accepts the assigned task, releasing the credential the
// hub withheld from task_assign. It delivers only when taskID matches the task this
// connection currently holds — a stale or mismatched task_id (e.g. a late
// task_accepted for a task that already ended) is ignored, so a credential is never
// delivered for work this connection is not actually on. It returns whether a
// credential was delivered (an assignment→acceptance→credential ordering point).
func (h *ContributeWSHub) acceptTaskCredential(c *ContributorConnection, taskID string) bool {
	if c == nil || taskID == "" {
		return false
	}
	return h.deliverTaskCredential(c, "explicit_accept", taskID)
}

// mintScopedToken produces a scoped GitHub token for the given trust tier via the
// GitHub App auth path, scoped to a single repository when repo is non-empty
// (hivecommons/hive C4). This is the single mint path shared by task_assign and the
// heartbeat/resume token-refresh, so all three advertise tokens minted the same way.
// See #2393 item 2.
//
// C4 (CWE-862/639): the previous full-cache FALLBACK — when no App auth was
// configured, returning the hive's own FULL cached installation token — has been
// DELETED. Handing a contributor relay the hive's installation-wide credential gave
// it push access to every repo the installation covers, wildly beyond the single
// issue the contributor was assigned, and it was reachable from the forgeable resume
// path. When there is no App auth to mint a properly scoped token, mint NOTHING: the
// caller treats an empty token as "leave the relay's current token in place", and
// selectTask surfaces token_mint_failed rather than leaking the full credential.
func (h *ContributeWSHub) mintScopedToken(tier, repo string) (string, error) {
	if h.server != nil && h.server.deps != nil && h.server.deps.GHAppAuth != nil {
		ctx := h.server.deps.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		// C4: restrict the installation token to the assignment's repository so the
		// credential cannot touch any other repo the installation covers. repoNameOnly
		// yields the bare repo name the GitHub API's Repositories option expects; an
		// empty repo (synthetic/pr-review tasks with no single repo) falls back to the
		// tier-scoped installation token — still permission-scoped, unchanged behavior.
		if name := repoNameOnly(repo); name != "" {
			return h.server.deps.GHAppAuth.ScopedTokenForRepos(ctx, ghpkg.TokenTier(tier), []string{name})
		}
		return h.server.deps.GHAppAuth.ScopedToken(ctx, ghpkg.TokenTier(tier))
	}
	// No App auth: mint nothing rather than leak a full credential (see the note
	// above — the cache fallback is deliberately gone).
	return "", nil
}

// mintTaskToken never substitutes a forge's broad credential for a task token.
// Each Forgejo audience must identify an integration restricted to exactly repo.
func (h *ContributeWSHub) mintTaskToken(forge, tier, repo, contributor string) (string, error) {
	if forge == "" {
		forge = config.ForgeGitHub
	}
	var cfg *config.Config
	if h != nil && h.server != nil && h.server.deps != nil {
		cfg = h.server.deps.Config
	}
	// An unknown repository forge is treated as GitHub (config.RepoOnGitHub),
	// as the catalog does; a GitLab, Gitea or Forgejo repository never gets
	// a GitHub credential, and a Forgejo credential needs a Forgejo repository.
	if repo != "" && ((forge == config.ForgeGitHub && !cfg.RepoOnGitHub(repo)) ||
		(forge != config.ForgeGitHub && cfg.ForgeKindForRepo(repo) != forge)) {
		return "", fmt.Errorf("task forge %q does not match configured forge for repository %q", forge, repo)
	}
	switch forge {
	case "github":
		return h.mintScopedToken(tier, repo)
	case "forgejo":
		switch tier {
		case "contributor", "trusted", "merger":
		default:
			return "", fmt.Errorf("Forgejo task credentials are not available for tier %q", tier)
		}
		if h == nil || h.server == nil || h.server.deps == nil {
			return "", fmt.Errorf("Forgejo contributor integration is not configured")
		}
		cfg := h.server.deps.Config
		aud, expectedLogin, err := cfg.ForgejoContributorCredentialFor(repo, contributor)
		if err != nil {
			return "", err
		}
		in := cfg.Forgejo.Integration
		signer := forgejwt.Signer{Issuer: forgejwt.Issuer(in.IssuerOrigin()), KeyFile: strings.TrimSpace(in.KeyFile)}
		tok, err := signer.Mint(forgejwt.Audience(aud), config.ContributorRelaySubject)
		if err != nil {
			return "", err
		}
		if err := h.verifyForgejoContributorCredential(cfg, repo, aud, expectedLogin, tok); err != nil {
			return "", err
		}
		return tok, nil
	default:
		return "", fmt.Errorf("unsupported task forge %q", forge)
	}
}

// forgejoTaskRepoEligible reports whether repo can mint a contributor
// credential for at least one identity: the shared contributor_audiences entry
// or a per-contributor audience. The catalog is contributor-independent, so it
// advertises the repository; a contributor with no mapping is refused at mint.
func forgejoTaskRepoEligible(cfg *config.Config, repo string) error {
	if err := cfg.ValidateForgejoContributorRepo(repo); err != nil {
		return err
	}
	in := cfg.Forgejo.Integration
	if strings.TrimSpace(in.ContributorAudiences[repo]) == "" && !in.HasContributorAudienceForRepo(repo) {
		return fmt.Errorf("no Forgejo contributor audience for repository %q", repo)
	}
	return nil
}

// forgejoCredentialVerifyTTL is how long a verified Forgejo contributor
// credential's identity and scope stay trusted before the next mint for the
// same repository, audience and login checks them again.
// It is kept short because a changed Forgejo user or integration permission
// is only noticed at the next check.
const forgejoCredentialVerifyTTL = 10 * time.Minute

// errForgejoCredentialRefused marks a Forgejo contributor credential that was
// minted but failed its identity or scope check. Selection puts the repository
// on the unmintable cooldown for it, so each ready does not repeat the check's
// Forgejo requests.
var errForgejoCredentialRefused = errors.New("Forgejo contributor credential refused by its identity and scope check")

// forgejoCredentialVerifyTimeout bounds one identity and scope check.
const forgejoCredentialVerifyTimeout = 45 * time.Second

// verifyForgejoContributorCredential refuses a contributor credential that
// acts as the hive's own Forgejo user, or that can write to a repository
// other than repo (Dependencies.ForgejoContributorCheck). A success is
// cached per repository, audience and login for forgejoCredentialVerifyTTL;
// a failure is never cached, so every later mint checks again.
func (h *ContributeWSHub) verifyForgejoContributorCredential(cfg *config.Config, repo, aud, login, tok string) error {
	login = strings.TrimSpace(login)
	probes := cfg.ForgejoContributorProbeRepos(repo)
	// The key covers everything the check depends on, so a new repository or
	// probe, or a changed login, is checked again at once.
	key := strings.Join([]string{repo, aud, strings.ToLower(login), strings.Join(probes, ",")}, "\x00")
	now := time.Now()
	h.forgejoVerifiedMu.Lock()
	until, ok := h.forgejoVerified[key]
	h.forgejoVerifiedMu.Unlock()
	if ok && now.Before(until) {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), forgejoCredentialVerifyTimeout)
	defer cancel()
	hive, err := h.forgejoHiveLogin(ctx, cfg, repo)
	if err != nil {
		return fmt.Errorf("Forgejo contributor credential: resolve the hive's own login: %w", err)
	}
	check := h.server.deps.ForgejoContributorCheck
	if check == nil {
		return errors.New("Forgejo contributor credential check is not wired; no credential is handed out")
	}
	if err := check(ctx, ForgejoContributorCredentialCheck{
		BaseURL:          cfg.ForgeURLForRepo(repo),
		Token:            tok,
		Repo:             repo,
		HiveLogin:        hive,
		ContributorLogin: login,
		ProbeRepos:       probes,
	}); err != nil {
		h.forgejoVerifiedMu.Lock()
		delete(h.forgejoVerified, key)
		h.forgejoVerifiedMu.Unlock()
		return fmt.Errorf("%w: %w", errForgejoCredentialRefused, err)
	}
	h.forgejoVerifiedMu.Lock()
	if h.forgejoVerified == nil {
		h.forgejoVerified = make(map[string]time.Time)
	}
	h.forgejoVerified[key] = now.Add(forgejoCredentialVerifyTTL)
	h.forgejoVerifiedMu.Unlock()
	return nil
}

// forgejoHiveLogin is the hive's own Forgejo login: the #20059 binding when
// wired, else the forgejo login setting. Empty is an error, so an unknown hive identity
// never lets a contributor credential through.
func (h *ContributeWSHub) forgejoHiveLogin(ctx context.Context, cfg *config.Config, repo string) (string, error) {
	if h.server != nil && h.server.deps != nil && h.server.deps.ForgejoHiveLogin != nil {
		login, err := h.server.deps.ForgejoHiveLogin(ctx, repo)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(login) == "" {
			return "", errors.New("the hive's Forgejo token has no login")
		}
		return strings.TrimSpace(login), nil
	}
	if login := strings.TrimSpace(cfg.Forgejo.Login); login != "" {
		return login, nil
	}
	return "", errors.New("set login under the forgejo block, or use a Forgejo token that can read GET /user")
}

// forgejoContributorLogin is the Forgejo user a Forgejo task credential acts
// as, for the relay's PR attribution; empty for any other forge. A contributor
// with a per-contributor identity for the task is credited to that user;
// otherwise the shared contributor_login is returned, as before #20827.
func forgejoContributorLogin(h *ContributeWSHub, forge, repo, contributor string) string {
	if forge != config.ForgeForgejo || h == nil || h.server == nil || h.server.deps == nil ||
		h.server.deps.Config == nil || h.server.deps.Config.Forgejo.Integration == nil {
		return ""
	}
	in := h.server.deps.Config.Forgejo.Integration
	if login, _, mapped, _ := in.ContributorIdentityFor(repo, contributor); mapped && login != "" {
		return login
	}
	return strings.TrimSpace(in.ContributorLogin)
}

// appOrgAndInstallURL returns the org this hive serves and the GitHub App
// install link for it, for the app_not_installed negative-ack (#14002).
// Either may be empty when the server or its config is not wired.
func (h *ContributeWSHub) appOrgAndInstallURL() (org, installURL string) {
	if h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return "", ""
	}
	cfg := h.server.deps.Config
	return strings.TrimSpace(cfg.Project.Org), cfg.GitHub.AppInstallURL()
}

// appNotInstalledMessage is the contributor-facing text carried on an
// app_not_installed task_unavailable. It says what is missing and who can fix
// it, so the contributor does not reset credentials or re-register.
func appNotInstalledMessage(org, installURL string) string {
	var b strings.Builder
	b.WriteString("This hive's GitHub App is not installed on ")
	if org != "" {
		b.WriteString("the ")
		b.WriteString(org)
		b.WriteString(" org")
	} else {
		b.WriteString("its org")
	}
	b.WriteString(", so no task token can be minted. Nothing is wrong on your side. ")
	b.WriteString("The hive operator (or an org admin) must install the App")
	if installURL != "" {
		b.WriteString(" at ")
		b.WriteString(installURL)
	}
	b.WriteString(" and select the hive's repositories; work resumes on the next request after that.")
	return b.String()
}

// repoNameOnly returns the bare repository name from an "owner/repo" (or already
// bare) value, for the GitHub App installation-token Repositories option, which is
// keyed on the repo name within the installation's org (hivecommons/hive C4). An
// empty input yields "".
func repoNameOnly(repo string) string {
	repo = strings.TrimSpace(repo)
	if idx := strings.LastIndex(repo, "/"); idx >= 0 {
		return repo[idx+1:]
	}
	return repo
}

// contributorCanPush reports whether the connected contributor can create a
// branch directly in repoFull. A personal repository cannot be forked back into
// the same account, so owner equality is both authoritative and deliberately
// independent of API availability. For organization repositories, GitHub's
// permission endpoint folds direct, team, organization, and enterprise grants
// into one effective permission. Any missing dependency, malformed identity,
// timeout, or API error fails closed to the universally safe fork workflow.
func (h *ContributeWSHub) contributorCanPush(repoFull, username string) bool {
	canPush, err := h.contributorPushLevel(repoFull, username)
	return err == nil && canPush
}

// contributorPushLevel is contributorCanPush's body split out with its error
// (hivecommons/hive#25016): whether username holds write or admin on repoFull,
// and why the answer could not be read. The owner-equality shortcut, the
// dependency checks and the repoPermissionTimeout bound are the fork-workflow
// behaviour contributorCanPush keeps; callers that must tell "no" from
// "could not read" (fixPushAccessFor) read the error instead of failing
// closed on it.
func (h *ContributeWSHub) contributorPushLevel(repoFull, username string) (bool, error) {
	level, err := h.contributorPermissionLevel(repoFull, username)
	if err != nil {
		return false, err
	}
	return contributorLevelCanPush(level), nil
}

// contributorLevelCanPush reports whether a permission level can push.
func contributorLevelCanPush(level string) bool {
	return level == "admin" || level == "write"
}

const closeCapabilityObservationTTL = 5 * time.Minute

type closeCapabilityObservation struct {
	allowed  bool
	verified time.Time
}

func closeCapabilityKey(repoFull, username string) string {
	return strings.ToLower(strings.TrimSpace(username)) + "\x00" + strings.ToLower(strings.TrimSpace(repoFull))
}

// contributorCanCloseIssue verifies the contributor's effective permission on
// the target repository. Issue triage can close issues without code-write,
// while read-only and unverified identities cannot.
func (h *ContributeWSHub) contributorCanCloseIssue(repoFull, username string) (bool, error) {
	key := closeCapabilityKey(repoFull, username)
	now := time.Now()
	h.closeCapabilitiesMu.Lock()
	if cached, ok := h.closeCapabilities[key]; ok && now.Sub(cached.verified) < closeCapabilityObservationTTL {
		allowed := cached.allowed
		h.closeCapabilitiesMu.Unlock()
		if allowed {
			return true, nil
		}
		return false, errors.New("contributor has no verified issue-close permission")
	}
	h.closeCapabilitiesMu.Unlock()

	level, err := h.contributorPermissionLevel(repoFull, username)
	allowed := err == nil && contributorLevelCanCloseIssue(level)
	h.closeCapabilitiesMu.Lock()
	if h.closeCapabilities == nil {
		h.closeCapabilities = make(map[string]closeCapabilityObservation)
	}
	h.closeCapabilities[key] = closeCapabilityObservation{allowed: allowed, verified: now}
	h.closeCapabilitiesMu.Unlock()
	if err != nil {
		return false, err
	}
	if !allowed {
		return false, fmt.Errorf("contributor repository permission %q cannot close issues", level)
	}
	return true, nil
}

func contributorLevelCanCloseIssue(level string) bool {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "admin", "maintain", "write", "triage":
		return true
	default:
		return false
	}
}

// issueRequiresCloseCapability names work whose intended terminal action is an
// issue close. Ordinary implementation issues remain compatible with the
// current task token tiers.
func issueRequiresCloseCapability(labels []string, direction string) bool {
	for _, label := range labels {
		if hasLabelFold(verifiedDoneLabels, label) {
			return true
		}
	}
	decision := strings.ToLower(strings.Join(strings.Fields(direction), " "))
	for _, negated := range []string{"do not close", "don't close", "keep open", "work remains"} {
		if strings.Contains(decision, negated) {
			return false
		}
	}
	for _, phrase := range []string{
		"close this issue",
		"close the issue",
		"close it as",
		"close as completed",
		"close as superseded",
		"close this checklist",
		"close the checklist",
	} {
		if decision == "close" || strings.Contains(decision, phrase) {
			return true
		}
	}
	return false
}

// closeCapabilityWait reports a terminal-close row that has recently been
// checked for dispatch and found no close-capable contributor. A positive
// observation wins so a capable worker leaves the row actionable.
func (h *ContributeWSHub) closeCapabilityWait(repoFull string) (waiting bool, checked int) {
	if h == nil {
		return false, 0
	}
	now := time.Now()
	repoFull = strings.ToLower(strings.TrimSpace(repoFull))
	denied := 0
	h.closeCapabilitiesMu.Lock()
	for key, observation := range h.closeCapabilities {
		_, repo, ok := strings.Cut(key, "\x00")
		if !ok || repo != repoFull || now.Sub(observation.verified) >= closeCapabilityObservationTTL {
			continue
		}
		checked++
		if observation.allowed {
			h.closeCapabilitiesMu.Unlock()
			return false, checked
		}
		denied++
	}
	h.closeCapabilitiesMu.Unlock()
	return denied > 0 && denied == checked, checked
}

func filterCloseIncapableRoleWork(h *ContributeWSHub, username string, items []clankerRoleWorkItem, withheld []clankerRoleWorkWithheld) ([]clankerRoleWorkItem, []clankerRoleWorkWithheld) {
	if username == "" {
		return items, withheld
	}
	kept := items[:0]
	for _, item := range items {
		requiresClose := issueRequiresCloseCapability(item.priorityLabels, item.OwnerDirection)
		if !requiresClose {
			kept = append(kept, item)
			continue
		}
		allowed := false
		if h != nil {
			allowed, _ = h.contributorCanCloseIssue(item.Repo, username)
		}
		if !allowed {
			w := AdmissionWithheldItem{
				Repo: item.Repo, Number: item.Number, Title: item.Title, URL: item.URL,
				Reason: withheldReasonClosePermission, Detail: withheldReasonLabel(withheldReasonClosePermission),
			}
			withheld = append(withheld, clankerWithheldRow(w))
			continue
		}
		kept = append(kept, item)
	}
	return kept, withheld
}

func closeCapableRoleWorkPage(s *Server, username string, snap *clankerLaneSnapshot, role string, limit int) ([]clankerRoleWorkItem, []clankerRoleWorkWithheld) {
	items, withheld := s.issueLanePage(snap, role, limit)
	return filterCloseIncapableRoleWork(s.contributeHub, username, items, withheld)
}

func closeCapableRoleWorkTotal(h *ContributeWSHub, username string, snap *clankerLaneSnapshot) int {
	items, _ := filterCloseIncapableRoleWork(h, username, append([]clankerRoleWorkItem(nil), snap.items...), nil)
	return len(items)
}

func applyStageTrackerCloseCapabilityWait(it *StageTrackerItem, h *ContributeWSHub) {
	if it == nil || h == nil || it.Kind != "issue" {
		return
	}
	requiresClose := issueRequiresCloseCapability(it.Labels, "")
	if it.Ownership != nil && it.Ownership.Verb == OwnershipVerbClose {
		requiresClose = true
	}
	if !requiresClose {
		return
	}
	waiting, checked := h.closeCapabilityWait(it.Repo)
	if !waiting {
		return
	}
	it.Caption = "Awaiting a close-capable worker"
	why := "close-only work is waiting for a worker with verified permission to close issues in this repository"
	if checked > 1 {
		why = fmt.Sprintf("%d workers were checked; none has permission to close issues in this repository", checked)
	}
	it.StageActor = &StageTrackerActor{Kind: StageActorNone, Since: it.StageSince, Why: why}
}

// contributorPermissionLevel is username's permission on repoFull as GitHub
// names it (admin, write, read, none), lower-cased; the repository owner is
// admin without a read (hivecommons/hive#25022).
func (h *ContributeWSHub) contributorPermissionLevel(repoFull, username string) (string, error) {
	owner, repo, ok := strings.Cut(strings.TrimSpace(repoFull), "/")
	username = strings.TrimSpace(username)
	if !ok || owner == "" || repo == "" || username == "" {
		return "", errors.New("malformed repository or username")
	}
	if strings.EqualFold(owner, username) {
		return "admin", nil
	}
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return "", errors.New("no GitHub client")
	}
	client := h.server.deps.GHClient.GoGitHub()
	if client == nil {
		return "", errors.New("no GitHub client")
	}
	ctx := h.server.deps.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, repoPermissionTimeout)
	defer cancel()
	level, _, err := client.Repositories.GetPermissionLevel(ctx, owner, repo, username)
	if err != nil {
		if h.logger != nil {
			h.logger.Debug("[contribute-ws] repository permission lookup failed; using fork workflow",
				"repo", repoFull, "username", username, "error", err)
		}
		return "", err
	}
	return strings.ToLower(level.GetPermission()), nil
}
