package dashboard

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fixqueue"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A push key the hive lends to one rework task (hivecommons/hive#25022).
//
// Since #25016 a PR's rework goes only to a relay whose contributor can push
// to the PR's branch. On a hive with few writers that leaves a PR waiting for
// its author. With hub.contribute_fix_lent_push on, the hive may give such a
// PR to a relay above newcomer and lend that one task a short-lived,
// one-repository installation key: the same key a new issue's task gets. The
// relay's push command adds the contributor's commits on top of the PR's own
// branch with it. The key is minted only after the relay accepts the task,
// never rides in task_assign, is renewed with the heartbeat and is revoked
// when the task ends. No key is ever logged.
//
// Since hivecommons/hive#26397 the same lending covers a relay that holds no
// GitHub credential of its own even when its login may push: such a relay
// declares so (capNoOwnGitHubPush), is never handed a non-lent fix-pr
// it could not deliver, and in fallback mode does not wait out the hour for
// a pusher it can never be.

const (
	// capFixLentPush: the relay keeps a lent key apart from its primary
	// task's key and pushes with it ($HIVE_FIX_PUSH).
	capFixLentPush = "fix_lent_push_v1"
	// capNoOwnGitHubPush: the relay holds no GitHub credential of its
	// own — its git credential helper answers an empty password, so a push
	// the hub expects the contributor's own login to make is refused
	// (hivecommons/hive#26397).
	capNoOwnGitHubPush = "no_own_github_credential_v1"
	// fixLentPushWait is how long a PR waits for a relay that can push with
	// its own login before fallback mode lends it.
	fixLentPushWait = time.Hour
	// fixPushRevokeTimeout bounds revoking one task's keys.
	fixPushRevokeTimeout = 10 * time.Second
	// fixLentPushMintFailed is the task_revoke reason when the key could
	// not be minted.
	fixLentPushMintFailed = "the hive could not mint the push key"
	// fixLentPushDetailMax bounds the relay's refusal detail.
	fixLentPushDetailMax = 300
)

// Lent push results a relay reports on task_complete / task_failed.
const (
	fixLentPushPushed  = "pushed"
	fixLentPushRefused = "refused"
	// fixLentPushUnusable: the relay could not store the key it was sent and
	// handed the task back without working on it.
	fixLentPushUnusable = "unusable"
)

// fixTake is how a relay may take one queued PR.
type fixTake int

const (
	fixTakeNo   fixTake = iota
	fixTakeOwn          // the contributor can push with their own login
	fixTakeLent         // the hive lends the key
)

// fixLentPushTierRank ranks the three tiers a key may be lent to. It is not
// tierRankValue: that ranks advisor above merger, and an advisor key cannot
// push.
var fixLentPushTierRank = map[string]int{"contributor": 1, "trusted": 2, "merger": 3}

// fixPushKey is one lent task's key bookkeeping, keyed by task id on the
// hub. tokens holds every key minted for the task, kept only to revoke
// them; it is empty until the relay accepts the task.
type fixPushKey struct {
	login, repo string
	number      int
	tier        string
	head        string
	headRepo    string
	headRef     string
	mintedAt    time.Time
	tokens      []string
}

func relaySupportsFixLentPush(c *ContributorConnection) bool {
	return c != nil && c.capabilities != nil && c.capabilities.DeclaresCapability(capFixLentPush)
}

// relayLacksOwnGitHubCredential reports whether c's relay declared it holds
// no GitHub credential of its own (hivecommons/hive#26397): a relay started
// without GH_TOKEN, a supported state, whose git credential helper answers an
// empty password. Such a relay can never push a fix-pr the hub expects its
// login to push, no matter what the login's repository permissions allow —
// so it takes a PR only lent a key. A relay that declared nothing (every
// relay before #26397, and one that cannot tell, such as a local-mode relay
// on a host whose credential store is not the relay's to inspect) is assumed
// to hold one. Like every capability this is a self-report that gates
// routing, never a trust signal.
func relayLacksOwnGitHubCredential(c *ContributorConnection) bool {
	return c != nil && c.capabilities != nil && c.capabilities.DeclaresCapability(capNoOwnGitHubPush)
}

