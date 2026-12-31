package automerge

// Human-stage routing (hivecommons/hive#12528). When a lane's opinion is
// "a human must act" the engine gathers what the lane did not evaluate —
// the reviewer verdict for the CURRENT head, a digest of the head's checks
// and DCO context, the sentinel / hold labels, the conflict reason and the
// contributor lane's soak — and stagelabels.RouteHuman turns the hand-off
// into 072 (author must fix), 050 (no verdict yet), 085 (needs a decision),
// 060 (gates still running) or 090 (ready for a human merge). Evidence is
// read only for human-routed PRs and cached per head.

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/config"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/oktotest"
	"github.com/hivecommons/hive/pkg/prstatus"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// humanChecksTTL bounds how often one head's checks are re-read. A new head
// is a cache miss, so a push is re-evaluated on the next pass.
const humanChecksTTL = 10 * time.Minute

// defaultSentinelLabel is the sentinel alert label when none is configured.
const defaultSentinelLabel = "sentinel-alert"

// humanChecksEntry is one cached head digest.
type humanChecksEntry struct {
	head    string
	at      time.Time
	summary hgithub.CommitChecksSummary
	err     bool
}

// CheckSummarizer reads the check digest for a head; tests swap it.
type CheckSummarizer func(ctx context.Context, owner, repo, sha string) (hgithub.CommitChecksSummary, error)

func (c *Engine) summarizeChecks(ctx context.Context, owner, repo, sha string, required func() map[string]bool) (hgithub.CommitChecksSummary, error) {
	if c.checkSummary != nil {
		return c.checkSummary(ctx, owner, repo, sha)
	}
	return hgithub.SummarizeCommitChecksRequired(ctx, c.gh, owner, repo, sha, required())
}

// humanRequiredEntry is one base branch's required check set.
type humanRequiredEntry struct {
	at  time.Time
	set map[string]bool
}

// headRequiredChecks is the required check set of obs's base branch (branch
// protection, rulesets, else the configured list), cached per repo and
// branch for humanChecksTTL; nil when unknown.
func (c *Engine) headRequiredChecks(ctx context.Context, tracker *StageTracker, obs stageObservation, now time.Time) map[string]bool {
	base := strings.TrimSpace(obs.BaseRef)
	if base == "" || c.gh == nil {
		return nil
	}
	key := strings.ToLower(obs.Owner+"/"+obs.Repo) + "@" + base
	tracker.mu.Lock()
	entry, ok := tracker.required[key]
	tracker.mu.Unlock()
	if ok && now.Sub(entry.at) < humanChecksTTL {
		return entry.set
	}
	set, known := c.requiredStatusCheckContexts(ctx, obs.Owner, obs.Repo, base)
	if !known {
		set = nil
	}
	tracker.mu.Lock()
	if tracker.required == nil {
		tracker.required = map[string]humanRequiredEntry{}
	}
	tracker.required[key] = humanRequiredEntry{at: now, set: set}
	tracker.mu.Unlock()
	return set
}

// headChecks returns the (possibly cached) check digest for obs's head.
func (c *Engine) headChecks(ctx context.Context, tracker *StageTracker, key string, obs stageObservation, now time.Time) (hgithub.CommitChecksSummary, bool) {
	tracker.mu.Lock()
	entry, ok := tracker.checks[key]
	tracker.mu.Unlock()
	if ok && entry.head == obs.HeadSHA && now.Sub(entry.at) < humanChecksTTL {
		return entry.summary, !entry.err
	}
	summary, err := c.summarizeChecks(ctx, obs.Owner, obs.Repo, obs.HeadSHA, func() map[string]bool { return c.headRequiredChecks(ctx, tracker, obs, now) })
	if err != nil {
		c.warn("stage labels: check digest failed", "repo", obs.Display, "pr", obs.Number, "error", err)
	}
	tracker.mu.Lock()
	tracker.checks[key] = humanChecksEntry{head: obs.HeadSHA, at: now, summary: summary, err: err != nil}
	tracker.mu.Unlock()
	return summary, err == nil
}

// humanFenceEntry is one head's contributor-lane diff fence ("" when the
// diff is clean), with the workflow fence scope it was judged under.
type humanFenceEntry struct {
	head  string
	scope string
	fence string
}

// humanApprovalEntry is one head's trusted approval as the human route read
// it ("" when there is none), and when it was read.
type humanApprovalEntry struct {
	head  string
	at    time.Time
	login string
}

type humanReviewsEntry struct {
	head     string
	at       time.Time
	requests []prstage.ChangeRequestRef
}

// headTrustedApproval is the trusted approval on obs's head for a route
// that would ask for one when no lane noted it this pass: an APPROVED review
// that reaches the head (on it, or carried over the hive's base merges) and,
// for a requires_human verdict, a recorded `/hive decision approve`
// (trustedHumanApprovalForRequiresHuman). It is read once per head per
// humanChecksTTL, like the head's checks: a new head is a miss, and an
// approval given on a parked head shows within the TTL.
func (c *Engine) headTrustedApproval(ctx context.Context, tracker *StageTracker, key string, obs stageObservation, verdict ContributorLaneVerdict, now time.Time) string {
	if c == nil || tracker == nil || strings.TrimSpace(obs.HeadSHA) == "" {
		return ""
	}
	tracker.mu.Lock()
	entry, ok := tracker.approvals[key]
	tracker.mu.Unlock()
	if ok && entry.head == obs.HeadSHA && now.Sub(entry.at) < humanChecksTTL {
		return entry.login
	}
	// Only a trusted merger's approval counts, so with none configured
	// there is nothing to read (as for the sign-off election's own read).
	var login string
	if _, configured := c.isTrustedMerger(""); configured {
		if verdictNeedsHuman(stageDetail{Verdict: verdict, VerdictKnown: true}) {
			login, _ = c.trustedHumanApprovalForRequiresHuman(ctx, obs.Owner, obs.Repo, obs.Number, obs.HeadSHA, verdict)
		} else {
			login, _ = c.latestTrustedHumanApproval(ctx, obs.Owner, obs.Repo, obs.Number, obs.HeadSHA)
		}
	}
	tracker.mu.Lock()
	if tracker.approvals == nil {
		tracker.approvals = map[string]humanApprovalEntry{}
	}
	tracker.approvals[key] = humanApprovalEntry{head: obs.HeadSHA, at: now, login: login}
	tracker.mu.Unlock()
	return login
}

// headDiffFence returns the contributor lane's merge diff fence for obs's
// head (contributorLaneMergeFence: the fenced files as
// workflow_fence_scope scopes them, tests removed), cached per head and
// scope: a head's diff does not change, a push is a new head, and a change
// to the scope or the repository's human_merge_paths is re-read. ok is
// false when it could not be read (transport error, incomplete file list, or
// the PR's head moved past obs); nothing is cached then, so the next pass
// tries again.
func (c *Engine) headDiffFence(ctx context.Context, tracker *StageTracker, key string, obs stageObservation) (string, bool) {
	scope := c.workflowFenceScopeKey(c.currentContributorLanePolicy(), obs.Owner, obs.Repo, obs.Number, obs.HeadSHA)
	tracker.mu.Lock()
	entry, ok := tracker.fences[key]
	tracker.mu.Unlock()
	if ok && entry.head == obs.HeadSHA && entry.scope == scope {
		if _, judged := c.humanMergePathFenceHead(tracker, key, obs); judged {
			return entry.fence, true
		}
	}
	fence, pr, files, err := c.adoptionMergeFence(ctx, obs)
	if err != nil {
		c.warn("stage labels: diff fence read failed", "repo", obs.Display, "pr", obs.Number, "error", err)
		return "", false
	}
	if fence == contributorLaneReasonFilesEvidence || fence == adoptionReasonHeadChanged {
		return "", false
	}
	// The same complete file list says whether the head is a person's
	// merge under human_merge_paths (humanMergePathFencePersonMerge).
	c.noteHumanMergePathFenceHead(tracker, key, obs.Owner, obs.Repo, obs.HeadSHA, pr, files)
	tracker.mu.Lock()
	if tracker.fences == nil {
		tracker.fences = map[string]humanFenceEntry{}
	}
	tracker.fences[key] = humanFenceEntry{head: obs.HeadSHA, scope: scope, fence: fence}
	tracker.mu.Unlock()
	return fence, true
}

// humanVerdict maps the reviewer verdict for the head to a VerdictState.
func humanVerdict(v ContributorLaneVerdict) stagelabels.VerdictState {
	v = normalizeContributorLaneVerdict(v)
	switch {
	case !v.Configured:
		return stagelabels.VerdictUnavailable
	case v.Approved:
		return stagelabels.VerdictApproved
	case verdictBlocks(stageDetail{Verdict: v, VerdictKnown: true}):
		return stagelabels.VerdictChangesRequested
	case verdictNeedsHuman(stageDetail{Verdict: v, VerdictKnown: true}):
		return stagelabels.VerdictRequiresHuman
	case strings.EqualFold(strings.TrimSpace(v.Verdict), trustedBotAdvisoryVerdict):
		return stagelabels.VerdictAdvisory
	}
	return stagelabels.VerdictPending
}

// manualMergeReason reports whether a lane reason leaves no unattended way
// to merge: a fenced file edited (CI workflow / action, the boundary
// guard's rule files, the pinned golden trees), tests removed, a human-merge
// path touched, or GitHub refusing the merge method the hive must use. An
// approval or `/hive approve` never overrides these, so the 085 comment says
// a person must merge (hivecommons/hive#13087).
func manualMergeReason(reason string) bool {
	switch reason {
	case contributorLaneReasonWorkflowPath, contributorLaneReasonTestsRemoved, autoMergeReasonHumanMergePath, autoMergeReasonMergeRefusedMethod:
		return true
	}
	return false
}

// humanConflictReasons are lane reasons that mean the head does not merge
// cleanly.
var humanConflictReasons = map[string]bool{"conflicting": true, "not-mergeable": true, "label:needs-rebase": true}

// humanConflict reports a head that does not merge cleanly. The stage reason
// is what classifyStage chose; for a hive or clanker PR a decision-requested
// verdict used to outrank the conflict (hivecommons/hive#14607), but since
// hivecommons/hive#26482 a conflict the classifier can spell outranks the
// pending decision, so what still hides a conflict behind the decision
// reason is one the classifier could not spell (the gated path's cached
// dirty state, automerge_stage_gated_conflict.go). A person's own PR
// is different: the conflict is theirs to fix, so the lane's own reason
// (kept in LaneReason) still counts (hivecommons/hive#15202).
func humanConflict(obs stageObservation) bool {
	return humanConflictReasons[obs.Reason] || hasLabelFold(obs.Labels, "needs-rebase") ||
		obs.AuthorKind == authorkind.Human && humanConflictReasons[obs.LaneReason]
}

