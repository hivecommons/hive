package dashboard

import (
	"context"
	"net/http"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/github"
)

// Which relays may be offered a PR's rework (hivecommons/hive#25016).
//
// The hive once handed rework to any connected relay without checking that
// its contributor could push to the PR's branch. GitHub refused the push, the
// run was wasted, and it still used up one of the PR's few hand-outs
// (fixRecoverMaxRequeues per head), so a PR whose author ran no relay could
// be stranded by runs that could never have worked. Before any hand-out the
// hub now asks one question: can this login push to this PR's head branch?

// fixAccess is what the hub knows about one login's push access to one PR's
// head branch.
type fixAccess int

const (
	// fixAccessUnchecked: no GitHub client (a hub built without one, as in
	// unit tests); hand the fix out as before.
	fixAccessUnchecked fixAccess = iota
	// fixAccessAllowed: the login can push to the PR's head branch.
	fixAccessAllowed
	// fixAccessDenied: the login cannot push to the PR's head branch.
	fixAccessDenied
	// fixAccessUnknown: GitHub could not be read just now.
	fixAccessUnknown
)

// fixPushAccessCacheTTL bounds how long a successful access read is reused.
const fixPushAccessCacheTTL = 30 * time.Minute

// fixPushFactsEntry is what one PR read taught the hub about a PR's head
// branch. headRepo is empty when the head repository was deleted.
type fixPushFactsEntry struct {
	author              string
	headRepo            string
	headOwner           string
	maintainerCanModify bool
	// headRef and headSHA are the PR's branch and its head commit, for a
	// lent push (hivecommons/hive#25022).
	headRef string
	headSHA string
	// mergeNeedsWorkflows: only a merge that brings in workflow files can
	// finish the PR, which a lent key cannot push; read at mergeCheckedAt
	// (readFixLentMerge).
	mergeNeedsWorkflows bool
	mergeCheckedAt      time.Time
	// gone: merged, closed or deleted; nothing is denied on it.
	gone bool
	at   time.Time
}

// fixPushLevelEntry is one successful repository-permission read. level is
// GitHub's answer (admin, write, read, none); empty on an entry that only
// knows canPush. The lent push rule reads it (hivecommons/hive#25022).
type fixPushLevelEntry struct {
	canPush bool
	level   string
	at      time.Time
}

// fixPushAccessFor says whether login can push to the head branch of
// repo#number:
//
//   - the head branch in the PR's own repository (not a fork): anyone with
//     write or admin on that repository, the author included;
//   - a fork: the PR's author and the fork's owner, plus — with "Allow edits
//     by maintainers" on — anyone with write or admin on the PR's own
//     repository;
//   - a fork whose repository was deleted: nobody.
//
// A PR that is no longer open (merged, closed, or 404) reads as allowed:
// dropClosedFixes runs next and removes it from the queue, and a denial here
// would stop that cleanup. A failed read is fixAccessUnknown and is never
// cached. No GitHub client reads as fixAccessUnchecked, the way fixPRStateOf
// returns fixPRStateUnchecked.
func (h *ContributeWSHub) fixPushAccessFor(ctx context.Context, login, repo string, number int) fixAccess {
	login = strings.TrimSpace(login)
	repo = h.canonicalRepoKey(strings.TrimSpace(repo))
	if h == nil || login == "" || repo == "" || number <= 0 {
		return fixAccessUnknown
	}
	if h.fixPushAccessHook != nil {
		return h.fixPushAccessHook(login, repo, number)
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return fixAccessUnchecked
	}
	client := h.server.deps.GHClient.GoGitHub()
	if client == nil {
		return fixAccessUnchecked
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return fixAccessUnchecked
	}
	if a, hit := h.fixCachedPushAccess(login, repo, number); hit {
		return a
	}
	facts, err := h.fixPushPRFacts(ctx, client, repo, owner, name, number)
	if err != nil {
		return fixAccessUnknown
	}
	// Warm the permission cache when the decision needs it, then answer
	// through the cache so live reads and fixNoPusher share one decision
	// path. A permission read that fails is unknown and caches nothing.
	if !facts.gone && facts.headRepo != "" && fixPushNeedsLevel(login, repo, facts) {
		if _, known := h.fixPushLevel(repo, login); !known {
			return fixAccessUnknown
		}
	}
	if a, hit := h.fixCachedPushAccess(login, repo, number); hit {
		return a
	}
	return fixAccessUnknown
}

// fixPushNeedsLevel reports whether the access decision for login on repo
// needs the repository permission read: a same-repo head always does (the
// author included), and a fork does unless login is the author or the fork's
// owner (always allowed) or the fork allows no maintainer edits (denied).
func fixPushNeedsLevel(login, repo string, facts fixPushFactsEntry) bool {
	if strings.EqualFold(facts.headRepo, repo) {
		return true
	}
	if strings.EqualFold(login, facts.author) || strings.EqualFold(login, facts.headOwner) {
		return false
	}
	return facts.maintainerCanModify
}

