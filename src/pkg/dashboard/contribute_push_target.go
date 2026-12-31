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
// The mid-run half (noteForkArchivedRefusal): a worker that was already handed
// the issue, finished the fix, and had its push refused because the fork is
// archived — the shape the two homebrew-hive incidents actually took — is heard
// on its terminal report. The refusal books the push hold at once
// (contribute_repo_push_hold.go, forkPushArchivedBacked), so the issue is
// released with the ten-minute release cooldown and nothing is booked against
// it or the contributor; the archived answer is written into the cache below,
// so the scan and the dispatch check withhold the repository from that account
// and name the fork and the fix; and ONE comment is posted on the issue, in
// plain words, naming the cause and the one step that fixes it, so the lost
// work is visible where a person reads and the issue is not silently handed
// on. The finished commit itself stays in the worker's checkout — the hub
// cannot deliver a push the forge refused — so the comment and the notice ask
// for the one repair that makes the account deliverable again.
//
// Deliberate boundaries:
//   - Only an affirmative "archived" withholds. A fork that does not exist yet
//     (gh creates one), a fork of something else, or a read that failed keeps
//     the fork workflow, as before: the check never blocks on the forge being
//     down. A read that gave no answer is not cached.
//   - The live read is GitHub's: the fork the dispatch prompt tells the worker
//     to push to is `gh repo fork`'s, on github.com, so a repository on another
//     forge (GitLab, Gitea — Forgejo is excluded earlier, in
//     contribute_select.go) has no fork this client could read, and asking
//     github.com for it could match an unrelated repository that happens to
//     share the slug. Such a repository keeps the fork workflow, unchanged.
//   - The answer is cached per account and repository for
//     forkPushTargetCacheTTL, so the selection scan reads only the cache and an
//     unarchived fork is offered again once the entry lapses.
//   - The fork read is the default fork name (<login>/<repo name>), the one
//     `gh repo fork` reuses.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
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

// forkArchivedState is the hub's archived-fork state, one field on
// ContributeWSHub so the god file stops growing with it: the fork push-target
// cache (whether a contributor's fork of a repository is archived, by
// repository and login, for forkPushTargetCacheTTL), the set of issues that
// already carry the one release comment (so a refusal posts it once, advanced
// only by a successful post), and the WaitGroup tracking the detached comment
// posts so tests can wait for them.
type forkArchivedState struct {
	targetsMu sync.Mutex
	targets   map[string]forkPushTargetEntry
	notedMu   sync.Mutex
	noted     map[string]struct{}
	posts     sync.WaitGroup
}

// forkPushTargetKey keys the cache on the repository and the account.
func forkPushTargetKey(repo, login string) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "\x00" + strings.ToLower(strings.TrimSpace(login))
}

// forkRepoReader is the forge read the check uses for repoFull: the test hook
// when set, otherwise the GitHub adapter over the hub's client. Nil when the
// hub has no client, or the repository does not live on GitHub, which keeps
// the fork workflow: the dispatch prompt's fork step is `gh repo fork`
// (github.com), so a GitLab or Gitea repository has no fork this client could
// read — and reading github.com for it could match an unrelated repository
// that happens to share the slug. Those forges are excluded here explicitly,
// the same exclusion the Forgejo dispatch check in contribute_select.go makes,
// rather than failing open by accident.
func (h *ContributeWSHub) forkRepoReader(repoFull string) forge.RepoReader {
	if h == nil {
		return nil
	}
	if h.forkRepoReaderHook != nil {
		return h.forkRepoReaderHook
	}
	if h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return nil
	}
	if cfg := h.server.deps.Config; cfg != nil && !cfg.RepoOnGitHub(repoFull) {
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
	reader := h.forkRepoReader(repoFull)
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
	h.forkArchived.targetsMu.Lock()
	if h.forkArchived.targets == nil {
		h.forkArchived.targets = map[string]forkPushTargetEntry{}
	}
	h.forkArchived.targets[forkPushTargetKey(repoFull, login)] = entry
	h.forkArchived.targetsMu.Unlock()
	return entry.fork, entry.archived
}