// humanBehindBase names obs's base branch when a lane's fresh PR fetch this
// cycle read GitHub's mergeable_state "behind" for exactly this head, and
// "" otherwise. GitHub reports "behind" only when the base requires
// up-to-date branches, so a human merge is refused until the base is merged
// in; the 090 comment says so instead of calling trust the only blocker
// (projectbluefin/common#1619, utah#1072).
func humanBehindBase(obs stageObservation) string {
	if obs.HeadSHA == "" || obs.Detail.MergeableStateHead != obs.HeadSHA || obs.Detail.MergeableState != "behind" {
		return ""
	}
	if base := strings.TrimSpace(obs.BaseRef); base != "" {
		return base
	}
	return "base"
}

// supersededCheckTTL bounds how often the hive-authored superseded check
// re-reads a PR that stays parked on a person at the same head.
const supersededCheckTTL = humanChecksTTL

// supersededCheckWarranted says whether the route the pass is about to
// take is one a merged closer would answer: the reviewer swarm's own
// requires_human (not an owner's decision question, which stays theirs),
// or a conflicting head / needs-rebase label. Other hand-offs (trust,
// policy, a person's hold) are not the rule's to pre-empt.
func supersededCheckWarranted(verdict stageVerdict, obs stageObservation) bool {
	if humanConflictReasons[obs.LaneReason] || humanConflictReasons[verdict.Reason] {
		return true
	}
	if !verdict.Human || !obs.Detail.VerdictKnown {
		return false
	}
	v := obs.Detail.Verdict
	if v.DecisionRequested {
		// A decision question that names the PR already carrying this
		// change ("close as a no-op?") is the superseded question itself
		// (hivecommons/hive#15499) — by marker or in words
		// (hivecommons/hive#15647); any other decision stays a person's.
		_, claimed := alreadyLandedVerdict(v)
		return claimed
	}
	return strings.EqualFold(strings.TrimSpace(v.Verdict), "requires_human")
}

// closeSupersededBeforeHumanRoute runs the hive-authored superseded rule
// (hgithub.CloseSupersededHivePRIfEligible) on a hive-authored PR about to
// be routed to a person — a reviewer's requires_human, a conflicting head,
// a needs-rebase label. The merge that closed its issue (or declared it
// superseded) is the answer the person would give, so the PR is closed
// with the `superseded-by-merge` reason instead of parked at 085
// (hivecommons/hive#15208). It reports whether the PR was closed.
func (c *Engine) closeSupersededBeforeHumanRoute(ctx context.Context, tracker *StageTracker, key string, obs stageObservation, pass *stageengine.PRPassFacts, now time.Time) bool {
	hiveAuthored := (pass != nil && pass.AuthorIsApp) || obs.AuthorKind == authorkind.Hive
	// A person's hold is that person's decision; the rule keeps held PRs,
	// so it is not asked.
	if c.gh == nil || obs.Hold != nil {
		return false
	}
	// Another author's PR is asked only the already-landed question, and
	// only when the reviewer raised it (hivecommons/hive#15732): the
	// closer then proves the landing before closing. Trust changes nothing.
	landedClaimed := obs.Detail.VerdictKnown && alreadyLandedClaimed(obs.Detail.Verdict)
	if !hiveAuthored && !landedClaimed {
		return false
	}
	closer, ok := c.transport.(supersededCloserTransport)
	if !ok && hiveAuthored {
		return false
	}
	cacheKey := key + "@" + obs.HeadSHA
	tracker.mu.Lock()
	last, seen := tracker.superseded[cacheKey]
	tracker.mu.Unlock()
	if seen && now.Sub(last) < supersededCheckTTL {
		return false
	}
	tracker.mu.Lock()
	tracker.superseded[cacheKey] = now
	tracker.mu.Unlock()
	pr, _, err := c.gh.PullRequests.Get(ctx, obs.Owner, obs.Repo, obs.Number)
	if err != nil {
		c.warn("stage labels: superseded check could not read the PR", "repo", obs.Display, "pr", obs.Number, "error", err)
		return false
	}
	if !hiveAuthored {
		return c.closeEmptyDiffBeforeHumanRoute(ctx, obs, pr, false, now)
	}
	res, err := closer.CloseSupersededHivePRIfEligible(ctx, obs.Owner+"/"+obs.Repo, pr)
	if err != nil {
		c.warn("stage labels: superseded check failed", "repo", obs.Display, "pr", obs.Number, "error", err)
		return false
	}
	if !res.Closed {
		if c.closeEmptyDiffBeforeHumanRoute(ctx, obs, pr, true, now) {
			return true
		}
		c.debug("stage labels: hive PR kept", "repo", obs.Display, "pr", obs.Number, "verdict", res.Verdict, "reason", res.Reason)
		return false
	}
	c.info("stage labels: hive PR closed as superseded instead of a human decision",
		"repo", obs.Display, "pr", obs.Number, "reason", stagelabels.LaneReasonSupersededByMerge, "action", res.Reason,
		"closer", res.CloserPR, "issue", res.Issue, "lane_reason", obs.LaneReason)
	return true
}

// alreadyLandedVerdict reads a reviewer verdict for "this change is already
// on the base": landed is the PR it named (the `hive-redundant-of` marker,
// else "already landed via #N" in words), claimed is true when it says so
// at all, number or not (hivecommons/hive#15647).
func alreadyLandedVerdict(v ContributorLaneVerdict) (landed int, claimed bool) {
	return review.AlreadyLandedFromVerdict(v.RedundantOf, v.DecisionQuestion, v.HumanSummaries)
}

// alreadyLandedClaimed is alreadyLandedVerdict's claimed alone.
func alreadyLandedClaimed(v ContributorLaneVerdict) bool {
	_, claimed := alreadyLandedVerdict(v)
	return claimed
}

// alreadyLandedCloserTransport is the optional transport hook that closes
// a hive-authored PR on the reviewer's already-landed verdict
// (hgithub.Client.CloseAlreadyLandedHivePRIfEligible; hivecommons/hive#15647).
type alreadyLandedCloserTransport interface {
	CloseAlreadyLandedHivePRIfEligible(ctx context.Context, repo string, pr *gh.PullRequest, redundantOf int) (hgithub.HiveEmptyDiffClose, error)
}

// closeEmptyDiffBeforeHumanRoute runs the hive-authored empty-diff rule
// (hgithub.CloseEmptyDiffHivePRIfEligible) on a hive-authored PR about to
// be routed to a person: a head whose compare against the base lists no
// files has nothing to merge, so the hive closes it as superseded (by the
// PR the reviewer's `hive-redundant-of` marker named, when it did) instead
// of asking the owner to say so on every head (hivecommons/hive#15499). The
// diff is measured by the closer; the reviewer's text only names the
// superseding PR.
//
// When the verdict for this head says the change is already landed, the
// already-landed entry is taken instead (hivecommons/hive#15647): no
// freshness guard, files identical on the base tip count as no diff, and
// the close settles the adoption's lineage — the original the copy
// superseded is closed as superseded by the same landed PR, so the orphan
// recovery does not re-adopt a head the base already has. That entry is
// open to any author (hivecommons/hive#15732); the closer proves the
// landing. hiveAuthored is false for another author's PR, which the plain
// empty-diff rule never touches.
func (c *Engine) closeEmptyDiffBeforeHumanRoute(ctx context.Context, obs stageObservation, pr *gh.PullRequest, hiveAuthored bool, now time.Time) bool {
	redundantOf, claimed := 0, false
	if obs.Detail.VerdictKnown {
		redundantOf, claimed = alreadyLandedVerdict(obs.Detail.Verdict)
	}
	if claimed {
		if landedCloser, ok := c.transport.(alreadyLandedCloserTransport); ok {
			return c.closeAlreadyLandedBeforeHumanRoute(ctx, obs, pr, landedCloser, redundantOf, now)
		}
	}
	if !hiveAuthored {
		// The sweep's empty-diff rule is the hive's own; another author's
		// PR closes only on the already-landed entry above.
		return false
	}
	closer, ok := c.transport.(emptyDiffCloserTransport)
	if !ok {
		return false
	}
	res, err := closer.CloseEmptyDiffHivePRIfEligible(ctx, obs.Owner+"/"+obs.Repo, pr, redundantOf)
	if err != nil {
		c.warn("stage labels: empty-diff check failed", "repo", obs.Display, "pr", obs.Number, "error", err)
		return false
	}
	if !res.Closed {
		if res.Empty {
			c.info("stage labels: empty-diff PR kept", "repo", obs.Display, "pr", obs.Number, "verdict", res.Verdict, "reason", res.Reason)
		}
		return false
	}
	c.info("stage labels: hive PR with an empty diff closed as superseded instead of a human decision",
		"repo", obs.Display, "pr", obs.Number, "reason", stagelabels.LaneReasonSupersededByMerge, "action", res.Reason,
		"redundant_of", res.RedundantOf, "lane_reason", obs.LaneReason)
	return true
}

// closeAlreadyLandedBeforeHumanRoute is the already-landed entry of the
// empty-diff rule (see closeEmptyDiffBeforeHumanRoute). It reports whether
// the PR was closed; a PR the closer kept (a real diff, a guard) falls
// through to the ordinary route.
func (c *Engine) closeAlreadyLandedBeforeHumanRoute(ctx context.Context, obs stageObservation, pr *gh.PullRequest, closer alreadyLandedCloserTransport, redundantOf int, now time.Time) bool {
	res, err := closer.CloseAlreadyLandedHivePRIfEligible(ctx, obs.Owner+"/"+obs.Repo, pr, redundantOf)
	if err != nil {
		c.warn("stage labels: already-landed check failed", "repo", obs.Display, "pr", obs.Number, "redundant_of", redundantOf, "error", err)
		return false
	}
	if !res.Closed {
		c.info("stage labels: already-landed verdict but the PR was kept", "repo", obs.Display, "pr", obs.Number, "redundant_of", redundantOf, "empty", res.Empty, "verdict", res.Verdict, "reason", res.Reason)
		return false
	}
	caption, _ := stagelabels.AlreadyLandedCaption(stagelabels.AlreadyLandedReason(res.RedundantOf))
	c.info("stage labels: PR closed as already landed instead of a human decision",
		"repo", obs.Display, "pr", obs.Number, "reason", stagelabels.AlreadyLandedAuthorReason(obs.AuthorKind), "action", res.Reason,
		"redundant_of", res.RedundantOf, "issues_closed", res.IssuesClosed, "supersedes", res.Supersedes, "caption", caption, "lane_reason", obs.LaneReason)
	c.settleAlreadyLandedLineage(ctx, obs, pr.GetNumber(), res.RedundantOf, res.Supersedes, now)
	return true
}