// fixRepoOnGitHub reports whether repo is served by GitHub, so a GitHub push
// key could be lent for it and a missing GitHub credential matters. A hub
// with no config reads as GitHub: that is the default forge and the direct
// test construction.
func (h *ContributeWSHub) fixRepoOnGitHub(repo string) bool {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return true
	}
	return h.server.deps.Config.RepoOnGitHub(repo)
}

// fixLentPushSettings returns the resolved mode and minimum tier.
func (h *ContributeWSHub) fixLentPushSettings() (mode, minTier string) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.DefaultFixLentPushMode, config.DefaultFixLentPushMinTier
	}
	hub := h.server.deps.Config.HubView()
	return hub.FixLentPushMode(), hub.FixLentPushMinTier()
}

// fixLentPushCanMint reports whether the hive can mint a key for repo: the
// repository is on GitHub and the hive has App auth.
func (h *ContributeWSHub) fixLentPushCanMint(repo string) bool {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return false
	}
	if !h.server.deps.Config.RepoOnGitHub(repo) {
		return false
	}
	return h.fixPushMintHook != nil || h.server.deps.GHAppAuth != nil
}

// fixLentPushRefusal says why c's relay may not be lent a push key for
// repo#number. "" means it may. It reads the config, the connection, the
// stage store and the caches #25016 fills. It never calls GitHub. The
// caller has already found c's contributor denied (fixAccessDenied), or
// allowed with a relay that holds no GitHub credential of its own
// (hivecommons/hive#26397).
func (h *ContributeWSHub) fixLentPushRefusal(c *ContributorConnection, repo string, number int, now time.Time) string {
	mode, minTier := h.fixLentPushSettings()
	if mode == config.FixLentPushOff {
		return "off"
	}
	repo = h.canonicalRepoKey(strings.TrimSpace(repo))
	if !h.fixLentPushCanMint(repo) {
		return "no-key"
	}
	if !relaySupportsFixLentPush(c) {
		return "relay-too-old"
	}
	c.mu.Lock()
	login, tier := "", ""
	if c.profile != nil {
		login, tier = c.profile.GitHubUsername, c.profile.TrustTier
	}
	c.mu.Unlock()
	rank := fixLentPushTierRank[strings.ToLower(strings.TrimSpace(tier))]
	if rank == 0 || rank < fixLentPushTierRank[minTier] {
		return "tier"
	}
	facts, level, ok := h.fixLentPushFacts(login, repo, number)
	if !ok {
		return "no-facts"
	}
	if level == "none" {
		return "no-read-access"
	}
	if facts.gone {
		return "pr-closed"
	}
	if facts.headRepo == "" {
		return "fork-deleted"
	}
	if !strings.EqualFold(facts.headRepo, repo) && !facts.maintainerCanModify {
		return "fork-no-maintainer-edits"
	}
	rec, hasRec := h.stageStoreOrShared().Get(fixqueue.Key(repo, number))
	if hasRec && rec.LentPushRefusedHead != "" && strings.EqualFold(rec.LentPushRefusedHead, facts.headSHA) {
		return "refused-at-head"
	}
	if _, needs := h.fixNeedsWorkflows(repo, number, facts.headSHA); needs {
		return "needs-workflow-files"
	}
	// A PR sent back for a base merge the App could not push because it
	// brings in workflow files does not conflict, so readFixLentMerge does
	// not see it, and a lent key may not push that merge either
	// (hivecommons/hive#28230). The stage matters: a parked PR keeps the
	// reason but may be offered for its red checks alone.
	sentBackForWorkflows := hasRec && rec.Stage == stagelabels.ReturnedToContributor &&
		rec.Reason == stageengineprstage.AutoMergeReasonForkWorkflowUpdate
	if sentBackForWorkflows || (facts.mergeNeedsWorkflows && now.Sub(facts.mergeCheckedAt) < fixLentMergeCheckTTL) {
		return "merge-needs-workflow-files"
	}
	if mode == config.FixLentPushFallback && !h.fixNoPusher(repo, number) &&
		!h.fixLentPushNoWaitFor(c, login, repo, number) &&
		!h.fixLentPushWaitIsMoot(repo, number, minTier) {
		if !hasRec || rec.EnteredAt.IsZero() || now.Sub(rec.EnteredAt) < fixLentPushWait {
			return "waiting-for-pusher"
		}
	}
	return ""
}

