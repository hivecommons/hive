package github

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

const (
	// DefaultSharedCIRerunMaxPRs caps how many PRs one sweep pass re-runs or,
	// for a build-file fix, updates from their base.
	DefaultSharedCIRerunMaxPRs = 10
	// DefaultSharedCIRerunLookback is how long after a [shared-ci] incident
	// closes the sweep keeps looking for PRs stamped with its marker.
	DefaultSharedCIRerunLookback = 72 * time.Hour

	// sharedCIRerunForbiddenTTL is how long a refused rerun suppresses further
	// rerun attempts (and the warning) for that repo.
	sharedCIRerunForbiddenTTL = time.Hour

	sharedCIIncidentTitlePrefix = "[shared-ci]"
	sharedCIRerunMaxIssuePages  = 3
)

// sharedCIRerunMarkerRE matches the marker the rerun sweep stamps on the PR
// after re-running its failed jobs or updating its base for incident <n>.
// It is the durable once-per-PR-per-incident record; sharedCIMarkerRE does
// not match it.
var sharedCIRerunMarkerRE = regexp.MustCompile(`<!-- hive-shared-ci-rerun-([1-9][0-9]*) -->`)

// sharedCILiftedMarkerRE matches the marker that says the deferral to
// incident <n> was lifted on this PR (hivecommons/hive#17500). The sweep
// stamps it next to the rerun marker; either one dedupes.
var sharedCILiftedMarkerRE = regexp.MustCompile(`<!-- hive-shared-ci-lifted-([1-9][0-9]*) -->`)

func sharedCIRerunMarker(incident int) string {
	return fmt.Sprintf("<!-- hive-shared-ci-rerun-%d -->", incident)
}

func sharedCILiftedMarker(incident int) string {
	return fmt.Sprintf("<!-- hive-shared-ci-lifted-%d -->", incident)
}

// SharedCIRerunOptions bounds one SweepSharedCIReruns pass.
type SharedCIRerunOptions struct {
	// MaxPRs caps PRs re-run or updated from their base per pass;
	// non-positive means DefaultSharedCIRerunMaxPRs.
	MaxPRs int
	// Lookback is how far back a closed incident still triggers re-runs;
	// non-positive means DefaultSharedCIRerunLookback.
	Lookback time.Duration
	Audit    func(SharedCIRerunEvent)
	// SkipRepo, when set, leaves a repository out of the pass before any
	// API call: the CI pressure gate parks re-runs on a repo whose queue is
	// busy or worse (hivecommons/hive#22650).
	SkipRepo func(repo string) bool
	// Now overrides the clock in tests.
	Now func() time.Time
}

// SharedCIRerunEvent records one PR whose failed jobs were re-run, or whose
// base was merged in because a build-file fix closed its incident.
type SharedCIRerunEvent struct {
	Repo      string
	Number    int
	HeadSHA   string
	Incidents []int
	RunIDs    []int64
	// BaseUpdated says the base was merged in instead of a re-run: a merged
	// build-file fix closed the incident and this hive-authored PR was
	// behind its base. RunIDs is empty.
	BaseUpdated bool
}

// SharedCIRerunResult summarizes one pass.
type SharedCIRerunResult struct {
	Incidents int
	Seen      int
	Rerun     []SharedCIRerunEvent
	Skipped   int
}

// sharedCIRerunSeen memoizes a PR that needed no action, so later passes skip
// re-listing its comments until the PR or the set of incidents over for its
// base changes.
type sharedCIRerunSeen struct {
	updatedAt time.Time
	incidents string
	block     SharedCIRerunBlock
}

// SharedCIRerunBlock is an observed permission refusal, not a CI verdict.
type SharedCIRerunBlock struct {
	HeadSHA string
	RunID   int64
}

// SharedCIRerunBlocked returns the recovery step owed on this exact head.
// The block survives the retry cooldown until a sweep observes recovery.
func (c *Client) SharedCIRerunBlocked(repo string, number int, head string) (SharedCIRerunBlock, bool) {
	owner, name := c.splitRepo(repo)
	c.sharedCIRerunMu.Lock()
	defer c.sharedCIRerunMu.Unlock()
	seen := c.sharedCIRerunSeen[fmt.Sprintf("%s/%s#%d", owner, name, number)]
	return seen.block, seen.block.RunID != 0 && seen.block.HeadSHA == head
}

func (c *Client) hasSharedCIRerunBlocks(owner, repo string) bool {
	c.sharedCIRerunMu.Lock()
	defer c.sharedCIRerunMu.Unlock()
	for key, seen := range c.sharedCIRerunSeen {
		if strings.HasPrefix(key, owner+"/"+repo+"#") && seen.block.RunID != 0 {
			return true
		}
	}
	return false
}

