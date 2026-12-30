package automerge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

const (
	// autoMergeReasonCurrentBaseCheck: auto_merge.require_current_base is on
	// for the repo but the base...head comparison could not be read. The
	// merge waits rather than landing a head of unknown freshness.
	autoMergeReasonCurrentBaseCheck = "current-base-check"
	// currentBaseUpdateReason is the update-branch claim reason recorded when
	// a green head is refreshed because the base moved under it.
	currentBaseUpdateReason = "base-moved"
	// currentBaseFallbackMessage is the one-per-PR WARN emitted when a repo
	// gated only by auto_merge.require_current_base_default has a behind head
	// the App cannot update, so the head merges as it was tested.
	currentBaseFallbackMessage = "automerge current-base gate: head is behind the base but the branch cannot be updated; merging as tested (list the repo in auto_merge.require_current_base to park it instead)"
	// currentBaseChangelogOnlyReason is the reason logged when a behind head
	// is treated as current because every file the base changed since the
	// PR's merge base is release-note bookkeeping (see changelogOnlyFile and
	// changelogOnlyFragmentDir).
	currentBaseChangelogOnlyReason = "behind only by changelog-only commits"
	// changelogOnlyFile is the repo-root changelog the release gate rewrites.
	// It is one half of the changelog-only allowlist: a base move that
	// touches only this file and changelogOnlyFragmentDir cannot change what
	// the PR's CI tested, so it does not make a green head stale.
	changelogOnlyFile = "CHANGELOG.md"
	// changelogOnlyFragmentDir is the repo-root directory of per-PR
	// changelog fragments (trailing slash included), the other half of the
	// changelog-only allowlist.
	changelogOnlyFragmentDir = "changelog.d/"
	// compareFilesResponseCap is the most files GitHub returns in one
	// compare response. A list this long may be truncated, so it can never
	// prove a base move changelog-only.
	compareFilesResponseCap = 300
	// currentBaseDisjointOnlyReason is the reason logged when a behind head
	// is treated as current because the base gained only commits that touch
	// no file the pull request changes
	// (auto_merge.merge_train.skip_disjoint_refresh).
	currentBaseDisjointOnlyReason = "behind only by commits touching no file the pull request changes"
)

// buildOrDependencyRootFiles are the repository-root build and dependency
// files whose change can break a head that edits none of the files the base
// delta lists. A delta that touches one always refreshes.
var buildOrDependencyRootFiles = []string{
	"go.mod", "go.sum", "go.work", "go.work.sum",
	"package.json", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml",
	"Cargo.toml", "Cargo.lock",
	"requirements.txt", "pyproject.toml", "poetry.lock", "Pipfile", "Pipfile.lock", "setup.py", "setup.cfg",
	"Gemfile", "Gemfile.lock", "composer.json", "composer.lock",
	"pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts",
	"Makefile", "justfile", "Justfile",
}

// buildOrDependencyFileNames are the same kind of file at any depth: a Go
// module or a package manifest below the root builds the same way.
var buildOrDependencyFileNames = []string{"go.mod", "go.sum", "package.json", "package-lock.json", "Makefile"}

// isBuildOrDependencyPath reports whether path is a build or dependency
// definition: a buildOrDependencyRootFiles entry, a buildOrDependencyFileNames
// name at any depth, a workflow under .github/workflows/, or a Dockerfile or
// compose file at any depth.
func isBuildOrDependencyPath(path string) bool {
	if path == "" || strings.Contains(path, "..") {
		return false
	}
	if slices.Contains(buildOrDependencyRootFiles, path) || strings.HasPrefix(path, ".github/workflows/") {
		return true
	}
	name := path[strings.LastIndex(path, "/")+1:]
	return slices.Contains(buildOrDependencyFileNames, name) || strings.HasPrefix(name, "Dockerfile") || strings.HasPrefix(name, "docker-compose")
}

// docsOnlyRoots are the documentation directory roots this repo uses
// (trailing slash included). A path under one of them is documentation only:
// no build, lint, or test reads these trees, so two heads that share a line
// in one cannot invalidate each other's CI evidence.
var docsOnlyRoots = []string{"src/docs/", "docs/", "changelog.d/"}