// fixLentPushNoWaitFor reports whether the fallback wait (fixLentPushWait)
// must not hold repo#number back from c's relay (hivecommons/hive#26397):
// the relay declares it holds no GitHub credential of its own while its
// login already has push access to the PR. The lent key then grants nothing
// the login lacks, and this relay can never be the "pusher with its own
// login" the hour waits for — waiting would only cool the PR down for
// nothing. It reads the access caches only, never GitHub.
func (h *ContributeWSHub) fixLentPushNoWaitFor(c *ContributorConnection, login, repo string, number int) bool {
	if !relayLacksOwnGitHubCredential(c) {
		return false
	}
	a, ok := h.fixCachedPushAccess(login, repo, number)
	return ok && a == fixAccessAllowed
}

// fixLentPushWaitIsMoot reports whether the fallback wait protects nobody on
// repo#number: a connected relay that holds no GitHub credential of its own,
// but whose login may push, is lent a key at once (fixLentPushNoWaitFor), so
// the PR goes out within seconds whoever else is kept waiting. Holding only the
// other relays back handed such a PR past an idle relay on a more preferred
// model. It reads the connections and the access caches only, never GitHub.
func (h *ContributeWSHub) fixLentPushWaitIsMoot(repo string, number int, minTier string) bool {
	for _, c := range h.fixRelays() {
		if !relaySupportsFixLentPush(c) {
			continue
		}
		c.mu.Lock()
		login, tier := "", ""
		if c.profile != nil {
			login, tier = c.profile.GitHubUsername, c.profile.TrustTier
		}
		c.mu.Unlock()
		rank := fixLentPushTierRank[strings.ToLower(strings.TrimSpace(tier))]
		if rank == 0 || rank < fixLentPushTierRank[minTier] {
			continue
		}
		if h.fixLentPushNoWaitFor(c, login, repo, number) {
			return true
		}
	}
	return false
}

// fixRelays returns the connected relays that take fix-pr tasks.
func (h *ContributeWSHub) fixRelays() []*ContributorConnection {
	h.mu.RLock()
	defer h.mu.RUnlock()
	conns := make([]*ContributorConnection, 0, len(h.connections))
	for _, c := range h.connections {
		if relaySupportsFixPR(c) {
			conns = append(conns, c)
		}
	}
	return conns
}

// fixLentPushNotLent names, for the hand-out's log line, every other connected
// contributor that could not be lent a key for repo#number and why
// ("login: reason", sorted). A relay that can push with its own login needs no
// key and is left out. It reads the caches only, never GitHub.
func (h *ContributeWSHub) fixLentPushNotLent(taker *ContributorConnection, repo string, number int) string {
	now := time.Now()
	var out []string
	for _, c := range h.fixRelays() {
		if c == taker {
			continue
		}
		c.mu.Lock()
		login := ""
		if c.profile != nil {
			login = c.profile.GitHubUsername
		}
		c.mu.Unlock()
		if login == "" {
			continue
		}
		if a, ok := h.fixCachedPushAccess(login, repo, number); ok && a == fixAccessAllowed && !relayLacksOwnGitHubCredential(c) {
			continue
		}
		if reason := h.fixLentPushRefusal(c, repo, number, now); reason != "" {
			out = append(out, login+": "+reason)
		}
	}
	slices.Sort(out)
	return strings.Join(slices.Compact(out), ", ")
}