// settleAlreadyLandedLineage closes the originals an already-landed copy
// declared it supersedes (hivecommons/hive#15647): the adoption promised
// "this PR closes when that copy merges"; the copy did not merge because
// the base already had the change, which is the same outcome for the
// original. Each original whose record names this copy as its adoption is
// told, marked superseded on the store (so settleSuperseder does not read
// the closed copy as an orphan and re-adopt), and closed. A refused close
// (403/404 on a fork PR) leaves the note and the mark, as the merged-copy
// path does. The original's record is required: without it the hive does
// not know which head it adopted, and a PR that moved on since is not
// closed on the copy's word.
func (c *Engine) settleAlreadyLandedLineage(ctx context.Context, obs stageObservation, copy, landed int, originals []int, now time.Time) {
	if c.gh == nil || len(originals) == 0 {
		return
	}
	store := c.stageStoreOrShared()
	for _, number := range originals {
		if number <= 0 || number == copy {
			continue
		}
		key := stageKey(obs.Owner, obs.Repo, number)
		rec, ok := store.Get(key)
		if !ok || rec.AdoptedBy != copy {
			c.info("stage labels: already-landed copy names an original the store does not tie to it; left alone", "repo", obs.Display, "pr", number, "copy", copy, "recorded_adopted_by", rec.AdoptedBy)
			continue
		}
		if rec.Superseded() {
			continue
		}
		orig, _, err := c.gh.PullRequests.Get(ctx, obs.Owner, obs.Repo, number)
		if err != nil {
			c.warn("stage labels: already-landed lineage could not read the original", "repo", obs.Display, "pr", number, "copy", copy, "error", err)
			continue
		}
		if orig.GetMerged() || strings.EqualFold(orig.GetState(), "closed") {
			store.MarkSuperseded(key, copy, false, now)
			continue
		}
		if head := strings.TrimSpace(orig.GetHead().GetSHA()); head != "" && rec.AdoptedHead != "" && !strings.EqualFold(head, rec.AdoptedHead) {
			c.warn("stage labels: already-landed lineage: the original moved on since the adoption; left open", "repo", obs.Display, "pr", number, "copy", copy, "adopted_head", rec.AdoptedHead, "head", head)
			continue
		}
		body := alreadyLandedOriginalNote(copy, landed, hgithub.SafeGetLogin(orig.GetUser()), nonEmpty(orig.GetBase().GetRef(), obs.BaseRef))
		item := writeback.Item{Number: number, IsPR: true, Author: hgithub.SafeGetLogin(orig.GetUser()), Labels: labelNames(orig.Labels), CreatedAt: orig.GetCreatedAt().Time, SupersededBy: copy}
		if d := c.writebackAllowed(obs.Display, item, writeback.KindSupersessionClose, body); !d.Allowed {
			c.info("stage labels: already-landed lineage close gated", "repo", obs.Display, "pr", number, "copy", copy, "reason", d.Reason)
			continue
		}
		if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil { // writeback:gated
			c.warn("stage labels: already-landed lineage note failed", "repo", obs.Display, "pr", number, "copy", copy, "error", err)
			continue
		}
		// The note is out: whatever the close below does, never post it
		// again, and never read the closed copy as an orphan.
		store.MarkSuperseded(key, copy, true, now)
		if _, _, err := c.gh.PullRequests.Edit(ctx, obs.Owner, obs.Repo, number, &gh.PullRequest{State: gh.Ptr("closed")}); err != nil { // writeback:gated
			c.warn("stage labels: already-landed lineage: closing the original failed; left open with the note", "repo", obs.Display, "pr", number, "copy", copy, "error", err)
			continue
		}
		store.MarkSuperseded(key, copy, false, now)
		c.info("stage labels: adopted original closed; its copy was already landed", "repo", obs.Display, "pr", number, "copy", copy, "landed", landed, "reason", stagelabels.LaneReasonAlreadyLanded)
	}
}

// alreadyLandedOriginalNote is the close note on an adopted original whose
// hive copy was closed as already landed.
func alreadyLandedOriginalNote(copy, landed int, author, base string) string {
	var b strings.Builder
	b.WriteString(adoptionCloseMarker)
	if landed > 0 {
		b.WriteString("\n" + writeback.RedundantOfMarker + " #" + strconv.Itoa(landed) + " -->")
	}
	b.WriteString("\nClosing: #" + strconv.Itoa(copy) + " (the hive's adoption of this PR, with @" + author + "'s commits) was closed because the change is already on `" + base + "`")
	if landed > 0 {
		b.WriteString(" via #" + strconv.Itoa(landed))
	}
	b.WriteString(", so there is nothing left to merge. Thank you — reopen if that's wrong.")
	return b.String()
}

// blockedGateClause is the route's gate clause for a `blocked` PR: the pull
// request it waits on, as the blocked sweep last read it from the PR's
// blocked-on markers ("blocked on owner/repo#N"), else the bare label.
func blockedGateClause(repo string, number int) string {
	if reason := hgithub.BlockedOnSeenReason(repo, number); reason != "" {
		return reason
	}
	return "the `" + hgithub.BlockedLabel + "` label is set"
}