// docsOnlyRootFiles are the repo-root documentation files that are likewise
// inert for build and test. Bare-root *.md files are covered in addition (see
// isDocsOnlyPath), so an unlisted root markdown file such as RELEASES.md is
// documentation too.
var docsOnlyRootFiles = []string{"README.md", "CHANGELOG.md", "ADOPTERS.md", "ROADMAP.md"}

// isDocsOnlyPath reports whether path is documentation only, the same
// distinction the changelog-only allowlist draws for base moves. It covers
// dirs under docsOnlyRoots, docsOnlyRootFiles at the repo root, and any other
// root-level *.md file. Everything that can affect a build or test - source,
// scripts, workflows, Justfile/Makefile, generated assets, config - stays off
// this list on purpose. Callers use it to decide that a shared *documentary*
// path does not make two base refreshes collide; a path outside the list keeps
// the strict disjointness requirement. Empty, escaped, and nested-markdown
// paths are not documentary.
func isDocsOnlyPath(path string) bool {
	if path == "" || strings.Contains(path, "..") {
		return false
	}
	if slices.Contains(docsOnlyRootFiles, path) {
		return true
	}
	if !strings.Contains(path, "/") {
		return strings.HasSuffix(path, ".md") && len(strings.TrimSuffix(path, ".md")) > 0
	}
	for _, root := range docsOnlyRoots {
		if rest, ok := strings.CutPrefix(path, root); ok && rest != "" {
			return true
		}
	}
	return false
}

// isChangelogOnlyPath reports whether path is on the changelog-only
// allowlist: the repo-root changelogOnlyFile, or a file under the repo-root
// changelogOnlyFragmentDir.
func isChangelogOnlyPath(path string) bool {
	if path == changelogOnlyFile {
		return true
	}
	rest, ok := strings.CutPrefix(path, changelogOnlyFragmentDir)
	return ok && rest != "" && !strings.Contains(rest, "..")
}

// behindOnlyByChangelog reports whether a head that is behind its base is
// behind only by release-note bookkeeping: every file the base changed
// between the PR's merge base and the base tip is on the changelog-only
// allowlist and none of them is a file the PR itself changes. Such a base
// move cannot change what the head's CI tested, so refreshing the branch
// would only re-run CI for nothing. headSide is the base...head comparison
// the gate already read. Fails closed: a missing merge base, a possibly
// truncated file list on either side, an API error, an unexpected compare
// status or any other path reads as stale (false).
func (c *Engine) behindOnlyByChangelog(ctx context.Context, owner, repo, baseBranch string, headSide *gh.CommitsComparison) bool {
	if c == nil || c.gh == nil || headSide == nil {
		return false
	}
	mergeBase := strings.TrimSpace(headSide.GetMergeBaseCommit().GetSHA())
	if mergeBase == "" || len(headSide.Files) >= compareFilesResponseCap {
		return false
	}
	baseSide, _, err := c.gh.Repositories.CompareCommits(hgithub.WithRESTCaller(ctx, "hive:automerge_current_base"), owner, repo, mergeBase, baseBranch, nil)
	if err != nil || baseSide == nil || !strings.EqualFold(baseSide.GetStatus(), "ahead") || baseSide.GetTotalCommits() <= 0 {
		return false
	}
	if len(baseSide.Files) == 0 || len(baseSide.Files) >= compareFilesResponseCap {
		return false
	}
	ours := make(map[string]bool, len(headSide.Files))
	for _, f := range headSide.Files {
		ours[f.GetFilename()] = true
		if prev := f.GetPreviousFilename(); prev != "" {
			ours[prev] = true
		}
	}
	for _, f := range baseSide.Files {
		name := f.GetFilename()
		if !isChangelogOnlyPath(name) || ours[name] {
			return false
		}
		if prev := f.GetPreviousFilename(); prev != "" && (!isChangelogOnlyPath(prev) || ours[prev]) {
			return false
		}
	}
	return true
}