// fixLentPushFacts reads the cached PR facts and login's permission level
// on repo. ok is false when either is missing or stale. The repository
// owner is admin without a cache entry.
func (h *ContributeWSHub) fixLentPushFacts(login, repo string, number int) (facts fixPushFactsEntry, level string, ok bool) {
	if login == "" || repo == "" || number <= 0 {
		return facts, "", false
	}
	h.fixPushFactsMu.Lock()
	facts, hit := h.fixPushFacts[fixqueue.Key(repo, number)]
	h.fixPushFactsMu.Unlock()
	if !hit || time.Since(facts.at) >= fixPushAccessCacheTTL {
		return fixPushFactsEntry{}, "", false
	}
	if owner, _, cut := strings.Cut(repo, "/"); cut && strings.EqualFold(owner, login) {
		return facts, "admin", true
	}
	h.fixPushLevelsMu.Lock()
	e, hit := h.fixPushLevels[strings.ToLower(repo)+"\x00"+strings.ToLower(login)]
	h.fixPushLevelsMu.Unlock()
	if !hit || time.Since(e.at) >= fixPushAccessCacheTTL {
		return fixPushFactsEntry{}, "", false
	}
	return facts, e.level, true
}

// fixTakeFor says how c's relay (login) may take repo#number. author is the
// PR's author from the stage record (may be empty). It may read GitHub, so
// it never runs under the scheduler's lock. A nil c is never lent a key.
//
// A relay that holds no GitHub credential of its own
// (relayLacksOwnGitHubCredential, hivecommons/hive#26397) can never cash an
// own-login push, whatever the login's permissions: its container's git
// credential helper answers an empty password and GitHub refuses the push.
// For such a relay an allowed or unchecked login is no better than a denied
// one — it takes the PR only lent a key, and otherwise the PR stays queued
// for a relay that can push. On a repository not served by GitHub there is
// no key to lend and no GitHub credential to miss, so the rule does not
// apply.
func (h *ContributeWSHub) fixTakeFor(ctx context.Context, c *ContributorConnection, login, repo string, number int, author string) fixTake {
	lent := func() fixTake {
		if c != nil && h.fixLendable(c, login, repo, number) {
			return fixTakeLent
		}
		return fixTakeNo
	}
	noCredential := relayLacksOwnGitHubCredential(c) && h.fixRepoOnGitHub(repo)
	switch h.fixPushAccessFor(ctx, login, repo, number) {
	case fixAccessDenied:
		return lent()
	case fixAccessUnknown:
		// GitHub is unreadable: only the author is offered it this time,
		// and an unknown answer is never a lent case. The author exception
		// is an own-push hope a relay with no credential cannot cash
		// (#26397), so that relay falls through to lending like a denied
		// login.
		if !noCredential && author != "" && strings.EqualFold(author, login) {
			return fixTakeOwn
		}
		if noCredential {
			return lent()
		}
		return fixTakeNo
	}
	// A PR that is gone still reads as takeable, so that dropClosedFixes
	// takes it out of the queue before anything is handed out. Refusing it
	// here would keep it queued on a hive whose relays all lack a credential.
	if noCredential && !h.fixPRGone(repo, number) {
		return lent()
	}
	return fixTakeOwn // allowed, or unchecked
}

// fixLendable reports whether the hive would lend c's relay a key for
// repo#number, which login is denied. It warms the permission cache rule 5
// of fixLentPushRefusal reads, so it may call GitHub; the cheap checks come
// first so a hive with the option off reads nothing more.
func (h *ContributeWSHub) fixLendable(c *ContributorConnection, login, repo string, number int) bool {
	now := time.Now()
	switch h.fixLentPushRefusal(c, repo, number, now) {
	case "":
		h.readFixLentMerge(repo, number)
		return h.fixLentPushRefusal(c, repo, number, now) == ""
	case "no-facts":
	default:
		return false
	}
	if h.fixPushAccessHook != nil {
		// Tests answer access directly and seed the caches themselves.
		return false
	}
	h.fixPushLevel(h.canonicalRepoKey(repo), login)
	if h.fixLentPushRefusal(c, repo, number, now) != "" {
		return false
	}
	h.readFixLentMerge(repo, number)
	return h.fixLentPushRefusal(c, repo, number, now) == ""
}