// cachedForkPushTarget answers from the cache only, for the selection scan,
// which must not call the forge under selectMu.
func (h *ContributeWSHub) cachedForkPushTarget(repoFull, login string, now time.Time) (forkPushTargetEntry, bool) {
	if h == nil {
		return forkPushTargetEntry{}, false
	}
	h.forkArchived.targetsMu.Lock()
	defer h.forkArchived.targetsMu.Unlock()
	key := forkPushTargetKey(repoFull, login)
	e, hit := h.forkArchived.targets[key]
	if !hit {
		return forkPushTargetEntry{}, false
	}
	if now.Sub(e.at) >= forkPushTargetCacheTTL {
		delete(h.forkArchived.targets, key)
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
// on every surface. plural is true when the sentence names more than one
// fork, so every pronoun agrees with the count.
func forkArchivedFix(plural bool) string {
	it, its := "it", "the fork's"
	if plural {
		it, its = "them", "each fork's"
	}
	return "unarchive " + it + " (" + its + " Settings → Danger Zone → Unarchive this repository), or delete " + it + " so the next task forks afresh"
}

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
	// Every clause agrees with how many forks are named: one fork is "it",
	// several are "them" (#28942 review: the plural form once said "forks
	// are" and then "push to it").
	noun, them := "fork is", "it"
	if len(parts) > 1 {
		noun, them = "forks are", "them"
	}
	return "Tasks from these repositories are not offered to you because your " + noun +
		" archived, so every push to " + them + " is refused and no pull request can be opened from " + them + ": " +
		strings.Join(parts, ", ") + ". To fix " + them + ", " + forkArchivedFix(len(parts) > 1) + "."
}

// The mid-run half of #28935: what a terminal report whose stated cause is the
// fork being archived does beyond the push hold (see the file comment above).

const (
	// forkArchivedRefusalTimeout bounds the one comment post on the issue.
	forkArchivedRefusalTimeout = 30 * time.Second
	// forkArchivedRefusalMarker tags the one comment the hub leaves on an
	// issue whose worker's finished fix was lost to an archived fork, so a
	// later reader (human or hive) can find it.
	forkArchivedRefusalMarker = "<!-- hive:fork-archived-release -->"
)

// taskPushTargetRepo is the repository the task's push target lives in: the
// fix repository when the task carries one (the credential is scoped to it,
// hivecommons/hive#28829), else the issue's own repository. It is the
// repository the dispatch check reads, the selection scan skips and the push
// hold withholds, so every one of them lands on the same place — the same
// repository recordRepoPushHoldReport books the hold on and
// noteForkArchivedRefusal caches the archived answer under.
func taskPushTargetRepo(task *WSTaskAssign) string {
	if task == nil {
		return ""
	}
	if fix := strings.TrimSpace(task.FixRepo); fix != "" {
		return fix
	}
	return strings.TrimSpace(task.Repo)
}

// noteContributorForkArchived remembers login's fork of repoFull as archived
// in the push-target cache, as a live forge read would: the selection scan and
// the dispatch check then withhold the repository from that account for
// forkPushTargetCacheTTL, and the idle message names the fork and the fix. The
// push hold booked by the same report keeps the account off the repository
// past the cache's expiry.
func (h *ContributeWSHub) noteContributorForkArchived(repoFull, login, fork string, now time.Time) {
	owner, name, ok := strings.Cut(strings.TrimSpace(repoFull), "/")
	login = strings.TrimSpace(login)
	if h == nil || !ok || owner == "" || name == "" || login == "" || strings.EqualFold(owner, login) {
		return
	}
	if fork == "" {
		fork = login + "/" + name
	}
	h.forkArchived.targetsMu.Lock()
	if h.forkArchived.targets == nil {
		h.forkArchived.targets = map[string]forkPushTargetEntry{}
	}
	h.forkArchived.targets[forkPushTargetKey(repoFull, login)] = forkPushTargetEntry{fork: fork, archived: true, at: now}
	h.forkArchived.targetsMu.Unlock()
}

// forkArchivedNoteDue reports whether the one release comment for this item
// should be posted: true the first time an item loses a worker to an archived
// fork, never again for the same item. The dedupe is keyed on the ITEM alone
// and is only advanced by a successful post, exactly as fixRepoSkipChanged is
// for the fix-repository note: a failed post is retried on the next refusal.
func (h *ContributeWSHub) forkArchivedNoteDue(itemKey string) bool {
	h.forkArchived.notedMu.Lock()
	defer h.forkArchived.notedMu.Unlock()
	if h.forkArchived.noted == nil {
		h.forkArchived.noted = make(map[string]struct{})
	}
	if _, noted := h.forkArchived.noted[itemKey]; noted {
		return false
	}
	if len(h.forkArchived.noted) >= admissionSkipLogLimit {
		for key := range h.forkArchived.noted {
			delete(h.forkArchived.noted, key)
			break
		}
	}
	h.forkArchived.noted[itemKey] = struct{}{}
	return true
}

// forkArchivedRefusalComment is the one comment the hub leaves on an issue
// whose worker finished a fix it could not deliver because its fork of the
// repository is archived. It names the cause and the one step that fixes it
// (#28935's acceptance: "the parked message names the cause ('the fork is
// archived') and the one step that fixes it") and says the issue stays open,
// because the wall is that account's, not the issue's.
func forkArchivedRefusalComment(fork, repo string) string {
	return fmt.Sprintf("%s\nhive: a worker finished a fix for this issue but could not deliver it: the fork it pushes to, %s (a fork of %s), is archived, so every push to it is refused and no pull request can be opened from it. The issue stays open for a contributor who can push. To fix the fork, %s.",
		forkArchivedRefusalMarker, fork, repo, forkArchivedFix(false))
}

// contributorForkArchivedHoldNotice is the push-hold notice for a hold an
// archived fork booked: the same words as the idle message and the issue
// comment name the cause and the fix, where the workflow-scope notice would
// send the contributor repairing a scope their token already has.
func contributorForkArchivedHoldNotice(hold contributorRepoPushHold) string {
	return "Tasks from " + hold.Repo + " are paused for you until " + hold.Until.UTC().Format(time.RFC3339) +
		": your fork of that repository is archived, so every push to it is refused and no pull request can be opened from it." +
		" To fix it, " + forkArchivedFix(false) + "." +
		" Tasks from other repositories keep arriving. This hive offers you " + hold.Repo +
		" again when the pause ends; a pull request from you there ends the pauses, another failed push starts a longer one."
}

// noteForkArchivedRefusal is what a terminal report whose stated cause is the
// fork being archived does beyond the push hold (#28935, called detached from
// announceRepoPushHold): it remembers the fork as archived in the push-target
// cache — so the selection scan and the dispatch check withhold the repository
// from this account and the idle message names the fork and the fix — and
// posts the ONE comment on the issue, in plain words, so the lost work is
// visible where a person reads. A missing forge seam or a failed post is
// logged and retried on the next refusal; the dedupe is only advanced by a
// successful post.
func (h *ContributeWSHub) noteForkArchivedRefusal(c *ContributorConnection, task *WSTaskAssign, reason string) {
	if h == nil || c == nil || c.profile == nil || task == nil {
		return
	}
	login := strings.TrimSpace(c.profile.GitHubUsername)
	// The push target is the repository the credential was scoped to — the
	// fix repository when the task carries one, else the issue's (#28829) —
	// the same repository the dispatch check reads and the selection scan
	// skips, so the cache entry lands where they look.
	repo := taskPushTargetRepo(task)
	if login == "" || repo == "" {
		return
	}
	fork := ""
	if forks := namedForkRepos(reason); len(forks) > 0 {
		fork = forks[0]
	}
	h.noteContributorForkArchived(repo, login, fork, time.Now())
	// The comment goes on the ISSUE the task was for; a fix-pr task's item is
	// a pull request, whose rework lane already tells its own story. The
	// refusal's decision record is announceRepoPushHold's (the booked hold);
	// this note's own surfaces are the log line and the comment below.
	if task.Kind != "issue" || task.ExternalID != "" || task.Number <= 0 {
		return
	}
	commenter := h.claimCommenterFor()
	if commenter == nil {
		h.logger.Debug("[contribute-ws] archived-fork refusal: no issue note without a forge client",
			"repo", task.Repo, "number", task.Number, "username", login)
		return
	}
	key := task.identityKey()
	if !h.forkArchivedNoteDue(key) {
		return
	}
	if fork == "" {
		if _, name, ok := strings.Cut(repo, "/"); ok {
			fork = login + "/" + name
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), forkArchivedRefusalTimeout)
	err := commenter.CreateIssueComment(ctx, task.Repo, task.Number, forkArchivedRefusalComment(fork, repo)) // writeback:solicited the worker's own terminal report asked for this delivery
	cancel()
	if err != nil {
		// Roll the dedupe back so the next refusal retries the note: the
		// issue must not sit silent because one post failed.
		h.forkArchived.notedMu.Lock()
		delete(h.forkArchived.noted, key)
		h.forkArchived.notedMu.Unlock()
		h.logger.Warn("[contribute-ws] archived-fork refusal note could not be posted; will retry on the next refusal",
			"repo", task.Repo, "number", task.Number, "username", login, "fork", fork, "error", err)
		return
	}
	h.logger.Info("[contribute-ws] archived-fork refusal: repository withheld from this contributor and the issue noted",
		"repo", task.Repo, "number", task.Number, "username", login, "fork", fork, "push_target", repo)
}