// fixCachedPushAccess answers fixPushAccessFor from the caches only, so
// callers that must not touch GitHub (fixNoPusher, the fleet card under the
// connection's lock) read the same decision the dispatch path made. ok is
// false when the caches hold no fresh answer.
func (h *ContributeWSHub) fixCachedPushAccess(login, repo string, number int) (access fixAccess, ok bool) {
	login = strings.TrimSpace(login)
	if h == nil || login == "" || repo == "" || number <= 0 {
		return 0, false
	}
	h.fixPushFactsMu.Lock()
	facts, hit := h.fixPushFacts[fixqueue.Key(repo, number)]
	h.fixPushFactsMu.Unlock()
	if !hit || time.Since(facts.at) >= fixPushAccessCacheTTL {
		return 0, false
	}
	if facts.gone {
		return fixAccessAllowed, true
	}
	if facts.headRepo == "" {
		return fixAccessDenied, true
	}
	if !strings.EqualFold(facts.headRepo, repo) {
		if strings.EqualFold(login, facts.author) || strings.EqualFold(login, facts.headOwner) {
			return fixAccessAllowed, true
		}
		if !facts.maintainerCanModify {
			return fixAccessDenied, true
		}
	}
	if o, _, cut := strings.Cut(strings.TrimSpace(repo), "/"); cut && strings.EqualFold(o, login) {
		return fixAccessAllowed, true
	}
	h.fixPushLevelsMu.Lock()
	level, hit := h.fixPushLevels[strings.ToLower(repo)+"\x00"+strings.ToLower(login)]
	h.fixPushLevelsMu.Unlock()
	if !hit || time.Since(level.at) >= fixPushAccessCacheTTL {
		return 0, false
	}
	if level.canPush {
		return fixAccessAllowed, true
	}
	return fixAccessDenied, true
}

// fixNoPusher reports whether repo#number waits because nobody connected can
// push to it: every connected relay that takes fix-pr tasks is known — from
// the access cache — to be denied, and at least one such relay is connected.
// It reads the caches only and never calls GitHub
// (hivecommons/hive#25016).
func (h *ContributeWSHub) fixNoPusher(repo string, number int) bool {
	repo = h.canonicalRepoKey(strings.TrimSpace(repo))
	if h == nil || repo == "" || number <= 0 {
		return false
	}
	h.mu.RLock()
	conns := make([]*ContributorConnection, 0, len(h.connections))
	for _, c := range h.connections {
		conns = append(conns, c)
	}
	h.mu.RUnlock()
	any := false
	for _, c := range conns {
		if !relaySupportsFixPR(c) {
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
		any = true
		if a, hit := h.fixCachedPushAccess(login, repo, number); !hit || a != fixAccessDenied {
			return false
		}
	}
	return any
}

// fixPushPRFacts reads (and caches by repo#number) the four facts the access
// rules need: the PR's author, its head repository and that repository's
// owner, and maintainer_can_modify. A PR that is merged, closed or gone reads
// as such. Errors are returned, never cached.
func (h *ContributeWSHub) fixPushPRFacts(ctx context.Context, client *gh.Client, repo, owner, name string, number int) (fixPushFactsEntry, error) {
	key := fixqueue.Key(repo, number)
	h.fixPushFactsMu.Lock()
	if e, hit := h.fixPushFacts[key]; hit && time.Since(e.at) < fixPushAccessCacheTTL {
		h.fixPushFactsMu.Unlock()
		return e, nil
	}
	h.fixPushFactsMu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, fixPRStateTimeout)
		defer cancel()
	}
	pr, resp, err := client.PullRequests.Get(github.WithRESTCaller(ctx, fixPRStateRESTCaller), owner, name, number)
	if err != nil {
		if resp != nil && resp.Response != nil && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone) {
			e := fixPushFactsEntry{gone: true, at: time.Now()}
			h.rememberFixPushFacts(key, e)
			return e, nil
		}
		return fixPushFactsEntry{}, err
	}
	e := fixPushFactsEntry{at: time.Now(), author: pr.GetUser().GetLogin(), maintainerCanModify: pr.GetMaintainerCanModify(),
		headRef: pr.GetHead().GetRef(), headSHA: pr.GetHead().GetSHA()}
	if headRepo := pr.GetHead().GetRepo(); headRepo != nil {
		e.headRepo = headRepo.GetFullName()
		e.headOwner = headRepo.GetOwner().GetLogin()
	}
	if pr.GetMerged() || !strings.EqualFold(pr.GetState(), "open") {
		e.gone = true
	}
	h.rememberFixPushFacts(key, e)
	return e, nil
}

