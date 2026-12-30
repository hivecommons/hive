package github

import (
	"context"
	"regexp"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/holdguard"
	"github.com/hivecommons/hive/pkg/review"
)

// githubWebFlowLogin is the committer GitHub stamps on a commit it makes
// server-side: update-branch, the merges API, createCommitOnBranch. A commit
// pushed with git names whoever pushed it instead.
const githubWebFlowLogin = "web-flow"

// githubCompareStatusDiverged is GitHub's compare status when the base is not
// an ancestor of the head: the reviewed head was rebased or force re-pushed,
// so its commits are no longer on the new head's history. That is the shape a
// same-patch carry has to prove, and the only one worth the extra compares.
const githubCompareStatusDiverged = "diverged"

// ReviewDeltaDiff fetches the compare between a PR's previously reviewed head
// and its current head for the review planner's delta re-review
// (review.delta_rereview). Both are immutable SHAs, so the answer cannot
// describe a newer push. One page of files is read: GitHub caps a compare's
// file list at githubCompareFileLimit per page, and a delta that large is not
// a candidate for the trivial skip anyway, so a full page is reported as
// unknown rather than paged. Any failure is also unknown, never an error: the
// planner then sends the delta instruction without a file list.
//
// When the commits on the first-parent path from the new head back to the
// reviewed head are all the hive's own merges of the base
// (reviewBaseSyncParents), it also reads the PR's own files and the
// base's side of the merge, so the planner can carry an approve across the
// hive's update-branch (DeltaDiff.BaseSync,
// projectbluefin/fsdk-containers#482). That is two more compares, only for
// such a head. baseRef is the branch the PR targets; "" skips that step.
func (c *Client) ReviewDeltaDiff(ctx context.Context, repo, baseRef, previousHead, head string) review.DeltaDiff {
	out := review.DeltaDiff{PreviousHead: strings.TrimSpace(previousHead)}
	head = strings.TrimSpace(head)
	if c == nil || c.client == nil || out.PreviousHead == "" || head == "" || review.SameHeadSHA(out.PreviousHead, head) {
		return out
	}
	owner, name := c.splitRepo(strings.TrimSpace(repo))
	restCtx := WithRESTCaller(ctx, "hive:review_delta")
	comparison, allCommits, ok := c.reviewCompare(restCtx, owner, name, out.PreviousHead, head, githubCompareFileLimit)
	if !ok || !allCommits {
		return out
	}
	out.Known = true
	for _, f := range comparison.Files {
		// PreviousFilename is set for a rename or a copy: the delta changed
		// that path too, and the planner's docs-only proof must see it.
		out.Files = append(out.Files, review.DeltaFile{Path: f.GetFilename(), PreviousPath: f.GetPreviousFilename(), Additions: f.GetAdditions(), Deletions: f.GetDeletions()})
	}
	baseRef = strings.TrimSpace(baseRef)
	if len(out.Files) == 0 || baseRef == "" {
		return out
	}
	// The head may have moved by a rebase or a force re-push that leaves the
	// PR's own three-dot diff against the base identical, in which case the
	// compare from the previous head is large (every rewritten commit) but
	// the change the reviewers judged did not move. GitHub reports that shape
	// as "diverged": the reviewed head is no longer an ancestor of the new one.
	// Only then is the two-compare proof worth its API cost; an ordinary
	// incremental push ("ahead") keeps the cheap delta path. Set SamePRPatch
	// only when the proof is file-for-file and the base's own movement touched
	// no dependency, Docker, deploy or CI path
	// (reviewSamePRPatchAcrossBaseMove).
	if strings.EqualFold(comparison.GetStatus(), githubCompareStatusDiverged) {
		if same, baseFiles, definite := reviewSamePRPatchAcrossBaseMove(restCtx, c.client.Repositories, owner, name, baseRef, out.PreviousHead, head); definite && same {
			out.SamePRPatch = true
			out.BaseDeltaFiles = baseFiles
			return out
		}
	}
	// A compare that is not a proven base-sync never carries a verdict, but
	// when it holds a merge, whoever pushed it, the PR's own files are still
	// read so the delta prompt can keep the base's files out of the review
	// (hivecommons/hive#25781, hivecommons/hive#28244).
	notBaseSync := func() review.DeltaDiff {
		if compareHasMerge(comparison) {
			c.readMergeOwnFiles(restCtx, owner, name, baseRef, head, &out)
		}
		return out
	}
	baseParents, ok := reviewBaseSyncParents(comparison, out.PreviousHead, head, c.AppBotLogin())
	if !ok {
		return notBaseSync()
	}
	merged := baseParents[len(baseParents)-1]
	// The PR's own files, and the proof the last merged parent is on the
	// base: the base branch's merge base with the head is that parent exactly
	// when the base contains it (it is an ancestor of the head, and the head
	// holds no newer base commit). Three-dot, like the PR's Files tab. The
	// file list is complete on the first page whatever the commit paging, so
	// one commit per page is enough.
	prSide, _, ok := c.reviewCompare(restCtx, owner, name, baseRef, head, 1)
	if !ok || !review.SameHeadSHA(prSide.GetMergeBaseCommit().GetSHA(), merged) {
		return notBaseSync()
	}
	// The base's side: what it changed since the reviewed head's merge base.
	// Earlier merged parents (more than one hive merge since the review) must
	// be among its commits, i.e. on the base below the last one, so only
	// then is the commit list read in full.
	earlier := baseParents[:len(baseParents)-1]
	perPage := 1
	if len(earlier) > 0 {
		perPage = githubCompareFileLimit
	}
	baseSide, baseAll, ok := c.reviewCompare(restCtx, owner, name, out.PreviousHead, merged, perPage)
	if !ok || (len(earlier) > 0 && !(baseAll && compareHasCommits(baseSide, earlier))) {
		return notBaseSync()
	}
	out.BaseSync = true
	out.PRFiles = compareFilePaths(prSide)
	out.BaseFiles = compareFilePaths(baseSide)
	return out
}

