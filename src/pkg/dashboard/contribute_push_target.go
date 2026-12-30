package dashboard

// A worker's push target must accept pushes (hivecommons/hive#28935).
//
// A contributor without write access to a repository is told to fork it and
// push there. `gh repo fork` reuses the fork the account already has, and when
// that fork is archived every push to it is refused with a 403: the worker
// finishes the fix, cannot deliver it, reports "complete without a pull
// request", and the next worker from the same account hits the same wall.
// Twice in one evening on hivecommons/homebrew-hive (#567, #581) a person had
// to step in.
//
// Before an issue is handed to a contributor who would push to a fork, the hub
// reads that fork through the forge layer (forge.RepoReader, so the answer has
// one shape on every forge). When it exists, forks the task's repository and is
// archived, the hand-out is rolled back and the repository is skipped for that
// account until the fork is fixed; the contributor is told the cause and the
// one step that fixes it. Other contributors are judged on their own forks, and
// a contributor who can push to the repository itself never reaches the read:
// they push a branch there instead.
//
// Deliberate boundaries:
//   - Only an affirmative "archived" withholds. A fork that does not exist yet
//     (gh creates one), a fork of something else, or a read that failed keeps
//     the fork workflow, as before: the check never blocks on the forge being
//     down. A read that gave no answer is not cached.
//   - The answer is cached per account and repository for
//     forkPushTargetCacheTTL, so the selection scan reads only the cache and an
//     unarchived fork is offered again once the entry lapses.
//   - The fork read is the default fork name (<login>/<repo name>), the one
//     `gh repo fork` reuses.

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/forge"
)

const (
	// forkPushTargetCacheTTL is how long one fork read is reused.
	forkPushTargetCacheTTL = 30 * time.Minute
	// forkPushTargetReadTimeout bounds the one fork read at dispatch.
	forkPushTargetReadTimeout = 5 * time.Second
	// filterForkArchived is the task_unavailable.filtered key for issues
	// withheld from a contributor whose fork of their repository is archived.
	filterForkArchived = "fork_archived"
	// maxForkArchivedRetries bounds how many hand-outs one ready may roll back
	// for an archived fork before it answers no_matching_work.
	maxForkArchivedRetries = 3
)

// forkPushTargetEntry is one fork read: whether login's fork of repo is
// archived, and the fork's own name.
type forkPushTargetEntry struct {
	fork     string
	archived bool
	at       time.Time
}

// forkPushTargetKey keys the cache on the repository and the account.
func forkPushTargetKey(repo, login string) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "\x00" + strings.ToLower(strings.TrimSpace(login))
}

// forkRepoReader is the forge read the check uses: the test hook when set,
// otherwise the GitHub adapter over the hub's client. Nil when the hub has no
// client, which keeps the fork workflow.
func (h *ContributeWSHub) forkRepoReader() forge.RepoReader {
	if h == nil {
		return nil
	}
	if h.forkRepoReaderHook != nil {
		return h.forkRepoReaderHook
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return nil
	}
	return forge.GitHubRepoReader(h.server.deps.GHClient, "")
}

// contributorForkArchived reports whether login's fork of repoFull is
// archived, so a push to it would be refused. fork is the fork's name. It
// reads the forge once per forkPushTargetCacheTTL; a failed read is not
// cached and reads as not archived.
func (h *ContributeWSHub) contributorForkArchived(ctx context.Context, repoFull, login string) (fork string, archived bool) {
	owner, name, ok := strings.Cut(strings.TrimSpace(repoFull), "/")
	login = strings.TrimSpace(login)
	if h == nil || !ok || owner == "" || name == "" || login == "" || strings.EqualFold(owner, login) {
		return "", false
	}
	if e, hit := h.cachedForkPushTarget(repoFull, login, time.Now()); hit {
		return e.fork, e.archived
	}
	reader := h.forkRepoReader()
	if reader == nil {
		return "", false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, forkPushTargetReadTimeout)
	defer cancel()
	fork = login + "/" + name
	repo, err := reader.GetRepo(ctx, fork)
	if err != nil || repo == nil {
		// Not there yet (gh creates it) or not readable just now: the fork
		// workflow stands, and nothing is cached.
		if h.logger != nil {
			h.logger.Debug("[contribute-ws] fork read gave no answer; keeping the fork workflow",
				"repo", repoFull, "fork", fork, "error", err)
		}
		return fork, false
	}
	entry := forkPushTargetEntry{fork: fork, at: time.Now()}
	if repo.FullName != "" {
		entry.fork = repo.FullName
	}
	entry.archived = repo.Archived && strings.EqualFold(strings.TrimSpace(repo.Parent), strings.TrimSpace(repoFull))
	h.forkPushTargetsMu.Lock()
	if h.forkPushTargets == nil {
		h.forkPushTargets = map[string]forkPushTargetEntry{}
	}
	h.forkPushTargets[forkPushTargetKey(repoFull, login)] = entry
	h.forkPushTargetsMu.Unlock()
	return entry.fork, entry.archived
}

// cachedForkPushTarget answers from the cache only, for the selection scan,
// which must not call the forge under selectMu.
func (h *ContributeWSHub) cachedForkPushTarget(repoFull, login string, now time.Time) (forkPushTargetEntry, bool) {
	if h == nil {
		return forkPushTargetEntry{}, false
	}
	h.forkPushTargetsMu.Lock()
	defer h.forkPushTargetsMu.Unlock()
	key := forkPushTargetKey(repoFull, login)
	e, hit := h.forkPushTargets[key]
	if !hit {
		return forkPushTargetEntry{}, false
	}
	if now.Sub(e.at) >= forkPushTargetCacheTTL {
		delete(h.forkPushTargets, key)
		return forkPushTargetEntry{}, false
	}
	return e, true
}

// forkArchivedSkip reports whether the selection scan skips repoFull for login
// because the cache says login's fork of it is archived. A contributor who can
// push to the repository itself never has an entry: the dispatch check reads
// the fork only for the fork workflow.
func (h *ContributeWSHub) forkArchivedSkip(repoFull, login string, now time.Time) (string, bool) {
	e, hit := h.cachedForkPushTarget(repoFull, login, now)
	if !hit || !e.archived {
		return "", false
	}
	return e.fork, true
}

// forkArchivedFix is the one step that fixes an archived fork, the same words
// on every surface.
const forkArchivedFix = "unarchive it (the fork's Settings → Danger Zone → Unarchive this repository), or delete it so the next task forks afresh"

// forkArchivedIdleMessage tells the contributor which repositories are
// withheld because their fork is archived, and how to fix it. Empty when none
// are.
func forkArchivedIdleMessage(forks map[string]string) string {
	if len(forks) == 0 {
		return ""
	}
	parts := make([]string, 0, len(forks))
	for repo, fork := range forks {
		parts = append(parts, fork+" (fork of "+repo+")")
	}
	sort.Strings(parts)
	noun := "fork is"
	if len(parts) > 1 {
		noun = "forks are"
	}
	return "Tasks from these repositories are not offered to you because your " + noun +
		" archived, so every push to it is refused and no pull request can be opened from it: " +
		strings.Join(parts, ", ") + ". To fix it, " + forkArchivedFix + "."
}
