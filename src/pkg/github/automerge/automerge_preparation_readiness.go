package automerge

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

const preparationMaxPredecessors = 3

var preparationReference = regexp.MustCompile(`#([1-9][0-9]*)|/(pull|issues)/([1-9][0-9]*)`)

// Missing evidence is different from a known pending verdict. Only the latter
// can yield priority to an independently admitted successor.
func (c *Engine) preparationReadiness(ctx context.Context, owner, repo string, pr *gh.PullRequest, lane string) (ready, known bool) {
	if lane != stageLaneSelf && lane != stageLaneTrusted {
		return false, false
	}
	st, requirementsKnown, err := c.commitCIForPRSkipping(ctx, owner, repo, pr.GetBase().GetRef(), pr.GetHead().GetSHA(), pr.GetNumber(), time.Time{}, newExpectedCheckCache(), nil)
	if err != nil || !requirementsKnown {
		return false, false
	}
	if !st.Green {
		// Unprotected bases use observed CI evidence rather than required
		// context names. These are explicit in-flight observations too;
		// missing/stale evidence and dispatch-age reasons remain unknown.
		pending := strings.HasPrefix(st.Reason, "required-check-pending:") || st.Reason == "status-pending" || st.Reason == "check-pending"
		return false, len(st.MissingRequired) == 0 && stageengine.ClassifyCIReason(st.Reason) == stageengine.CIReasonPending && pending
	}
	if gate := c.currentReviewGate(); gate != nil && gate.effectiveMode() == ReviewGateModeEnforce {
		if gate.Verdict == nil {
			return false, false
		}
		verdict := gate.Verdict(owner+"/"+repo, pr.GetNumber(), pr.GetHead().GetSHA())
		if !verdict.Loaded || !verdict.Found {
			return false, false
		}
		return verdict.Approved, true
	}
	return true, true
}

func (c *Engine) preparationCompleted(ctx context.Context, owner, repo string, pr *gh.PullRequest, attempt preparationAttempt) bool {
	if !attempt.AuthoritativeBase || attempt.Head == "" || attempt.Base == "" || pr.GetHead().GetSHA() == attempt.Head {
		return false
	}
	for _, ancestor := range []string{attempt.Head, attempt.Base} {
		cmp, _, err := c.gh.Repositories.CompareCommits(ctx, owner, repo, ancestor, pr.GetHead().GetSHA(), &gh.ListOptions{PerPage: 1})
		if err != nil || (cmp.GetStatus() != "ahead" && cmp.GetStatus() != "identical") {
			return false
		}
	}
	return true
}

func (c *Engine) preparationFiles(ctx context.Context, owner, repo string, pr *gh.PullRequest) ([]string, error) {
	if pr.GetChangedFiles() <= 0 {
		return nil, fmt.Errorf("unknown changed-file count")
	}
	var files []string
	count := 0
	opts := &gh.ListOptions{PerPage: 100}
	for page := 0; page < mergeTrainFilesPages; page++ {
		list, resp, err := c.gh.PullRequests.ListFiles(ctx, owner, repo, pr.GetNumber(), opts)
		if err != nil {
			return nil, err
		}
		for _, f := range list {
			if f.GetFilename() == "" {
				return nil, fmt.Errorf("unknown changed path")
			}
			count++
			files = append(files, f.GetFilename())
			if f.GetPreviousFilename() != "" {
				files = append(files, f.GetPreviousFilename())
			}
		}
		if resp == nil || resp.NextPage == 0 {
			if count != pr.GetChangedFiles() {
				return nil, fmt.Errorf("incomplete changed paths")
			}
			return files, nil
		}
		opts.Page = resp.NextPage
	}
	return nil, fmt.Errorf("changed paths exceed bounded pagination")
}

func preparationClaims(pr *gh.PullRequest, fullRepo string) ([]int, bool) {
	text := pr.GetTitle() + "\n" + pr.GetBody()
	claims := hgithub.ParseClaimedIssues(text, fullRepo)
	if len(claims) == 0 || len(hgithub.ParseReferencedIssues(text, fullRepo)) != 0 {
		return nil, false
	}
	var numbers []int
	for _, ref := range claims {
		if ref.Repo != "" && !strings.EqualFold(ref.Repo, fullRepo) {
			return nil, false
		}
		numbers = append(numbers, ref.Issue)
	}
	// An additional reference is ambiguous, not an inferred dependency.
	// The existing native issue graph must explain the relationships.
	for _, match := range preparationReference.FindAllStringSubmatch(text, -1) {
		n, _ := strconv.Atoi(match[1])
		if match[2] == "issues" {
			n, _ = strconv.Atoi(match[3])
		}
		if match[2] == "pull" || !slices.Contains(numbers, n) {
			return nil, false
		}
	}
	return numbers, true
}

// preparationClaimsClear returns both PRs' claimed issues when every claim is
// known and no claimed issue has blocking dependency evidence.
func (c *Engine) preparationClaimsClear(ctx context.Context, owner, repo string, a, b *gh.PullRequest) ([]int, []int, bool) {
	fullRepo := owner + "/" + repo
	ac, ak := preparationClaims(a, fullRepo)
	bc, bk := preparationClaims(b, fullRepo)
	if !ak || !bk {
		return nil, nil, false
	}
	for _, n := range append(slices.Clone(ac), bc...) {
		blocked, known, err := hgithub.ReadIssueDependencyEvidence(ctx, c.gh, owner, repo, n)
		if err != nil || !known || blocked {
			return nil, nil, false
		}
	}
	return ac, bc, true
}