// rememberFixPushFacts stores one successful facts read.
func (h *ContributeWSHub) rememberFixPushFacts(key string, e fixPushFactsEntry) {
	h.fixPushFactsMu.Lock()
	defer h.fixPushFactsMu.Unlock()
	if h.fixPushFacts == nil {
		h.fixPushFacts = map[string]fixPushFactsEntry{}
	}
	h.fixPushFacts[key] = e
}

// fixPRGone reports whether the push-facts cache says repo#number is merged,
// closed or deleted.
func (h *ContributeWSHub) fixPRGone(repo string, number int) bool {
	repo = h.canonicalRepoKey(strings.TrimSpace(repo))
	h.fixPushFactsMu.Lock()
	defer h.fixPushFactsMu.Unlock()
	return h.fixPushFacts[fixqueue.Key(repo, number)].gone
}

// fixPRHeadRepo is repo#number's head repository (owner/name) from the
// push-facts cache, or "" when the hub never read it. Age is ignored: a PR's
// head repository does not change.
func (h *ContributeWSHub) fixPRHeadRepo(repo string, number int) string {
	if h == nil {
		return ""
	}
	h.fixPushFactsMu.Lock()
	defer h.fixPushFactsMu.Unlock()
	return h.fixPushFacts[fixqueue.Key(repo, number)].headRepo
}

// fixPushLevel reports whether login holds write or admin on repo, from the
// cache when a successful read is fresh. known is false when the answer could
// not be read; such answers are never cached. The repository owner always
// can, without a read.
func (h *ContributeWSHub) fixPushLevel(repo, login string) (canPush, known bool) {
	if owner, _, ok := strings.Cut(strings.TrimSpace(repo), "/"); ok && strings.EqualFold(owner, login) {
		return true, true
	}
	key := strings.ToLower(repo) + "\x00" + strings.ToLower(strings.TrimSpace(login))
	h.fixPushLevelsMu.Lock()
	if e, hit := h.fixPushLevels[key]; hit && time.Since(e.at) < fixPushAccessCacheTTL {
		h.fixPushLevelsMu.Unlock()
		return e.canPush, true
	}
	h.fixPushLevelsMu.Unlock()
	level, err := h.contributorPermissionLevel(repo, login)
	canPush = contributorLevelCanPush(level)
	if err != nil {
		if h.logger != nil {
			h.logger.Debug("[contribute-ws] repository permission lookup failed; fix push access unknown",
				"repo", repo, "username", login, "error", err)
		}
		return false, false
	}
	h.fixPushLevelsMu.Lock()
	defer h.fixPushLevelsMu.Unlock()
	if h.fixPushLevels == nil {
		h.fixPushLevels = map[string]fixPushLevelEntry{}
	}
	h.fixPushLevels[key] = fixPushLevelEntry{canPush: canPush, level: level, at: time.Now()}
	return canPush, true
}

// fixQueueRowClaimableBy reports whether login, a REST lane worker's verified
// identity, may be handed fix-queue row repo#number: it re-reads, for that
// login alone, the dispatch restrictions takeableFixes enforces when the
// relay path serves the same row. A login the hub push-held from the
// repository or the pull request is refused, and so is a login that cannot
// push the branch with its own credential: the claim lends no key, so a REST
// claim is always an own-login push or nothing (a relay may still be lent a
// key where hub.contribute_fix_lent_push allows it; the nil connection here
// makes fixTakeFor answer own-or-no). An empty login — no verified identity
// to check for — refuses nothing, exactly as hiveAuthoredReworkPushRefusal
// does. The read may reach GitHub; it runs before the claim's exclusion lock.
func (h *ContributeWSHub) fixQueueRowClaimableBy(ctx context.Context, login, repo string, number int) bool {
	if h == nil || strings.TrimSpace(login) == "" {
		return true
	}
	repo = h.canonicalRepoKey(strings.TrimSpace(repo))
	now := time.Now()
	if _, isHeld := h.contributorRepoPushHeldLogin(login, repo, now); isHeld {
		// The worker's login is push-held from this repository; another
		// worker's or a relay's may still push the fix.
		return false
	}
	if _, isHeld := h.contributorPushHeldLogin(login, repo, number, now); isHeld {
		return false
	}
	author := ""
	if rec, ok := h.stageStoreOrShared().Get(fixqueue.Key(repo, number)); ok {
		author = rec.Author
	}
	ctx, cancel := context.WithTimeout(ctx, fixPRStateTimeout)
	defer cancel()
	return h.fixTakeFor(ctx, nil, login, repo, number, author) != fixTakeNo
}

