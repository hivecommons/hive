package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/worksource"
)

// taskCredentialTarget reports the repository and forge a task's credential
// must be scoped to: the declared fix repository when the assignment carries
// one, the issue's own repository otherwise. It is the one reader every mint
// path (assignment, heartbeat refresh, resume) resolves through, so all
// three advertise credentials scoped the same way for one task. It names the
// PRIMARY target: hub.contribute_token_repo_scope may widen the mint around
// it (ContributeWSHub.scopedTokenRepoNamesUnder), but the primary is what the
// credential fences on and what the task(=default) mode mints for alone.
func (t *WSTaskAssign) taskCredentialTarget() (repo, forge string) {
	if t == nil {
		return "", ""
	}
	if t.FixRepo != "" {
		return t.FixRepo, t.FixForge
	}
	return t.Repo, t.Forge
}

// leaseCredentialTarget is taskCredentialTarget for a lease: the persisted
// fix-repository target when the task carries one, the lease's issue
// repository otherwise.
func (l *taskLease) leaseCredentialTarget() (repo, forge string) {
	if l == nil {
		return "", ""
	}
	if l.fixRepo != "" {
		return l.fixRepo, l.fixForge
	}
	return l.repo, l.forge
}

// tokenRepoScopeMode resolves hub.contribute_token_repo_scope nil-safely: a
// hub without a Config (direct-in-test construction) or an unset key resolves
// to task — the C4 single-repo default — so existing deployments and tests
// keep minting exactly as before.
func (h *ContributeWSHub) tokenRepoScopeMode() string {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.DefaultTokenRepoScope
	}
	return h.server.deps.Config.HubView().TokenRepoScopeMode()
}

