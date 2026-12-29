package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/gitidentity"
	"github.com/hivecommons/hive/crux/pushbroker"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The forge relay's push-branch, review and merge queues
// (hivecommons/hive#19916).
//
// On a GitHub hive these queues are served by *github.Client watchers, which
// never start without a usable GitHub App. A forge-only hive has none, so an
// agent outside a sandbox Job kick had no way to publish a branch (its
// FORGEJO_TOKEN is stripped from the pane, #19498) and the PR relay had no
// head to open a PR from.
//
//   - push-requests are served here. The checks are the GitHub watcher's that
//     do not read GitHub data: the manager's push authorizer (file owner UID
//     and the CanPush ACMM gate), repo managed / off GitHub / not paused / in
//     the agent's scope, a branch name that is safe in a refspec, a checkout
//     owned by the requesting agent, and never the repo's default branch. The
//     push goes to the repo's forgeRemoteResolver remote, the same host and
//     token minter a sandbox kick pushes with, at the contributor tier. Git
//     runs with the checkout's hooks, fsmonitor and credential helpers
//     neutralised (github.PushBranchGitEnv) and the token only as a header
//     scoped to that one remote URL. As on GitHub, a push is refused when a
//     commit in the pushed range is authored by a hive identity without a
//     Signed-off-by trailer (forgeHiveCommitIdentities), and a published
//     branch is audited as agent_branch_pushed (#19960). A checkout whose
//     config could redirect the push (url.*.insteadOf, http.proxy,
//     http.<url>.* and the like) is refused
//     (github.PushBranchConfigRefusal, hivecommons/hive#19959), and the push
//     itself runs from a hive-owned GIT_DIR over the checkout's objects
//     (github.PushBranchIsolatedGitDir), so it never reads that config.
//   - review-requests serve record_verdict and the events that post to the
//     forge (forge_review_relay.go, #20292, #22074); resolve_thread, which
//     reads GitHub thread nodes, is answered with a reason and renamed
//     .rejected, so the agent stops waiting instead of polling a queue no
//     relay reads.
//   - merge-requests are served through the repo's forge.Merger with the
//     GitHub merge relay's admission (#22074): the manager's merge authorizer
//     bound to the target (agent, file UID, CanMerge, a pinned head SHA and
//     the governor's merge-eligible list, bindMergeAuthz), the lane write
//     allowlist, repoRefusal, and the human-merge-path refusal a non-GitHub
//     repo cannot check. A repo with auto_merge.human_merge_paths configured
//     is refused outright, as the GitHub client's forge merge path does.

// forgePushRelayTier is the token tier a relayed push mints for. The push
// authorizer has already required CanPush, which is the contributor tier's
// capability; no relayed push needs more.
const forgePushRelayTier = pushbroker.DefaultTier

// forgePushOutputLines is how many lines of git's output a failed push quotes
// in its result.
const forgePushOutputLines = 3

// forgePushExecTimeout bounds one git command of the push relay. Push
// requests are served on the same goroutine as the PR and issue queues, so a
// git that never returns (a stalled remote, or a proxy the agent set in its
// checkout's git config) must not stall every queue.
const forgePushExecTimeout = 5 * time.Minute

// forgeRelayThreadUnsupported is the reason a forge-only hive gives for the
// one review event it does not serve: resolve_thread, whose guard reads
// GitHub's review-thread nodes, which no forge adapter can.
const forgeRelayThreadUnsupported = "thread resolution is not served on a forge-only hive: the relay cannot read the forge's review threads safely enough to resolve one; resolve it in the forge's web UI, or leave it for a human"

