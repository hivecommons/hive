package dashboard

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// ----------------------------------------------------------------------------
// Fix-repository routing (hivecommons/hive#28829). This block used to sit
// inside contribute_select.go, folded there so the package root did not
// grow another file (#28368's shape admission test ratchets the root file
// count); the go-file-size ratchet moved it back out (#29486 review: the
// selector is the package's largest file and this routing is its own
// concern, admitted in testdata/shape_admission.d). The withheld-issue
// notes sit beside the admission skip log in contribute_admission_log.go.
//
// Some managed repositories have issues turned off, so findings about them
// are filed in the hive's own repository. A worker that takes such an issue
// used to receive a credential for the repository the ISSUE is in, not for
// the repository the FIX belongs to: it could do the work but not deliver
// it, and neither could the next worker (#28788 — two sessions in a row
// stopped at the same 403).
//
// The contract this block implements, per the accepted direction on #28829:
// an issue may NAME the managed repository its fix belongs to with an
// issue-body declaration, and the worker that takes it gets its session and
// credential for that repository — never for one the hive does not manage.
// Text in an issue alone is never enough to widen a credential: the declared
// repository must already be one of the hive's managed repositories
// (project.repos, Config.IsManagedRepo), on a forge the hive can start a
// task session for, and it must pass every repository-level gate the issue's
// own repository passes. When no session can be started for the target, the
// hive says so on the issue at once and does not hand the issue to a second
// worker: the item is filtered out of every selection pass while the
// declaration stands, so no worker repeats the dead end.

// fixRepoDeclarationKeyPattern matches the KEY of an issue-body declaration
// of the repository a fix belongs to, in the same line-anchored shape as
// the release-line declaration (targetBranchDeclarationPattern):
//
//	Fix repository: hivecommons/vexa
//	fix-repo: hivecommons/vexa
//	**Fix repo:** `hivecommons/vexa`
//	Fix: hivecommons/vexa
//	- Fix repository: hivecommons/vexa
//	… prose. Fix repository: hivecommons/vexa (issues are off there).
//
// A declaration key starts a line (optionally behind a list marker) or
// follows a sentence boundary. The capture group records whether the key
// spelled the routing word out ("fix repository", "fix repo", "fix-repo")
// or used the bare short form ("Fix:"): a value that is not an owner/repo
// slug is only refused as a malformed declaration behind the EXPLICIT key —
// behind the short key it is ordinary prose ("Fix: owner/repo#141", "Fix:
// cmd/foo/bar.go"), which must not withhold a legitimate issue (review on
// hivecommons/hive#28829: the short key is collision-prone, so it fails
// safe). The VALUE is read by fixRepositoryFromBody as the first non-space
// token after the colon, with backticks and trailing sentence punctuation
// stripped. Prose that merely mentions a repository
// ("the fix repository for this is undecided") has no colon-anchored
// `fix …:` key, and a bare single name is not a routing directive: only an
// "owner/repo" slug is.
var fixRepoDeclarationKeyPattern = regexp.MustCompile("(?im)(?:^[ \t]*(?:[-*+][ \t]+)?|[.;)][ \t]+)(?:\\*\\*)?fix(?:[ \t-](repository|repo))?(?:\\*\\*)?:(?:\\*\\*)?[ \t]*")

// fixRepoSlugPattern is the VALUE a declaration accepts: an "owner/repo"
// slug, each side made of letters, digits, underscores, hyphens and dots.
var fixRepoSlugPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*/[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*$`)

// fixRepositoryFromBody extracts the issue's explicit fix-repository
// declaration (see fixRepoDeclarationKeyPattern): the declared value when
// the body carries one, "" when it does not. A value that contains a slash
// but is not a well-formed slug — a pasted URL, a path with extra slashes
// or stray characters — is returned as-is behind the EXPLICIT key ("fix
// repository:", "fix repo:", "fix-repo:"), so resolveTaskFixRepo can refuse
// it instead of silently treating the issue as ordinary. Behind the bare
// short key ("Fix:") a non-slug value is ordinary prose — a cross-reference
// like "Fix: owner/repo#141" or a path like "Fix: cmd/foo/bar.go" — and
// yields "" (review on hivecommons/hive#28829: the short key collides with
// ordinary sentence shape, so it fails safe instead of withholding a
// legitimate issue); a value with no slash is a bare name, which is not a
// routing directive either way. A declaration that yields no value does not
// shadow a later one: every key in the body is read in order and the first
// VALUE-YIELDING declaration wins, so an early prose line behind the short
// key cannot silence an explicit "Fix repository:" declaration further down
// and leave the issue silently working in its own repository (review on
// hivecommons/hive#28886).
func fixRepositoryFromBody(body string) string {
	for _, groups := range fixRepoDeclarationKeyPattern.FindAllStringSubmatchIndex(body, -1) {
		explicitKey := groups[2] >= 0
		rest := body[groups[1]:]
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			rest = rest[:i]
		}
		token := strings.TrimSpace(rest)
		if i := strings.IndexAny(token, " \t"); i >= 0 {
			token = token[:i]
		}
		token = strings.Trim(token, "`")
		token = strings.TrimRight(token, ".,;)")
		if token == "" || !strings.Contains(token, "/") {
			continue
		}
		if !explicitKey && !fixRepoSlugPattern.MatchString(token) {
			continue
		}
		return token
	}
	return ""
}