// managedTokenRepoNames lists the bare GitHub repository names of the hive's
// contribution-eligible managed set — the same source GET /api/contribute/
// repositories serves (contributeEligibleRepositories) — for the all_managed
// scope mode, INTERSECTED with the connection's acknowledged repository scope
// (repo_scope_v1, #12805): a relay that narrowed its selection is never handed
// a credential for a repository it did not acknowledge, exactly as the
// selection loop's "before any lease or mint" contract promises. A nil or
// unrestricted scope keeps the whole managed set. Non-GitHub repositories are
// skipped: ScopedTokenForRepos mints a GitHub App installation token, which
// can only name repositories on GitHub.
func (h *ContributeWSHub) managedTokenRepoNames(repoScope *contributorRepoScope) []string {
	if h == nil || h.server == nil {
		return nil
	}
	var out []string
	seen := make(map[string]bool)
	for _, r := range h.server.contributeEligibleRepositories() {
		if r.Forge != repoScopeDefaultForge {
			continue
		}
		if !repoScope.allows(r.ID) {
			continue
		}
		name := repoNameOnly(r.FullName)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// scopedTokenRepoNamesUnder resolves the bare repository names a task
// credential is minted for, under one explicit mode:
//
//   - task (default, C4): [primary] alone.
//   - task_and_fix_repo: primary plus every non-empty extra (the issue's
//     repository when primary is the declared fix repository), deduplicated.
//   - all_managed: the managed set above intersected with repoScope, with
//     primary appended when the result does not already name it (a task may
//     legitimately target a repository that is momentarily absent from the
//     eligible list, and the credential must always cover the repository the
//     work happens in — the primary passed every scope gate at assignment).
//
// The result is never empty when primary names a repository, so a widened mode
// can never degrade to the installation-wide token.
//
// mode is the ASSIGNMENT-TIME scope mode the credential was pinned to: ""
// reads the live config (the assignment mint, where pin and config agree). The
// heartbeat refresh and the resume path pass the mode recorded on the
// assignment or lease, so an operator flipping
// hub.contribute_token_repo_scope back to task cannot narrow an in-flight
// task's credential at its next refresh (#29478) — the scope a task is minted
// under is decided once, at assignment, and held for the task's life.
//
// repoScope is the connection's acknowledged repository scope (repo_scope_v1,
// #12805), snapshotted by the caller. It bounds the all_managed widening: the
// mint can never cover a repository the relay did not acknowledge, so the
// widened mode extends, rather than overrides, the selection loop's
// "before any lease or mint" filter. A nil or unrestricted scope (an old relay
// that never sent repo_scope, or mode "all") keeps the whole managed set.
func (h *ContributeWSHub) scopedTokenRepoNamesUnder(mode, primary string, repoScope *contributorRepoScope, extras ...string) []string {
	name := repoNameOnly(primary)
	if name == "" {
		return nil
	}
	if mode == "" {
		mode = h.tokenRepoScopeMode()
	}
	switch mode {
	case config.TokenRepoScopeAllManaged:
		names := h.managedTokenRepoNames(repoScope)
		if len(names) == 0 {
			return []string{name}
		}
		for _, n := range names {
			if n == name {
				return names
			}
		}
		return append(names, name)
	case config.TokenRepoScopeTaskAndFixRepo:
		names := []string{name}
		for _, extra := range extras {
			if n := repoNameOnly(extra); n != "" && !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
		return names
	default:
		return []string{name}
	}
}

// taskTokenRepoNames is scopedTokenRepoNamesUnder for a task's assignment: the
// credential target plus, under task_and_fix_repo, the issue's own repository
// when the credential targets a declared fix repository, resolved under the
// mode the assignment PINNED (TokenRepoScope; the live config when the
// assignment carries none) and the connection's acknowledged repository scope.
// It is what the audit row counts, and what every mint path for an assigned
// task resolves through.
func (h *ContributeWSHub) taskTokenRepoNames(t *WSTaskAssign, repoScope *contributorRepoScope) []string {
	if t == nil {
		return nil
	}
	repo, _ := t.taskCredentialTarget()
	if repo == "" {
		return nil
	}
	extra := ""
	if t.FixRepo != "" {
		extra = t.Repo
	}
	return h.scopedTokenRepoNamesUnder(t.TokenRepoScope, repo, repoScope, extra)
}

// standbyItemCredentialTarget resolves the fix-repository target a standby
// dispatch must scope its credential to: "" when the item's issue declares no
// fix repository (the item's own repository is the target, as before). The
// queue row does not carry the issue body, so the issue is read from the same
// status snapshot the queue was built from, and the declaration is resolved by
// the same resolveTaskFixRepo the selection path uses — including its refusal
// of a target this hive cannot honour (unmanaged repository, wrong forge) and
// the mint-failure cooldown check. Without this, a standby-dispatched
// fix-repository task was minted for the issue's repository while every other
// mint path scoped to the declared target — the standby worker could prepare
// the work but never push it (#28829, the standby gap on #29478).
func (h *ContributeWSHub) standbyItemCredentialTarget(item ReadyQueueItem) (fixRepo, fixForge string, err error) {
	if h == nil || h.server == nil {
		return "", "", nil
	}
	h.server.statusMu.RLock()
	status := h.server.status
	h.server.statusMu.RUnlock()
	if status == nil {
		return "", "", fmt.Errorf("standby item %s: no status snapshot to read the issue's fix-repository declaration from", item.identityKey())
	}
	key := item.identityKey()
	body := ""
	found := false
	for _, repo := range status.Repos {
		if repo.Full != item.Repo {
			continue
		}
		forEachActionableIssue(nil, "", repo.Full, repo.ActionableIssues, func(issue map[string]any, ref worksource.Ref) {
			if found || ref.Key() != key {
				return
			}
			found = true
			body, _ = issue["body"].(string)
		})
		if found {
			break
		}
	}
	if !found {
		return "", "", fmt.Errorf("standby item %s: not in the status snapshot, cannot resolve its fix-repository declaration", key)
	}
	fixRepo, err = resolveTaskFixRepo(h.fixRepoConfig(), body, item.Repo)
	if err != nil {
		return "", "", err
	}
	if fixRepo != "" {
		if h.repoUnmintable(fixRepo, time.Now()) {
			return "", "", fmt.Errorf("no task credential can currently be minted for repository %q", fixRepo)
		}
		fixForge = h.fixRepoConfig().ForgeKindForRepo(fixRepo)
	}
	return fixRepo, fixForge, nil
}

// setLeaseFixTarget records on the lease that the task's credential targets
// a managed repository other than the issue's, so a task resumed after a
// reconnect or a hub restart is still minted for the repository the fix
// belongs to (the resume path re-mints from the lease, and without this it
// would hand the resumed session a credential for the issue's repository —
// the original #28829 failure, recurring on every flap). A failed save is
// only logged: the lease in memory keeps the target, like setLeaseFinishPR.
func (h *ContributeWSHub) setLeaseFixTarget(identity, taskID, fixRepo, fixForge string) {
	if h == nil || identity == "" || taskID == "" || strings.TrimSpace(fixRepo) == "" {
		return
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	l := h.leases[leaseKey(identity, taskID)]
	if l == nil {
		return
	}
	l.fixRepo = strings.TrimSpace(fixRepo)
	l.fixForge = strings.TrimSpace(fixForge)
	if err := h.saveLeasesLocked(); err != nil {
		h.logger.Warn("[contribute-ws] lease fix-repository target not persisted", "task", taskID, "error", err)
	}
}

// setLeaseTokenScopeMode records on the lease the repo-scope mode the task's
// credential was minted under (hivecommons/hive#29478), so a task resumed
// after a reconnect or a hub restart re-mints under the assignment-time mode
// rather than the live config — an operator flipping
// hub.contribute_token_repo_scope back to task cannot narrow an in-flight
// task's credential. A failed save is only logged, like setLeaseFixTarget.
func (h *ContributeWSHub) setLeaseTokenScopeMode(identity, taskID, mode string) {
	if h == nil || identity == "" || taskID == "" || strings.TrimSpace(mode) == "" {
		return
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	l := h.leases[leaseKey(identity, taskID)]
	if l == nil {
		return
	}
	l.scopeMode = strings.TrimSpace(mode)
	if err := h.saveLeasesLocked(); err != nil {
		h.logger.Warn("[contribute-ws] lease token-scope mode not persisted", "task", taskID, "error", err)
	}
}