// behindOnlyByDisjointBaseDelta reports whether a behind head is behind only
// by commits that touch no file the pull request changes, so refreshing it
// would re-run CI on the same tested content (hivecommons/hive#26258, rule
// 5; the logic is ported from hivecommons/hive#26295). It answers true only
// with auto_merge.merge_train.skip_disjoint_refresh on (default off), where
// GitHub itself does not require up-to-date branches (neither this pull
// request's mergeable_state nor the repository's strict-base observation
// says so), and never on a repository listed in
// auto_merge.require_current_base. The base may be at most
// auto_merge.merge_train.skip_disjoint_max_base_commits ahead and its delta
// may touch no build or dependency file. It fails closed like behindOnlyByChangelog: a missing
// merge base, a file list that may be truncated on either side, an API error
// or an unexpected compare status all read as stale.
func (c *Engine) behindOnlyByDisjointBaseDelta(ctx context.Context, owner, repo, baseBranch string, headSide *gh.CommitsComparison, pr *gh.PullRequest) bool {
	if c == nil || c.gh == nil || headSide == nil || !c.disjointBaseMoveAllowed(owner, repo, pr) {
		return false
	}
	mergeBase := strings.TrimSpace(headSide.GetMergeBaseCommit().GetSHA())
	if mergeBase == "" || headSide.GetBehindBy() <= 0 || headSide.GetBehindBy() > c.mergeTrainSkipDisjointMaxBaseCommits() ||
		len(headSide.Files) == 0 || len(headSide.Files) >= compareFilesResponseCap {
		return false
	}
	baseSide, _, err := c.gh.Repositories.CompareCommits(hgithub.WithRESTCaller(ctx, "hive:automerge_current_base"), owner, repo, mergeBase, baseBranch, nil)
	if err != nil || baseSide == nil || !strings.EqualFold(baseSide.GetStatus(), "ahead") || baseSide.GetTotalCommits() <= 0 {
		return false
	}
	if len(baseSide.Files) == 0 || len(baseSide.Files) >= compareFilesResponseCap {
		return false
	}
	ours := make(map[string]bool, len(headSide.Files))
	for _, f := range headSide.Files {
		ours[f.GetFilename()] = true
		if prev := f.GetPreviousFilename(); prev != "" {
			ours[prev] = true
		}
	}
	for _, f := range baseSide.Files {
		for _, name := range []string{f.GetFilename(), f.GetPreviousFilename()} {
			if name != "" && (ours[name] || isBuildOrDependencyPath(name)) {
				return false
			}
		}
		if f.GetFilename() == "" {
			return false
		}
	}
	return true
}

// disjointBaseMoveAllowed reports whether a base move that touches none of
// pr's files may be passed over at all on this repository: the owner's
// switch is on and nothing requires an up-to-date branch.
func (c *Engine) disjointBaseMoveAllowed(owner, repo string, pr *gh.PullRequest) bool {
	return pr != nil && c.mergeTrainPolicyNow().SkipDisjointRefresh &&
		!strings.EqualFold(strings.TrimSpace(pr.GetMergeableState()), "behind") &&
		!c.strictBaseObserved(owner+"/"+repo) && !c.requireCurrentBaseStrictFor(owner+"/"+repo)
}

// requireCurrentBaseFor reports whether repo's merges wait for a head that
// contains the current base tip: auto_merge.require_current_base (or its
// default) says so, or GitHub itself requires up-to-date branches there and
// auto_merge.branch_updates.merge_ready_only_on_strict_base is on
// (strictBaseObserved).
func (c *Engine) requireCurrentBaseFor(repo string) bool {
	if c == nil {
		return false
	}
	if c.requireCurrentBase != nil && c.requireCurrentBase(repo) {
		return true
	}
	return c.strictBaseObserved(repo)
}

// requireCurrentBaseStrictFor reports whether a head the App cannot update
// parks instead of merging as tested: the repo is explicitly listed in
// auto_merge.require_current_base, or GitHub requires up-to-date branches
// there and would refuse the stale head anyway (strictBaseObserved).
func (c *Engine) requireCurrentBaseStrictFor(repo string) bool {
	if c == nil {
		return false
	}
	if c.requireCurrentBaseStrict != nil && c.requireCurrentBaseStrict(repo) {
		return true
	}
	return c.strictBaseObserved(repo)
}

