package github

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/dupsweep"
	"github.com/hivecommons/hive/pkg/prstatus"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Duplicate reasons reported in CreatePRResult.DuplicateReason.
const (
	// DuplicateReasonClosesIssue: an open PR already carries Closes/Fixes for
	// an issue this PR also closes.
	DuplicateReasonClosesIssue = "closes-issue"
	// DuplicateReasonOverlappingFiles: an open PR this hive's own App bot (or
	// another configured hive bot) opened edits an overlapping file set
	// (identical, or one set contained in the other).
	DuplicateReasonOverlappingFiles = "overlapping-files"
	// DuplicateReasonMergedFix: a merged PR on the same base already closed an
	// issue this PR also closes.
	DuplicateReasonMergedFix = "merged-fix"
	// DuplicateReasonSameIssueFiles: an open PR by a person references an
	// issue this PR also references (in any repository, closing keyword or
	// not) and already edits every file this PR edits.
	DuplicateReasonSameIssueFiles = "same-issue-files"
)

// duplicateGuardMarker tags the redirect comment so a retried request does not
// stack a second one on the same PR.
const duplicateGuardMarker = "<!-- hive:create-pr-duplicate-guard -->"

// maxMergedFixCandidates bounds how many recently closed PRs the merged-fix
// check reads.
const maxMergedFixCandidates = 50

// guardHeadSentinelNumber stands in for the not-yet-opened head PR when it is
// clustered with dupsweep, which drops members with Number <= 0. No real PR
// number reaches it.
const guardHeadSentinelNumber = math.MaxInt32