// SweepSharedCIReruns re-runs the failed jobs on open PRs that a fix lane
// deferred to a [shared-ci] incident (`<!-- hive-shared-ci-<n> -->`), or that
// the incident's tracker lists, once that incident is over, so a PR left red
// by the broken baseline gets a fresh verdict without a human pushing or
// clicking re-run (hivecommons/hive#12253). An incident is over when it is
// closed, or, while it stays open, once its check has completed green on the
// PR's base tip after the incident was filed: the hive never closes a
// tracker itself (#17546), and an outside outage that ends on its own
// (projectbluefin/utah#1336, codeberg.org DNS) left every PR red until a
// person closed it. It pushes nothing to any other author's branch, so the
// re-run applies to every author, bot branches included; when the incident
// was closed by a merged build-file change, a PR one of the hive's own
// accounts authored is updated from its base instead (write-back gated as
// a base refresh, falling back to the re-run when refused), because a
// re-run would reuse the merge ref the failed run already computed. A
// refresh error leaves the incident pending for the next pass. Each
// PR is acted on at most once per incident: the
// `<!-- hive-shared-ci-rerun-<n> -->` comment it leaves afterwards is the
// dedupe record.
func (c *Client) SweepSharedCIReruns(ctx context.Context, opts SharedCIRerunOptions) (*SharedCIRerunResult, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	maxPRs := opts.MaxPRs
	if maxPRs <= 0 {
		maxPRs = DefaultSharedCIRerunMaxPRs
	}
	lookback := opts.Lookback
	if lookback <= 0 {
		lookback = DefaultSharedCIRerunLookback
	}
	now := time.Now()
	if opts.Now != nil {
		now = opts.Now()
	}
	ctx = WithRESTCaller(ctx, "hive:shared_ci_rerun")
	result := &SharedCIRerunResult{}

	for _, repo := range c.getRepos() {
		if len(result.Rerun) >= maxPRs {
			break
		}
		if opts.SkipRepo != nil && opts.SkipRepo(repo) {
			continue
		}
		owner, repoName := c.splitRepo(repo)
		incs := &sharedCIRerunIncidents{listed: map[int]map[int]bool{}, buildFileFix: map[int]int{}}
		closed, err := c.recentlyClosedSharedCIIncidents(ctx, owner, repoName, now.Add(-lookback), incs.listed)
		if err != nil {
			return result, err
		}
		incs.closed = closed
		if incs.recovered, err = c.recoveredOpenSharedCIIncidents(ctx, owner, repoName, incs.listed); err != nil {
			return result, err
		}
		if len(closed) == 0 && len(incs.recovered) == 0 && !c.hasSharedCIRerunBlocks(owner, repoName) {
			continue
		}
		result.Incidents += len(closed) + len(incs.recovered)
		prs, err := c.listOpenPRsForSupersessionSweep(ctx, owner, repoName)
		if err != nil {
			return result, err
		}
		for _, pr := range prs {
			if len(result.Rerun) >= maxPRs {
				break
			}
			if pr == nil {
				continue
			}
			result.Seen++
			event, ok, err := c.trySharedCIRerun(ctx, repo, owner, repoName, pr, incs)
			if IsBaseRefreshAwaitingAdmission(err) {
				// A native-stack layer or a merge-train member: a deliberate
				// deferral that recurs every pass until the stack or train
				// clears, so it must not end the pass for later PRs and
				// repos (as in the supersession sweep, hivecommons/hive#24640).
				// Nothing was stamped or memoized: the next pass retries.
				result.Skipped++
				c.logger.Debug("shared-ci rerun: skipped PR whose base refresh is deferred", "repo", repo, "pr", pr.GetNumber(), "reason", err)
				continue
			}
			if err != nil {
				return result, err
			}
			if !ok {
				result.Skipped++
				continue
			}
			result.Rerun = append(result.Rerun, event)
			if opts.Audit != nil {
				opts.Audit(event)
			}
		}
	}
	return result, nil
}

// sharedCIRerunIncidents is what one repository's [shared-ci] incidents
// say for one sweep pass.
type sharedCIRerunIncidents struct {
	// closed are the incidents closed as completed within the lookback.
	closed map[int]bool
	// recovered are the open incidents whose check has completed green on a
	// base tip of the repository since the incident was filed. A PR is due
	// a rerun for one only when the check passed on its own base.
	recovered map[int]sharedCIOpenIncident
	// listed maps an incident to the PRs its tracker body names.
	listed map[int]map[int]bool
	// buildFileFix memoizes, per closed incident, the merged pull request
	// that closed it through a CI-owning (build-file) change, or 0 when it
	// has none: no closing pull request, a file listing that failed or
	// truncated, or no build file touched. Rebuilt each pass; the lookups
	// cost one GraphQL read and one file listing per closed incident.
	buildFileFix map[int]int
}

// sharedCIOpenIncident is an open incident's check and filing time.
type sharedCIOpenIncident struct {
	check  string
	opened time.Time
}