// humanEvidence gathers the Evidence for one human-routed observation.
func (c *Engine) humanEvidence(ctx context.Context, tracker *StageTracker, key string, obs stageObservation, cause stagelabels.HumanCause, now time.Time) stagelabels.Evidence {
	if strings.HasPrefix(obs.Reason, prstage.FiledForHelpReasonPrefix) {
		return stagelabels.Evidence{Head: obs.HeadSHA, LaneReason: obs.Reason, Cause: cause, CauseReason: decisionCause(obs.Reason), SelfAuthored: obs.Lane == stageLaneSelf, AuthorKind: obs.AuthorKind}
	}
	contributorVerdict := normalizeContributorLaneVerdict(c.contributorLaneVerdictFor(obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA))
	if by := authorReplyApprovedBy(obs.Detail.Verdict); by != "" && obs.Detail.VerdictKnown {
		// The pass read a maintainer's approval as the answer to the
		// review's changes request on this head (foldAuthorReplyApproval):
		// route on that, not on the reviewer's raw verdict.
		contributorVerdict = authorReplyApproved(contributorVerdict, by, obs.HeadSHA)
	}
	if lane, ok := c.sweepLaneForAuthor(obs.Author); ok {
		// The stored verdict is the raw one. Route a trusted bot's PR on the
		// verdict its lane acts on (auto_merge.trusted_bot_skip_review), or
		// an advisory changes_requested turns the 090 ClassifyStage chose
		// into 070, where nobody fixes a bot's PR.
		contributorVerdict = c.trustedBotLaneVerdict(obs.Display, obs.Number, obs.HeadSHA, lane, contributorVerdict)
	}
	// A head that touches auto_merge.human_merge_paths is a person's merge:
	// an owner's approval releases the workflow fence only into the
	// human-merge-path refusal, so it is never asked for.
	humanMergePath := c.humanMergePathFencePersonMerge(ctx, tracker, key, obs)
	// On a repository that lets an owner's approval release the refusal
	// (auto_merge.human_merge_owner_approval) the head is a person's merge
	// only until a trusted merger approves it: an approved head is routed on
	// its own progress, and an unapproved one is asked for that approval.
	humanMergeOwnerApproval := humanMergePath && c.humanMergeOwnerApprovalEnabled(obs.Owner+"/"+obs.Repo)
	humanMergeApprover := ""
	if humanMergeOwnerApproval {
		if login, ok := c.headHumanMergeOwnerApproval(ctx, obs); ok {
			humanMergePath, humanMergeApprover = false, login
		}
	}
	workflowManual := c.workflowFenceManual(obs.Owner, obs.Repo, obs.Number, obs.HeadSHA) || humanMergePath
	// A gate stops the lane before it reads mergeability, so the head's
	// mergeable_state comes from the hive's own reads of it
	// (automerge_stage_gated_conflict.go).
	headDirty := c.stageHeadDirty(key, obs)
	e := stagelabels.Evidence{
		Head:             obs.HeadSHA,
		HeadDirty:        headDirty,
		Verdict:          humanVerdict(contributorVerdict),
		ReviewPaused:     contributorVerdict.ReviewPaused,
		ApprovedAsIsBy:   authorReplyApprovedBy(contributorVerdict),
		Conflict:         humanConflict(obs) || stageGatedConflict(obs, headDirty),
		Holds:            stagelabels.Holds(obs.Labels),
		Hold:             obs.Hold,
		Cause:            cause,
		CauseReason:      decisionCauseFor(obs.Reason, workflowManual),
		DecisionQuestion: strings.TrimSpace(contributorVerdict.DecisionQuestion),
		DecisionFinding:  strings.TrimSpace(contributorVerdict.DecisionFinding),
		HumanSummaries:   append([]string(nil), contributorVerdict.HumanSummaries...),
		SelfAuthored:     obs.Lane == stageLaneSelf,
		AuthorKind:       obs.AuthorKind,
		ManualMerge:      manualMergeReason(obs.Reason),
		LaneReason:       obs.Reason,
		ManualMergeRule:  manualMergeRuleReasonFor(obs.Reason, workflowManual),
		WorkflowRunsHeld: strings.HasPrefix(obs.Reason, prstage.WorkflowRunsHeldPrefix),
		// The 085 actions ask for the approval that releases the fence
		// instead of saying none helps (hivecommons/hive#14664).
		ApprovalReleasesFence: obs.Reason == contributorLaneReasonWorkflowPath && !workflowManual,
	}
	if e.Verdict == stagelabels.VerdictChangesRequested {
		// The verdict this route is decided on is the one the author's
		// nudge renders: a lane that stopped at a gate never read it into
		// the observation's detail.
		e.ReviewAsks = swarmVerdictAsks(contributorVerdict)
	}
	if hasLabelFold(obs.Labels, hgithub.BlockedLabel) {
		e.Blocked = blockedGateClause(obs.Owner+"/"+obs.Repo, obs.Number)
	}
	// A trusted merger's APPROVED review on exactly this head is the human
	// decision the lane noted (latestTrustedHumanApproval): it settles a
	// requires_human verdict and a manual-merge lane rule, so the route
	// must not keep asking for a decision already made (hivecommons/hive#14568).
	if approver := strings.TrimSpace(obs.Detail.HumanApprover); approver != "" && obs.HeadSHA != "" && strings.TrimSpace(obs.Detail.HumanApprovalHead) == obs.HeadSHA {
		e.HumanApprover = approver
	}
	// A trusted maintainer's CHANGES_REQUESTED review (or recorded
	// direction) on exactly this head is the human answer every park on it
	// was waiting for: the route is the author's fixing stage, not 085
	// (hivecommons/hive#15159).
	if requester := strings.TrimSpace(obs.Detail.HumanChangeRequester); requester != "" && obs.HeadSHA != "" && strings.TrimSpace(obs.Detail.HumanChangeRequestHead) == obs.HeadSHA {
		e.HumanChangeRequester = requester
	}
	e.BehindBase = humanBehindBase(obs)
	if obs.Reason == nativeQueueReasonRejectedRepeatedly {
		// Link the repository's merge-group runs.
		e.CauseReason = nativeQueueRejectedRepeatedlyCause(obs.Owner + "/" + obs.Repo)
	}
	if check, ok := prstage.ParseMergeRefusedRequiredCheck(obs.Reason); ok {
		// Link the PR's checks, where the failed run is.
		e.CauseReason = requiredCheckRefusedCause(check, obs.Owner+"/"+obs.Repo, obs.Number)
	}
	// The merge or enqueue was refused at the lane's merge step, for a
	// person's step (mergeRefusalAsksPerson). The lane's CI gate passed on
	// this head first, so a red check in the digest is one the lane merges
	// past: it stays in the digest the 085 comment prints and does not send
	// the PR to a repair stage.
	e.MergeRefused = mergeRefusalAsksPerson(obs.Reason)
	if obs.Reason == autoMergeReasonMergeRefusedReview {
		// GitHub wants an approving review, and someone's change request
		// still stands: the ask is that reviewer's re-review, not an
		// approval over it (projectbluefin/utah-packages#633).
		if cause := mergeRefusedReviewChangeRequestCause(obs.HeadSHA, obs.Detail.StandingChangeRequests); cause != "" {
			e.CauseReason = cause
		}
	}
	if reviewers, ok := prstage.ParseReReviewRequested(obs.Reason); ok {
		// Name each reviewer's review, the commit it was on and the author's
		// push since, from the lane's own ListReviews walk.
		e.CauseReason = reReviewRequestedCause(obs.HeadSHA, obs.Author, reviewers, obs.Detail.StandingChangeRequests)
	}
	if rec, ok := c.stageStoreOrShared().Get(key); ok && rec.AdoptedHead != "" && rec.AdoptDiffFence != "" && rec.AdoptDiffFence == obs.Reason && e.CauseReason != "" {
		// An adopted head whose diff fence is the blocker: the 085 note
		// says the hive repaired it and why it still will not merge it.
		e.CauseReason = "the hive adopted this PR to repair CI, but " + e.CauseReason
	}
	if !e.ManualMerge && obs.Lane == stageLaneContributor && obs.HeadSHA != "" {
		// The lane stops at the first thing that blocks a PR, and a
		// sentinel alert, a hold label or a requires_human verdict is
		// reached before the diff fence. A PR that edits a fenced file
		// was then asked for an approval that can never lead to a merge,
		// and told it is manual-merge only once the first block cleared.
		// Name the fence from the start.
		// The fence's standing is this head's, as for a lane reason: an
		// owner's approval may release a workflow-path fence.
		if fence, ok := c.headDiffFence(ctx, tracker, key, obs); ok && manualMergeReason(fence) {
			e.ManualMerge = true
			e.ApprovalReleasesFence = fence == contributorLaneReasonWorkflowPath && !workflowManual
			if e.CauseReason == "" {
				e.CauseReason = decisionCauseFor(fence, workflowManual)
			}
		}
	}
	if e.HumanApprover == "" && e.HumanChangeRequester == "" && (e.Verdict == stagelabels.VerdictRequiresHuman || (e.ManualMerge && e.ApprovalReleasesFence)) {
		// A lane that stopped at an earlier gate (a fork-guard check, a
		// hold) never reached the review gate or the workflow fence, so
		// nothing noted the approval on this head: read it here rather
		// than ask for one a maintainer already gave
		// (projectbluefin/utah-packages#1181, #1013).
		e.HumanApprover = c.headTrustedApproval(ctx, tracker, key, obs, contributorVerdict, now)
	}
	if humanMergePath {
		applyHumanMergePathFenceRoute(&e, obs, humanMergeOwnerApproval)
	}
	if humanMergeApprover != "" && e.HumanApprover == "" {
		e.HumanApprover = humanMergeApprover
	}
	e.CauseAwaitsApproval = e.ApprovalReleasesFence && strings.HasSuffix(e.CauseReason, prstage.CauseWorkflowPathAwaitingApproval)
	// The trusted-author lane's own word on this head, whichever lane this
	// observation is from: it merges over a requires_human verdict unless
	// its review gate enforces (hivecommons/hive#19421).
	if hold, ok := stageTrustedAuthorMerges(tracker, key, obs.HeadSHA, now); ok {
		e.TrustedAuthorMerges, e.TrustedAuthorHoldLabel = true, hold
	}
	sentinel := c.sentinelLabelName()
	if sentinel == "" {
		sentinel = defaultSentinelLabel
	}
	e.Sentinel = hasLabelFold(obs.Labels, sentinel)
	summary, known := c.headChecks(ctx, tracker, key, obs, now)
	e.Checks = stagelabels.CheckSummary{Total: summary.Total, Green: summary.Green, Pending: summary.Pending, Red: summary.Red, Failed: summary.Failed, Missing: summary.MissingRequired, Known: known}
	e.ForkGuard = humanForkGuard(obs, summary.Red, known)
	// The held checks the human route skips: read as a CI failure, the
	// label's own 085 park became 070 check-failing (hivecommons/hive#26180, #26328).
	e.HeldChecks = hgithub.HeldPolicyChecks(obs.Labels, summary.Red)
	// A head the lane holds for an owner's approval of a workflow change
	// (the workflow-path fence an approval releases, hivecommons/hive#28409)
	// is that owner's to rule on even when a check the base does not
	// require is red: such a check often cannot pass before the merge, and
	// routing it to the fixing stage hid the approval ask behind "the hive
	// is fixing this head" for hours (hivecommons/hive#29149). The base's
	// required set decides, read here as the digest's own Missing is: only
	// when it is known and holds none of the head's red checks does the
	// approval ask keep the PR, with the red check left in the digest the
	// 085 comment prints for the owner to weigh. A red required check, or a
	// set that could not be read, still sends the head to its author.
	e.ApprovalOverOptionalRed = e.ApprovalReleasesFence && approvalOverOptionalRed(e, c.headRequiredChecks(ctx, tracker, obs, now))
	if c.hiveSupersedingPR(obs) {
		e.HiveSuperseder = true
		e.HiveSupersederHardStop, _ = hiveSupersederHardStop(e, contributorVerdict, c.sentinelAcknowledgedFor(obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA))
	}
	switch summary.DCO {
	case 1:
		e.DCO = stagelabels.DCOYes
	case -1:
		e.DCO = stagelabels.DCONo
	}
	// Nothing has reported on the head yet: it was just pushed (a repo
	// with no CI at all would not pass the lane's evidence gate either).
	e.HeadFresh = known && summary.Total == 0
	// An agent or a person parked this PR for a decision: needs-human next
	// to the 085 label. A pending verdict must not turn it into 050
	// (hivecommons/hive#23096). A trusted merger's approval of this head
	// is the answer, and releases it.
	e.DecisionParked = e.HumanApprover == "" &&
		hasLabelFold(obs.Labels, config.DefaultNeedsHumanLabel) && hasLabelFold(obs.Labels, stagelabels.NeedsDecision.Label())
	if soak := c.contributorSoakWindow(obs.Owner, obs.Repo, obs.Number, obs.HeadSHA); soak > 0 {
		e.Soak = soak
		if known && summary.Total > 0 && summary.Pending == 0 && len(summary.Red) == 0 {
			first := c.soakFirstGreen(ctx, obs.Owner, obs.Repo, obs.Number, obs.HeadSHA, now)
			e.SoakElapsed = now.Sub(first)
		}
	}
	return e
}

// approvalOverOptionalRed reports whether every red check the route would
// send the head to its author for is one the base's required set does not
// hold, so the workflow-fence approval ask can keep the PR: required nil
// (the set could not be read, an unknown base is not an empty one) and an
// unreadable digest keep today's fixing route, and a fork-guard or held
// check is skipped the way the route itself skips it. A head with no red
// check needs no flag: nothing sends it to a repair stage.
func approvalOverOptionalRed(e stagelabels.Evidence, required map[string]bool) bool {
	if !e.Checks.Known || required == nil {
		return false
	}
	any := false
	for _, name := range e.Checks.Red {
		if slices.Contains(e.ForkGuard, name) || slices.Contains(e.HeldChecks, name) {
			continue
		}
		any = true
		if required[strings.TrimSpace(name)] {
			return false
		}
	}
	return any
}

// humanForkGuard is the fork guard the human route weighs for obs: the
// head's red checks that refuse it only because it is from a fork. A
// `fork-guard:` reason is the stage's own verdict and stands as recorded.
// Any other reason (a gate or fence the lane stopped at before its CI
// step, such as sentinel-blocked or workflow-path) takes the guard
// foldForkGuard found for the head only for checks the digest shows red,
// so a guard a maintainer's run has since turned green is not asked for
// again (projectbluefin/utah-packages#1258). With the digest unreadable
// the head's guard stands as foldForkGuard left it (the parked guard it
// carried), so the PR does not flap to 060 and back.
func humanForkGuard(obs stageObservation, red []string, known bool) []string {
	if strings.HasPrefix(obs.Reason, stageReasonForkGuard) || !known {
		return append([]string(nil), obs.ForkGuardChecks...)
	}
	var out []string
	for _, name := range obs.ForkGuardChecks {
		if slices.Contains(red, name) {
			out = append(out, name)
		}
	}
	return out
}

// manualMergeRuleReasonFor reports whether a lane reason is a rule no
// review or reply overrides: the hive never merges the head unattended, a
// person clicks merge. workflowManual supplies the workflow-path fence's
// standing: true when the hive will not merge the head itself even once
// approved (toggle off, or the App lacks `workflows: write` for this head);
// false when owner approval releases it (hivecommons/hive#14664).
func manualMergeRuleReasonFor(reason string, workflowManual bool) bool {
	switch reason {
	case contributorLaneReasonWorkflowPath:
		return workflowManual
	case contributorLaneReasonTestsRemoved, autoMergeReasonHumanMergePath, autoMergeReasonHumanMergeRequired:
		return true
	}
	return false
}

// workflowFenceManual reports whether a workflow-path PR at this head is
// one a person must merge: the owner-approval release is off, or the lane
// has learnt the App cannot merge the head (unauthorized merge-workflow-path).
func (c *Engine) workflowFenceManual(owner, repo string, number int, headSHA string) bool {
	if c == nil {
		return true
	}
	if !c.currentContributorLanePolicy().OwnerApprovalReleasesWorkflowFence {
		return true
	}
	return c.unauthorizedStep(owner, repo, number, headSHA) == unauthorizedStepMergeWorkflowPath
}