// firstLentFix returns the key of the first queued PR, in queue order, the
// relay would be lent a key for, or "".
func firstLentFix(queued []fixqueue.Item, takeable map[string]fixTake) string {
	for _, it := range queued {
		if takeable[it.Key()] == fixTakeLent {
			return it.Key()
		}
	}
	return ""
}

// markFixTaskLent fills a lent dispatch's PR from the cached PR facts and
// opens the task's key entry; the key is minted after task_accepted. The head
// is the PR's head now, not the one it was queued at: the relay's push command
// takes everything after that head for the worker's own commits, and a refused
// push is remembered for it.
func (h *ContributeWSHub) markFixTaskLent(c *ContributorConnection, taskID string, pr *WSFixPR) {
	repo := h.canonicalRepoKey(pr.Repo)
	key := fixqueue.Key(repo, pr.Number)
	live, err := h.fixPRRead(context.Background(), repo, pr.Number)
	if err != nil && !fixPRReadDeferred(err) {
		h.logger.Warn("[contribute-ws] lent push: could not read the PR's head; the task goes out with the queued one", "pr", key, "error", err)
	}
	head := strings.TrimSpace(live.GetHead().GetSHA())
	h.fixPushFactsMu.Lock()
	facts, known := h.fixPushFacts[key]
	if known && head != "" {
		// fixLentPushRefusal compares a refused head with this one.
		facts.headSHA = head
		h.fixPushFacts[key] = facts
	}
	h.fixPushFactsMu.Unlock()
	pr.HeadSHA = nonEmptyString(head, pr.HeadSHA)
	pr.headUnread = head == ""
	pr.LentPush = true
	pr.HeadRepo, pr.HeadRef = facts.headRepo, facts.headRef
	pr.HeadSHA = nonEmptyString(pr.HeadSHA, facts.headSHA)
	login, tier := "", ""
	c.mu.Lock()
	if c.profile != nil {
		login, tier = c.profile.GitHubUsername, c.profile.TrustTier
	}
	c.mu.Unlock()
	notLent := h.fixLentPushNotLent(c, repo, pr.Number)
	h.fixPushKeysMu.Lock()
	defer h.fixPushKeysMu.Unlock()
	if h.fixPushKeys == nil {
		h.fixPushKeys = map[string]*fixPushKey{}
	}
	h.fixPushKeys[taskID] = &fixPushKey{
		login: login, repo: repo, number: pr.Number, tier: tier,
		head: pr.HeadSHA, headRepo: pr.HeadRepo, headRef: pr.HeadRef,
	}
	h.logger.Info("[contribute-ws] fix-pr task lent a push key",
		"username", login, "task", taskID, "pr", fixqueue.Key(repo, pr.Number), "tier", tier, "not_lent", notLent)
}

// fixPushKeyOf returns a copy of taskID's key entry, without its keys, or
// nil when the task was not lent one.
func (h *ContributeWSHub) fixPushKeyOf(taskID string) *fixPushKey {
	h.fixPushKeysMu.Lock()
	defer h.fixPushKeysMu.Unlock()
	k, ok := h.fixPushKeys[taskID]
	if !ok {
		return nil
	}
	cp := *k
	cp.tokens = nil
	return &cp
}

// fixTaskLent reports whether taskID was lent a push key.
func (h *ContributeWSHub) fixTaskLent(taskID string) bool {
	return h.fixPushKeyOf(taskID) != nil
}

// fillLentFixPR fills a rebuilt fix PR (adoptInFlightFixTask) from taskID's
// key entry, so a lent task keeps saying so on a new socket.
func (h *ContributeWSHub) fillLentFixPR(taskID string, pr *WSFixPR) {
	k := h.fixPushKeyOf(taskID)
	if k == nil {
		return
	}
	pr.LentPush = true
	pr.HeadRepo, pr.HeadRef = k.headRepo, k.headRef
	pr.HeadSHA = nonEmptyString(k.head, pr.HeadSHA)
}