// reviewBaseSyncParents reports whether head is previousHead plus nothing but
// merges of the base the hive App asked GitHub for, and returns each merge's
// second (base) parent, oldest first. It walks first parents from head back to
// previousHead, and each commit on that path must be a two-parent merge
// (holdguard.IsHygieneMerge, the shape the hold guard already adopts as
// hygiene, hivecommons/hive#14535), authored by the App and committed by GitHub
// itself (web-flow): update-branch and the merges API make exactly that, and
// refuse a conflicting merge rather than resolve it. A merge pushed with git,
// by a person, another bot or an agent (agents may commit under the App-linked
// identity, hivecommons/hive#9478), names its pusher as committer and never
// counts. The compare also lists the base's own commits, which each merge
// brought in; they are off that path and need no check here, because every one
// is an ancestor of a returned parent (hivecommons/hive#27234). Proving
// that the base parents are on the base is the caller's job.
func reviewBaseSyncParents(comparison *gh.CommitsComparison, previousHead, head, appLogin string) ([]string, bool) {
	appLogin = strings.TrimSpace(appLogin)
	if comparison == nil || appLogin == "" || len(comparison.Commits) == 0 || comparison.GetTotalCommits() != len(comparison.Commits) {
		return nil, false
	}
	commits := make(map[string]*gh.RepositoryCommit, len(comparison.Commits))
	for _, rc := range comparison.Commits {
		commits[rc.GetSHA()] = rc
	}
	// GitHub lists the head last.
	sha := comparison.Commits[len(comparison.Commits)-1].GetSHA()
	if !review.SameHeadSHA(sha, head) {
		return nil, false
	}
	var parents []string
	// The reviewed head may be recorded abbreviated (review.SameHeadSHA); the
	// merge names it in full.
	for !review.SameHeadSHA(sha, previousHead) {
		rc := commits[sha]
		if rc == nil || !strings.EqualFold(rc.GetAuthor().GetLogin(), appLogin) || rc.GetCommitter().GetLogin() != githubWebFlowLogin || len(rc.Parents) == 0 {
			return nil, false
		}
		delete(commits, sha) // each commit once, so the walk always ends
		commit := holdguard.Commit{SHA: sha}
		for _, p := range rc.Parents {
			commit.Parents = append(commit.Parents, p.GetSHA())
		}
		baseParent := ""
		record := func(s string) bool {
			baseParent = s
			return true
		}
		// requestedHead is the merge's own first parent, so holdguard's
		// linkage check is vacuous here: the walk itself proves the chain by
		// following first parents from the verified head. IsHygieneMerge is
		// still load-bearing for the two-parent merge shape and for handing
		// out the base parent through record.
		if !holdguard.IsHygieneMerge(commit, commit.Parents[0], record) {
			return nil, false
		}
		parents = append([]string{baseParent}, parents...)
		sha = commit.Parents[0]
	}
	return parents, len(parents) > 0
}