// routeHuman refines a lane's human hand-off into the stage the evidence
// supports. It returns the route (with the lane-vocabulary reason to
// record) and the evidence it was decided on, which the stage pass hands
// the engine as PRPassFacts.Route so DerivePR routes identically.
func (c *Engine) routeHuman(ctx context.Context, tracker *StageTracker, key string, obs stageObservation, stage stagelabels.Stage, now time.Time) (stagelabels.Route, stagelabels.Evidence) {
	cause := stagelabels.CauseTrust
	if stage == stagelabels.NeedsDecision {
		cause = stagelabels.CauseDecision
	}
	e := c.humanEvidence(ctx, tracker, key, obs, cause, now)
	route := stagelabels.RouteHuman(e)
	if route.Stage != stagelabels.ReadyForHumanMerge {
		return route, e
	}

	requests := obs.Detail.StandingChangeRequests
	known := obs.Detail.ReviewsKnown
	fresh := known
	if !known {
		tracker.mu.Lock()
		detail := tracker.details[key]
		entry, cached := tracker.humanReviews[key]
		tracker.mu.Unlock()
		if detail.ReviewsKnown {
			requests, known, fresh = detail.StandingChangeRequests, true, true
		} else if cached && entry.head == obs.HeadSHA && now.Sub(entry.at) < humanChecksTTL {
			requests, known = entry.requests, true
		}
	}
	if !known {
		if c.gh == nil {
			e.Cause = stagelabels.CauseDecision
			e.CauseReason = "GitHub reviews could not be read; check for outstanding change requests before merging"
			e.ManualMergeRule, e.CauseAwaitsApproval = false, false
			return stagelabels.RouteHuman(e), e
		}
		opts := &gh.ListOptions{PerPage: 100}
		var reviews []*gh.PullRequestReview
		for {
			page, resp, err := c.gh.PullRequests.ListReviews(ctx, obs.Owner, obs.Repo, obs.Number, opts)
			if err != nil {
				c.warn("stage labels: could not read PR reviews", "repo", obs.Display, "pr", obs.Number, "error", err)
				e.Cause = stagelabels.CauseDecision
				e.CauseReason = "GitHub reviews could not be read; check for outstanding change requests before merging"
				e.ManualMergeRule, e.CauseAwaitsApproval = false, false
				return stagelabels.RouteHuman(e), e
			}
			reviews = append(reviews, page...)
			if resp == nil || resp.NextPage == 0 {
				break
			}
			opts.Page = resp.NextPage
		}
		requests = c.standingChangeRequests(reviews)
		fresh = true
	}
	if fresh {
		tracker.mu.Lock()
		if tracker.humanReviews == nil {
			tracker.humanReviews = map[string]humanReviewsEntry{}
		}
		tracker.humanReviews[key] = humanReviewsEntry{head: obs.HeadSHA, at: now, requests: requests}
		tracker.mu.Unlock()
	}
	var clauses []string
	for _, request := range requests {
		trusted, configured := c.isTrustedMerger(request.Login)
		if request.CommitID == obs.HeadSHA && obs.HeadSHA != "" && configured && trusted {
			e.HumanChangeRequester = request.Login
			return stagelabels.RouteHuman(e), e
		}
		clauses = append(clauses, changeRequestClause(request, obs.HeadSHA, "the author"))
	}
	if len(clauses) == 0 {
		return route, e
	}
	e.Cause = stagelabels.CauseDecision
	e.CauseReason = "A change request still stands: " + strings.Join(clauses, "; ") + ". Ask the reviewer to re-review or a maintainer to dismiss the request before merging"
	e.ManualMergeRule, e.CauseAwaitsApproval = false, false
	return stagelabels.RouteHuman(e), e
}

// trustCause renders the trust reason for the 090 comment.
func trustCause(reason string, role stagelabels.Role) string {
	tier := "`" + role.Label() + "`"
	if role == stagelabels.RoleNone {
		tier = "the author's trust tier"
	}
	switch reason {
	case contributorLaneReasonClaimTier:
		return tier + " (below require_tiers)"
	case contributorLaneReasonNoClaim, contributorLaneReasonNoLinkedIssue, contributorLaneReasonClaimUnverified,
		contributorLaneReasonClaimAuthor, contributorLaneReasonClaimOtherHive, contributorLaneReasonAuthorAssociation:
		return tier + " (no verified hive claim or registry tier)"
	case "untrusted-author-role", "author-permission-missing", "fork-non-member":
		return tier + " (no trusted-author role)"
	}
	return tier
}

// readyCommentRoute adds to route the two facts only the 090 comment's
// wording needs. A 090 a person merges for a reason other than the
// author's trust (auto-merge off for the repo, a refused merge method, …)
// states that reason in the dashboard's words instead of "Blocked only by
// `role/trusted`", which named the wrong blocker
// (projectbluefin/website#1036). A repo with none of Prow's plugin labels
// on the PR is asked for a GitHub approve and merge instead of `/lgtm`
// `/approve` (projectbluefin/actions#757). Trust reasons, and reasons with
// no words of their own, keep trustCause.
func readyCommentRoute(route stagelabels.Route, obs stageObservation) stagelabels.Route {
	switch code := prstage.HumanMergeReason(obs.Reason); code {
	case "", prstage.HumanMergeReasonUntrustedAuthor, prstage.HumanMergeReasonPolicy:
	default:
		if _, why, ok := prstage.HumanMergeReasonWords(code); ok {
			route.HumanMergeWhy = why
		}
	}
	route.NoProw = !hgithub.ProwManagedLabels(obs.Labels)
	return route
}

// decisionCause renders a non-trust human-only lane reason as prose for the
// 085 comment ("" for reasons the labels already explain). The workflow-path
// fence reads as a manual-merge rule; decisionCauseFor refines it.
func decisionCause(reason string) string {
	return decisionCauseFor(reason, true)
}

// workflowPathCause is the 085 prose for the workflow-path fence: a rule a
// person merges around when workflowManual, otherwise a fence awaiting the
// owner's explicit approval (hivecommons/hive#14664).
func workflowPathCause(workflowManual bool) string {
	if workflowManual {
		return prstage.CauseWorkflowPathManual
	}
	return prstage.CauseWorkflowPathAwaitingApproval
}

// decisionCauseFor is decisionCause with the workflow-path fence's standing
// supplied (see workflowFenceManual).
func decisionCauseFor(reason string, workflowManual bool) string {
	switch {
	case reason == "held", reason == "label:hold", reason == autoMergeReasonLabelBlocked, reason == "label:needs-human", reason == "exempt-label",
		strings.HasPrefix(reason, "excluded-label:"), reason == "sentinel", reason == contributorLaneReasonSentinelBlocked:
		return ""
	case reason == contributorLaneReasonWorkflowPath:
		return workflowPathCause(workflowManual)
	case reason == contributorLaneReasonTestsRemoved:
		return prstage.CauseTestsRemoved
	case strings.HasPrefix(reason, stageReasonForkGuard):
		// RouteHuman names the fork-guard checks from the evidence.
		return ""
	case reason == contributorLaneReasonNoReviewer, reason == stageReasonVerdictRequiresHuman, reason == stageReasonDecisionRequested:
		// RouteHuman renders the verdict itself from the evidence.
		return ""
	case reason == contributorLaneReasonReporterTrustHold:
		return prstage.CauseReporterTrustHold
	case reason == contributorLaneReasonReviewOff:
		return prstage.CauseReviewOff
	case reason == autoMergeReasonHumanMergePath, reason == autoMergeReasonHumanMergePathEvidence:
		return prstage.CauseHumanMergePath
	case reason == autoMergeReasonAdoptersDecision:
		return prstage.CauseAdoptersDecision
	case reason == autoMergeReasonHumanMergeRequired:
		return prstage.CauseHumanMergeRequired
	case reason == autoMergeReasonIntentUnauthorized, reason == autoMergeReasonIntentEvidence:
		return prstage.CauseIntentUnauthorized
	case reason == autoMergeReasonWorkflowPermission:
		return "GitHub refused to bring the branch up to date: the base changed `.github/workflows/` files and the token the hive used lacks the Workflows permission, so no hive agent can push that update. A person must merge or rebase the base into the branch and push, or grant the App Workflows: write if the installation lacks it"
	case reason == autoMergeReasonHeadOutOfSync:
		return "GitHub still shows an older commit as this pull request's head, although its branch has another one. The hive cannot update, check or merge the branch in that state. Close this pull request and reopen it, or push another commit to the branch, so that GitHub reads the branch again"
	case reason == autoMergeReasonForkWorkflowUpdate:
		return "GitHub refused to bring the branch up to date: the head branch is in a fork and the base changed `.github/workflows/` files, which the Hive App cannot push to a fork. The author, or a maintainer with push access when \"Allow edits by maintainers\" is on, must run `gh pr update-branch` on this PR or merge the base into the branch and push"
	case strings.HasPrefix(reason, workflowApprovalUntrustedPrefix):
		return prstage.CauseWorkflowApprovalUntrusted()
	case strings.HasPrefix(reason, workflowApprovalWorkflowMissingPrefix):
		return prstage.CauseWorkflowApprovalWorkflowMissing()
	case strings.HasPrefix(reason, unauthorizedReasonPrefix):
		return "the hive's GitHub App is not permitted to " + strings.ReplaceAll(strings.TrimPrefix(reason, unauthorizedReasonPrefix), "-", " ") + " (GitHub answered 403 Resource not accessible by integration); the `" + unauthorizedLabel + "` note above names the permission and the step a maintainer must take"
	case strings.HasPrefix(reason, prstage.WorkflowRunsHeldPrefix):
		ids, _ := prstage.ParseWorkflowRunsHeld(reason)
		return prstage.CauseWorkflowRunsHeld(ids)
	case strings.HasPrefix(reason, workflowApprovalRequiredPrefix):
		return prstage.CauseWorkflowApprovalRequired()
	case strings.HasPrefix(reason, prstage.StageReasonCIRerunExhaustedPrefix):
		return "the hive re-ran `" + strings.TrimPrefix(reason, prstage.StageReasonCIRerunExhaustedPrefix) + "` as often as `auto_merge.ci_rerun.max_per_head` allows and it is still not green, and there is nothing to change in this pull request that the hive knows of. Open the run: re-run it, fix the workflow, or ask for a change"
	case strings.HasPrefix(reason, prstage.StageReasonCIRerunCancelledPrefix):
		return "`" + strings.TrimPrefix(reason, prstage.StageReasonCIRerunCancelledPrefix) + "` was cancelled on this head, and the hive did not re-run it: it re-runs a cancelled run only when it can tell from GitHub that an optional run was cut off at its time limit after running it in full, so that a person's cancel stands. Open the run: re-run it, fix its time limit or the workflow, or close or hold the pull request"
	case strings.HasPrefix(reason, requiredCheckNeverReportedPrefix):
		return "the base branch requires a check named `" + strings.TrimPrefix(reason, requiredCheckNeverReportedPrefix) + "`, and no run on this head reports it. Usually a job or matrix entry was renamed. A maintainer changes the required name (branch protection, or `auto_merge.required_checks`) or the workflow, or merges by hand"
	case reason == "approval-desk-withheld":
		return prstage.CauseApprovalDeskWithheld
	case strings.HasPrefix(reason, prstage.FiledForHelpReasonPrefix):
		target, filer, _ := strings.Cut(strings.TrimPrefix(reason, prstage.FiledForHelpReasonPrefix), ":")
		return target + " carries `" + hgithub.FiledForHelpMarker(filer) + "`: this PR's agent filed the issue for outside help. The merge gate holds this PR while someone else has taken " + target + ", and releases it on its own once nobody has; while it is taken, approve this pull request's current head (a GitHub Approve, the dashboard's Approve, `/hive decision approve`), or have a maintainer remove the marker from the issue to release this PR"
	case strings.HasPrefix(reason, "linked-issue:"):
		if kind, issue, label, ok := prstage.ParseLinkedIssueReason(reason); ok {
			ref := "#" + strconv.Itoa(issue)
			if kind == linkedIssueReasonHoldPrefix {
				return "issue " + ref + ", which this PR closes, is on hold (`" + label + "`); remove `" + label + "` from " + ref + " to release this PR"
			}
			return "issue " + ref + ", which this PR works on, is parked for a decision (`" + label + "`); once it is decided, remove `" + label + "` from " + ref + " to release this PR"
		}
	case reason == autoMergeReasonMergeRefusedReview:
		return "GitHub refused the merge: branch protection requires an approving review from someone with write access, and the Hive App cannot give it. A GitHub **Approve** review on this head (or an App bypass in the branch rules) lets the hive merge it; the hive retries once GitHub reports the PR unblocked, or within 30 minutes"
	case strings.HasPrefix(reason, prstage.ReReviewRequestedReasonPrefix):
		reviewers, _ := prstage.ParseReReviewRequested(reason)
		return reReviewRequestedCause("", "", reviewers, nil)
	case reason == autoMergeReasonUnresolvedReviewThreads:
		return "GitHub refused the merge: this repository requires every review conversation to be resolved, and the hive left the open threads for a person. The hive resolves its own non-blocking threads itself when nothing else is open; it never resolves a person's or another bot's thread, a hive thread someone has replied in, or a hive finding not marked non-blocking (with `review.severity.block_at: P3` every finding blocks, so it resolves none). A reply from the pull request's author alone stops counting once the commented lines change or the hive's review approves a newer head after the reply. It also parks here when GitHub refused three times although the hive saw nothing left it could resolve. Answer and resolve the remaining threads; the hive tries again within 30 minutes or on a new push"
	case reason == nativeQueueReasonRejectedRepeatedly:
		return nativeQueueRejectedRepeatedlyCause("")
	case mergeRefusedRequiredCheck(reason):
		check, _ := prstage.ParseMergeRefusedRequiredCheck(reason)
		return requiredCheckRefusedCause(check, "", 0)
	case reason == autoMergeReasonMergeRefusedMethod:
		return "GitHub refused the merge: the repository does not allow the merge method the hive chose for this PR. The hive does not switch methods on its own: a forward merge or a `" + stagelabels.MergeCommitLabel + "` PR must never be squashed. Merge it by hand with an allowed method, or allow the method in the repository settings and the hive retries within 30 minutes"
	case reason == "":
		return ""
	}
	return prstage.CauseLaneReported(reason)
}