// takeableFixes returns how target's relay may take each queued PR, keyed by
// fixqueue.Item.Key(); a PR it may not take is absent. The rules, in order:
//
//  1. a recorded author direction is offered only to its author's relay
//     (hivecommons/hive#24343);
//  2. a PR or repository the relay is push-held from is not taken
//     (hivecommons/hive#23927);
//  3. a rerouted PR is taken: a person chose this relay, and the reroute
//     prompt already says to open a replacement PR when the branch cannot
//     be pushed. A relay that holds no GitHub credential of its own can do
//     neither, so it takes one only lent a key (hivecommons/hive#26397);
//  4. a PR whose sign-off check failed is offered to its author's relay or,
//     when the hive opened it, to a contributor hive_pr_rewrite_logins names:
//     no added commit clears that check, and nobody else may rewrite the branch (hivecommons/hive#28004);
//  5. otherwise the relay's contributor must be able to push to the PR's
//     head branch, or the hive must be willing to lend the relay a push key
//     for it (fixTakeFor, hivecommons/hive#25022). A relay that holds no
//     GitHub credential of its own can never cash an own-login push, so for
//     it every GitHub PR is lend-or-nothing (hivecommons/hive#26397).
//
// One fixPRStateTimeout deadline bounds the whole pass: a PR not read in
// time counts as unknown. The map is rebuilt on each dispatch turn; the
// access caches make that cheap.
func (h *ContributeWSHub) takeableFixes(target *ContributorConnection, items []fixqueue.Item) map[string]fixTake {
	ctx, cancel := context.WithTimeout(context.Background(), fixPRStateTimeout)
	defer cancel()
	return h.takeableFixesCtx(ctx, target, items)
}

// takeableFixesCtx is takeableFixes under the caller's deadline: the rework
// across-roles probe asks it once per idle preferred relay, so one shared
// deadline keeps a slow forge from stretching a dispatch pass by as many
// budgets as there are relays.
func (h *ContributeWSHub) takeableFixesCtx(ctx context.Context, target *ContributorConnection, items []fixqueue.Item) map[string]fixTake {
	if target == nil || target.profile == nil || len(items) == 0 {
		return nil
	}
	login := target.profile.GitHubUsername
	now := time.Now()
	var takeable map[string]fixTake
	take := func(key string, t fixTake) {
		if takeable == nil {
			takeable = map[string]fixTake{}
		}
		takeable[key] = t
	}
	for _, it := range items {
		repo := h.canonicalRepoKey(it.Repo)
		if it.Cause.Signature == authorDirectionReason && !strings.EqualFold(it.Owner, login) {
			// The author's recorded direction waits for the author's relay;
			// the item stays queued for it.
			continue
		}
		if _, isHeld := h.contributorRepoPushHeldLogin(login, repo, now); isHeld {
			// The relay is push-held from this repository; another
			// contributor's relay may still push the fix.
			continue
		}
		if _, isHeld := h.contributorPushHeldLogin(login, repo, it.Number, now); isHeld {
			continue
		}
		if it.Rerouted() {
			t := fixTakeOwn
			if relayLacksOwnGitHubCredential(target) && h.fixRepoOnGitHub(repo) {
				// It can push neither the branch nor a replacement PR
				// without a key (hivecommons/hive#26397).
				t = h.fixTakeFor(ctx, target, login, repo, it.Number, "")
			}
			if t != fixTakeNo {
				take(it.Key(), t)
			}
			continue
		}
		if rec, held := h.server.standingNoWork(h.server.clankerLaneClaims(), it.Repo, it.Number, it.HeadSHA); held && !notWritableByAnother(rec, login) {
			// A fixer already reported nothing to push on this head
			// (hivecommons/hive#25979): it stays queued, unoffered, until
			// the head moves. A reroute above is a person's choice and
			// still goes out, and so does the base merge the head's author
			// is offered once the base moved. Another login's "may not
			// push" says nothing about this relay, so the push check below
			// decides (hivecommons/hive#27988), until the head's turns are
			// spent (hivecommons/hive#28233).
			if _, open := h.baseMergeFor(login, it.Repo, it.Number, it.HeadSHA); !open {
				continue
			}
		}
		author := ""
		if rec, ok := h.stageStoreOrShared().Get(it.Key()); ok {
			author = rec.Author
		}
		if h.fixNeedsBranchOwner(it, login, nonEmpty(author, it.Author)) {
			// Only a rewrite of the branch repairs it, and it is not this
			// contributor's branch (hivecommons/hive#28004).
			continue
		}
		t := h.fixTakeFor(ctx, target, login, repo, it.Number, author)
		if t == fixTakeLent && it.Cause.Signature == finishDraftReason {
			// A lent key pushes the branch and nothing else: the worker could
			// neither mark the draft ready nor close it.
			continue
		}
		if t == fixTakeOwn && relayCannotPushWorkflows(target) {
			if _, needs := h.fixNeedsWorkflows(repo, it.Number, it.HeadSHA); needs {
				continue
			}
		}
		if t != fixTakeNo {
			take(it.Key(), t)
		}
	}
	return takeable
}