// mintFixPushKey mints one lent key for repo at tier. The key is pinned to
// the task mode, NOT the live hub.contribute_token_repo_scope: a lent key's
// contract is the PR's one repository (#25022), so a widened mode an operator
// selected for issue-work credentials never widens a rework push key.
func (h *ContributeWSHub) mintFixPushKey(tier, repo, login string) (string, error) {
	if h.fixPushMintHook != nil {
		return h.fixPushMintHook(tier, repo)
	}
	// A nil acknowledged scope is deliberate: the task mode this mint is
	// pinned to never widens, so there is nothing for a repo scope to bound.
	return h.mintTaskTokenUnder(config.TokenRepoScopeTask, config.ForgeGitHub, tier, repo, login, nil)
}

// deliverFixPushKey mints and sends the key of a lent fix-pr task once its
// relay accepted it. It returns at once unless taskID is a fix task on c
// with exactly one PR, that PR is lent, and no key was minted for it yet.
// A failed or empty mint withdraws the task without counting an attempt.
func (h *ContributeWSHub) deliverFixPushKey(c *ContributorConnection, taskID string) {
	if h == nil || c == nil || taskID == "" {
		return
	}
	c.mu.Lock()
	assign, ok := c.fixTasks[taskID]
	gen := c.fixTaskGens[taskID]
	login, tier := "", ""
	if c.profile != nil {
		login, tier = c.profile.GitHubUsername, c.profile.TrustTier
	}
	c.mu.Unlock()
	if !ok || assign == nil || len(assign.FixPRs) != 1 || !assign.FixPRs[0].LentPush || login == "" {
		return
	}
	h.fixPushKeysMu.Lock()
	k, has := h.fixPushKeys[taskID]
	pending := has && len(k.tokens) == 0
	h.fixPushKeysMu.Unlock()
	if !pending {
		return
	}
	repo := k.repo
	tok, err := h.mintFixPushKey(tier, repo, login)
	if err != nil || tok == "" {
		h.logger.Warn("[contribute-ws] lent push key: mint failed; withdrawing the fix-pr task",
			"username", login, "task", taskID, "pr", fixqueue.Key(repo, k.number), "tier", tier, "error", err)
		h.withdrawLentFixTask(c, taskID, login)
		return
	}
	expiresAt, err := h.sendFixPushKey(c, taskID, gen, repo, k.number, tok)
	if !h.addFixPushToken(taskID, tok) {
		// The task ended while the key was being minted.
		h.revokeFixPushTokens([]string{tok})
		return
	}
	if err != nil {
		h.logger.Info("[contribute-ws] lent push key: send failed; will resend on the next heartbeat",
			"username", login, "task", taskID, "error", err)
		h.fixPushKeysMu.Lock()
		if e, ok := h.fixPushKeys[taskID]; ok {
			e.mintedAt = time.Time{}
		}
		h.fixPushKeysMu.Unlock()
		return
	}
	// TokenRepoScope names the scope the key was actually minted under: the
	// task mode mintFixPushKey pins, never the live config (a widened mode
	// must not be recorded for a one-repository key).
	h.auditTokenMinted(c, &WSTaskAssign{TaskID: taskID, Kind: taskKindFixPR, Repo: repo, Number: k.number, TokenRepoScope: config.TokenRepoScopeTask}, expiresAt)
	h.logger.Info("[contribute-ws] lent push key delivered",
		"username", login, "task", taskID, "pr", fixqueue.Key(repo, k.number), "tier", tier)
}

// addFixPushToken records tok as minted for taskID now. It reports false
// when the task has no key entry any more.
func (h *ContributeWSHub) addFixPushToken(taskID, tok string) bool {
	h.fixPushKeysMu.Lock()
	defer h.fixPushKeysMu.Unlock()
	k, ok := h.fixPushKeys[taskID]
	if !ok {
		return false
	}
	k.tokens = append(k.tokens, tok)
	k.mintedAt = time.Now()
	return true
}