func (c *Engine) preparationIndependent(ctx context.Context, owner, repo string, a, b *gh.PullRequest) bool {
	if mergeTrainAdoptionPair(a, b) || a.GetHead().GetSHA() == b.GetHead().GetSHA() {
		return false
	}
	ac, bc, ok := c.preparationClaimsClear(ctx, owner, repo, a, b)
	if !ok {
		return false
	}
	for _, n := range ac {
		if slices.Contains(bc, n) {
			return false
		}
	}
	af, err := c.preparationFiles(ctx, owner, repo, a)
	if err != nil {
		return false
	}
	bf, err := c.preparationFiles(ctx, owner, repo, b)
	if err != nil {
		return false
	}
	for _, file := range af {
		// Only a shared path that can affect a build or test makes two
		// refreshes collide. Documentary paths (docsOnlyRoots,
		// docsOnlyRootFiles, root *.md) are ignored: sharing a prose line
		// cannot invalidate either head's CI evidence, so a ready successor
		// must not queue behind an unready front merely because both PRs
		// touched the same contributor documentation. A shared code, script,
		// workflow, build, asset, or config path still requires the
		// successor to wait for the front.
		if slices.Contains(bf, file) && !isDocsOnlyPath(file) {
			return false
		}
	}
	cmp, _, err := c.gh.Repositories.CompareCommits(ctx, owner, repo, a.GetHead().GetSHA(), b.GetHead().GetSHA(), &gh.ListOptions{PerPage: 1})
	return err == nil && cmp.GetStatus() == "diverged"
}

// preparationOnlyAwaitsInFlightRun reports whether front is green and approved
// and the merge gate (ciAwarenessGate) still waits for a workflow run on its
// head. Whether that run is advisory, or one the gate cannot prove advisory
// (without declared required_checks every run holds as required), does not
// matter here: the gate, not the refresh slot, waits for it, and the slot does
// nothing for front until the run ends. It also asks that merging candidate
// leaves front as tested, the rule by which candidate may already merge past
// it (preparationOwnerHoldsSuccessor). Otherwise every pass would cost front a
// refresh, which starts the same run again, and it could be passed for ever.
func (c *Engine) preparationOnlyAwaitsInFlightRun(ctx context.Context, owner, repo string, candidate, front *gh.PullRequest, lane string) bool {
	if !c.outsideMergeIsHarmless(owner, repo) {
		return false
	}
	if ready, known := c.preparationReadiness(ctx, owner, repo, front, lane); !ready || !known {
		return false
	}
	reason, err := c.ciAwarenessMergeGate(ctx, owner, repo, front, front.GetHead().GetSHA())
	return err == nil && strings.HasPrefix(reason, prstage.CIAwarenessReasonInFlight+":") &&
		c.preparationLeavesFrontAlone(ctx, owner, repo, candidate.GetNumber(), candidate.GetHead().GetSHA(), front)
}

func (c *Engine) preparationMayPass(ctx context.Context, owner, repo, base string, candidate, predecessor *gh.PullRequest, callerLane, lane string) bool {
	if c.strictBaseObserved(owner + "/" + repo) {
		// GitHub requires up-to-date branches here: only one head can merge
		// per base tip, so a second refresh while the first one's CI runs
		// is a CI run paid again after the first merges
		// (hivecommons/hive#26219). The line keeps its order.
		return false
	}
	tip, _, err := c.gh.Repositories.GetBranch(ctx, owner, repo, base, 0)
	if err != nil || tip.GetCommit().GetSHA() == "" {
		return false
	}
	candidateReady, candidateKnown := c.preparationReadiness(ctx, owner, repo, candidate, callerLane)
	if !candidateReady || !candidateKnown {
		return false
	}
	if c.preparationOnlyAwaitsInFlightRun(ctx, owner, repo, candidate, predecessor, lane) {
		return true
	}
	ready, known := c.preparationReadiness(ctx, owner, repo, predecessor, lane)
	if !known || ready || !c.preparationIndependent(ctx, owner, repo, candidate, predecessor) {
		return false
	}
	// Paths and dependency reads are not a head/base admission proof.
	// Recheck both PR payloads, including mutable bodies and labels.
	for _, before := range []*gh.PullRequest{candidate, predecessor} {
		after, _, err := c.gh.PullRequests.Get(ctx, owner, repo, before.GetNumber())
		if err != nil || after.GetHead().GetSHA() != before.GetHead().GetSHA() ||
			after.GetBody() != before.GetBody() || after.GetTitle() != before.GetTitle() ||
			after.GetChangedFiles() != before.GetChangedFiles() || !slices.Equal(labelNames(after.Labels), labelNames(before.Labels)) ||
			c.preparationInvalidPR(after, base, false) != "" {
			return false
		}
	}
	ready, known = c.preparationReadiness(ctx, owner, repo, predecessor, lane)
	if !known || ready {
		return false
	}
	// Deliberate re-read: claims and dependency evidence may have changed since
	// the independence check above.
	if _, _, ok := c.preparationClaimsClear(ctx, owner, repo, candidate, predecessor); !ok {
		return false
	}
	candidateReady, candidateKnown = c.preparationReadiness(ctx, owner, repo, candidate, callerLane)
	liveTip, _, err := c.gh.Repositories.GetBranch(ctx, owner, repo, base, 0)
	return candidateReady && candidateKnown && err == nil && liveTip.GetCommit().GetSHA() == tip.GetCommit().GetSHA()
}
