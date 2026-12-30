package dashboard

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// Fix-repository routing (hivecommons/hive#28829).
//
// Some managed repositories have issues turned off, so findings about them
// are filed in the hive's own repository. A worker that takes such an issue
// used to receive a credential for the repository the ISSUE is in, not for
// the repository the FIX belongs to: it could do the work but not deliver
// it, and neither could the next worker (#28788 — two sessions in a row
// stopped at the same 403).
//
// The contract this file implements, per the accepted direction on #28829:
// an issue may NAME the managed repository its fix belongs to with an
// issue-body declaration, and the worker that takes it gets its session and
// credential for that repository — never for one the hive does not manage.
// Text in an issue alone is never enough to widen a credential: the declared
// repository must already be one of the hive's managed repositories
// (project.repos, Config.IsManagedRepo), on a forge the hive can start a
// task session for. When no session can be started for the target, the hive
// says so on the issue at once and does not hand the issue to a second
// worker: the item is filtered out of every selection pass while the
// declaration stands, so no worker repeats the dead end.

// fixRepoDeclarationPattern matches every spelling of the issue-body
// declaration of the repository a fix belongs to, in the same line-anchored
// shape as the release-line declaration (targetBranchDeclarationPattern):
//
//	Fix repository: hivecommons/vexa
//	fix-repo: hivecommons/vexa
//	**Fix repo:** `hivecommons/vexa`
//	- Fix repository: hivecommons/vexa
//	… prose. Fix repository: hivecommons/vexa (issues are off there).
//
// A declaration starts a line (optionally behind a list marker) or follows a
// sentence boundary; the value is an "owner/repo" slug, optionally
// backticked. Prose that merely mentions a repository ("the fix repository
// for this is undecided") is not a routing directive, because it has no
// colon-anchored `fix …:` key.
var fixRepoDeclarationPattern = regexp.MustCompile("(?im)(?:^[ \t]*(?:[-*+][ \\t]+)?|[.;)][ \\t]+)(?:\\*\\*)?fix(?:[ \\t-](?:repository|repo))?(?:\\*\\*)?:(?:\\*\\*)?[ \\t]*`?([A-Za-z0-9_-]+(?:\\.[A-Za-z0-9_-]+)*/[A-Za-z0-9_-]+(?:\\.[A-Za-z0-9_-]+)*)`?(?:[ \t]|$|[.,;)])")

// fixRepositoryFromBody extracts the issue's explicit fix-repository
// declaration (see fixRepoDeclarationPattern). Only an "owner/repo" slug is
// accepted; prose mentioning a repository is not a routing directive.
func fixRepositoryFromBody(body string) string {
	match := fixRepoDeclarationPattern.FindStringSubmatch(body)
	if len(match) != 2 {
		return ""
	}
	return strings.TrimSpace(match[1])
}

// resolveTaskFixRepo resolves the managed repository a task's fix belongs
// to from the issue body: "" for an ordinary task (no declaration, or one
// naming the repository the issue is already in), and an error when the
// declaration cannot be honoured — the repository is not one the hive
// manages, or it sits on a forge the hive cannot start a task session for.
// The error is what the selection filter and the issue note report; it never
// widens a credential (hivecommons/hive#28829).
func resolveTaskFixRepo(cfg *config.Config, body, issueRepo string) (string, error) {
	declared := fixRepositoryFromBody(body)
	if declared == "" {
		return "", nil
	}
	if cfg == nil {
		return "", fmt.Errorf("fix repository %q cannot be verified without the hive configuration", declared)
	}
	// The managed-set check is the whole security posture of this feature: a
	// repository an issue's text alone names is not a repository this hive
	// will mint for. NormalizeOwnerPromptRepo refuses a malformed slug and
	// anything outside project.repos, and returns the canonical spelling.
	canonical, err := cfg.NormalizeOwnerPromptRepo(declared)
	if err != nil {
		return "", err
	}
	if issueRepo != "" && strings.EqualFold(canonical, strings.TrimSpace(issueRepo)) {
		// The fix belongs where the issue already is: an ordinary task.
		return "", nil
	}
	// The routing decision must not depend on one forge's credential type:
	// resolve the target's forge from the config, exactly as mintTaskToken
	// will, and refuse here — before any worker is handed the item — when
	// the hive has no task-credential path for it. GitHub and Forgejo have
	// one; anything else cannot be started as a session today.
	kind := cfg.ForgeKindForRepo(canonical)
	if kind == config.ForgeForgejo {
		// A Forgejo target needs a contributor audience for that repository;
		// without one no credential can be minted for it, whatever the
		// integration's other settings allow.
		if err := forgejoTaskRepoEligible(cfg, canonical); err != nil {
			return "", err
		}
	} else if kind != config.ForgeGitHub {
		return "", fmt.Errorf("fix repository %q is on forge %q, for which this hive cannot start a task session", canonical, kind)
	}
	return canonical, nil
}

// fixRepoUnavailableMessage is the no_matching_work text when issues were
// withheld over an unhonourable fix-repository declaration: it names the
// missing access for the relay, which cannot see the notes posted on the
// issues themselves.
func fixRepoUnavailableMessage(count int) string {
	return fmt.Sprintf("%d issue(s) name a fix repository this hive cannot start a task session for; each carries a comment on the issue naming the missing access (fix_repo_unavailable)", count)
}

// fixRepoConfig is the config resolveTaskFixRepo is answered from,
// nil-safe for hubs constructed in tests without a full dependency graph.
func (h *ContributeWSHub) fixRepoConfig() *config.Config {
	if h == nil || h.server == nil || h.server.deps == nil {
		return nil
	}
	return h.server.deps.Config
}