// sendFixPushKey sends one fix_push_credential frame and returns the expiry
// it named.
func (h *ContributeWSHub) sendFixPushKey(c *ContributorConnection, taskID string, gen uint64, repo string, number int, tok string) (string, error) {
	expiresAt := time.Now().Add(wsTokenTTL).UTC().Format(time.RFC3339)
	msg := WSMessage{
		Type: "fix_push_credential", Seq: h.nextSeq(), TaskID: taskID, TaskGen: gen,
		Repo: repo, Number: number, GitHubToken: tok, TokenExpiresAt: expiresAt,
	}
	if h.fixDispatched != nil {
		h.fixDispatched(c, msg)
	}
	if c.ws == nil {
		return expiresAt, nil
	}
	return expiresAt, c.send(msg)
}

// withdrawLentFixTask takes a lent fix task whose key could not be minted
// off c, puts its PR back with the retry backoff (no attempt counted) and
// tells the relay to stop.
func (h *ContributeWSHub) withdrawLentFixTask(c *ContributorConnection, taskID, login string) {
	c.mu.Lock()
	if _, ok := c.fixTasks[taskID]; ok {
		c.dropFixTaskLocked(taskID)
	}
	c.mu.Unlock()
	h.endFixPushKey(taskID)
	h.fixQueue().Return(login, taskID, fixTaskRetryBackoff)
	msg := WSMessage{Type: "task_revoke", Seq: h.nextSeq(), TaskID: taskID, Reason: fixLentPushMintFailed}
	if h.fixDispatched != nil {
		h.fixDispatched(c, msg)
	}
	if c.ws != nil {
		_ = c.send(msg)
	}
}

// maybeRefreshFixPushKeys renews, from the heartbeat, every lent key of c's
// contributor that is at least wsTokenRefreshPeriod old (or whose last send
// failed) and whose task c holds. A failed mint is retried on the next
// heartbeat.
func (h *ContributeWSHub) maybeRefreshFixPushKeys(c *ContributorConnection) {
	if h == nil || c == nil {
		return
	}
	c.mu.Lock()
	login, tier := "", ""
	if c.profile != nil {
		login, tier = c.profile.GitHubUsername, c.profile.TrustTier
	}
	held := map[string]uint64{}
	for id := range c.fixTasks {
		held[id] = c.fixTaskGens[id]
	}
	c.mu.Unlock()
	if login == "" || len(held) == 0 {
		return
	}
	type due struct {
		taskID, repo string
		number       int
	}
	var todo []due
	now := time.Now()
	h.fixPushKeysMu.Lock()
	for id, k := range h.fixPushKeys {
		if _, ok := held[id]; !ok || !strings.EqualFold(k.login, login) || len(k.tokens) == 0 {
			continue
		}
		if now.Sub(k.mintedAt) >= wsTokenRefreshPeriod {
			todo = append(todo, due{taskID: id, repo: k.repo, number: k.number})
		}
	}
	h.fixPushKeysMu.Unlock()
	for _, d := range todo {
		tok, err := h.mintFixPushKey(tier, d.repo, login)
		if err != nil || tok == "" {
			h.logger.Warn("[contribute-ws] lent push key: renewal mint failed, will retry next heartbeat",
				"username", login, "task", d.taskID, "tier", tier, "error", err)
			continue
		}
		if !h.addFixPushToken(d.taskID, tok) {
			h.revokeFixPushTokens([]string{tok})
			continue
		}
		expiresAt, err := h.sendFixPushKey(c, d.taskID, held[d.taskID], d.repo, d.number, tok)
		if err != nil {
			h.logger.Info("[contribute-ws] lent push key: renewal send failed", "username", login, "task", d.taskID, "error", err)
			continue
		}
		h.auditTokenMinted(c, &WSTaskAssign{TaskID: d.taskID, Kind: taskKindFixPR, Repo: d.repo, Number: d.number, TokenRepoScope: config.TokenRepoScopeTask}, expiresAt)
		h.logger.Info("[contribute-ws] lent push key renewed", "username", login, "task", d.taskID, "tier", tier)
	}
}