var closingRefRe = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s*:?\s+(?:https://github\.com/([\w.-]+/[\w.-]+)/issues/|([\w.-]+/[\w.-]+)#|#)(\d+)`)

// closingIssueRefs returns the issue numbers body closes in owner/repo via a
// GitHub closing keyword. References into other repositories are ignored, and
// so is anything inside a fenced block or an inline code span: a PR body that
// demonstrates "`Fixes #12`" closes nothing, and treating it as a closing
// target made CreatePR look up (and could link) #12 (hivecommons/hive#22664).
// Issue URLs stay supported, unlike stripClosingFalsePositiveText.
func closingIssueRefs(body, owner, repo string) map[int]bool {
	out := map[int]bool{}
	for _, m := range closingRefRe.FindAllStringSubmatch(stripMarkdownCode(body), -1) {
		target := m[1]
		if target == "" {
			target = m[2]
		}
		if target != "" && !strings.EqualFold(target, owner+"/"+repo) {
			continue
		}
		if n, err := strconv.Atoi(m[3]); err == nil {
			out[n] = true
		}
	}
	return out
}

func sharedIssue(a, b map[int]bool) (int, bool) {
	best := 0
	for n := range a {
		if b[n] && (best == 0 || n < best) {
			best = n
		}
	}
	return best, best != 0
}

// issueRefRe matches any issue reference, closing keyword or not: an issues
// URL, owner/repo#N, or a bare #N.
var issueRefRe = regexp.MustCompile(`(?im)(?:https://github\.com/([\w.-]+/[\w.-]+)/issues/|\b([\w.-]+/[\w.-]+)#|(?:^|[^\w&/#])#)(\d+)\b`)

// issueReferences returns every issue body references, as lower-case
// owner/repo#N keys; a bare #N is an issue of owner/repo.
func issueReferences(body, owner, repo string) map[string]bool {
	out := map[string]bool{}
	for _, m := range issueRefRe.FindAllStringSubmatch(body, -1) {
		target := m[1]
		if target == "" {
			target = m[2]
		}
		if target == "" {
			target = owner + "/" + repo
		}
		out[strings.ToLower(target)+"#"+m[3]] = true
	}
	return out
}

// sharedReference returns the lexically smallest key in both sets.
func sharedReference(a, b map[string]bool) (string, bool) {
	best := ""
	for k := range a {
		if b[k] && (best == "" || k < best) {
			best = k
		}
	}
	return best, best != ""
}

type duplicateFinding struct {
	pr     *gh.PullRequest
	reason string
	issue  int
	// ref is the shared issue reference for DuplicateReasonSameIssueFiles.
	ref string
}

// findDuplicatePR is the PR-side admission check CreatePR runs after the
// head-branch and identical-tree checks. It returns the first existing PR that
// makes opening this one redundant, or nil. Retryable lookup errors are
// returned for the caller to queue; a candidate whose evidence cannot be read
// definitively is skipped rather than blocking the PR.
//
// superseded lists the open PRs that would have refused this one but are
// exempt (supersedeExempt): the body declares `Supersedes #N` for them and
// they have been red for supersedeRedAge. The caller closes them once the new
// PR is open (hivecommons/hive#22013).
func (c *Client) findDuplicatePR(ctx context.Context, owner, repo, head, base, body string) (found *duplicateFinding, superseded []*gh.PullRequest, err error) {
	mine := closingIssueRefs(body, owner, repo)

	open, _, err := c.client.PullRequests.List(ctx, owner, repo, &gh.PullRequestListOptions{
		State:       "open",
		Base:        base,
		ListOptions: gh.ListOptions{PerPage: 100},
	})
	if err != nil {
		return nil, nil, err
	}

	hiveBots := c.hiveBotLogins()
	var candidates []*gh.PullRequest
	for _, pr := range open {
		if pr == nil || pr.GetHead().GetRef() == head {
			continue
		}
		// Somebody else's draft is not ready to take this work. The hive's own
		// draft is where the work already is: on a draft-first repository every
		// pull request it opens starts as one (hivecommons/hive#27696).
		if pr.GetDraft() && (!isHiveBotLogin(hiveBots, pr.GetUser().GetLogin()) || c.ownPRStopLabel(pr) != "") {
			continue
		}
		if n, ok := sharedIssue(mine, closingIssueRefs(pr.GetBody(), owner, repo)); ok {
			if c.supersedeExempt(ctx, owner, repo, pr, body, false) {
				superseded = append(superseded, pr)
				continue
			}
			return &duplicateFinding{pr: pr, reason: DuplicateReasonClosesIssue, issue: n}, nil, nil
		}
		candidates = append(candidates, pr)
	}

	f, more, err := c.findOverlappingBotPR(ctx, owner, repo, head, base, body, candidates)
	superseded = append(superseded, more...)
	if err != nil || f != nil {
		return f, nil, err
	}
	if f, err := c.findSameIssuePersonPR(ctx, owner, repo, head, base, body, candidates); err != nil || f != nil {
		return f, nil, err
	}

	if len(mine) == 0 {
		return nil, superseded, nil
	}
	closed, _, err := c.client.PullRequests.List(ctx, owner, repo, &gh.PullRequestListOptions{
		State:       "closed",
		Base:        base,
		Sort:        "updated",
		Direction:   "desc",
		ListOptions: gh.ListOptions{PerPage: maxMergedFixCandidates},
	})
	if err != nil {
		return nil, nil, err
	}
	for _, pr := range closed {
		if pr == nil || pr.MergedAt == nil {
			continue
		}
		n, ok := sharedIssue(mine, closingIssueRefs(pr.GetBody(), owner, repo))
		if !ok {
			continue
		}
		// A merged Closes #N closed N; if N is open again it was reopened
		// (incomplete fix or revert) and a follow-up PR is exactly what is
		// wanted, so only a still-closed issue counts as already fixed.
		issue, _, err := c.client.Issues.Get(ctx, owner, repo, n)
		if err != nil {
			return nil, nil, err
		}
		if issue.GetState() != "closed" {
			continue
		}
		return &duplicateFinding{pr: pr, reason: DuplicateReasonMergedFix, issue: n}, nil, nil
	}
	return nil, superseded, nil
}

// findOverlappingBotPR runs the dupsweep file-set clustering synchronously over
// head's changed files and each open hive-agent PR's. Overlap means identical
// sets or one set contained in the other (the #1434 ⊃ #1413 shape); a single
// shared path is not enough, because that is where the false positives live. An
// overlapping PR the body supersedes and that has been red long enough is
// returned in superseded instead of refusing the head.
//
// Only PRs this hive's agents opened count: the App bot's own login plus any
// github.additional_bot_logins (hiveBotLogins). The guard exists so two agents
// do not race each other on one change. Any other bot, such as Renovate,
// Dependabot or a custom-named dependency App (mergeraptor[bot] on
// projectbluefin), is not another agent: a one-line digest bump in a file a
// refactor also edits is contained in the refactor's file set, and treating
// it as the home for the refactor dropped the agent's work onto a PR nobody
// will continue (projectbluefin/server#637). A client with no hive bot login
// (PAT auth, nothing configured) has no agent PRs to recognise, so the check
// does not run.
//
// The hive's own PR on the same finding (its body references an issue the
// head's body also references) is a candidate even while it waits on a gate
// label the hive put there, such as the one that parks a question for the
// owner, and even as a draft: opening a second PR beside it would answer the
// question behind the owner's back (hivecommons/hive#27696).
func (c *Client) findOverlappingBotPR(ctx context.Context, owner, repo, head, base, body string, candidates []*gh.PullRequest) (found *duplicateFinding, superseded []*gh.PullRequest, err error) {
	hiveBots := c.hiveBotLogins()
	mine := issueReferences(body, owner, repo)
	var bots []*gh.PullRequest
	for _, pr := range candidates {
		login := pr.GetUser().GetLogin()
		// Hive-agent PRs are always candidates (the guard exists so two agents
		// do not race on one change). Any other bot joins them only when the
		// body carries a Supersedes claim at all: a head taking over a
		// dependency PR (hivecommons/hive#22013) must see its siblings and be
		// refused when it names the wrong one, while a plain head with no claim
		// never refuses over a dependency PR (projectbluefin/server#637).
		if !isHiveBotLogin(hiveBots, login) &&
			!(strings.HasSuffix(login, "[bot]") && supersedesRefRe.MatchString(body)) {
			continue
		}
		reason := c.unmergeableLabelReason(pr)
		sameFinding := false
		if isHiveBotLogin(hiveBots, login) {
			_, sameFinding = sharedReference(mine, issueReferences(pr.GetBody(), owner, repo))
		}
		if sameFinding && reason != "" {
			reason = c.ownPRStopLabel(pr)
		}
		if pr.GetDraft() && !sameFinding {
			continue
		}
		if reason != "" {
			c.logger.Info("duplicate guard: skipping held or stalled PR for the overlapping-files check",
				slog.String("repo", owner+"/"+repo), slog.Int("number", pr.GetNumber()), slog.String("reason", reason))
			continue
		}
		bots = append(bots, pr)
	}
	if len(bots) == 0 {
		return nil, nil, nil
	}
	cmp, _, err := c.client.Repositories.CompareCommits(ctx, owner, repo, base, head, &gh.ListOptions{PerPage: 300})
	if err != nil {
		return nil, nil, err
	}
	var headFiles []string
	for _, f := range cmp.Files {
		if f != nil {
			headFiles = append(headFiles, f.GetFilename())
		}
	}
	if len(headFiles) == 0 {
		return nil, nil, nil
	}
	headSet := map[string]bool{}
	for _, f := range headFiles {
		headSet[f] = true
	}

	for i, pr := range bots {
		if i >= maxDuplicateTreeCandidates {
			c.logger.Info("duplicate guard: candidate cap reached, remaining open PRs not inspected",
				slog.String("repo", owner+"/"+repo), slog.Int("inspected", i), slog.Int("open_prs", len(bots)))
			break
		}
		dirty := c.prIsDirty(ctx, owner, repo, pr.GetNumber())
		if dirty && !supersedesSameRepoPR(body, owner, repo, pr.GetNumber()) {
			c.logger.Info("duplicate guard: skipping PR with merge conflicts for the overlapping-files check",
				slog.String("repo", owner+"/"+repo), slog.Int("number", pr.GetNumber()))
			continue
		}
		fp, ok := c.prChangedFiles(ctx, owner, repo, pr)
		if !ok {
			continue
		}
		cluster := dupsweep.Find([]dupsweep.PR{
			{Repo: owner + "/" + repo, Number: pr.GetNumber(), Files: fp.files},
			{Repo: owner + "/" + repo, Number: guardHeadSentinelNumber, Files: headFiles},
		}, dupsweep.Options{})
		if len(cluster) > 0 || fileSetContained(headSet, fp.files) {
			if c.supersedeExempt(ctx, owner, repo, pr, body, dirty) {
				superseded = append(superseded, pr)
				continue
			}
			return &duplicateFinding{pr: pr, reason: DuplicateReasonOverlappingFiles}, nil, nil
		}
	}
	return nil, superseded, nil
}

// findSameIssuePersonPR returns an open PR by a person that already makes the
// change head would: it references an issue head's body also references, in
// any repository and with or without a closing keyword, and every file head
// changes is in its file set. The overlapping-files check deliberately ignores
// people's PRs, and the closes-issue check only sees same-repo closing
// keywords, so a person fixing a tracker filed in another repository ("Fixes
// the ocm-status-addon half of kubestellar/console#25376") was invisible to
// both and an agent opened the same change beside it
// (kubestellar/ocm-status-addon#203 next to #202, hivecommons/hive#22514).
// Requiring both signals keeps the false positives of either alone out: a
// shared epic reference over different files, or a shared file for a
// different reason, never refuses. Bots other than the hive's own are not
// people and stay out, as in findOverlappingBotPR.
func (c *Client) findSameIssuePersonPR(ctx context.Context, owner, repo, head, base, body string, candidates []*gh.PullRequest) (*duplicateFinding, error) {
	mine := issueReferences(body, owner, repo)
	if len(mine) == 0 {
		return nil, nil
	}
	hiveBots := c.hiveBotLogins()
	var headFiles []string
	loaded, inspected := false, 0
	for _, pr := range candidates {
		login := pr.GetUser().GetLogin()
		if login == "" || isHiveBotLogin(hiveBots, login) || strings.HasSuffix(login, "[bot]") {
			continue
		}
		ref, ok := sharedReference(mine, issueReferences(pr.GetBody(), owner, repo))
		if !ok {
			continue
		}
		if inspected >= maxDuplicateTreeCandidates {
			break
		}
		inspected++
		if !loaded {
			cmp, _, err := c.client.Repositories.CompareCommits(ctx, owner, repo, base, head, &gh.ListOptions{PerPage: 300})
			if err != nil {
				return nil, err
			}
			for _, f := range cmp.Files {
				if f != nil && f.GetFilename() != "" {
					headFiles = append(headFiles, f.GetFilename())
				}
			}
			loaded = true
		}
		if len(headFiles) == 0 {
			return nil, nil
		}
		fp, ok := c.prChangedFiles(ctx, owner, repo, pr)
		if !ok {
			continue
		}
		theirs := map[string]bool{}
		for _, f := range fp.files {
			theirs[f] = true
		}
		covered := true
		for _, f := range headFiles {
			if !theirs[f] {
				covered = false
				break
			}
		}
		if covered {
			return &duplicateFinding{pr: pr, reason: DuplicateReasonSameIssueFiles, ref: ref}, nil
		}
	}
	return nil, nil
}

// supersedeRedAge is how long an open App-bot PR must have been red before a
// new PR that declares `Supersedes #N` for it may open over it and close it
// (hivecommons/hive#22013: Dependabot's docs#795 was red and structurally
// unmergeable, the guard refused the fix PR, and a person had to open #812).
const supersedeRedAge = 24 * time.Hour

// supersedesRefRe matches a `Supersedes` statement naming one PR: `#N`,
// `owner/repo#N` or a pull URL.
var supersedesRefRe = regexp.MustCompile(`(?i)\bsupersedes\b:?\s+(?:https://github\.com/([\w.-]+/[\w.-]+)/pull/|([\w.-]+/[\w.-]+)#|#)(\d+)`)

// supersedesSameRepoPR reports whether body declares `Supersedes #number`
// for a PR of owner/repo. A reference into another repository never counts.
func supersedesSameRepoPR(body, owner, repo string, number int) bool {
	if number <= 0 {
		return false
	}
	for _, m := range supersedesRefRe.FindAllStringSubmatch(body, -1) {
		target := m[1]
		if target == "" {
			target = m[2]
		}
		if target != "" && !strings.EqualFold(target, owner+"/"+repo) {
			continue
		}
		if n, err := strconv.Atoi(m[3]); err == nil && n == number {
			return true
		}
	}
	return false
}

// supersedeExempt reports whether pr, which would otherwise refuse the new
// PR, is exempt because the new PR's body declares `Supersedes #<pr>` and pr
// is a broken App-bot PR: held-labelled PRs never qualify, the
// governor.auto_close_superseded switch must be on, and pr must have
// conflicted with its base (dirty) or had a red check on its current head for
// at least supersedeRedAge. A green, pending or recently-red PR is not exempt,
// and neither is one whose CI cannot be read.
func (c *Client) supersedeExempt(ctx context.Context, owner, repo string, pr *gh.PullRequest, body string, dirty bool) bool {
	if pr == nil || !strings.HasSuffix(pr.GetUser().GetLogin(), "[bot]") ||
		!supersedesSameRepoPR(body, owner, repo, pr.GetNumber()) || c.unmergeableLabelReason(pr) != "" {
		return false
	}
	if enabled, _ := c.supersededAutoClosePolicyFor(owner + "/" + repo); !enabled {
		return false
	}
	if !dirty {
		dirty = c.prIsDirty(ctx, owner, repo, pr.GetNumber())
	}
	if dirty && c.conflictAtLeast(ctx, owner, repo, pr, supersedeRedAge) {
		return true
	}
	since, ok := c.prRedSince(ctx, owner, repo, pr)
	return ok && time.Since(since) >= supersedeRedAge
}

// conflictAtLeast reports whether pr's merge conflict has provably lasted at
// least age. GitHub does not date a conflict, but mergeability depends only on
// the PR's head and its base branch tip, so when neither has moved within age
// the conflict is at least that old. A head or base that cannot be read or
// dated counts as recent.
func (c *Client) conflictAtLeast(ctx context.Context, owner, repo string, pr *gh.PullRequest, age time.Duration) bool {
	headSHA, base := pr.GetHead().GetSHA(), pr.GetBase().GetRef()
	if headSHA == "" || base == "" {
		return false
	}
	ref, _, err := c.client.Git.GetRef(ctx, owner, repo, "heads/"+base)
	if err != nil || ref.GetObject().GetSHA() == "" {
		return false
	}
	for _, sha := range []string{headSHA, ref.GetObject().GetSHA()} {
		commit, _, err := c.client.Git.GetCommit(ctx, owner, repo, sha)
		if err != nil {
			c.logger.Info("duplicate guard: could not date commit, treating supersede target's conflict as recent",
				slog.String("repo", owner+"/"+repo), slog.Int("number", pr.GetNumber()), slog.String("error", err.Error()))
			return false
		}
		t := commit.GetCommitter().GetDate().Time
		if t.IsZero() || time.Since(t) < age {
			return false
		}
	}
	return true
}

// prRedSince returns when pr's current head first went red: the earliest
// completion of a failing latest check run, or the earliest failing commit
// status. ok is false when nothing on the head is red or the reads fail.
func (c *Client) prRedSince(ctx context.Context, owner, repo string, pr *gh.PullRequest) (since time.Time, ok bool) {
	sha := pr.GetHead().GetSHA()
	if sha == "" {
		return time.Time{}, false
	}
	note := func(t time.Time) {
		if !t.IsZero() && (since.IsZero() || t.Before(since)) {
			since = t
		}
	}
	var runs []*gh.CheckRun
	opts := &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for {
		page, resp, err := c.client.Checks.ListCheckRunsForRef(ctx, owner, repo, sha, opts)
		if err != nil {
			c.logger.Info("duplicate guard: could not read check runs, treating supersede target as not red",
				slog.String("repo", owner+"/"+repo), slog.Int("number", pr.GetNumber()), slog.String("error", err.Error()))
			return time.Time{}, false
		}
		if page != nil {
			runs = append(runs, page.CheckRuns...)
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	for _, cr := range latestCheckRunsByNameAndApp(runs) {
		name := cr.GetName()
		if name == "" || isMetaCheck(name) || isIgnorableCICheck(name) {
			continue
		}
		if cr.GetStatus() == "completed" && checkConclusionIsRed(cr.GetConclusion()) {
			note(cr.GetCompletedAt().Time)
		}
	}
	if combined, _, err := c.client.Repositories.GetCombinedStatus(ctx, owner, repo, sha, &gh.ListOptions{PerPage: 100}); err == nil && combined != nil {
		for _, st := range combined.Statuses {
			if s := st.GetState(); s == "failure" || s == "error" {
				t := st.GetCreatedAt().Time
				if t.IsZero() {
					t = st.GetUpdatedAt().Time
				}
				note(t)
			}
		}
	}
	return since, !since.IsZero()
}

// closeSupersededAtCreate closes each PR the newly opened PR superseded
// past the duplicate guard: the supersession notice naming the new PR, the
// superseded label, close (the branch is kept so it can be reopened), and the
// stage engine told. Best-effort: the new PR is already open, so a failure is
// logged and the supersession sweep can still pick the PR up later.
func (c *Client) closeSupersededAtCreate(ctx context.Context, owner, repo string, newPR *gh.PullRequest, superseded []*gh.PullRequest) {
	for _, old := range superseded {
		number := old.GetNumber()
		body := fmt.Sprintf("%s\nSuperseded by #%d, which declares `Supersedes #%d`. This PR has been red for at least 24h or conflicts with its base, "+
			"so the hive closed it when the superseding PR opened. The branch is kept; reopen if that's wrong.",
			supersessionSweepMarker, newPR.GetNumber(), number)
		if _, err := c.ensureSupersessionComment(ctx, owner, repo, number, body); err != nil {
			c.logger.Warn("duplicate guard: could not post the superseded notice, leaving the PR open",
				slog.String("repo", owner+"/"+repo), slog.Int("number", number), slog.String("error", err.Error()))
			continue
		}
		if err := c.labelAndCloseSupersededPR(ctx, owner, repo, number); err != nil {
			c.logger.Warn("duplicate guard: could not close the superseded PR",
				slog.String("repo", owner+"/"+repo), slog.Int("number", number), slog.String("error", err.Error()))
			continue
		}
		if sink := c.StageFacts(); sink != nil {
			if err := sink.Closed(ctx, c.PRStageRef(owner+"/"+repo, number)); err != nil {
				c.logger.Warn("duplicate guard: stage close deferred to next sweep",
					slog.String("repo", owner+"/"+repo), slog.Int("number", number), slog.String("error", err.Error()))
			}
		}
		c.logger.Info("duplicate guard: closed red PR superseded by the new PR",
			slog.String("repo", owner+"/"+repo), slog.Int("number", number), slog.Int("superseded_by", newPR.GetNumber()))
	}
}

// unmergeableLabelReason returns the label that marks pr as not the place to
// continue new work, or "" when none is present. The hold class is the hive's
// canonical one (c.isHeld: HoldLabels plus operator-configured hold labels),
// so a PR the automerge sweep skips is skipped here too; do-not-merge,
// hive-pause/*, stage/stalled and needs-rebase are matched explicitly. Labels
// are carried by the list-pulls payload, so this runs before any per-PR fetch.
func (c *Client) unmergeableLabelReason(pr *gh.PullRequest) string {
	for _, l := range pr.Labels {
		if name := l.GetName(); c.isUnmergeableLabel(name) {
			return name
		}
	}
	return ""
}

func (c *Client) isUnmergeableLabel(name string) bool {
	lower := strings.ToLower(name)
	return lower == stagelabels.DoNotMergeLabel || strings.HasPrefix(lower, "hive-pause/") ||
		lower == "stage/stalled" || lower == "needs-rebase" || c.isHeld([]string{name})
}

// ownPRStopLabel returns the label that says the hive's own pr is not the
// place to go on with its finding, or "". It is unmergeableLabelReason without
// the labels that only say the pull request is not finished: the hive's own
// gate labels and the mirror of the draft bit. A person's hold, any other
// never-merge label and a stalled pull request still stop it.
func (c *Client) ownPRStopLabel(pr *gh.PullRequest) string {
	for _, l := range pr.Labels {
		name := l.GetName()
		if IsHiveGateLabel(name) || strings.EqualFold(strings.TrimSpace(name), wipMirrorLabel) {
			continue
		}
		if IsNeverMergeLabel(name) || c.isUnmergeableLabel(name) {
			return name
		}
	}
	return ""
}

// prIsDirty reports whether the PR has merge conflicts. mergeable_state is only
// present on the single-PR GET, never in list responses, so it is fetched here
// for the capped set of candidates. Fetch errors and the transient "unknown"
// state are not treated as dirty.
func (c *Client) prIsDirty(ctx context.Context, owner, repo string, number int) bool {
	full, _, err := c.client.PullRequests.Get(ctx, owner, repo, number)
	if err != nil {
		c.logger.Info("duplicate guard: could not read mergeable state, treating PR as mergeable",
			slog.String("repo", owner+"/"+repo), slog.Int("number", number), slog.String("error", err.Error()))
		return false
	}
	return strings.EqualFold(full.GetMergeableState(), "dirty")
}

// fileSetContained reports whether either set contains the other entirely.
func fileSetContained(headSet map[string]bool, other []string) bool {
	if len(other) == 0 {
		return false
	}
	otherSet := map[string]bool{}
	inHead := 0
	for _, f := range other {
		otherSet[f] = true
		if headSet[f] {
			inHead++
		}
	}
	if inHead == len(otherSet) {
		return true
	}
	for f := range headSet {
		if !otherSet[f] {
			return false
		}
	}
	return true
}

func duplicateGuardComment(f *duplicateFinding, head string) string {
	var why string
	switch f.reason {
	case DuplicateReasonClosesIssue:
		why = fmt.Sprintf("this PR already closes #%d", f.issue)
	case DuplicateReasonMergedFix:
		why = fmt.Sprintf("this merged PR already closed #%d", f.issue)
	case DuplicateReasonSameIssueFiles:
		why = fmt.Sprintf("this PR already edits the same files for %s", f.ref)
	default:
		why = "this PR edits an overlapping set of files"
	}
	msg := fmt.Sprintf("%s\nAnother agent tried to open a PR from `%s`, but %s. No second PR was opened; "+
		"please continue here, or rebase the new work onto this branch.", duplicateGuardMarker, head, why)
	if f.reason == DuplicateReasonMergedFix {
		return msg
	}
	return msg + fmt.Sprintf("\n\nThe branch is still on the remote as a ready-to-apply draft. To take it onto this PR's branch: "+
		"`git fetch origin %s && git merge --no-edit FETCH_HEAD`, then push. A push-capable agent can do the same.", head)
}

// redirectToExistingPR posts the redirect comment on the existing PR, once.
// Best-effort: the refusal is the enforcement, the comment is courtesy. In
// quiet notification mode it is a section of the PR's hive status comment,
// edited in place, so a retried request or a second agent never emails the
// watchers again.
func (c *Client) redirectToExistingPR(ctx context.Context, owner, repo, head string, f *duplicateFinding) {
	if f.reason == DuplicateReasonMergedFix {
		return
	}
	RecordDraftFix(owner+"/"+repo, f.pr.GetNumber(), head)
	if c.notificationsQuiet() {
		if _, err := c.UpsertPRStatusSection(ctx, owner+"/"+repo, f.pr.GetNumber(), prstatus.KeyDuplicateGuard, duplicateGuardComment(f, head)); err != nil {
			c.logger.Warn("duplicate guard: could not record the redirect in the status comment",
				slog.String("repo", repo), slog.Int("number", f.pr.GetNumber()), slog.String("error", err.Error()))
		}
		return
	}
	comments, _, err := c.client.Issues.ListComments(ctx, owner, repo, f.pr.GetNumber(), &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}})
	if err != nil {
		c.logger.Warn("duplicate guard: could not read comments on the existing PR, skipping redirect comment",
			slog.String("repo", repo), slog.Int("number", f.pr.GetNumber()), slog.String("error", err.Error()))
		return
	}
	for _, cm := range comments {
		if strings.Contains(cm.GetBody(), duplicateGuardMarker) && strings.Contains(cm.GetBody(), "`"+head+"`") {
			return
		}
	}
	if err := c.CreateIssueComment(ctx, owner+"/"+repo, f.pr.GetNumber(), duplicateGuardComment(f, head)); err != nil {
		c.logger.Warn("duplicate guard: could not post the redirect comment",
			slog.String("repo", repo), slog.Int("number", f.pr.GetNumber()), slog.String("error", err.Error()))
	}
}

// duplicateGuardIssueNote is the note left on an issue whose agent's PR the
// overlapping-files check refused. It names the branch, so the work can be
// found, and the PR that blocked it.
func duplicateGuardIssueNote(agent, head string, blocking int) string {
	who := "A hive agent"
	if agent = strings.TrimSpace(agent); agent != "" {
		who = "Hive agent `" + agent + "`"
	}
	return fmt.Sprintf("%s\n%s pushed work for this issue on branch `%s`, but no pull request was opened for it: "+
		"open PR #%d, from another hive agent, edits an overlapping set of files. The branch is still on the remote. "+
		"Continue the work on #%d, or request the PR again once #%d has merged or closed.",
		duplicateGuardMarker, who, head, blocking, blocking, blocking)
}

// noteDuplicateGuardOnIssues tells the issues a refused PR request was for
// that the agent's branch did not become a PR, and why. The redirect on the
// blocking PR (redirectToExistingPR) reaches that PR's watchers; this note
// reaches the people following the blocked work. Only the overlapping-files
// refusal needs it: the blocking PR shares files with the request, not
// issues, so nothing on the issue would otherwise say the work stalled.
//
// Best-effort like the redirect: the refusal is the enforcement. Each write
// consults the write-back gate first; with the attention pilot on the note
// is a section of the issue's status card, otherwise one marked comment per
// head, never stacked on a retry.
func (c *Client) noteDuplicateGuardOnIssues(ctx context.Context, req PRRequest, blocking int, issues []int) {
	for _, n := range issues {
		if n <= 0 || n == blocking {
			continue
		}
		body := duplicateGuardIssueNote(req.Agent, req.Head, blocking)
		item, err := c.WritebackItemForNumber(ctx, req.Repo, n)
		if err != nil {
			c.logger.Warn("duplicate guard: could not read the blocked issue, skipping its note",
				slog.String("repo", req.Repo), slog.Int("issue", n), slog.String("error", err.Error()))
			continue
		}
		if d := c.WritebackAllowed(req.Repo, item, writeback.KindDuplicateFixNotice, body); !d.Allowed {
			c.logger.Info("duplicate guard: write-back policy withheld the note on the blocked issue",
				slog.String("repo", req.Repo), slog.Int("issue", n), slog.String("reason", d.Reason))
			continue
		}
		_, err = c.PostIssueNote(ctx, req.Repo, n, prstatus.KeyDuplicateGuard, body, func(ctx context.Context) error {
			owner, name := c.splitRepo(req.Repo)
			comments, err := c.listIssueComments(ctx, owner, name, n)
			if err != nil {
				return err
			}
			for _, cm := range comments {
				if strings.Contains(cm.GetBody(), duplicateGuardMarker) && strings.Contains(cm.GetBody(), "`"+req.Head+"`") {
					return nil
				}
			}
			return c.CreateIssueComment(ctx, req.Repo, n, body) // writeback:gated — WritebackAllowed consulted above
		})
		if err != nil {
			c.logger.Warn("duplicate guard: could not leave the note on the blocked issue",
				slog.String("repo", req.Repo), slog.Int("issue", n), slog.String("error", err.Error()))
		}
	}
}