// resolveTaskFixRepo resolves the managed repository a task's fix belongs
// to from the issue body: "" for an ordinary task (no declaration, or one
// naming the repository the issue is already in), and an error when the
// declaration cannot be honoured — the value is not an owner/repo slug, the
// repository is not one the hive manages, or it sits on a forge the hive
// cannot start a task session for. The error is what the selection filter
// and the issue note report; it never widens a credential
// (hivecommons/hive#28829).
func resolveTaskFixRepo(cfg *config.Config, body, issueRepo string) (string, error) {
	declared := fixRepositoryFromBody(body)
	if declared == "" {
		return "", nil
	}
	// A value with a slash that is not a well-formed slug is a malformed
	// declaration, not prose: the body clearly means to route the fix
	// somewhere, so refuse it loudly (withheld, noted on the issue) rather
	// than silently working in the issue's repository.
	if !fixRepoSlugPattern.MatchString(declared) {
		return "", fmt.Errorf("fix repository %q is not an owner/repo slug", declared)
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
	// The relay branches on the assignment's forge identity — token cache,
	// clone and PR routes — for the repository the WORK happens in, so a
	// target on a different forge than the issue would reach the worker as
	// a task of the issue's forge holding a credential for the other: the
	// same undeliverable dead end this feature exists to remove, in a shape
	// the relay cannot be taught cheaply. Refused here, at the declaration,
	// before any worker is handed the item (hivecommons/hive#28886 review:
	// gate the feature to the modes that work).
	if issueRepo != "" && !strings.EqualFold(cfg.ForgeKindForRepo(canonical), cfg.ForgeKindForRepo(issueRepo)) {
		return "", fmt.Errorf("fix repository %q is on forge %q while the issue is in %s on forge %q; a fix may only route to a repository on the issue's own forge",
			canonical, cfg.ForgeKindForRepo(canonical), issueRepo, cfg.ForgeKindForRepo(issueRepo))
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

// repoInAcknowledgedScope reports whether repo falls inside a connection's
// acknowledged repository scope (#12805). It is the one scope computation
// both the repository loop in selectTaskPass and fixRepoAdmissionRefusal
// gate with — the fix-repository refusal must answer exactly what the loop
// would answer for an issue in that repository, so the two share this
// helper instead of a copy that can drift (review on hivecommons/hive#28886).
func repoInAcknowledgedScope(cfg *config.Config, repo string, repoScope *contributorRepoScope, scopeHost string) bool {
	forge, host, _, eligible := contributorRepoIdentity(cfg, repo)
	onGitHub := cfg == nil || cfg.RepoOnGitHub(repo)
	inScope := false
	if eligible {
		inScope = repoScope.allows(repoScopeID(forge, host, repo))
	} else {
		inScope = repoScope.allows(repoScopeID(repoScopeDefaultForge, scopeHost, repo))
	}
	if !eligible && !inScope && !onGitHub {
		kind := cfg.ForgeKindForRepo(repo)
		if u, err := url.Parse(cfg.ForgeURLForRepo(repo)); err == nil && u.Host != "" {
			inScope = repoScope.allows(repoScopeID(kind, u.Host, repo))
			if !inScope && kind == config.ForgeForgejo {
				inScope = repoScope.allows(repoScopeID(config.ForgeGitea, u.Host, repo))
			}
		}
	}
	return inScope
}

// fixRepoAdmissionRefusal mirrors selectTaskPass's repository-level gates
// onto the repository a fix-repository task's credential is scoped to
// (#28829 review follow-up): the gates the issue's own repository passed in
// the repository loop must hold for the fix repository too, or the item is
// filtered under the same key the loop would have used. "" when the target
// is admissible for this connection. The repo-unmintable cooldown is
// checked earlier, at the declaration, because it drives the issue note;
// the per-contributor push hold is checked by the caller, because its
// refusal message carries the booked hold.
func (h *ContributeWSHub) fixRepoAdmissionRefusal(fixRepo string, cfg *config.Config, disabledRepos []string, repoScope *contributorRepoScope, scopeHost string, declaredCaps *ContributorCapabilities, tier string) string {
	if fixRepo == "" {
		return ""
	}
	// hub.disabled_repos / operator pause, asked of the target exactly as of
	// the issue's repository.
	name := fixRepo[strings.LastIndex(fixRepo, "/")+1:]
	if repoSwitchedOff(cfg, fixRepo, name, disabledRepos) {
		return filterDisabledRepo
	}
	// The relay's acknowledged repository scope: its documented contract is
	// "skips every repo outside it here, before any lease or mint", and the
	// mint here is for the FIX repository. The same helper the repository
	// loop gates with, so the two can never drift (the gate-parity contract
	// this refusal exists to uphold).
	forge, _, _, eligible := contributorRepoIdentity(cfg, fixRepo)
	if !repoInAcknowledgedScope(cfg, fixRepo, repoScope, scopeHost) {
		return filterRepoOutOfScope
	}
	if !eligible {
		return contributorRepoRefusal(cfg, fixRepo)
	}
	// A Forgejo target needs this relay's declared capability and tier
	// exactly as an issue in that repository would.
	if forge == config.ForgeForgejo {
		if declaredCaps == nil || !declaredCaps.DeclaresCapability("forgejo_contributor_v1") {
			return filterForgejoCapabilityRequired
		}
		if tier != "contributor" && tier != "trusted" && tier != "merger" {
			return filterForgejoTierIneligible
		}
	}
	// #22936: CI busy or worse in enforce mode pauses new issue tasks in the
	// repository the work happens in.
	if h.ciPressureRelayPaused(fixRepo) {
		return filterCIPressure
	}
	// hivecommons/hive#24291: an archived repository is read-only; no
	// contributor can open a PR there.
	if h.repoArchived(fixRepo) {
		return filterArchivedRepo
	}
	return ""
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