// endFixPushKey removes taskID's key entry and revokes every key minted for
// it, in the background. A task with no entry is a no-op.
func (h *ContributeWSHub) endFixPushKey(taskID string) {
	if h == nil || taskID == "" {
		return
	}
	h.fixPushKeysMu.Lock()
	k, ok := h.fixPushKeys[taskID]
	if ok {
		delete(h.fixPushKeys, taskID)
	}
	h.fixPushKeysMu.Unlock()
	if !ok {
		return
	}
	if len(k.tokens) > 0 {
		h.logger.Info("[contribute-ws] lent push key ended", "username", k.login, "task", taskID, "keys", len(k.tokens))
	}
	h.revokeFixPushTokens(k.tokens)
}

// endStaleFixPushKeys ends every key entry whose dispatch is no longer in
// flight.
func (h *ContributeWSHub) endStaleFixPushKeys(sched *fixqueue.Scheduler) {
	h.fixPushKeysMu.Lock()
	n := len(h.fixPushKeys)
	h.fixPushKeysMu.Unlock()
	if n == 0 || sched == nil {
		return
	}
	inFlight := map[string]bool{}
	for _, d := range sched.InFlight("") {
		inFlight[d.ID] = true
	}
	h.fixSendMu.Lock()
	for id := range h.fixSending {
		inFlight[id] = true
	}
	h.fixSendMu.Unlock()
	var stale []string
	h.fixPushKeysMu.Lock()
	for id := range h.fixPushKeys {
		if !inFlight[id] {
			stale = append(stale, id)
		}
	}
	h.fixPushKeysMu.Unlock()
	for _, id := range stale {
		h.endFixPushKey(id)
	}
}

// revokeFixPushTokens revokes tokens in the background within
// fixPushRevokeTimeout. Failures are logged without the key.
func (h *ContributeWSHub) revokeFixPushTokens(tokens []string) {
	if len(tokens) == 0 {
		return
	}
	revoke := h.fixPushRevokeHook
	if revoke == nil {
		if h.server == nil || h.server.deps == nil || h.server.deps.GHAppAuth == nil {
			return
		}
		auth := h.server.deps.GHAppAuth
		revoke = func(tok string) error {
			ctx, cancel := context.WithTimeout(context.Background(), fixPushRevokeTimeout)
			defer cancel()
			return auth.RevokeToken(ctx, tok)
		}
	}
	h.fixPushRevokes.Add(1)
	go func() {
		defer h.fixPushRevokes.Done()
		for _, tok := range tokens {
			if err := revoke(tok); err != nil {
				h.logger.Warn("[contribute-ws] lent push key: revoke failed; GitHub expires it within the hour", "error", err)
			}
		}
	}()
}

// lentPushUnusable reports a task_failed that says the relay could not use
// the key it was lent, so the fix was never tried.
func lentPushUnusable(k *fixPushKey, msg WSMessage) bool {
	return k != nil && strings.EqualFold(strings.TrimSpace(msg.LentPushResult), fixLentPushUnusable)
}

// noteLentPushRefused reads a lent task's terminal frame. A refused push
// saves the head on the PR's stage record, so the PR is not lent again until
// its head changes, and reports true: the caller returns the PR without
// counting an attempt and books no push hold.
func (h *ContributeWSHub) noteLentPushRefused(user, taskID string, k *fixPushKey, msg WSMessage) bool {
	if k == nil || !strings.EqualFold(strings.TrimSpace(msg.LentPushResult), fixLentPushRefused) {
		return false
	}
	detail := strings.TrimSpace(msg.LentPushDetail)
	if r := []rune(detail); len(r) > fixLentPushDetailMax {
		detail = string(r[:fixLentPushDetailMax])
	}
	key := fixqueue.Key(k.repo, k.number)
	if store := h.stageStoreOrShared(); store != nil && k.head != "" {
		store.SetLentPushRefusedHead(key, k.head)
	}
	h.logger.Info("[contribute-ws] lent push refused; returned without counting an attempt",
		"username", user, "task", taskID, "pr", key, "head", shortSHA(k.head), "detail", detail)
	return true
}