// fixRepoWithheld is one issue a selection pass withheld because its
// fix-repository declaration cannot be honoured. It travels out of the
// selection pass (which holds selectMu) to the note delivery below, so the
// GitHub round-trip never runs under the lock.
type fixRepoWithheld struct {
	repo     string
	number   int
	key      string
	declared string
	reason   string
}

// fixRepoWithheldComment is the note posted on the issue once, naming the
// missing access. It says why no worker is offered the issue and what makes
// it offerable again, so a person reading the issue knows the work is not
// being silently dropped (hivecommons/hive#28829: "the hive says so before
// a worker starts, and does not hand the issue to a second worker").
func fixRepoWithheldComment(w fixRepoWithheld) string {
	var b strings.Builder
	b.WriteString("<!-- hive:fix-repo-withheld -->\n")
	b.WriteString("hive: this issue declares its fix belongs in `")
	b.WriteString(w.declared)
	b.WriteString("`, but this hive cannot start a task session for that repository:\n\n> ")
	b.WriteString(w.reason)
	b.WriteString("\n\nNo worker is offered this issue while that stands — a worker would take it, prepare the fix, and be unable to deliver it. ")
	b.WriteString("Add the repository to this hive's managed repositories (`project.repos`) and make sure the hive's credential covers it, or drop the declaration, and the issue is offered again.")
	return b.String()
}

// fixRepoPromptNote is the sentence the assignment prompt carries when the
// fix belongs in a different repository than the issue: it tells the worker
// where the work happens and that the credential it holds is scoped to that
// repository alone.
func fixRepoPromptNote(issueRepo, fixRepo string) string {
	return fmt.Sprintf(
		" This issue is filed in %s, but its fix belongs in %s: do ALL work in %s — "+
			"clone that repository (not the issue's), read ITS AGENTS.md and CONTRIBUTING, "+
			"branch, implement, and open the pull request THERE. The task credential you "+
			"receive is scoped to %s and cannot write to any other repository. "+
			"A pull request in %s cannot close an issue in %s, so reference the issue "+
			"from the PR body (for example 'Fixes %s') and leave closing it to the maintainers.",
		issueRepo, fixRepo, fixRepo, fixRepo, fixRepo, issueRepo, issueRepo)
}

// fixRepoSkipChanged reports whether this withholding reason for this item
// should be acted on: true the first time an item is withheld for a reason,
// and again only when the reason changes — the same dedupe contract as
// admissionSkipChanged, on its own map because the value also gates the
// one-shot issue note below.
func (h *ContributeWSHub) fixRepoSkipChanged(itemKey, reason string) bool {
	h.fixRepoNotedMu.Lock()
	defer h.fixRepoNotedMu.Unlock()
	if h.fixRepoNoted == nil || len(h.fixRepoNoted) >= admissionSkipLogLimit {
		h.fixRepoNoted = make(map[string]string)
	}
	if h.fixRepoNoted[itemKey] == reason {
		return false
	}
	h.fixRepoNoted[itemKey] = reason
	return true
}

// deliverFixRepoWithheldNotes posts the one-shot note on every issue the
// pass withheld for an unhonourable fix-repository declaration. Called from
// selectTaskInTurn AFTER the selection pass returned, so the comment post
// (a forge round-trip) never runs under selectMu; a failed post is logged
// and retried on the next pass that withholds the item unchanged, because
// the dedupe map is only advanced by a successful delivery.
func (h *ContributeWSHub) deliverFixRepoWithheldNotes(pass *selectPassState) {
	if h == nil || pass == nil {
		return
	}
	for _, w := range pass.fixRepoWithheld {
		commenter := h.claimCommenterFor()
		if commenter == nil || w.number <= 0 {
			// No forge seam to post through. The dedupe map is NOT advanced,
			// so a client wired later still delivers the note.
			h.logger.Debug("[contribute-ws] fix-repository declaration cannot be honoured; no issue note without a forge client",
				"repo", w.repo, "number", w.number, "declared", w.declared, "reason", w.reason)
			continue
		}
		if !h.fixRepoSkipChanged(w.key, w.reason) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), claimCommentTimeout)
		// The note answers the issue's own fix-repository declaration, which
		// asked for this routing; it says why the hive cannot honour it, on
		// the item that asked.
		err := commenter.CreateIssueComment(ctx, w.repo, w.number, fixRepoWithheldComment(w)) // writeback:solicited the issue's own fix-repository declaration asked for this routing
		cancel()
		if err != nil {
			// Roll the dedupe back so the next pass retries the note: the
			// issue must not sit silent because one post failed.
			h.fixRepoNotedMu.Lock()
			delete(h.fixRepoNoted, w.key)
			h.fixRepoNotedMu.Unlock()
			h.logger.Warn("[contribute-ws] fix-repository withholding note could not be posted; will retry on the next pass",
				"repo", w.repo, "number", w.number, "declared", w.declared, "error", err)
			continue
		}
		h.logger.Info("[contribute-ws] fix-repository declaration cannot be honoured; issue withheld and noted",
			"repo", w.repo, "number", w.number, "declared", w.declared, "reason", w.reason)
	}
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

// taskCredentialTarget reports the repository and forge a task's credential
// must be scoped to: the declared fix repository when the assignment carries
// one, the issue's own repository otherwise. It is the one reader every mint
// path (assignment, heartbeat refresh, resume) resolves through, so all
// three advertise credentials scoped the same way for one task.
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