// forgePushExec runs one git command for the push relay and returns its
// combined output. Inherited forge and GitHub credentials are stripped from
// the environment (pushbroker.PushEnv) before env is appended. It is a
// variable so tests run without a git binary or network.
var forgePushExec = func(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, forgePushExecTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(pushbroker.PushEnv(os.Environ()), env...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

// forgeRepoDefaultBranch returns repo's default branch on its forge. It is a
// variable so tests can substitute a fake.
var forgeRepoDefaultBranch = func(ctx context.Context, cfg *config.Config, repo string) (string, error) {
	l, err := forgeListerForRepo(cfg, repo)
	if err != nil {
		return "", err
	}
	g, ok := l.(interface {
		GetRepo(ctx context.Context, repo string) (*forge.Repo, error)
	})
	if !ok {
		return "", fmt.Errorf("the %s adapter cannot read repos", cfg.ForgeKindForRepo(repo))
	}
	r, err := g.GetRepo(ctx, repo)
	if err != nil {
		return "", err
	}
	if r == nil || strings.TrimSpace(r.DefaultBranch) == "" {
		return "", fmt.Errorf("the forge reported no default branch for %s", repo)
	}
	return r.DefaultBranch, nil
}

// forgeRepoOpenChangeRequests lists repo's open change requests on its
// forge, for the person's-PR check (#20631). It is a variable so tests can
// substitute a fake.
var forgeRepoOpenChangeRequests = func(ctx context.Context, cfg *config.Config, repo string) ([]forge.ChangeRequest, error) {
	l, err := forgeListerForRepo(cfg, repo)
	if err != nil {
		return nil, err
	}
	return l.ListOpenChangeRequests(ctx, repo)
}

// forgePersonPRBranchRefusal applies the person's-PR rule to a relayed push
// onto branch (#20631): a squash merge lands every commit on a PR under its
// author, so a branch that is the source of an open change request a person
// opened is refused unless it carries merge-method/merge. The forge adapters
// list open change requests only, with their author; a closed one cannot be
// checked here. A change request counts as the hive's when its author is
// one of the hive's own forge or GitHub logins (forgeHiveCommitIdentities).
// The source repository of a change request is not exposed, so any open
// change request from a branch of that name counts (fail closed).
func forgePersonPRBranchRefusal(crs []forge.ChangeRequest, branch string, hive github.HiveCommitIdentities) string {
	for _, cr := range crs {
		if !strings.EqualFold(strings.TrimSpace(cr.SourceBranch), branch) {
			continue
		}
		author := strings.TrimSpace(cr.Author)
		if author != "" && slices.ContainsFunc(hive.Logins, func(l string) bool { return strings.EqualFold(l, author) }) {
			continue
		}
		if stagelabels.HasMergeCommitLabel(cr.Labels) {
			continue
		}
		who := author
		if who == "" {
			who = "an unknown author"
		}
		return fmt.Sprintf("branch %q is the source branch of #%d, opened by %s, and the hive may not write to a person's PR branch: a squash merge of #%d would land the work under %s's name. Push to a new branch and open your own PR, or ask a maintainer to add the %s label to #%d so it merges with a merge commit", branch, cr.Number, who, cr.Number, who, stagelabels.MergeCommitLabel, cr.Number)
	}
	return ""
}

// forgeExemptPersonPR identifies a matching person's change request whose
// merge label requires checking the identity of every newly added commit.
func forgeExemptPersonPR(crs []forge.ChangeRequest, branch string, hive github.HiveCommitIdentities) *forge.ChangeRequest {
	for i := range crs {
		cr := &crs[i]
		if !strings.EqualFold(strings.TrimSpace(cr.SourceBranch), branch) || !stagelabels.HasMergeCommitLabel(cr.Labels) {
			continue
		}
		author := strings.TrimSpace(cr.Author)
		if author != "" && slices.ContainsFunc(hive.Logins, func(l string) bool { return strings.EqualFold(l, author) }) {
			continue
		}
		return cr
	}
	return nil
}

// forgeHiveCommitIdentities is the hive's own commit identity on a forge,
// for the push relay's sign-off check (#19960). The GitHub watcher matches
// GitHub logins; on a forge the hive is the configured forge user
// (project.ai_author, or the effective author), matched by author name or by
// the local part of its commit email (Forgejo's "<user>@noreply.<host>"), and
// every lane, which commits as "<agent>@<bot email domain>"
// (gitidentity.AgentIdentity). A hive that still has a usable GitHub App
// gives its lanes the App bot's noreply address instead
// (gitidentity.AppLinkedAgentIdentity), so the bot login is included too.
func forgeHiveCommitIdentities(cfg *config.Config) github.HiveCommitIdentities {
	ids := github.HiveCommitIdentities{EmailDomains: []string{gitidentity.BotEmailDomain()}}
	for _, login := range []string{cfg.Project.AIAuthor, cfg.EffectiveAIAuthor(), cfg.GitHub.BotLogin()} {
		if login = strings.TrimSpace(login); login != "" {
			ids.Logins = append(ids.Logins, login)
		}
	}
	return ids
}

// withPushAudit sets where a published branch's agent_branch_pushed entry
// goes: the same typed audit sink the GitHub client records to. Without one
// the entry is not recorded.
func (r *forgeRequestRelay) withPushAudit(audit func(github.AuditRecord)) *forgeRequestRelay {
	r.pushAudit = audit
	return r
}

// launchMeta is agent's launch metadata for an audit entry.
func (r *forgeRequestRelay) launchMeta(agent string) github.InvocationMeta {
	if r.agentMeta == nil {
		return github.InvocationMeta{Agent: agent}
	}
	return r.agentMeta(agent)
}

// withPushRelay turns on the push-branch queue with authz, the manager's push
// authorizer. A relay without it still answers push requests, and denies
// every one (fail closed).
func (r *forgeRequestRelay) withPushRelay(authz github.PushBranchRequestAuthorizer) *forgeRequestRelay {
	r.pushAuthz = authz
	return r
}

// ensureQueueDirs creates the push, review and merge queues once, the first
// time the relay finds a forge-only config, so an agent's request lands and
// is answered instead of failing to write. The PR and issue queues are
// created at boot (github.PrepareRequestDirs).
func (r *forgeRequestRelay) ensureQueueDirs() {
	if r.queuesReady {
		return
	}
	ready := true
	for kind, dir := range map[string]string{"push": r.pushDir, "review": r.reviewDir, "merge": r.mergeDir, "clone": r.cloneDir, "read": r.readDir} {
		if dir != "" && !github.EnsureRequestDir(r.logger, kind, dir) {
			ready = false
		}
	}
	r.queuesReady = ready
}

func (r *forgeRequestRelay) handlePushBranch(ctx context.Context, path string) {
	var req github.PushBranchRequest
	result := func(resp github.PushBranchResponse) {
		if resp.Branch == "" {
			resp.Branch = req.Branch
		}
		resp.At = r.stamp()
		writeRelayResult(path, resp)
	}
	fail := func(msg string) { result(github.PushBranchResponse{Error: msg}) }
	if !r.readRequest(path, &req, fail) {
		return
	}
	deny := func(reason string) {
		fail("authorization denied: " + reason)
		r.settle(path, ".denied", false)
		r.logger.Warn("forge request relay: push DENIED (policy)", "agent", req.Agent, "repo", req.Repo, "branch", req.Branch, "reason", reason)
	}
	reject := func(reason string) {
		fail("push rejected: " + reason)
		r.settle(path, ".rejected", false)
		r.logger.Warn("forge request relay: push REJECTED", "agent", req.Agent, "repo", req.Repo, "branch", req.Branch, "reason", reason)
	}
	if r.pushAuthz == nil {
		deny("no authorizer configured (fail closed)")
		return
	}
	fileUID := github.RequestFileOwnerUID(path)
	if err := r.pushAuthz(req.Agent, fileUID); err != nil {
		deny(err.Error())
		return
	}
	cfg := r.cfg()
	// The lane write allowlist (write_surface.allowlist) applies here as on
	// the GitHub push watcher: it needs no GitHub data.
	if !cfg.AgentMayWrite(req.Agent, github.WriteOpPushBranch) {
		deny(github.WriteAllowlistReason(req.Agent, github.WriteOpPushBranch))
		return
	}
	if reason := repoRefusal(cfg, req.Agent, req.Repo); reason != "" {
		reject(reason)
		return
	}
	branch := strings.TrimPrefix(strings.TrimSpace(req.Branch), "refs/heads/")
	if !github.ValidPushBranchName(branch) {
		reject(fmt.Sprintf("branch %q is not a valid branch name for the push relay", req.Branch))
		return
	}
	if err := github.ValidatePushBranchDir(req.Dir, fileUID); err != nil {
		reject(err.Error())
		return
	}
	// The "owner/name" shape forge URLs are built from.
	repo := fullRepoName(strings.TrimSpace(req.Repo), cfg.Project.Org)
	if r.pushRemote == nil {
		reject("no forge remote resolver configured (fail closed)")
		return
	}
	remote, ok, err := r.pushRemote(repo)
	if err != nil || !ok {
		reason := fmt.Sprintf("repo %s has no forge remote this hive can push to", repo)
		if err != nil {
			reason = err.Error()
		}
		reject(reason)
		return
	}
	remoteURL := pushbroker.ForgeRepoURL(remote.BaseURL, repo)
	if remoteURL == "" {
		reject(fmt.Sprintf("repo %s has no usable push URL on %s", repo, remote.BaseURL))
		return
	}
	attempt := r.attempts[path] + 1
	retry := func(msg string) {
		result(github.PushBranchResponse{Attempts: attempt, Error: msg})
		r.settle(path, "", true)
		r.logger.Warn("forge request relay: push failed, will retry", "repo", repo, "branch", branch, "attempt", attempt, "error", msg)
	}

	// Never the default branch: agents propose changes through PRs. A failed
	// lookup is retried, never treated as "not the default branch".
	def, err := forgeRepoDefaultBranch(ctx, cfg, req.Repo)
	if err != nil {
		retry("reading the default branch: " + err.Error())
		return
	}
	if strings.EqualFold(branch, def) {
		reject(fmt.Sprintf("branch %q is the default branch of %s; the push relay only publishes topic branches", branch, repo))
		return
	}
	// Never a person's PR branch (#20631). A failed listing is retried,
	// never read as "no change request".
	crs, err := forgeRepoOpenChangeRequests(ctx, cfg, req.Repo)
	if err != nil {
		retry("listing the open change requests: " + err.Error())
		return
	}
	hive := forgeHiveCommitIdentities(cfg)
	if reason := forgePersonPRBranchRefusal(crs, branch, hive); reason != "" {
		deny(reason)
		return
	}
	exemptPR := forgeExemptPersonPR(crs, branch, hive)

	token, err := pushbroker.WithTier(remote.Minter, forgePushRelayTier).MintPushToken(ctx, repo)
	if err != nil {
		retry("minting push token: " + err.Error())
		return
	}
	// Commands that read the agent's checkout run without the token; only
	// the push, from a hive-owned GIT_DIR, carries it (#19959).
	env := github.PushBranchGitEnv(req.Dir, remoteURL, "")
	sha, err := forgePushExec(ctx, req.Dir, env, "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		retry(fmt.Sprintf("local branch %q not found in %s: %s", branch, req.Dir, github.FirstOutputLines(sha, forgePushOutputLines)))
		return
	}
	sha = strings.TrimSpace(sha)

	// Every commit a hive identity authors must carry its sign-off before it
	// leaves the checkout, the same refusal as the GitHub push watcher. Hooks
	// are neutralised by PushBranchGitEnv, so the relay checks itself. A
	// failed listing is retried, never treated as "nothing to check".
	log, err := forgePushExec(ctx, req.Dir, env, github.UnsignedHiveCommitLogArgs(sha)...)
	if err != nil {
		retry("listing the commits to push: " + github.FirstOutputLines(log, forgePushOutputLines))
		return
	}
	if reason := github.HiveCommitSignoffRefusal(log, forgeHiveCommitIdentities(cfg)); reason != "" {
		deny(reason)
		return
	}

	// Refuse a checkout whose own config could redirect the push
	// (hivecommons/hive#19959). The push below never reads that config.
	listing, err := forgePushExec(ctx, req.Dir, env, github.PushBranchConfigListArgs()...)
	if err != nil {
		retry(fmt.Sprintf("reading the git config of %s: %s", req.Dir, github.FirstOutputLines(listing, forgePushOutputLines)))
		return
	}
	if reason := github.PushBranchConfigRefusal(listing); reason != "" {
		deny(reason)
		return
	}
	repoInfo, err := forgePushExec(ctx, req.Dir, env, github.PushBranchRepoInfoArgs()...)
	if err != nil {
		retry(fmt.Sprintf("locating the git dir of %s: %s", req.Dir, github.FirstOutputLines(repoInfo, forgePushOutputLines)))
		return
	}
	gitDir, isolation, cleanup, err := github.PushBranchIsolatedGitDir(repoInfo, branch, sha, fileUID)
	if err != nil {
		deny(err.Error())
		return
	}
	defer cleanup()
	pushEnv := append(github.PushBranchGitEnv(gitDir, remoteURL, token), isolation...)
	var exemptOldSHA string
	if exemptPR != nil {
		name, email, ok := gitidentity.AgentIdentity(req.Agent)
		if !ok {
			deny("the lane's commit identity could not be resolved")
			return
		}
		lane := gitidentity.SignoffLane{Name: name, Emails: []string{email}}
		if r.pushAppBotIdentity != nil {
			id, login := r.pushAppBotIdentity()
			if id < 0 {
				// Pending, not refused: the App identity resolves shortly.
				retry("the hive's App bot identity is not resolved yet, so the lane's commit identity cannot be checked")
				return
			}
			if id > 0 {
				if _, appEmail, ok := gitidentity.AppLinkedAgentIdentity(req.Agent, id, login); ok && !strings.EqualFold(appEmail, email) {
					lane.Emails = append(lane.Emails, appEmail)
				}
			}
		}
		exemptOldSHA, err = github.ExemptPushIdentityCheck(ctx, gitDir, pushEnv, remoteURL, branch, sha, lane, forgePushExec)
		if err != nil {
			// Only a commit identity that is not the lane's
			// (ErrExemptPushIdentity) is final; a remote, shallow or
			// history read failure may clear on retry, as in the GitHub
			// relay.
			msg := fmt.Sprintf("branch %q is the head of exempt person's change request #%d: %s", branch, exemptPR.Number, err)
			if errors.Is(err, github.ErrExemptPushIdentity) {
				deny(msg)
			} else {
				retry(msg)
			}
			return
		}
		// A fast-forward is required with or without --force-with-lease, as
		// in the GitHub relay (#20933).
		if _, err := forgePushExec(ctx, gitDir, github.ExemptPushHistoryEnv(pushEnv), "merge-base", "--is-ancestor", exemptOldSHA, sha); err != nil {
			if req.ForceWithLease {
				deny(fmt.Sprintf("branch %q is the head of exempt person's change request #%d: %s", branch, exemptPR.Number, github.ExemptForcePushRefusal))
				return
			}
			retry(fmt.Sprintf("branch %q is the head of exempt person's change request #%d: the push is not a fast-forward or its history could not be read", branch, exemptPR.Number))
			return
		}
	}
	args := []string{"push"}
	if exemptPR != nil {
		args = append(args, "--force-with-lease=refs/heads/"+branch+":"+exemptOldSHA)
	} else if req.ForceWithLease {
		args = append(args, "--force-with-lease")
	}
	args = append(args, remoteURL, "refs/heads/"+branch+":refs/heads/"+branch)
	if out, err := forgePushExec(ctx, gitDir, pushEnv, args...); err != nil {
		retry("git push failed: " + github.FirstOutputLines(out, forgePushOutputLines))
		return
	}
	if r.pushAudit != nil {
		r.pushAudit(github.AgentBranchPushedAuditRecord(r.launchMeta(req.Agent), req.Repo, branch, sha, req.ForceWithLease))
	}
	result(github.PushBranchResponse{OK: true, Branch: branch, SHA: sha, Attempts: attempt})
	r.settle(path, "", false)
	r.logger.Info("forge request relay: branch pushed", "agent", req.Agent, "repo", repo, "branch", branch, "sha", sha, "force_with_lease", req.ForceWithLease)
}

// withMergeRelay turns on the merge queue with authz, the manager's merge
// authorizer bound to the target (bindMergeAuthz: agent, file UID, CanMerge,
// a pinned head SHA and the merge-eligible list), and merge, the per-repo
// forge merge router (forgeMergeSelector). A relay without them still
// answers merge requests, and denies or rejects every one (fail closed).
func (r *forgeRequestRelay) withMergeRelay(authz github.MergeRequestAuthorizer, merge github.ForgeMergeSelector) *forgeRequestRelay {
	r.mergeAuthz = authz
	r.mergeFor = merge
	return r
}

// handleMergeRequest lands a merge request on the repo's forge with the
// GitHub merge relay's admission (#22074). The irreversible-decision guard
// and the forge's own refusals (not mergeable, head moved) are the last
// lines of defence, as on the GitHub client's forge merge path
// (handleForgeMergeRequest).
func (r *forgeRequestRelay) handleMergeRequest(ctx context.Context, path string) {
	var req github.MergeRequest
	fail := func(msg string) {
		writeRelayResult(path, github.MergeResponse{OK: false, Number: req.Number, Error: msg, At: r.stamp()})
	}
	if !r.readRequest(path, &req, fail) {
		return
	}
	deny := func(reason string) {
		fail("authorization denied: " + reason)
		r.settle(path, ".denied", false)
		r.logger.Warn("forge request relay: merge DENIED (policy)", "agent", req.Agent, "repo", req.Repo, "number", req.Number, "reason", reason)
	}
	reject := func(reason string) {
		fail("merge rejected: " + reason)
		r.settle(path, ".rejected", false)
		r.logger.Warn("forge request relay: merge REJECTED", "agent", req.Agent, "repo", req.Repo, "number", req.Number, "reason", reason)
	}
	if r.mergeAuthz == nil {
		deny("no authorizer configured (fail closed)")
		return
	}
	if err := r.mergeAuthz(req.Agent, github.RequestFileOwnerUID(path), req.Repo, req.Number, req.ExpectSHA); err != nil {
		deny(err.Error())
		return
	}
	cfg := r.cfg()
	// The lane write allowlist (#9587), as the GitHub merge relay applies it.
	if !cfg.AgentMayWrite(req.Agent, github.WriteOpMergePR) {
		deny(github.WriteAllowlistReason(req.Agent, github.WriteOpMergePR))
		return
	}
	if reason := repoRefusal(cfg, req.Agent, req.Repo); reason != "" {
		reject(reason)
		return
	}
	// A repo whose merges need a human for some paths is refused outright:
	// its changed files cannot be checked on a non-GitHub forge (fail
	// closed), exactly as the GitHub client's forge merge path refuses it.
	if repo := fullRepoName(strings.TrimSpace(req.Repo), cfg.Project.Org); len(cfg.AutoMerge.HumanMergePathsFor(repo)) > 0 {
		deny(fmt.Sprintf("%s is set for %s but changed files cannot be checked on a non-GitHub forge (fail closed)", github.HumanMergePathsConfigKey, repo))
		return
	}
	if r.mergeFor == nil {
		reject("no forge merge resolver configured (fail closed)")
		return
	}
	merge := r.mergeFor(req.Repo)
	if merge == nil {
		reject(fmt.Sprintf("repo %s is not on a forge this relay can merge through", req.Repo))
		return
	}
	if err := github.CheckIrreversible(ctx, req.Repo, req.Number, true); err != nil {
		fail(err.Error())
		r.settle(path, "", true)
		return
	}
	method := strings.TrimSpace(req.Method)
	if method == "" {
		method = "squash"
	}
	if err := merge(ctx, req.Repo, req.Number, method, req.ExpectSHA); err != nil {
		fail(err.Error())
		if isPermanentForgeRefusal(err) {
			r.settle(path, ".rejected", false)
			return
		}
		r.settle(path, "", true)
		r.logger.Warn("forge request relay: merge failed, will retry", "agent", req.Agent, "repo", req.Repo, "number", req.Number, "error", err.Error())
		return
	}
	writeRelayResult(path, github.MergeResponse{OK: true, Number: req.Number, SHA: req.ExpectSHA, At: r.stamp()})
	r.settle(path, "", false)
	if r.pushAudit != nil {
		r.pushAudit(github.PRMergedByRelayAuditRecord(req.Agent, req.Repo, req.Number, method, req.ExpectSHA))
	}
	r.logger.Info("forge request relay: change request merged", "agent", req.Agent, "repo", req.Repo, "number", req.Number, "sha", req.ExpectSHA)
}