// currentBaseUpdateUnavailable reports whether an update-branch attempt
// failed because the App may not write the head at all — a fork head without
// maintainer edits, or a same-repo 403 (branch protection or a missing
// contents:write) — as opposed to a transient or conflict failure. Only
// these outcomes let a default-gated repo fall back to merging as tested;
// a conflict or an unknown error still stops the merge.
func currentBaseUpdateUnavailable(reason string, err error) bool {
	if reason == autoMergeReasonForkNotEditable {
		return true
	}
	var ghErr *gh.ErrorResponse
	return err != nil && errors.As(err, &ghErr) && ghErr.Response != nil && ghErr.Response.StatusCode == http.StatusForbidden
}

// warnCurrentBaseFallbackOnce logs, once per repo#pr, that the default gate
// is letting a behind head merge as tested because the App cannot update it.
// Later ticks for the same PR log at Debug so a parked PR does not repeat
// the line every sweep.
func (c *Engine) warnCurrentBaseFallbackOnce(displayRepo string, number int, reason string, err error) {
	if c == nil {
		return
	}
	key := fmt.Sprintf("%s#%d", strings.ToLower(displayRepo), number)
	c.currentBaseFallbackWarnedMu.Lock()
	if c.currentBaseFallbackWarned == nil || len(c.currentBaseFallbackWarned) > 4096 {
		c.currentBaseFallbackWarned = map[string]struct{}{}
	}
	_, seen := c.currentBaseFallbackWarned[key]
	c.currentBaseFallbackWarned[key] = struct{}{}
	c.currentBaseFallbackWarnedMu.Unlock()
	args := []any{"repo", displayRepo, "pr", number, "reason", reason, "error", err, "opt_in_key", "auto_merge.require_current_base"}
	if seen {
		c.debug(currentBaseFallbackMessage, args...)
		return
	}
	c.warn(currentBaseFallbackMessage, args...)
}

