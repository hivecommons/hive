package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/fixqueue"
)

// Contributor work for archived repositories (hivecommons/hive#24291).
//
// An archived repository is read-only: no relay can push a fix there or open
// a PR for an issue. The hub kept requeueing stage-072 rework for an open PR
// in an archived repository and dispatching it as fix-pr, three times in 40
// minutes on knuckle, while its own label writes to the same repository were
// refused with "Repository was archived so is read-only". The fix queue
// (requeue and dispatch) and issue selection now skip a repository the hive
// knows is archived: from the GitHub client's archived-write memo
// (Client.ArchivedWrite, hivecommons/hive#14026), which the dispatch check
// also feeds when a PR read reports its base repository archived. Each skip
// is logged once per repository and process, as the contributor-nudge path
// does.

// filterArchivedRepo is the task_unavailable.filtered key for issues skipped
// because their repository is archived.
const filterArchivedRepo = "archived_repo"

// fixRemoveRepoArchived: the PR's repository is archived and read-only.
const fixRemoveRepoArchived = "repo-archived"

// repoArchived reports whether repo is known to be archived and read-only.
func (h *ContributeWSHub) repoArchived(repo string) bool {
	if h == nil {
		return false
	}
	key := strings.ToLower(h.canonicalRepoKey(repo))
	if key == "" {
		return false
	}
	if h.repoArchivedHook != nil {
		return h.repoArchivedHook(key)
	}
	h.archivedMu.Lock()
	known := h.archivedRepos[key]
	h.archivedMu.Unlock()
	if known {
		return true
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return false
	}
	return h.server.deps.GHClient.ArchivedWrite(key, nil)
}

// noteRepoArchived records repo as archived, here and in the GitHub
// client's memo so the stage sweeps skip it too.
func (h *ContributeWSHub) noteRepoArchived(repo string) {
	if h == nil {
		return
	}
	key := strings.ToLower(h.canonicalRepoKey(repo))
	if key == "" {
		return
	}
	h.archivedMu.Lock()
	if h.archivedRepos == nil {
		h.archivedRepos = map[string]bool{}
	}
	h.archivedRepos[key] = true
	h.archivedMu.Unlock()
	if h.server != nil && h.server.deps != nil && h.server.deps.GHClient != nil {
		h.server.deps.GHClient.NoteArchived(key)
	}
}

// logArchivedSkipOnce logs that contributor work in repo is skipped because
// the repository is archived, the first time only for each repository.
func (h *ContributeWSHub) logArchivedSkipOnce(repo string, args ...any) {
	key := strings.ToLower(h.canonicalRepoKey(repo))
	h.archivedMu.Lock()
	if h.archivedLogged == nil {
		h.archivedLogged = map[string]bool{}
	}
	first := !h.archivedLogged[key]
	h.archivedLogged[key] = true
	h.archivedMu.Unlock()
	if !first {
		return
	}
	h.logger.Info("[contribute-ws] skip: repository is archived and read-only, skipping contributor work there until restart; remove it from the configured repos",
		append([]any{"repo", key}, args...)...)
}

// dropArchivedFix takes it out of user's fix queue because its repository is
// archived: the fix can never be pushed.
func (h *ContributeWSHub) dropArchivedFix(user string, it fixqueue.Item) {
	h.fixQueue().RemoveFor(user, it.Repo, it.Number, fixRemoveRepoArchived)
	h.forgetFixOwner(user, it.Key())
	h.logArchivedSkipOnce(it.Repo, "username", user, "pr", it.Key())
	h.logger.Info("[contribute-ws] fix queue: dropped a fix in an archived repository", "username", user, "pr", it.Key(), "head", shortSHA(it.HeadSHA))
}