// reviewCompare is one compare page whose file list is complete: GitHub
// returns every changed file on the first page, up to githubCompareFileLimit,
// so a full list there is reported as unknown (ok false). allCommits is true
// when that page also holds every commit of the comparison.
func (c *Client) reviewCompare(ctx context.Context, owner, name, base, head string, perPage int) (comparison *gh.CommitsComparison, allCommits, ok bool) {
	comparison, resp, err := c.client.Repositories.CompareCommits(ctx, owner, name, base, head, &gh.ListOptions{PerPage: perPage})
	if err != nil || comparison == nil || len(comparison.Files) >= githubCompareFileLimit {
		return nil, false, false
	}
	allCommits = (resp == nil || resp.NextPage == 0) && comparison.GetTotalCommits() <= len(comparison.Commits)
	return comparison, allCommits, true
}

func compareFilePaths(comparison *gh.CommitsComparison) []string {
	paths := make([]string, 0, len(comparison.Files))
	for _, f := range comparison.Files {
		if p := strings.TrimSpace(f.GetFilename()); p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

// compareHasMerge reports whether comparison holds a merge commit.
func compareHasMerge(comparison *gh.CommitsComparison) bool {
	for _, rc := range comparison.Commits {
		if len(rc.Parents) >= 2 {
			return true
		}
	}
	return false
}

// readMergeOwnFiles reads the PR's own changed paths at head, and the ones it
// changed at previousHead (out.PreviousHead) and no longer does: a push that
// merges the base can also put one of the PR's files back to the base's
// content, and that file is still the PR's doing. Both are three-dot from the
// base, like the PR's Files tab. Either read failing leaves out untouched, so
// the whole compare stays in review scope.
func (c *Client) readMergeOwnFiles(ctx context.Context, owner, name, baseRef, head string, out *review.DeltaDiff) {
	now, _, ok := c.reviewCompare(ctx, owner, name, baseRef, head, 1)
	if !ok {
		return
	}
	before, _, ok := c.reviewCompare(ctx, owner, name, baseRef, out.PreviousHead, 1)
	if !ok {
		return
	}
	out.MergeOwnFiles = compareBothPaths(now)
	own := map[string]bool{}
	for _, p := range out.MergeOwnFiles {
		own[p] = true
	}
	for _, p := range compareBothPaths(before) {
		if !own[p] {
			out.MergeDroppedFiles = append(out.MergeDroppedFiles, p)
		}
	}
	out.MergeOwnFilesKnown = true
}

// compareBothPaths is compareFilePaths plus the old path of each rename or
// copy: the PR's change touches both.
func compareBothPaths(comparison *gh.CommitsComparison) []string {
	paths := compareFilePaths(comparison)
	for _, f := range comparison.Files {
		if p := strings.TrimSpace(f.GetPreviousFilename()); p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

// compareHasCommits reports whether every sha is among the compare's commits.
func compareHasCommits(comparison *gh.CommitsComparison, shas []string) bool {
	have := map[string]bool{}
	for _, rc := range comparison.Commits {
		have[rc.GetSHA()] = true
	}
	for _, sha := range shas {
		if !have[sha] {
			return false
		}
	}
	return true
}

// baseDeltaRestrictedRE is the refresh-only head contract's SENSITIVE path
// policy (`.github/scripts/refresh-only-head.sh`, DELTA_POLICY=deny): a base
// delta over any of these can change what a diff means - a dependency
// manifest or lock file, a Dockerfile or .dockerignore, FOSSA config, the
// deploy tree, CI workflows, actions and the refresh-only script itself - so
// it is never carried across. It is the same list on purpose: a carry must
// not have a second, weaker notion of which base changes are safe. The two
// copies are pinned together by
// TestBaseDeltaRestrictedMatchesRefreshOnlyScript, so an edit to the script's
// SENSITIVE regex fails CI until this one carries it.
var baseDeltaRestrictedRE = regexp.MustCompile(`(^|/)(go\.mod|go\.sum|go\.work|go\.work\.sum|package[^/]*\.json|npm-shrinkwrap\.json|yarn\.lock|pnpm-lock\.yaml|requirements[^/]*|pyproject\.toml|poetry\.lock|Cargo\.[^/]*|\.fossa\.ya?ml|\.dockerignore)$|(^|/)[^/]*[Dd]ockerfile[^/]*$|^src/deploy/|^\.github/workflows/|^\.github/actions/|^\.github/scripts/refresh-only-head\.sh$`)

// baseDeltaRestrictedPath reports whether path is one the refresh-only head
// contract refuses to carry a base delta over.
func baseDeltaRestrictedPath(path string) bool {
	return baseDeltaRestrictedRE.MatchString(strings.TrimSpace(path))
}

// reviewSamePRPatchAcrossBaseMove proves that previousHead and head carry the
// same PR patch against baseRef: the three-dot diff baseRef...previousHead and
// baseRef...head touch the same files the same way (sameChangedFiles, which
// tolerates only hunk line numbers moving outside .github/). The base's own
// movement between the two merge-bases is then read; same is true only when
// its changed paths pass the refresh-only contract's restriction, so a base
// change to a dependency, Docker, deploy or CI path makes the head new.
//
// baseFiles are the base's changed paths (empty when the base did not move),
// for the carry record. definite is false when a compare failed or reached
// GitHub's file cap: an unproven answer is never a carry.
func reviewSamePRPatchAcrossBaseMove(ctx context.Context, api BaseRefreshRepos, owner, repo, baseRef, previousHead, head string) (same bool, baseFiles []string, definite bool) {
	baseRef, previousHead, head = strings.TrimSpace(baseRef), strings.TrimSpace(previousHead), strings.TrimSpace(head)
	if api == nil || baseRef == "" || previousHead == "" || head == "" || review.SameHeadSHA(previousHead, head) {
		return false, nil, true
	}
	oldCmp, oldFiles, err := compareAllFiles(ctx, api, owner, repo, baseRef, previousHead)
	if err != nil || oldCmp == nil {
		return false, nil, false
	}
	newCmp, newFiles, err := compareAllFiles(ctx, api, owner, repo, baseRef, head)
	if err != nil || newCmp == nil {
		return false, nil, false
	}
	if !sameChangedFiles(oldFiles, newFiles) {
		return false, nil, true
	}
	oldBase := strings.TrimSpace(oldCmp.GetMergeBaseCommit().GetSHA())
	newBase := strings.TrimSpace(newCmp.GetMergeBaseCommit().GetSHA())
	if oldBase == "" || newBase == "" {
		return false, nil, false
	}
	if oldBase == newBase {
		return true, nil, true
	}
	_, moved, err := compareAllFiles(ctx, api, owner, repo, oldBase, newBase)
	if err != nil {
		return false, nil, false
	}
	for _, f := range moved {
		if f == nil {
			continue
		}
		p := strings.TrimSpace(f.GetFilename())
		if p == "" {
			continue
		}
		if baseDeltaRestrictedPath(p) {
			return false, baseFiles, true
		}
		baseFiles = append(baseFiles, p)
	}
	return true, baseFiles, true
}