// currentBaseGate enforces auto_merge.require_current_base
// (hivecommons/hive#13634). GitHub only reports mergeable_state "behind" when
// branch protection requires up-to-date branches, so a head that was green
// against an older base otherwise merges untested against everything landed
// since; a semantic conflict then breaks the base for every open PR. When the
// repo opts in, the head must contain the current base tip: if it does not,
// the branch is updated (a merge commit, no human commit rewritten) and the
// merge waits for CI on the new head. holdReason is returned instead when
// the caller may not update the branch this tick. pr is the PR payload the
// lane evaluated (fork head, dependency-bot branch); nil reads as a
// same-repo, non-bot head.
//
// A base that refused a direct merge as merge-queue-only is not updated
// (hivecommons/hive#14068): the hive cannot enqueue, so the PR never merges
// from here, and GitHub's merge queue tests base plus PR itself. Updating
// only moved the head off the review it was held on, so the PR waited for a
// fresh review each time the base moved (projectbluefin/finpilot#599). The
// gate lets the PR through instead, and the sweep holds it at
// merge-queue-required after the review gate.
//
// stop is false when the merge may proceed; otherwise the caller returns the
// event, reason and error as-is.
func (c *Engine) currentBaseGate(ctx context.Context, displayRepo, owner, repo string, number int, baseBranch, headSHA string, branchUpdateAllowed bool, holdReason string, pr *gh.PullRequest, admissionLane ...string) (AutoMergeSweepEvent, string, bool, error) {
	if combined, err := integrationCombinedBaseCheck(ctx, owner+"/"+repo, baseBranch, number, headSHA); combined {
		if err != nil {
			return AutoMergeSweepEvent{}, autoMergeReasonCurrentBaseCheck, true, err
		}
		return AutoMergeSweepEvent{}, "", false, nil
	}
	if reason := c.trainPRSentBackReason(owner, repo, number, headSHA); reason != "" {
		return AutoMergeSweepEvent{}, reason, true, nil
	}
	if !c.requireCurrentBaseFor(owner+"/"+repo) || c.gh == nil {
		return AutoMergeSweepEvent{}, "", false, nil
	}
	baseBranch = strings.TrimSpace(baseBranch)
	if baseBranch == "" || strings.TrimSpace(headSHA) == "" {
		return AutoMergeSweepEvent{}, autoMergeReasonCurrentBaseCheck, true, nil
	}
	stackLane := stageLaneSelf
	if len(admissionLane) > 0 {
		stackLane = admissionLane[0]
	}
	if reason := c.preparationOwnerHoldsSuccessor(ctx, owner, repo, baseBranch, number); reason != "" {
		// Asked before the stack gate, so a member proven in the stack waits too: merging
		// past a front that is green and reviewed on its refresh makes it stale again.
		return AutoMergeSweepEvent{}, reason, true, nil
	}
	if reason, handled, err := c.mergeTrainStackGate(ctx, owner, repo, baseBranch, number, headSHA, pr, stackLane, !branchUpdateAllowed); handled {
		// auto_merge.merge_train.stack (default off): a passed ref whose tree
		// is what this merge lands stands in for "the head contains the base
		// tip". Nothing is pushed to the pull request.
		return AutoMergeSweepEvent{}, reason, reason != "" || err != nil, err
	}
	cmp, _, err := c.gh.Repositories.CompareCommits(hgithub.WithRESTCaller(ctx, "hive:automerge_current_base"), owner, repo, baseBranch, headSHA, &gh.ListOptions{PerPage: 1})
	if err != nil {
		return AutoMergeSweepEvent{}, autoMergeReasonCurrentBaseCheck, true, err
	}
	if cmp.GetBehindBy() <= 0 {
		// Ownership serializes REFRESHES, never already-current ready work.
		// A fully gated successor may land while another head prepares.
		return AutoMergeSweepEvent{}, "", false, nil
	}
	if c.mergeQueueBaseHoldsRefresh(owner, repo, baseBranch) {
		c.debug("automerge head is behind a merge-queue-only base; not updating", "repo", displayRepo, "pr", number, "base", baseBranch, "behind_by", cmp.GetBehindBy())
		return AutoMergeSweepEvent{}, "", false, nil
	}
	if hold := c.trainPRHoldReason(owner, repo, number, ""); hold != "" {
		// A new head on a member voids its open train pull request
		// (hivecommons/hive#26761). Asked before admission, so the member
		// does not take the base's refresh slot.
		return AutoMergeSweepEvent{}, hold, true, nil
	}
	// GitHub refuses a behind head on a base that requires up-to-date
	// branches whatever the base move touched, so a changelog-only move
	// still needs the refresh there.
	if !c.githubRequiresCurrentBase(owner, repo, pr) && c.behindOnlyByChangelog(ctx, owner, repo, baseBranch, cmp) {
		// The release gate's CHANGELOG-only merges move the base without
		// changing anything CI tests. Refreshing for them re-runs every
		// workflow on the head and starves the preparation front, so the
		// head counts as current. Anything else still refreshes.
		c.info("automerge head treated as current", "repo", displayRepo, "pr", number, "base", baseBranch, "behind_by", cmp.GetBehindBy(), "reason", currentBaseChangelogOnlyReason)
		return AutoMergeSweepEvent{}, "", false, nil
	}
	if c.behindOnlyByDisjointBaseDelta(ctx, owner, repo, baseBranch, cmp, pr) {
		// auto_merge.merge_train.skip_disjoint_refresh (default off): the
		// base gained nothing in the files this head changes, so the head
		// merges as it was tested instead of paying a CI run for a refresh.
		c.info("automerge head treated as current", "repo", displayRepo, "pr", number, "base", baseBranch, "behind_by", cmp.GetBehindBy(), "reason", currentBaseDisjointOnlyReason)
		return AutoMergeSweepEvent{}, "", false, nil
	}
	if c.trainPRBypassCurrentBase(ctx, owner, repo, baseBranch, number) {
		// The train pull request (hivecommons/hive#26268) merges this
		// head onto the current base tip itself and tests the combined
		// tree, so a behind member of its batch needs no refresh: the
		// refresh would spend a CI run and a new head to prove the same
		// thing. Asked after the two rules above, so a head they call current
		// is not marked as one only a train pull request may land.
		c.info("automerge head treated as current", "repo", displayRepo, "pr", number, "base", baseBranch, "behind_by", cmp.GetBehindBy(), "reason", "train-pull-request")
		return AutoMergeSweepEvent{}, "", false, nil
	}
	if !branchUpdateAllowed {
		return AutoMergeSweepEvent{}, holdReason, true, nil
	}
	if !branchUpdateBudgetFrom(ctx).allows() {
		// Asked before admission, so a head the lane cannot update this
		// sweep does not take the base's preparation slot.
		return AutoMergeSweepEvent{}, autoMergeReasonBehindBudgetExhausted, true, nil
	}
	if c.leaveBaseSyncToDependencyBot(displayRepo, owner, repo, pr, "current-base") {
		// The bot keeps its own branch current, and a hive merge commit
		// would stop it doing so for good. The head holds as "behind" until
		// the bot rebases it when the repo is explicitly listed in
		// auto_merge.require_current_base, or when GitHub itself requires
		// up-to-date branches (mergeable_state "behind": GitHub would refuse
		// the merge, and Renovate rebases behind branches under that rule).
		// A repo gated only by the hive-wide default merges it as tested,
		// like a head the App may not write: no bot rebases a merely stale
		// branch there.
		if c.requireCurrentBaseStrictFor(owner+"/"+repo) || strings.EqualFold(pr.GetMergeableState(), "behind") {
			return AutoMergeSweepEvent{}, "behind", true, nil
		}
		c.warnCurrentBaseFallbackOnce(displayRepo, number, "dependency-bot-branch", nil)
		return AutoMergeSweepEvent{}, "", false, nil
	}
	lane := stageLaneSelf
	if len(admissionLane) > 0 {
		lane = admissionLane[0]
	}
	baseSHA := cmp.GetBaseCommit().GetSHA()
	if c.branchUpdateWorkflowRefused(owner, repo, number, headSHA, baseSHA) {
		// GitHub already refused this refresh for this head and base (the
		// base changed workflow files the App may not push). The head cannot
		// use the base's refresh slot, so it does not take it from the pull
		// requests that can (hivecommons/hive#26258); the lane answers with
		// the refusal, as it did after taking the slot.
		event, reason, err := c.updateBranchAndSkip(ctx, displayRepo, owner, repo, number, headSHA, baseSHA, currentBaseUpdateReason, pr)
		return event, reason, true, err
	}
	if reason, err := c.admitBasePreparation(ctx, owner, repo, baseBranch, number, headSHA, lane, false); reason != "" || err != nil {
		return AutoMergeSweepEvent{}, nonEmpty(reason, basePreparationPrefix+"state-unavailable"), true, err
	}
	if !c.branchUpdateWorkflowRefused(owner, repo, number, headSHA, baseSHA) {
		c.info("automerge head is behind the current base; updating before merge", "repo", displayRepo, "pr", number, "base", baseBranch, "behind_by", cmp.GetBehindBy())
	}
	event, reason, err := c.updateBranchAndSkip(ctx, displayRepo, owner, repo, number, headSHA, baseSHA, currentBaseUpdateReason, pr)
	reason = c.preparationFrontReason(owner, repo, baseBranch, number, reason)
	if currentBaseUpdateUnavailable(reason, err) && !c.requireCurrentBaseStrictFor(owner+"/"+repo) {
		// Gate inherited from the hive-wide default (#15335) on a head the App
		// may not write: parking it would turn every non-editable fork PR
		// into a stall a human has to clear, so keep the pre-gate behaviour
		// for this PR and say so once. Strict (explicitly listed) repos
		// still park.
		c.warnCurrentBaseFallbackOnce(displayRepo, number, reason, err)
		return AutoMergeSweepEvent{}, "", false, nil
	}
	return event, reason, true, err
}