// requiredCheckRefusedCause is the 085 prose for an enqueue GitHub refused
// for a required check that failed on the head
// (prstage.MergeRefusedRequiredCheckReason). check is the check GitHub
// named ("" when it named none); with repo (owner/name) and number the
// prose links the PR's checks, where the failed run is.
func requiredCheckRefusedCause(check, repo string, number int) string {
	what := "a check the base requires"
	if check != "" {
		what = "the required check `" + check + "`"
	}
	where := "the PR's checks"
	if strings.Contains(repo, "/") && !strings.HasPrefix(repo, "/") && !strings.HasSuffix(repo, "/") && number > 0 {
		where = "the [PR's checks](https://github.com/" + repo + "/pull/" + strconv.Itoa(number) + "/checks)"
	}
	return "GitHub refused the merge-queue entry: " + what + " failed on this head, although the hive's own CI read let it through. The hive's GitHub App cannot re-run a check. Find the failed run in " + where +
		" and re-run it, or push a fix. The hive tries again on its own within " + strconv.Itoa(int(mergeRefusalRecheck.Minutes())) + " minutes, and at once on a new push"
}

// mergeRefusedReviewChangeRequestCause is the 085 prose for GitHub's
// "approving review required" merge refusal when change requests still
// stand on the PR ("" when none does, and the plain approval ask applies).
// It names each reviewer, the commit they reviewed and what the hive has
// pushed since, and asks them to re-review or a maintainer to dismiss the
// review. On projectbluefin/utah-packages#633 the hive asked three times
// for an Approve review on a head it had reworked for @hanthor's change
// request, without ever naming it.
func mergeRefusedReviewChangeRequestCause(head string, requests []prstage.ChangeRequestRef) string {
	if len(requests) == 0 {
		return ""
	}
	head = strings.TrimSpace(head)
	var said, names []string
	for _, r := range requests {
		login := strings.TrimSpace(r.Login)
		if login == "" {
			continue
		}
		names = append(names, "@"+login)
		said = append(said, changeRequestClause(r, head, "the hive"))
	}
	if len(said) == 0 {
		return ""
	}
	return "GitHub refused the merge: branch protection requires an approving review from someone with write access, and the Hive App cannot give it. " +
		"A change request still stands on this PR: " + strings.Join(said, "; ") + ". " +
		"GitHub keeps a change request standing across pushes until its reviewer re-reviews or it is dismissed, so settle it before anyone approves: " +
		joinNames(names) + ", please re-review this head; if the request no longer applies, a maintainer can dismiss the review. " +
		"The hive retries once GitHub reports the PR unblocked, or within 30 minutes"
}

// changeRequestClause renders one standing change request: who, when, on
// which commit, a link to the review, and, when the commit is not head,
// that pusher ("the hive", "@author") has pushed since, with a compare
// link for what changed.
func changeRequestClause(r prstage.ChangeRequestRef, head, pusher string) string {
	var b strings.Builder
	b.WriteString("@" + strings.TrimSpace(r.Login) + " requested changes")
	if !r.SubmittedAt.IsZero() {
		b.WriteString(" on " + r.SubmittedAt.UTC().Format("2006-01-02"))
	}
	commit := strings.TrimSpace(r.CommitID)
	switch {
	case commit != "" && commit == head:
		b.WriteString(" on this head")
	case commit != "":
		b.WriteString(" at `" + stagelabels.ShortSHA(commit) + "`")
	}
	if url := strings.TrimSpace(r.URL); url != "" {
		b.WriteString(" ([review](" + url + "))")
	}
	if commit != "" && head != "" && commit != head {
		b.WriteString(", and " + pusher + " has pushed since")
		if i := strings.Index(r.URL, "/pull/"); i > 0 {
			b.WriteString(" ([changes since that review](" + r.URL[:i] + "/compare/" + commit + "..." + head + "))")
		}
	}
	return b.String()
}

// reReviewRequestedCause is the 085 prose for a ReReviewRequestedReason:
// every change request standing on the PR is on an older commit the author
// has pushed past, so the PR waits on those reviewers, not on its author
// (projectbluefin/chairlift#799). requests are the lane's standing change
// requests; the clauses name the reviewers' own reviews when they are known
// and fall back to the logins the reason carries.
func reReviewRequestedCause(head, author string, reviewers []string, requests []prstage.ChangeRequestRef) string {
	head = strings.TrimSpace(head)
	pusher := "the author"
	if a := strings.TrimPrefix(strings.TrimSpace(author), "@"); a != "" {
		pusher = "@" + a
	}
	var said, names []string
	for _, login := range reviewers {
		names = append(names, "@"+login)
		for _, r := range requests {
			if strings.EqualFold(strings.TrimSpace(r.Login), login) && strings.TrimSpace(r.CommitID) != "" && strings.TrimSpace(r.CommitID) != head {
				said = append(said, changeRequestClause(r, head, pusher))
			}
		}
	}
	if len(names) == 0 {
		names = []string{"the reviewer"}
	}
	lead := joinNames(names) + " requested changes on an older commit, and " + pusher + " has pushed since"
	if len(said) > 0 {
		lead = "A change request on an older commit still stands: " + strings.Join(said, "; ")
	}
	return lead + ". GitHub keeps a change request blocking across pushes until its reviewer re-reviews or it is dismissed, so this PR now waits on the reviewer, not on " + pusher + ": " +
		joinNames(names) + ", please re-review this head; if the request no longer applies, a maintainer can dismiss the review"
}