// eligibleFor is the incidents over for a PR on baseRef: every closed one,
// and each open one whose check passed on that base after it was filed (on
// any base of the repo when the PR's base is unknown).
func (s *sharedCIRerunIncidents) eligibleFor(c *Client, owner, repo, baseRef string) map[int]bool {
	out := maps.Clone(s.closed)
	if out == nil {
		out = map[int]bool{}
	}
	for n, inc := range s.recovered {
		if c.baseRed.greenAfter(owner, repo, baseRef, inc.check, inc.opened) {
			out[n] = true
		}
	}
	return out
}

// listedFor is the incidents whose tracker lists PR number, ascending.
func (s *sharedCIRerunIncidents) listedFor(number int) []int {
	var out []int
	for n, prs := range s.listed {
		if prs[number] {
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

// sharedCITrackerPRLineRE matches the line of a [shared-ci] tracker body
// that lists the PRs failing its check: the hive's own tracker ("- Open
// pull requests failing it (18): #1, #2") or an agent's ("Affected PRs:
// #1274, #1295").
var sharedCITrackerPRLineRE = regexp.MustCompile(`(?im)^[ \t>*-]*(?:open pull requests failing it(?: \(\d+\))?|affected (?:prs|pull requests))\**:\**(.*)$`)

var sharedCITrackerPRRefRE = regexp.MustCompile(`#([1-9][0-9]*)\b`)

// sharedCITrackerListedPRs returns the PR numbers a tracker body lists.
func sharedCITrackerListedPRs(body string) map[int]bool {
	var out map[int]bool
	for _, line := range sharedCITrackerPRLineRE.FindAllStringSubmatch(body, -1) {
		for _, m := range sharedCITrackerPRRefRE.FindAllStringSubmatch(line[1], -1) {
			if n, err := strconv.Atoi(m[1]); err == nil {
				if out == nil {
					out = map[int]bool{}
				}
				out[n] = true
			}
		}
	}
	return out
}

// trustedSharedCITrackerListedPRs is sharedCITrackerListedPRs for a tracker
// one of the hive's own accounts wrote (its sweep's tracker, or an agent's
// filed for help): anyone can open an issue under the `[shared-ci]` title, and
// a stranger's list must not pick which PRs the hive re-runs (#18946 review).
// A hive that cannot name its own accounts trusts every author, as the other
// hive-authorship checks do. Marker-stamped PRs are unaffected.
func (c *Client) trustedSharedCITrackerListedPRs(issue *gh.Issue) map[int]bool {
	prs := sharedCITrackerListedPRs(issue.GetBody())
	if len(prs) == 0 || c.isHiveAccount(issue.GetUser()) || !c.knowsOwnAccounts() {
		return prs
	}
	return nil
}

// recoveredOpenSharedCIIncidents returns the open [shared-ci] incidents in
// owner/repo whose check has completed green on a base tip since the
// incident was filed, and records the PRs each one's tracker lists. The
// green times come from the base-red gate's own base-tip reads
// (baseRedMemory.noteGreen); with none recorded for the repo it lists
// nothing.
func (c *Client) recoveredOpenSharedCIIncidents(ctx context.Context, owner, repo string, listed map[int]map[int]bool) (map[int]sharedCIOpenIncident, error) {
	if !c.baseRed.anyGreen(owner, repo) {
		return nil, nil
	}
	open, err := c.openSharedCIIncidentIssues(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	var out map[int]sharedCIOpenIncident
	for check, issue := range open {
		opened := issue.GetCreatedAt().Time
		if opened.IsZero() || !c.baseRed.greenAfter(owner, repo, "", check, opened) {
			continue
		}
		if out == nil {
			out = map[int]sharedCIOpenIncident{}
		}
		out[issue.GetNumber()] = sharedCIOpenIncident{check: check, opened: opened}
		if prs := c.trustedSharedCITrackerListedPRs(issue); len(prs) > 0 {
			listed[issue.GetNumber()] = prs
		}
	}
	return out, nil
}

// recentlyClosedSharedCIIncidents returns the [shared-ci] incident issues in
// owner/repo closed at or after since, and records in listed the PRs each
// one's tracker body names. Incidents closed as not planned are excluded,
// matching .github/scripts/pr-auto-update.sh: nothing was fixed.
func (c *Client) recentlyClosedSharedCIIncidents(ctx context.Context, owner, repo string, since time.Time, listed map[int]map[int]bool) (map[int]bool, error) {
	opts := &gh.IssueListByRepoOptions{
		State:       "closed",
		Sort:        "updated",
		Direction:   "desc",
		Since:       cacheableSince(since), // the closed_at filter below keeps the exact since
		ListOptions: gh.ListOptions{PerPage: 100},
	}
	out := map[int]bool{}
	for page := 0; page < sharedCIRerunMaxIssuePages; page++ {
		issues, resp, err := c.client.Issues.ListByRepo(ctx, owner, repo, opts)
		if err != nil {
			return nil, fmt.Errorf("listing closed shared-CI incidents in %s/%s: %w", owner, repo, err)
		}
		for _, issue := range issues {
			if issue == nil || issue.IsPullRequest() {
				continue
			}
			if !strings.HasPrefix(strings.TrimSpace(issue.GetTitle()), sharedCIIncidentTitlePrefix) {
				continue
			}
			if strings.EqualFold(issue.GetStateReason(), "not_planned") {
				continue
			}
			if issue.ClosedAt == nil || issue.GetClosedAt().Time.Before(since) {
				continue
			}
			out[issue.GetNumber()] = true
			if prs := c.trustedSharedCITrackerListedPRs(issue); len(prs) > 0 && listed != nil {
				listed[issue.GetNumber()] = prs
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.ListOptions.Page = resp.NextPage
	}
	return out, nil
}

func sharedCIIncidentSetKey(incidents map[int]bool) string {
	nums := make([]int, 0, len(incidents))
	for n := range incidents {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ",")
}

// pendingSharedCIReruns returns the incidents in over (closed, or open and
// recovered) that a PR's comments (oldest first) defer it to, or whose
// tracker lists it (listed), and that have not been re-run yet. A PR whose
// newest marker names an incident outside over is still deferred elsewhere
// and gets none.
func pendingSharedCIReruns(texts []string, over map[int]bool, listed ...int) []int {
	newest := newestSharedCIMarker(texts)
	if newest != 0 && !over[newest] {
		return nil
	}
	stamped := map[int]bool{}
	for _, n := range listed {
		stamped[n] = true
	}
	done := map[int]bool{}
	for _, text := range texts {
		for _, m := range sharedCIMarkerRE.FindAllStringSubmatch(text, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil {
				stamped[n] = true
			}
		}
		for _, m := range sharedCIRerunMarkerRE.FindAllStringSubmatch(text, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil {
				done[n] = true
			}
		}
		for _, m := range sharedCILiftedMarkerRE.FindAllStringSubmatch(text, -1) {
			if n, err := strconv.Atoi(m[1]); err == nil {
				done[n] = true
			}
		}
	}
	var out []int
	for n := range stamped {
		if over[n] && !done[n] {
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

func (c *Client) trySharedCIRerun(ctx context.Context, repo, owner, repoName string, pr *gh.PullRequest, incs *sharedCIRerunIncidents) (SharedCIRerunEvent, bool, error) {
	if labels := labelNames(pr.Labels); c.isHeld(labels) || c.isExempt(labels) {
		return SharedCIRerunEvent{}, false, nil
	}
	if _, carried := c.CarriedIn(repo, pr.GetNumber(), pr.GetHead().GetSHA()); carried {
		// Carried by an open stack PR: re-run the stack, not the
		// constituent (hivecommons/hive#22615). Not memoised, so the PR is
		// looked at again once its stack is gone.
		return SharedCIRerunEvent{}, false, nil
	}
	// The memo is keyed on the incidents over for this PR's own base, not
	// the repo's: a PR seen while its base was still red must be looked at
	// again once that base goes green, though nothing else changed.
	over := incs.eligibleFor(c, owner, repoName, pr.GetBase().GetRef())
	incidentKey := sharedCIIncidentSetKey(over)
	seenKey := fmt.Sprintf("%s/%s#%d", owner, repoName, pr.GetNumber())
	updatedAt := pr.GetUpdatedAt().Time
	c.sharedCIRerunMu.Lock()
	prev, known := c.sharedCIRerunSeen[seenKey]
	c.sharedCIRerunMu.Unlock()
	if known && prev.incidents == incidentKey && prev.updatedAt.Equal(updatedAt) && prev.block.RunID == 0 {
		return SharedCIRerunEvent{}, false, nil
	}
	markSeen := func() {
		c.sharedCIRerunMu.Lock()
		if c.sharedCIRerunSeen == nil {
			c.sharedCIRerunSeen = map[string]sharedCIRerunSeen{}
		}
		c.sharedCIRerunSeen[seenKey] = sharedCIRerunSeen{updatedAt: updatedAt, incidents: incidentKey}
		c.sharedCIRerunMu.Unlock()
	}
	markBlocked := func(runID int64) {
		c.sharedCIRerunMu.Lock()
		defer c.sharedCIRerunMu.Unlock()
		if c.sharedCIRerunSeen == nil {
			c.sharedCIRerunSeen = map[string]sharedCIRerunSeen{}
		}
		c.sharedCIRerunSeen[seenKey] = sharedCIRerunSeen{
			updatedAt: updatedAt, incidents: incidentKey,
			block: SharedCIRerunBlock{HeadSHA: pr.GetHead().GetSHA(), RunID: runID},
		}
	}

	comments, err := c.listIssueComments(ctx, owner, repoName, pr.GetNumber())
	if err != nil {
		return SharedCIRerunEvent{}, false, err
	}
	texts := make([]string, 0, len(comments))
	for _, cm := range comments {
		texts = append(texts, cm.GetBody())
	}
	if prev.block.RunID != 0 && prev.block.HeadSHA == pr.GetHead().GetSHA() {
		// Discovery's lookback must not strand an already-observed refusal.
		// Keep its incident eligible without broadening discovery for other PRs.
		for _, raw := range strings.Split(prev.incidents, ",") {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				over[n] = true
			}
		}
		incidentKey = sharedCIIncidentSetKey(over)
	}
	incidents := pendingSharedCIReruns(texts, over, incs.listedFor(pr.GetNumber())...)
	if len(incidents) == 0 {
		markSeen()
		return SharedCIRerunEvent{}, false, nil
	}

	sha := pr.GetHead().GetSHA()
	runs, err := c.latestFailedWorkflowRuns(ctx, owner, repoName, sha)
	if err != nil {
		return SharedCIRerunEvent{}, false, err
	}
	if len(runs) == 0 {
		// Nothing red to re-run (already green, re-run by hand, or still
		// pending). No comment: the memo keeps this PR quiet until it changes.
		markSeen()
		return SharedCIRerunEvent{}, false, nil
	}

	if saturated, queued := c.rerunQueueSaturated(ctx, owner, repoName); saturated {
		// Not memoised: the next pass retries once the runner queue drains.
		c.logger.Info("shared-ci rerun deferred: runner queue saturated", "repo", repo, "pr", pr.GetNumber(), "queued", queued)
		return SharedCIRerunEvent{}, false, nil
	}
	event := SharedCIRerunEvent{Repo: repo, Number: pr.GetNumber(), HeadSHA: sha, Incidents: incidents}

	// A closed incident that a merged build-file fix closed cannot be
	// repaired by a re-run: a re-run reuses the merge ref the failed run
	// already computed, so the fix never reaches the jobs it broke
	// (hivecommons/hive#27773). A PR one of the hive's own accounts authored
	// gets the base merged in instead — pinned to this head, gated as a base
	// refresh. A refusal (write-back gate, conflict, branch already
	// current) falls back to the re-run below. Other authors' branches are
	// only re-run, and an open tracker that recovered with no closing pull
	// request is re-run only.
	if c.isHiveAccount(pr.GetUser()) {
		if fixIncidents, fixPR := c.sharedCIBuildFileIncidents(ctx, owner, repoName, incs, incidents); len(fixIncidents) > 0 {
			// One new head covers all pending incidents, including those
			// without a build-file fix.
			ev, done, err := c.trySharedCIBaseRefresh(ctx, repo, owner, repoName, pr, incidents, fixPR, sha)
			if err != nil {
				return SharedCIRerunEvent{}, false, err
			}
			if done {
				markSeen()
				for _, incident := range incidents {
					c.logger.Info("shared-ci rerun: base merged in for a build-file fix", "repo", repo, "pr", pr.GetNumber(), "incident", "#"+strconv.Itoa(incident), "head", sha, "fix_pr", fixPR)
				}
				return ev, true, nil
			}
		}
	}

	var rerun []*gh.WorkflowRun
	blocked := false
	for _, run := range runs {
		if c.sharedCIRerunRefused(repo) {
			markBlocked(run.GetID())
			blocked = true
			break
		}
		if err := c.rerunSharedCIRun(ctx, owner, repoName, pr.GetNumber(), run); err != nil {
			if errors.Is(err, errCIRerunRequestRetry) {
				// Neither accepted nor refused: a later pass asks again.
				c.logger.Info("shared-ci rerun: request to the repository's workflow failed; asked again on a later pass", "repo", repo, "pr", pr.GetNumber(), "run", run.GetID(), "error", err)
				blocked = true
				break
			}
			if isWriteForbiddenError(err) {
				// The App installation lacks the Actions write permission for
				// rerun-failed-jobs: a permanent gap, so stop this pass and
				// warn once per repo per TTL instead of once per run.
				if c.markSharedCIRerunForbidden(repo) {
					c.logger.Warn("shared-ci rerun forbidden: the App installation lacks Actions write permission for rerun-failed-jobs", "repo", repo, "pr", pr.GetNumber(), "run", run.GetID(), "error", err)
				}
				markBlocked(run.GetID())
				blocked = true
				break
			}
			c.logger.Warn("shared-ci rerun failed", "repo", repo, "pr", pr.GetNumber(), "run", run.GetID(), "error", err)
			continue
		}
		rerun = append(rerun, run)
		event.RunIDs = append(event.RunIDs, run.GetID())
	}
	if len(rerun) == 0 {
		// A permission refusal must remain retryable after the repo cooldown,
		// even when neither the PR nor the incident changed.
		if !blocked {
			markSeen()
		}
		return SharedCIRerunEvent{}, false, nil
	}
	if blocked {
		// Do not stamp an incident complete when only some runs were accepted.
		return event, true, nil
	}

	recovered := map[int]string{}
	for _, n := range incidents {
		if inc, ok := incs.recovered[n]; ok && !incs.closed[n] {
			recovered[n] = inc.check
		}
	}
	body := renderSharedCIRerunComment(incidents, recovered, sha, rerun)
	if err := c.stampSharedCIMarkerComment(ctx, repo, owner, repoName, pr.GetNumber(), body); err != nil {
		return event, false, err
	}
	markSeen()
	for _, incident := range incidents {
		c.logger.Info("shared-ci rerun", "repo", repo, "pr", pr.GetNumber(), "incident", "#"+strconv.Itoa(incident), "head", sha, "runs", len(event.RunIDs))
	}
	return event, true, nil
}

// sharedCIBuildFileIncidents returns which of incidents were closed by a
// merged pull request whose changed files own CI (TouchesCIOwningPath: a
// workflow, a Dockerfile, or the Go module manifest), with the lowest such
// pull request's number. Such a fix changes what the failing jobs run, so a
// re-run of them reuses the merge ref the failed run already computed and
// never sees it; only a new head does. Open incidents are skipped: a tracker
// that recovered with no closing pull request is re-run only.
func (c *Client) sharedCIBuildFileIncidents(ctx context.Context, owner, repo string, incs *sharedCIRerunIncidents, incidents []int) ([]int, int) {
	var out []int
	fix := 0
	for _, n := range incidents {
		if !incs.closed[n] {
			continue
		}
		if pr := c.sharedCIBuildFileFix(ctx, owner, repo, incs, n); pr != 0 {
			out = append(out, n)
			if fix == 0 || pr < fix {
				fix = pr
			}
		}
	}
	return out, fix
}

// sharedCIBuildFileFix returns the merged pull request that closed incident
// through a CI-owning change, 0 when there is none. Memoized on incs for the
// pass, so the GraphQL closing-PR read and the file listing each happen once
// per closed incident however many PRs wait on it.
func (c *Client) sharedCIBuildFileFix(ctx context.Context, owner, repo string, incs *sharedCIRerunIncidents, incident int) int {
	if n, ok := incs.buildFileFix[incident]; ok {
		return n
	}
	n := 0
	if closer, found := c.closedByPullRequestReference(ctx, owner, repo, incident, 0); found {
		files, ok := c.prChangedPaths(ctx, owner, repo, closer.Number)
		if !ok {
			c.logger.Warn("shared-ci rerun: incomplete closing PR file listing", "repo", owner+"/"+repo, "incident", incident, "fix_pr", closer.Number)
		} else if TouchesCIOwningPath(files) {
			n = closer.Number
		}
	} else {
		c.logger.Info("shared-ci rerun: no merged closing PR identified", "repo", owner+"/"+repo, "incident", incident)
	}
	incs.buildFileFix[incident] = n
	return n
}

// trySharedCIBaseRefresh merges the PR's base tip into its branch, pinned to
// the evaluated head and gated as a base refresh (KindBaseRefresh), because
// the incident's fix landed in a build file and a re-run would reuse the
// merge ref the failed run already computed. done is true only when GitHub
// accepted the update and the rerun and lifted markers landed. Only false
// with a nil error permits the fallback re-run. A refresh or marker error
// leaves the incident pending so the next pass re-evaluates the head.
func (c *Client) trySharedCIBaseRefresh(ctx context.Context, repo, owner, repoName string, pr *gh.PullRequest, incidents []int, fixPR int, sha string) (SharedCIRerunEvent, bool, error) {
	baseRef := prBaseRef(pr)
	baseSHA, exists, err := c.BranchHead(ctx, repo, baseRef)
	if err != nil {
		return SharedCIRerunEvent{}, false, fmt.Errorf("reading shared-CI base for %s#%d: %w", repo, pr.GetNumber(), err)
	}
	if !exists {
		return SharedCIRerunEvent{}, false, nil
	}
	_, headRepo, fromFork := prHeadOrigin(pr)
	light := PullRequest{
		Repo:                repo,
		Number:              pr.GetNumber(),
		Author:              pr.GetUser().GetLogin(),
		Labels:              labelNames(pr.Labels),
		HeadSHA:             sha,
		BaseRef:             baseRef,
		HeadRepo:            headRepo,
		FromFork:            fromFork,
		CreatedAt:           pr.GetCreatedAt().Time,
		MaintainerCanModify: pr.GetMaintainerCanModify(),
	}
	outcome, err := c.refreshPRBehindBase(ctx, light, baseSHA, "hive:shared_ci_rerun",
		"shared-CI incident closed by a merged build-file fix")
	if err != nil {
		// A re-run would stamp the incident complete on the old merge ref.
		return SharedCIRerunEvent{}, false, fmt.Errorf("refreshing shared-CI base for %s#%d: %w", repo, pr.GetNumber(), err)
	}
	if !outcome.Updated {
		// Refused or settled without an update (write-back gate, conflict,
		// head moved, branch already current): the re-run is the answer.
		return SharedCIRerunEvent{}, false, nil
	}
	body := renderSharedCIBaseUpdateComment(incidents, fixPR, sha, baseSHA)
	if err := c.stampSharedCIMarkerComment(ctx, repo, owner, repoName, pr.GetNumber(), body); err != nil {
		return SharedCIRerunEvent{}, false, err
	}
	return SharedCIRerunEvent{Repo: repo, Number: pr.GetNumber(), HeadSHA: sha, Incidents: incidents, BaseUpdated: true}, true, nil
}

// stampSharedCIMarkerComment posts the once-per-incident marker comment on a
// pull request this sweep acted on, whatever wording the action took: the
// re-run comment and the base-update comment are the same record (the rerun
// and lifted markers), so they share this single direct comment write — the
// one pkg/writeback's ratchet baselines for this file. A new posting site
// would be a new unsolicited GitHub write.
func (c *Client) stampSharedCIMarkerComment(ctx context.Context, repo, owner, repoName string, number int, body string) error {
	if _, _, err := c.client.Issues.CreateComment(ctx, owner, repoName, number, &gh.IssueComment{Body: &body}); err != nil {
		return fmt.Errorf("stamping shared-CI marker on %s#%d: %w", repo, number, err)
	}
	return nil
}

// renderSharedCIBaseUpdateComment is the branch-update comment for incidents
// closed by a merged build-file fix: the same rerun and lifted markers (the
// once-per-incident record), with wording that says the base was merged in.
func renderSharedCIBaseUpdateComment(incidents []int, fixPR int, sha, baseSHA string) string {
	var b strings.Builder
	refs := make([]string, len(incidents))
	for i, n := range incidents {
		fmt.Fprintln(&b, sharedCIRerunMarker(n))
		fmt.Fprintln(&b, sharedCILiftedMarker(n))
		refs[i] = "#" + strconv.Itoa(n)
	}
	closedBy := ""
	if fixPR > 0 {
		closedBy = " by #" + strconv.Itoa(fixPR)
	}
	fmt.Fprintf(&b, "Shared-CI incident %s closed%s through a build-file change: merging the base (up to `%s`) into `%s` instead of re-running, because a re-run reuses the merge ref the failed run already computed, so the fix reaches this pull request only through a new head.\n\n",
		strings.Join(refs, ", "), closedBy, shortSHA(baseSHA), shortSHA(sha))
	fmt.Fprintln(&b, "_The deferral to that incident is lifted; Hive acts on a PR at most once per incident and the new head's checks are this PR's verdict._")
	return b.String()
}

// sharedCIRerunRefused reports whether a rerun was refused for repo within the TTL.
func (c *Client) sharedCIRerunRefused(repo string) bool {
	c.sharedCIRerunMu.Lock()
	defer c.sharedCIRerunMu.Unlock()
	at, ok := c.sharedCIRerunForbidden[repo]
	return ok && time.Since(at) < sharedCIRerunForbiddenTTL
}

// CIRerunRefused reports whether GitHub refused the hive a workflow re-run on
// repo ("owner/name") within the last hour: the App has no Actions write
// there. Until that is granted, a head that only needs a re-run needs a person.
func (c *Client) CIRerunRefused(repo string) bool {
	if c == nil {
		return false
	}
	owner, name := c.splitRepo(repo)
	return c.sharedCIRerunRefused(owner + "/" + name)
}

// markSharedCIRerunForbidden records a refusal and reports whether it is the
// first one in the current TTL window (so the caller logs it once).
func (c *Client) markSharedCIRerunForbidden(repo string) bool {
	c.sharedCIRerunMu.Lock()
	defer c.sharedCIRerunMu.Unlock()
	if at, ok := c.sharedCIRerunForbidden[repo]; ok && time.Since(at) < sharedCIRerunForbiddenTTL {
		return false
	}
	if c.sharedCIRerunForbidden == nil {
		c.sharedCIRerunForbidden = map[string]time.Time{}
	}
	c.sharedCIRerunForbidden[repo] = time.Now()
	return true
}

// rerunSharedCIRun re-runs one red workflow run. A failed or timed-out run
// gets its failed jobs re-run; a cancelled run (a job that hit its
// timeout-minutes is recorded as cancelled, hivecommons/hive#17500) has no
// "failed" job for that endpoint, so the whole workflow is re-run. Where the
// App may not, the repository's workflow is asked (rerunOrRequest).
func (c *Client) rerunSharedCIRun(ctx context.Context, owner, repo string, number int, run *gh.WorkflowRun) error {
	return c.rerunOrRequest(ctx, owner, repo, number, run, func() error { return c.rerunSharedCIRunDirect(ctx, owner, repo, run) })
}

func (c *Client) rerunSharedCIRunDirect(ctx context.Context, owner, repo string, run *gh.WorkflowRun) error {
	// A cancelled or stale run has no failed job to re-run (the runner was
	// cut off, or the run never finished reporting), so the whole workflow
	// is re-run. Only a real failure has failed jobs for that endpoint.
	if conclusion := run.GetConclusion(); conclusion == sharedCIConclusionCancelled || conclusion == sharedCIConclusionStale {
		_, err := c.client.Actions.RerunWorkflowByID(ctx, owner, repo, run.GetID())
		return err
	}
	_, err := c.client.Actions.RerunFailedJobsByID(ctx, owner, repo, run.GetID())
	return err
}

// sharedCIConclusionCancelled is GitHub's conclusion for a run whose job
// was cancelled, including by its own timeout-minutes.
const sharedCIConclusionCancelled = "cancelled"

// sharedCIConclusionStale is GitHub's own conclusion for a check or run
// that never finished reporting ("the check suite was not completed in
// time"). It carries no verdict, like `cancelled`, and a re-run is the only
// answer that does not push a new head.
const sharedCIConclusionStale = "stale"

// latestFailedWorkflowRuns returns, per workflow, the newest run for sha when
// that run completed red: failure, timed_out, or cancelled (a job cut off
// by timeout-minutes, which is how the shared-CI `mutation` incident of
// hivecommons/hive#17463 presented). Newest-per-workflow keeps a run
// cancelled by a later push or re-run out of the list.
func (c *Client) latestFailedWorkflowRuns(ctx context.Context, owner, repo, sha string) ([]*gh.WorkflowRun, error) {
	if sha == "" {
		return nil, nil
	}
	opts := &gh.ListWorkflowRunsOptions{HeadSHA: sha, ListOptions: gh.ListOptions{PerPage: 100}}
	latest := map[int64]*gh.WorkflowRun{}
	for page := 0; page < claimSearchMaxPages; page++ {
		runs, resp, err := c.client.Actions.ListRepositoryWorkflowRuns(ctx, owner, repo, opts)
		if err != nil {
			return nil, fmt.Errorf("listing workflow runs for %s/%s@%s: %w", owner, repo, sha, err)
		}
		if runs != nil {
			for _, run := range runs.WorkflowRuns {
				if run == nil || run.GetHeadSHA() != sha {
					continue
				}
				cur, ok := latest[run.GetWorkflowID()]
				if !ok || run.GetRunNumber() > cur.GetRunNumber() ||
					(run.GetRunNumber() == cur.GetRunNumber() && run.GetRunAttempt() > cur.GetRunAttempt()) {
					latest[run.GetWorkflowID()] = run
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.ListOptions.Page = resp.NextPage
	}
	var out []*gh.WorkflowRun
	for _, run := range latest {
		if run.GetStatus() != "completed" {
			continue
		}
		switch run.GetConclusion() {
		case "failure", "timed_out", sharedCIConclusionCancelled:
			out = append(out, run)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GetID() < out[j].GetID() })
	return out, nil
}

// renderSharedCIRerunComment is the rerun comment for incidents; recovered
// names the still-open ones (incident → check) whose check passed on the
// base again.
func renderSharedCIRerunComment(incidents []int, recovered map[int]string, sha string, runs []*gh.WorkflowRun) string {
	var b strings.Builder
	refs := make([]string, len(incidents))
	for i, n := range incidents {
		fmt.Fprintln(&b, sharedCIRerunMarker(n))
		fmt.Fprintln(&b, sharedCILiftedMarker(n))
		refs[i] = "#" + strconv.Itoa(n)
		if check, ok := recovered[n]; ok {
			refs[i] += " (still open; `" + check + "` has passed on the base branch since it was filed)"
		}
	}
	short := sha
	if len(short) > 7 {
		short = short[:7]
	}
	names := make([]string, 0, len(runs))
	for _, run := range runs {
		name := run.GetName()
		if name == "" {
			name = fmt.Sprintf("run %d", run.GetID())
		}
		names = append(names, "`"+name+"`")
	}
	over := "closed"
	if len(recovered) > 0 {
		over = "is over"
	}
	fmt.Fprintf(&b, "Shared-CI incident %s %s — re-running %s on `%s`:\n\n", strings.Join(refs, ", "), over, strings.Join(names, ", "), short)
	for _, run := range runs {
		name := run.GetName()
		if name == "" {
			name = fmt.Sprintf("run %d", run.GetID())
		}
		if url := run.GetHTMLURL(); url != "" {
			fmt.Fprintf(&b, "- [%s](%s)\n", name, url)
		} else {
			fmt.Fprintf(&b, "- %s\n", name)
		}
	}
	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "_The deferral to that incident is lifted; Hive re-runs a PR at most once per incident and the new results are this PR's verdict._")
	return b.String()
}