// joinNames renders "a", "a and b", "a, b and c".
func joinNames(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// postHumanEntry writes the 085 / 090 entry comment once per stage visit,
// and again when a parked 085 PR's decision cause changes on the same head
// to one this visit has not explained yet: the maintainer who cleared the
// sentinel alert the comment named must be told the workflow-path fence is
// what now holds the PR, not left reading a stale cause. Each distinct
// cause is posted once per head. A fork-guard park is also rewritten for a
// new head within the visit, since its ask names the head
// (forkGuardEntryStale). Returns the comments posted.
// readyEntryCause is the entry-comment cause of a 090 route with no
// reasons of its own (trust is the only objection).
var readyEntryCause = stagelabels.EntryCause([]string{"ready for a human merge"})

// sameHeadDecisionRoute is the 085 route preserveNeedsDecisionOnSameHead
// re-parks a head on. The human route built this pass can disagree with
// the stage pass's own verdict read: on projectbluefin/fsdk-containers#553
// the contributor lane's verdict cache read no verdict while the stage pass
// held `requires_human` with its finding, the route came back without a
// decision, and the re-park posted "Needs a decision, not a merge:" with no
// reason at all. The reasons come from the stage pass's verdict instead;
// with no verdict known for the head the comment names
// stagelabels.DecisionReasonUnnamed.
func sameHeadDecisionRoute(obs stageObservation) stagelabels.Route {
	route := stagelabels.Route{Stage: stagelabels.NeedsDecision, Head: obs.HeadSHA, SelfAuthored: obs.Lane == stageLaneSelf,
		Holds: stagelabels.Holds(obs.Labels), Hold: obs.Hold}
	if !obs.Detail.VerdictKnown {
		return route
	}
	v := normalizeContributorLaneVerdict(obs.Detail.Verdict)
	route.Verdict = stagelabels.VerdictRequiresHuman
	if approver := strings.TrimSpace(obs.Detail.HumanApprover); approver != "" && obs.HeadSHA != "" && strings.TrimSpace(obs.Detail.HumanApprovalHead) == obs.HeadSHA {
		// The trusted approval on this head answered the verdict, as in
		// humanEvidence: the re-park does not ask the reviewer's question again.
		route.HumanApprover = approver
		return route
	}
	route.Reasons = stagelabels.RequiresHumanReasons(obs.HeadSHA, v.DecisionFinding, v.DecisionQuestion, v.HumanSummaries)
	return route
}

// withTrustedAuthorMerges carries the trusted-author lane's note for obs's
// head onto route, a same-head re-park built without Evidence: the lane
// merges the head over the reviewer's question, so the comment must not lead
// with "Needs a decision, not a merge" (hivecommons/hive#19421). A sentinel
// alert, the `blocked` label or a dirty or conflicting head keeps the route
// as it is, as in RouteHuman.
func (c *Engine) withTrustedAuthorMerges(tracker *StageTracker, key string, obs stageObservation, route stagelabels.Route, now time.Time) stagelabels.Route {
	hold, ok := stageTrustedAuthorMerges(tracker, key, obs.HeadSHA, now)
	if !ok || humanConflict(obs) || c.stageHeadDirty(key, obs) {
		return route
	}
	sentinel := c.sentinelLabelName()
	if sentinel == "" {
		sentinel = defaultSentinelLabel
	}
	if hasLabelFold(obs.Labels, sentinel) || hasLabelFold(obs.Labels, hgithub.BlockedLabel) {
		return route
	}
	return stagelabels.WithTrustedAuthorMerges(route, hold)
}

// sameHeadApproved reports whether a trusted approval stands on obs's head
// when the same-head 085 re-park is about to keep asking for one. A lane
// that stopped before the review gate noted none this pass, so it is read
// here (headTrustedApproval) and stamped on obs; the approval answers the
// parked question, so the PR is not re-parked on it.
func (c *Engine) sameHeadApproved(ctx context.Context, tracker *StageTracker, key string, obs *stageObservation, now time.Time) bool {
	if obs == nil || obs.HeadSHA == "" {
		return false
	}
	if strings.TrimSpace(obs.Detail.HumanApprover) != "" && strings.TrimSpace(obs.Detail.HumanApprovalHead) == obs.HeadSHA {
		return true
	}
	if strings.TrimSpace(obs.Detail.HumanChangeRequester) != "" && strings.TrimSpace(obs.Detail.HumanChangeRequestHead) == obs.HeadSHA {
		return false
	}
	login := c.headTrustedApproval(ctx, tracker, key, *obs, normalizeContributorLaneVerdict(obs.Detail.Verdict), now)
	if login == "" {
		return false
	}
	obs.Detail.HumanApprover, obs.Detail.HumanApprovalHead = login, obs.HeadSHA
	return true
}

func (c *Engine) postHumanEntry(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation, role stagelabels.Role, route stagelabels.Route) (int, error) {
	rec, ok := store.Get(key)
	if !ok || rec.Stage != route.Stage {
		return 0, nil
	}
	cause := stagelabels.EntryCause(route.Reasons)
	if route.Stage == stagelabels.ReadyForHumanMerge && cause == "" {
		// A plain ready route has no reasons; give it a cause of its own
		// so that a gate lifted on the same head (held → ready,
		// hivecommons/hive#17327) reads as a cause change and the "Held:"
		// line is rewritten, while a return to 090 on the same head stays
		// quiet as before.
		cause = readyEntryCause
	}
	decisionKey := ""
	if route.Stage == stagelabels.NeedsDecision && obs.Detail.VerdictKnown && obs.Detail.Verdict.DecisionRequested {
		decisionKey = writeback.DecisionKey(obs.Detail.Verdict.RedundantOf, obs.Detail.Verdict.DecisionQuestion)
	}
	// A fork-guard park names the one head a maintainer must run the check
	// for, and the guard carries onto a new head without leaving 085, so
	// the comment is rewritten for each new head instead of naming one the
	// run would no longer prove (projectbluefin/utah-packages#917).
	headBound := forkGuardEntryStale(rec, obs, route)
	// The 085 comment follows whether the trusted-author lane will still
	// merge the PR (hivecommons/hive#19421). The causes already explained
	// cannot tell "will still merge" from "will not merge" apart once both
	// were posted on a head, so a wording that differs from the one last
	// written is rewritten in place; the record then matches and the next
	// pass is quiet.
	// An 085 comment marked superseded when the PR left 085
	// (retireLeftStageNotes) is rewritten on the return, whatever the
	// record says it explained before.
	revived := route.Stage == stagelabels.NeedsDecision && rec.DecisionCommentRetired
	reworded := revived || (route.Stage == stagelabels.NeedsDecision && rec.EntryCommentedStage == stagelabels.NeedsDecision &&
		rec.EntryCommentedHead != "" && rec.EntryCommentedTrustedMerges != route.TrustedAuthorMerges)
	if !reworded && !headBound && rec.EntryCommentRepeatsDecision(decisionKey) {
		// Same question, new head (hivecommons/hive#15499): the person
		// has it already; the tracker shows the current wording.
		store.MarkEntryCommentedCause(key, obs.HeadSHA, cause)
		return 0, nil
	}
	if rec.EntryCommented && !headBound && !reworded {
		// A 085 or 090 comment is re-explained when its cause changes on
		// the same head: at 090 a gate — sentinel alert, hold label — is
		// lifted or set (hivecommons/hive#17327), and the "Held:" line must
		// follow; the edit-in-place below keeps it to one comment.
		if (route.Stage != stagelabels.NeedsDecision && route.Stage != stagelabels.ReadyForHumanMerge) || obs.HeadSHA == "" || cause == "" || rec.EntryCommentedHead != obs.HeadSHA {
			return 0, nil
		}
		if rec.EntryCommentExplains(obs.HeadSHA, cause) {
			// Also seeds the cause on records from before causes were kept.
			store.MarkEntryCommentedCause(key, obs.HeadSHA, cause)
			return 0, nil
		}
	} else if !reworded && !rec.EntryCommented && obs.HeadSHA != "" && rec.EntryCommentExplains(obs.HeadSHA, cause) {
		// Same stage, head and cause already explained on an earlier visit.
		store.MarkEntryCommentedCause(key, obs.HeadSHA, cause)
		return 0, nil
	}
	var body string
	switch route.Stage {
	case stagelabels.ReadyForHumanMerge:
		body = stagelabels.ReadyComment(readyCommentRoute(route, obs), trustCause(obs.Reason, role))
	case stagelabels.NeedsDecision:
		if len(route.Reasons) == 0 {
			// The comment falls back to DecisionReasonUnnamed; name the
			// route that carried no reason so it can be found.
			c.warn("stage labels: 085 route carries no reason; the entry comment names a generic one", "repo", obs.Display, "pr", obs.Number, "head", obs.HeadSHA, "reason", obs.Reason, "lane", obs.Lane)
		}
		body = stagelabels.DecisionComment(route) + c.workflowApprovalSnippet(obs.Reason)
	default:
		return 0, nil
	}
	_, fixerExhausted := stagelabels.ParseFixerExhausted(obs.Reason)
	_, botOptionalRed := stagelabels.ParseBotAuthorOptionalRed(obs.Reason)
	if obs.Reason == autoMergeReasonHumanMergeRequired || fixerExhausted || obs.Reason == stagelabels.LaneReasonBotAuthorFinding || botOptionalRed {
		// The "waiting for a person" note on a breaking-titled or
		// owner-flagged PR is an unsolicited write (hivecommons/hive#15442):
		// it goes through the write-back gate like every other hive
		// comment, and a refusal leaves the record unmarked so the next
		// pass asks again. The fixer-exhausted note on the hive's own PR
		// takes the same gate (hivecommons/hive#15744), and so do the
		// notes on another bot's PR (a review finding, or a red check the
		// base does not require).
		item := writebackItemForObservation(obs)
		item.HiveAuthored = fixerExhausted
		if d := c.writebackAllowed(obs.Display, item, writeback.KindNeedsDecisionComment, body); !d.Allowed {
			c.info("stage labels: entry comment withheld by the write-back gate", "repo", obs.Display, "pr", obs.Number, "stage", route.Stage.String(), "reason", d.Reason)
			return 0, nil
		}
	}
	// One entry comment per PR and stage, edited in place
	// (hivecommons/hive#16433): a later head or cause rewrites the hive's
	// existing 085 / 090 comment with an "updated" line instead of posting
	// another copy, which emailed everyone again to say the same thing.
	existing := c.findOwnEntryComment(ctx, obs, stagelabels.EntryCommentMarker(route.Stage))
	if route.Stage == stagelabels.ReadyForHumanMerge && existing == nil && c.stagePolicy().QuietNotifications {
		if readyEntryFolds(route) {
			n, err := c.writeStatusSectionWith(ctx, obs.Owner, obs.Repo, obs.Number, prstatus.KeyStageReady, readyCardSection(body), prstatus.Write)
			if err != nil {
				c.warn("stage labels: ready line on the status card failed", "repo", obs.Display, "pr", obs.Number, "error", err)
				return 0, err
			}
			store.MarkEntryCommentedCause(key, obs.HeadSHA, cause)
			store.MarkEntryCommentedDecisionKey(key, decisionKey)
			store.MarkEntryCommentedTrustedMerges(key, route.TrustedAuthorMerges)
			c.info("stage labels: ready entry folded into the status card", "repo", obs.Display, "pr", obs.Number)
			return n, nil
		}
		// A held or manual-merge 090 is a person's step and posts its own
		// comment below; the plain "ready" line it replaces is dropped so
		// the card never reads ready next to the hold. Best effort.
		if _, err := c.writeStatusSectionWith(ctx, obs.Owner, obs.Repo, obs.Number, prstatus.KeyStageReady, "", prstatus.Write); err != nil {
			c.warn("stage labels: clearing the ready line on the status card failed", "repo", obs.Display, "pr", obs.Number, "error", err)
		}
	}
	if existing != nil {
		updated := stagelabels.EntryCommentUpdated(body, c.now())
		// Rewrites the comment the gate admitted when it was posted; an edit notifies nobody.
		if _, _, err := c.gh.Issues.EditComment(ctx, obs.Owner, obs.Repo, existing.GetID(), &gh.IssueComment{Body: gh.Ptr(updated)}); err != nil { // writeback:gated
			c.warn("stage labels: entry comment edit failed", "repo", obs.Display, "pr", obs.Number, "stage", route.Stage.String(), "error", err)
			return 0, err
		}
		store.MarkEntryCommentedCause(key, obs.HeadSHA, cause)
		store.MarkEntryCommentedDecisionKey(key, decisionKey)
		store.MarkEntryCommentedTrustedMerges(key, route.TrustedAuthorMerges)
		if route.Stage == stagelabels.NeedsDecision {
			store.MarkDecisionCommentRetired(key, false)
		}
		c.info("stage labels: entry comment updated in place", "repo", obs.Display, "pr", obs.Number, "stage", route.Stage.String(), "reasons", route.Reasons)
		return 0, nil
	}
	if _, _, err := c.gh.Issues.CreateComment(ctx, obs.Owner, obs.Repo, obs.Number, &gh.IssueComment{Body: gh.Ptr(body)}); err != nil {
		c.warn("stage labels: entry comment failed", "repo", obs.Display, "pr", obs.Number, "stage", route.Stage.String(), "error", err)
		return 0, err
	}
	store.MarkEntryCommentedCause(key, obs.HeadSHA, cause)
	store.MarkEntryCommentedDecisionKey(key, decisionKey)
	store.MarkEntryCommentedTrustedMerges(key, route.TrustedAuthorMerges)
	if route.Stage == stagelabels.NeedsDecision {
		store.MarkDecisionCommentRetired(key, false)
	}
	c.info("stage labels: entry comment posted", "repo", obs.Display, "pr", obs.Number, "stage", route.Stage.String(), "reasons", route.Reasons)
	return 1, nil
}

// readyCardMarker stamps the 090 status-card line. It deliberately is not
// stagelabels.ReadyCommentMarker: findOwnEntryComment would read a card
// carrying that marker as the entry comment and overwrite the whole card.
const readyCardMarker = "<!-- hive:stage-ready-card -->"

// readyEntryFolds reports whether a 090 entry is the plain "ready for a
// human merge" note that quiet mode writes as the stage-ready line of the
// PR's hive:status card (hivecommons/hive#18606): the PR's only objection is
// the author's trust tier and the stage/090 label and tracker already show
// it. A held head (a sentinel alert or hold label, route.Gates) or an
// approved manual-merge route asks a person for a specific step, so it
// keeps its own notifying comment, as does every 085 entry.
func readyEntryFolds(route stagelabels.Route) bool {
	return route.Stage == stagelabels.ReadyForHumanMerge && !route.ManualMerge && len(route.Gates) == 0
}

// readyCardSection is body (a stagelabels.ReadyComment) as a status-card
// section: the same text under readyCardMarker.
func readyCardSection(body string) string {
	return strings.Replace(body, stagelabels.ReadyCommentMarker, readyCardMarker, 1)
}

// findOwnEntryComment returns the hive's existing entry comment carrying
// marker on the PR, or nil. Only a comment the hive's App login wrote
// counts: anyone can type the marker, and the hive must never edit a
// stranger's comment. A list failure reads as "none", so the entry is
// posted rather than lost.
func (c *Engine) findOwnEntryComment(ctx context.Context, obs stageObservation, marker string) *gh.IssueComment {
	if marker == "" || c == nil || c.transport == nil {
		return nil
	}
	app := normalizeBotLogin(c.transport.AppBotLogin())
	if app == "" {
		return nil
	}
	comments, err := c.listIssueComments(ctx, obs.Owner, obs.Repo, obs.Number)
	if err != nil {
		c.warn("stage labels: could not list comments for the entry upsert", "repo", obs.Display, "pr", obs.Number, "error", err)
		return nil
	}
	for _, cm := range comments {
		if cm == nil || !strings.Contains(cm.GetBody(), marker) || normalizeBotLogin(cm.GetUser().GetLogin()) != app {
			continue
		}
		return cm
	}
	return nil
}

// workflowApprovalSnippet appends the self-contained ok-to-test workflow,
// rendered for this hive's own App login, to the 085 entry when held runs
// stayed `action_required` past the grace period (the repository most likely
// lacks the workflow). It contains no `uses:` reference so it installs under
// restrictive Actions policies and on GHES.
func (c *Engine) workflowApprovalSnippet(reason string) string {
	if !strings.HasPrefix(reason, workflowApprovalWorkflowMissingPrefix) {
		return ""
	}
	login := ""
	if c != nil && c.transport != nil {
		login = strings.TrimSpace(c.transport.AppBotLogin())
	}
	workflow := oktotest.Workflow(oktotest.Options{AppLogins: login})
	var b strings.Builder
	b.WriteString("\n\n<details><summary>Install <code>")
	b.WriteString(oktotest.WorkflowPath)
	b.WriteString("</code> (self-contained; commit it to the default branch)</summary>\n\n```yaml\n")
	b.WriteString(strings.TrimRight(workflow, "\n"))
	b.WriteString("\n```\n\n</details>")
	return b.String()
}

// fixDispatchStatusFor reads the review fixer's standing on obs's head for
// a PR the hive fixes: one it authored (hiveFixedPR), or a contributor's PR
// it adopted in place (adoptedInPlace, the store's in-place adoption
// record), whose branch the hive's fixer pushes. ok is false when the
// engine has no dispatch reader or the PR is neither (the hive never fixes
// a PR it did not open or adopt in place).
func (c *Engine) fixDispatchStatusFor(obs stageObservation, pass *stageengine.PRPassFacts, adoptedInPlace bool) (review.FixDispatchStatus, bool) {
	if c == nil || c.fixDispatch == nil || obs.Number <= 0 {
		return review.FixDispatchStatus{}, false
	}
	if !hiveFixedPR(obs, pass) && !adoptedInPlace {
		return review.FixDispatchStatus{}, false
	}
	status, ok := c.fixDispatch(obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA)
	if ok {
		// A person's direction recorded after the fixer gave up earns the
		// head one more fix, which the dispatcher kicks on its next cycle
		// (review.DirectionGrantOpen, hivecommons/hive#23538): until it
		// does, the PR stays fixing instead of re-parking at 085.
		status = status.WithDirectionGrant(c.humanChangeRequests, obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA)
	}
	return status, ok
}

// hiveFixedPR reports whether obs is the hive's own PR for the fixer's
// standing: the self lane, the App's login, or the hive author kind.
func hiveFixedPR(obs stageObservation, pass *stageengine.PRPassFacts) bool {
	return obs.Lane == stageLaneSelf || (pass != nil && pass.AuthorIsApp) || obs.AuthorKind == authorkind.Hive
}

// fixerExhaustedRoute is the 085 route (and so the entry comment, once per
// head) for a PR whose fixer gave up (hivecommons/hive#15744): the hive's
// own, or, with contributor set, a contributor's PR it adopted in place
// (stagelabels.FixerExhaustedContributorRoute: approve leads, no fixer run
// promised).
func (c *Engine) fixerExhaustedRoute(obs stageObservation, fixer review.FixDispatchStatus, reauthoredFrom int, contributor bool) stagelabels.Route {
	v := obs.Detail.Verdict
	if !obs.Detail.VerdictKnown {
		v = c.contributorLaneVerdictFor(obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA)
	}
	summary := fixerExhaustedSummary(v, obs.LaneReason)
	if contributor {
		return withRerouteSpent(stagelabels.FixerExhaustedContributorRoute(obs.HeadSHA, fixer.Attempts, summary), fixer.Rerouted)
	}
	return withRerouteSpent(stagelabels.FixerExhaustedRoute(obs.HeadSHA, fixer.Attempts, summary, reauthoredFrom), fixer.Rerouted)
}

// withRerouteSpent names a spent reroute in the 085 route's reasons when
// the dispatch state records rerouted attempts (FixDispatchStatus.Rerouted):
// fixes the reroute policy sent past the cap to a fixer agent the PR's
// earlier attempts never ran on, which did not clear the review either. It
// counts only attempts the reroute itself dispatched, never the attempt
// count past the cap, so an attempt a direction or regression grant allowed
// — or a hive with the reroute disabled — never reads as a reroute.
func withRerouteSpent(r stagelabels.Route, rerouted int) stagelabels.Route {
	if rerouted <= 0 {
		return r
	}
	word := "attempt"
	if rerouted != 1 {
		word = "attempts"
	}
	r.Reasons = append(r.Reasons, "the reroute policy spent "+strconv.Itoa(rerouted)+" extra "+word+" past the fix cap on another fixer agent too, and the review still blocks")
	return r
}

// botAuthorFinding returns the author login when obs is another bot's PR
// (review.bot_authors, never this hive's App or agents, never an adoption)
// that the reviewer swarm asked to change on its head and that would
// otherwise return to its author at 071; "" otherwise. A person's own
// change request is left to the usual route.
func (c *Engine) botAuthorFinding(obs stageObservation, pass *stageengine.PRPassFacts, verdict stageVerdict) string {
	if c == nil || c.reviewBotAuthors == nil || verdict.Terminal || verdict.Stage != fixingStage(obs) {
		return ""
	}
	if obs.Lane == stageLaneSelf || (pass != nil && pass.AuthorIsApp) || obs.AuthorKind == authorkind.Hive || hasLabelFold(obs.Labels, stagelabels.AdoptedByHive.Label()) {
		return ""
	}
	d := obs.Detail
	if !d.VerdictKnown {
		// The lanes that hand a PR to the human route read the verdict
		// there, not into the observation.
		d.Verdict, d.VerdictKnown = c.contributorLaneVerdictFor(obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA), true
	}
	if strings.TrimSpace(d.HumanChangeRequester) != "" || !verdictBlocks(d) {
		return ""
	}
	app := ""
	if c.transport != nil {
		app = c.transport.AppBotLogin()
	}
	login := strings.TrimSpace(obs.Author)
	if !review.IsBotAuthor(login, c.reviewBotAuthors(), app) {
		return ""
	}
	return login
}

// botAuthorFindingRoute is the 085 route (and so the entry comment, once
// per head) for botAuthorFinding's PR.
func (c *Engine) botAuthorFindingRoute(obs stageObservation, bot string) stagelabels.Route {
	v := obs.Detail.Verdict
	if !obs.Detail.VerdictKnown {
		v = c.contributorLaneVerdictFor(obs.Owner+"/"+obs.Repo, obs.Number, obs.HeadSHA)
	}
	summary := ""
	for _, s := range v.HumanSummaries {
		if s = strings.TrimSpace(s); s != "" {
			summary = firstLine(s)
			break
		}
	}
	return stagelabels.BotAuthorFindingRoute(obs.HeadSHA, bot, obs.BaseRef, summary)
}

// fixerExhaustedSummary is the reviewer's one-line reason the fixer kept
// failing to clear: the first human summary, else the decision question or
// directive, else the lane's reason in words.
func fixerExhaustedSummary(v ContributorLaneVerdict, laneReason string) string {
	for _, s := range v.HumanSummaries {
		if s = strings.TrimSpace(s); s != "" {
			return firstLine(s)
		}
	}
	if q := strings.TrimSpace(v.DecisionQuestion); q != "" {
		return firstLine(q)
	}
	if d := strings.TrimSpace(v.DecisionDirective); d != "" {
		return firstLine(d)
	}
	r := strings.TrimSpace(laneReason)
	for _, prefix := range []string{"contributor-lane:", "reviewer-verdict:"} {
		r = strings.TrimPrefix(r, prefix)
	}
	return strings.NewReplacer("-", " ", "_", " ").Replace(r)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}
