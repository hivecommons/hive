package automerge

// CI-aware merge gate (auto_merge.ci_awareness).
//
// Every lane's CI gate (commitGreen / commitCIForPRSkipping) reads the
// REQUIRED checks: it answers "is branch protection satisfied", not "is the
// proof in". On tuna-os/escape-hatch#261 the real proof was four
// workflow_dispatch runs of a 60-100 minute Windows end-to-end workflow on the
// PR's head branch — not PR checks, not required checks. The contributor lane
// saw green required checks for its 30-minute soak and merged; all four runs
// failed after the merge (also tuna-os/escape-hatch#234 and tuna-os/escape-hatch#248).
//
// This gate runs at every lane's merge step (contributor, self-authored and
// trusted-bot, queued, trusted-author, the serialized lane's final authorize,
// the native merge queue enqueue that follows those gates, the merge-request
// relay and the Prow self-satisfy pass) and holds the merge when:
//
//   - a maintainer put a hold on the pull request itself: a hold label
//     (default `needs-e2e`) or a title marker (default "do not merge",
//     case-insensitive) — reason `merge-hold:label:<l>` / `merge-hold:title:<m>`;
//   - any workflow run on the head SHA, or on the head branch since the head
//     was pushed, is queued, waiting or in progress, whatever its event
//     (pull_request, push, workflow_dispatch, schedule, …) — `ci-in-flight:<names>`;
//     a run whose workflow produced no check in the repository's required set
//     is advisory and holds at most MaxAdvisoryHold (see below), and one whose
//     workflow produced no check on the head at all holds nothing;
//   - the latest run of any workflow on the head ended failure, cancelled,
//     timed_out or startup_failure (block_on_failed_runs, default on) —
//     `ci-failed-run:<name>=<conclusion>`.
//
// Required or advisory is decided without reading branch protection: the
// required set is the operator-declared auto_merge.required_checks set
// (per-repository override included), and a run's checks are the head's
// check runs in its own check suite. hivecommons/pluk#584 was approved 5/5 and
// held at merge admission for 13 minutes by a 50-minute advisory "Mutation"
// run; on a repository whose protection hive cannot read every run looked
// required. An advisory run may hold up to MaxAdvisoryHold and never beyond
// it, and the reason says so (`ci-in-flight:mutation (advisory, held
// 12m/30m)`), so an operator sees why and how long. When the required set is
// unknown every run keeps the unbounded hold, exactly as before, except the
// workflows auto_merge.ci_awareness.ignore_workflows lists (the configured
// advisory list), which are not waited for at all.
//
// It also learns how long the repository's CI usually takes (the adaptive
// soak): per workflow, the configured percentile of recent completed run
// durations. The contributor lane's soak becomes max(soak_minutes, slowest
// relevant workflow's typical duration + margin), capped by max_soak_minutes,
// so a head whose e2e suite normally takes 94 minutes is not merged 30
// minutes after its required checks went green.
//
// Reads are budgeted: head runs are cached for ciHeadRunsTTL per head, the
// repository's run-time statistics for ciStatsTTL, and a cold read under
// rate-limit caution fails closed (`ci-awareness-deferred`) rather than
// spending quota or merging blind.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/cistatus"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

const (
	// ciHeadRunsTTL bounds how long one head's run listing is reused. A
	// sweep evaluates a ready PR in several places (lane gate, serialized
	// authorize, relay); one listing serves them all.
	ciHeadRunsTTL = time.Minute
	// ciStatsTTL is how long a repository's (or a workflow's) run-time
	// statistics are reused: CI duration moves slowly.
	ciStatsTTL = 6 * time.Hour
	// ciStatsErrTTL is how long a failed statistics read is remembered, so
	// a repository the App cannot read Actions on is not re-asked every
	// pass.
	ciStatsErrTTL = 15 * time.Minute
	// ciMaxWorkflowStatReads caps per-workflow history reads per gate call
	// for workflows that ran on the head but not in the repo-wide window.
	ciMaxWorkflowStatReads = 3
	// ciHeadRunsPerPage is the page size of a head's run listing.
	ciHeadRunsPerPage = 100
	// ciBranchRunsPerPage is the page size of a head branch's run listing.
	ciBranchRunsPerPage = 50
	// ciReasonMaxNames is how many workflow names a reason spells out.
	ciReasonMaxNames = 3
	// ciCacheMaxEntries bounds each cache map; on overflow the map resets.
	ciCacheMaxEntries = 4096
	// ciCheckRunsPerPage is the page size of a head's check-run listing.
	ciCheckRunsPerPage = 100
	// ciCheckRunPages caps the check-run listing: a head with more pages
	// than this has its inventory read as unknown, so the gate holds the
	// runs as required rather than releasing them on a partial view.
	ciCheckRunPages = 5
)

// DefaultCIAwarenessMaxAdvisoryHold is how long an advisory workflow run (one
// whose workflow produced no check in the repository's required set) may hold
// a merge when auto_merge.ci_awareness.max_advisory_hold_minutes is unset. A
// required run holds without bound, before and after this bound existed.
const DefaultCIAwarenessMaxAdvisoryHold = 30 * time.Minute

// CIAwarenessPolicy is the live auto_merge.ci_awareness policy. The zero
// value is off: an engine built without cmd/hive's wiring (tests, one-shot
// readers) keeps today's behaviour; cmd/hive installs the config-derived
// policy, which is on by default.
type CIAwarenessPolicy struct {
	Enabled bool
	// LookbackRuns is the number of completed runs the statistics read.
	LookbackRuns int
	// Percentile is the run-time percentile taken as typical (1-100).
	Percentile int
	// Margin is added to the slowest typical duration.
	Margin time.Duration
	// MaxSoak caps the adaptive soak.
	MaxSoak time.Duration
	// BlockOnFailedRuns holds a merge on a failed latest run.
	BlockOnFailedRuns bool
	// MaxAdvisoryHold caps how long an in-flight run whose workflow
	// produced no check in the repository's required set holds the merge.
	// Zero means DefaultCIAwarenessMaxAdvisoryHold; a run older than the
	// bound is released to the required checks. A required run is never
	// bounded.
	MaxAdvisoryHold time.Duration
	// IgnoreWorkflows are lower-cased workflow names or file names the
	// gate neither waits for nor blocks on.
	IgnoreWorkflows []string
	// HoldLabels are lower-cased labels that hold the merge.
	HoldLabels []string
	// HoldTitleMarkers are lower-cased title phrases that hold the merge.
	HoldTitleMarkers []string
}

// ciAwarenessVerdict is the gate's answer for one head.
type ciAwarenessVerdict struct {
	// Reason is the skip reason; "" lets the merge proceed.
	Reason string
}

// ciAdaptiveSoak is the adaptive soak for one head.
type ciAdaptiveSoak struct {
	// Soak is the slowest relevant workflow's typical duration plus the
	// margin, capped; 0 when nothing is known.
	Soak time.Duration
	// Workflow, Typical and Samples describe the workflow that set it.
	Workflow string
	Typical  time.Duration
	Samples  int
	// Percentile and Margin are the policy values it was computed with.
	Percentile int
	Margin     time.Duration
	// Capped is set when MaxSoak cut the soak short.
	Capped bool
}

// Note renders the adaptive soak for comments and refusals:
// "windows-e2e-nightly typically takes 94m (p90 of 12 runs) + 10m margin".
func (a ciAdaptiveSoak) Note() string {
	if a.Soak <= 0 || a.Workflow == "" {
		return ""
	}
	note := fmt.Sprintf("%s typically takes %s (p%d of %d runs)", a.Workflow, fmtMinutes(a.Typical), a.Percentile, a.Samples)
	if a.Margin > 0 {
		note += " + " + fmtMinutes(a.Margin) + " margin"
	}
	if a.Capped {
		note += ", capped at " + fmtMinutes(a.Soak)
	}
	return note
}

func fmtMinutes(d time.Duration) string {
	m := int(math.Ceil(d.Minutes()))
	if m >= 120 && m%60 == 0 {
		return fmt.Sprintf("%dh", m/60)
	}
	return fmt.Sprintf("%dm", m)
}

// ciWorkflowStat is one workflow's run-time statistics.
type ciWorkflowStat struct {
	ID      int64
	Name    string
	Path    string
	Typical time.Duration
	Samples int
	// PR is set when the window holds a pull_request(_target) run of it:
	// the workflow normally runs for pull requests.
	PR bool
	// PRSamples counts the measured pull_request(_target) runs. When it is
	// above zero, Typical leaves the push and schedule runs out.
	PRSamples int
}

type ciHeadRunsEntry struct {
	runs []*gh.WorkflowRun
	at   time.Time
}

type ciStatsEntry struct {
	stats map[int64]ciWorkflowStat
	err   error
	at    time.Time
}

// CIAwarenessCache holds the gate's reads across one-shot engines: head run
// listings, repository and per-workflow run-time statistics, and the
// effective contributor-lane soak last computed per head (the stage pass
// reads it so the dashboard counts the same window down). nil Options share
// the process-wide cache.
type CIAwarenessCache struct {
	mu    sync.Mutex
	heads map[string]ciHeadRunsEntry
	stats map[string]ciStatsEntry
	soaks map[string]ciAdaptiveSoak
	// checks caches each head's check-run inventory (the required/advisory
	// classification reads it), for ciHeadRunsTTL like the runs.
	checks map[string]ciHeadChecksEntry
	// released records the advisory holds already logged as released at the
	// bound, keyed repo@head|workflow, so one release is logged once.
	released map[string]time.Time
}

// NewCIAwarenessCache returns an empty cache (tests).
func NewCIAwarenessCache() *CIAwarenessCache { return &CIAwarenessCache{} }

var sharedCIAwarenessCache = NewCIAwarenessCache()

// TypicalPullRequestCITime is how long repo's slowest pull request workflow
// usually takes (the lanes' percentile of its recent runs), leaving out the
// ignored workflows; 0 when no lane has read the run times. It reads the
// lanes' process-wide cache only, never GitHub, so the Activity monitor may
// call it on every build. A figure past its refresh time still answers.
func TypicalPullRequestCITime(repo string, ignore []string) time.Duration {
	return sharedCIAwarenessCache.typicalPullRequest(repo, ignore)
}

func (cache *CIAwarenessCache) typicalPullRequest(repo string, ignore []string) time.Duration {
	prefix := "repo:" + strings.ToLower(strings.TrimSpace(repo)) + "|"
	cache.mu.Lock()
	defer cache.mu.Unlock()
	var newest ciStatsEntry
	for key, entry := range cache.stats {
		if strings.HasPrefix(key, prefix) && entry.err == nil && entry.at.After(newest.at) {
			newest = entry
		}
	}
	var typical time.Duration
	for _, st := range newest.stats {
		if st.PR && st.Samples > 0 && !ciWorkflowIgnored(st.Name, st.Path, ignore) {
			typical = max(typical, st.Typical)
		}
	}
	return typical
}

func (c *Engine) ciCache() *CIAwarenessCache {
	if c != nil && c.ciAwarenessCache != nil {
		return c.ciAwarenessCache
	}
	return sharedCIAwarenessCache
}

func (c *Engine) currentCIAwarenessPolicy() CIAwarenessPolicy {
	if c == nil || c.ciAwarenessPolicy == nil {
		return CIAwarenessPolicy{}
	}
	p := c.ciAwarenessPolicy()
	if p.LookbackRuns <= 0 {
		p.LookbackRuns = 50
	}
	if p.LookbackRuns > 100 {
		p.LookbackRuns = 100
	}
	if p.Percentile <= 0 || p.Percentile > 100 {
		p.Percentile = 90
	}
	if p.MaxSoak <= 0 {
		p.MaxSoak = 6 * time.Hour
	}
	if p.MaxAdvisoryHold <= 0 {
		p.MaxAdvisoryHold = DefaultCIAwarenessMaxAdvisoryHold
	}
	return p
}

// ciAwarenessGate is the merge-step gate. pr may be nil (the serialized
// lane's final authorize knows only the head): the hold markers and the
// head-branch listing are then skipped, the head-SHA listing is not. err is
// set with a reason when GitHub could not be read; the gate fails closed.
func (c *Engine) ciAwarenessGate(ctx context.Context, owner, repo string, pr *gh.PullRequest, head string) (ciAwarenessVerdict, error) {
	policy := c.currentCIAwarenessPolicy()
	if !policy.Enabled || strings.TrimSpace(head) == "" {
		return ciAwarenessVerdict{}, nil
	}
	if pr != nil {
		if reason := mergeHoldMarkerReason(pr, policy); reason != "" {
			return ciAwarenessVerdict{Reason: reason}, nil
		}
	}
	runs, err := c.ciHeadRuns(ctx, owner, repo, pr, head)
	if err != nil {
		if errors.Is(err, errCIAwarenessDeferred) {
			return ciAwarenessVerdict{Reason: prstage.CIAwarenessReasonDeferred}, nil
		}
		return ciAwarenessVerdict{Reason: prstage.CIAwarenessReasonUnreadable}, err
	}
	// The classification needs the head's check-run inventory, and that is
	// paid for only where it can change the answer: when the repository's
	// required set is known. Unknown, every run holds as it always did.
	required, requiredKnown := c.ciRequiredCheckNames(owner, repo)
	var checks ciHeadChecks
	if requiredKnown {
		checks = c.ciHeadChecksFor(ctx, owner, repo, head)
	}
	reason, released := ciRunsReason(runs, checks, required, requiredKnown, policy, c.clock())
	c.noteAdvisoryReleases(owner, repo, pr, head, released)
	return ciAwarenessVerdict{Reason: reason}, nil
}

// ciRequiredCheckNames is the repository's required check set as a
// lower-cased membership map, from the operator-declared
// auto_merge.required_checks (per-repository override included). ok is false
// when the configuration declares none: branch protection is deliberately not
// read here, so an undeclared repository keeps the gate's original unbounded
// hold.
func (c *Engine) ciRequiredCheckNames(owner, repo string) (map[string]bool, bool) {
	set, ok := c.configRequiredChecksForRepo(owner + "/" + repo)
	if !ok || len(set) == 0 {
		return nil, false
	}
	lower := make(map[string]bool, len(set))
	for name := range set {
		if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
			lower[name] = true
		}
	}
	if len(lower) == 0 {
		return nil, false
	}
	return lower, true
}

// ciHeadChecks is a head's check-run inventory, grouped by check suite: the
// names of the check runs each workflow run on the head produced. known is
// false when the inventory was not read (or the read failed), and the gate
// then cannot tell an advisory run from a required one.
type ciHeadChecks struct {
	known   bool
	bySuite map[int64][]string
}

type ciHeadChecksEntry struct {
	checks ciHeadChecks
	at     time.Time
}

// ciHeadChecksFor reads the head's latest check run per name and groups the
// names by check suite, which is how a workflow run is matched to the checks
// it produced. Cached per head for ciHeadRunsTTL. A read GitHub refuses (or
// one skipped under rate-limit caution) yields an unknown inventory, not an
// error: the gate keeps every run's unbounded hold, which is the pre-existing
// behaviour.
func (c *Engine) ciHeadChecksFor(ctx context.Context, owner, repo, head string) ciHeadChecks {
	key := strings.ToLower(owner+"/"+repo) + "@" + head + "|checks"
	cache := c.ciCache()
	now := c.clock()
	cache.mu.Lock()
	if e, ok := cache.checks[key]; ok && now.Sub(e.at) < ciHeadRunsTTL && !e.at.After(now) {
		cache.mu.Unlock()
		return e.checks
	}
	cache.mu.Unlock()
	if c.cautionEngaged() || c.gh == nil {
		return ciHeadChecks{}
	}
	caller := hgithub.WithRESTCaller(ctx, "hive:automerge_ci_awareness")
	opts := &gh.ListCheckRunsOptions{ListOptions: gh.ListOptions{PerPage: ciCheckRunsPerPage}}
	bySuite := map[int64][]string{}
	pages := 0
	for {
		page, resp, err := c.gh.Checks.ListCheckRunsForRef(caller, owner, repo, head, opts)
		if err != nil {
			c.debug("ci awareness: could not read the head's check runs; every run holds without bound", "repo", owner+"/"+repo, "head", head, "error", err)
			return ciHeadChecks{}
		}
		if page != nil {
			for _, cr := range page.CheckRuns {
				if cr == nil || cr.GetName() == "" {
					continue
				}
				suite := cr.GetCheckSuite().GetID()
				if suite == 0 {
					continue
				}
				bySuite[suite] = append(bySuite[suite], cr.GetName())
			}
		}
		pages++
		if resp == nil || resp.NextPage == 0 {
			break
		}
		if pages >= ciCheckRunPages {
			// A partial inventory could call a required run advisory:
			// hold everything instead.
			c.debug("ci awareness: the head's check-run listing is longer than the gate reads; every run holds without bound", "repo", owner+"/"+repo, "head", head)
			return ciHeadChecks{}
		}
		opts.Page = resp.NextPage
	}
	checks := ciHeadChecks{known: true, bySuite: bySuite}
	cache.mu.Lock()
	if cache.checks == nil || len(cache.checks) > ciCacheMaxEntries {
		cache.checks = map[string]ciHeadChecksEntry{}
	}
	cache.checks[key] = ciHeadChecksEntry{checks: checks, at: now}
	cache.mu.Unlock()
	return checks
}

// noteAdvisoryReleases logs, once per head and workflow, that the gate let an
// advisory run's hold go at the configured bound.
func (c *Engine) noteAdvisoryReleases(owner, repo string, pr *gh.PullRequest, head string, released []ciAdvisoryRelease) {
	for _, rel := range released {
		key := strings.ToLower(owner+"/"+repo) + "@" + head + "|advisory|" + strings.ToLower(rel.Workflow)
		if !c.ciCache().firstRelease(key, c.clock()) {
			continue
		}
		c.warn("ci awareness: released an advisory hold at the bound; the lane proceeds on the required checks",
			"repo", owner+"/"+repo, "pr", pr.GetNumber(), "head", head,
			"workflow", rel.Workflow, "held", fmtMinutes(rel.Held), "bound", fmtMinutes(rel.Bound))
	}
}

// firstRelease reports whether key has not been seen before (recording it).
func (cache *CIAwarenessCache) firstRelease(key string, now time.Time) bool {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.released == nil || len(cache.released) > ciCacheMaxEntries {
		cache.released = map[string]time.Time{}
	}
	if _, ok := cache.released[key]; ok {
		return false
	}
	cache.released[key] = now
	return true
}

// mergeHoldMarkerReason is the hold a maintainer put on the pull request:
// a hold label, then a title marker.
func mergeHoldMarkerReason(pr *gh.PullRequest, policy CIAwarenessPolicy) string {
	if len(policy.HoldLabels) > 0 {
		for _, l := range pr.Labels {
			name := strings.ToLower(strings.TrimSpace(l.GetName()))
			for _, hold := range policy.HoldLabels {
				if name == hold {
					return prstage.MergeHoldReasonPrefix + "label:" + name
				}
			}
		}
	}
	title := strings.ToLower(pr.GetTitle())
	for _, marker := range policy.HoldTitleMarkers {
		if marker != "" && strings.Contains(title, marker) {
			return prstage.MergeHoldReasonPrefix + "title:" + marker
		}
	}
	return ""
}

var errCIAwarenessDeferred = errors.New("ci awareness: GitHub is pacing the hive and the head's runs are not cached")

// ciHeadRuns lists the workflow runs on head: every run whose head_sha is
// head, plus (when pr names its head branch) runs on that branch created
// since the head was pushed. Cached per head for ciHeadRunsTTL.
func (c *Engine) ciHeadRuns(ctx context.Context, owner, repo string, pr *gh.PullRequest, head string) ([]*gh.WorkflowRun, error) {
	headRef, headRepo := "", ""
	if pr != nil {
		headRef = pr.GetHead().GetRef()
		headRepo = strings.ToLower(pr.GetHead().GetRepo().GetFullName())
	}
	key := strings.ToLower(owner+"/"+repo) + "@" + head + "|" + headRef
	cache := c.ciCache()
	now := c.clock()
	cache.mu.Lock()
	if e, ok := cache.heads[key]; ok && now.Sub(e.at) < ciHeadRunsTTL && !e.at.After(now) {
		cache.mu.Unlock()
		return e.runs, nil
	}
	cache.mu.Unlock()
	if c.cautionEngaged() {
		return nil, errCIAwarenessDeferred
	}
	if c.gh == nil {
		return nil, hgithub.ErrNoGitHubClient
	}
	caller := hgithub.WithRESTCaller(ctx, "hive:automerge_ci_awareness")
	bySHA, _, err := c.gh.Actions.ListRepositoryWorkflowRuns(caller, owner, repo, &gh.ListWorkflowRunsOptions{
		HeadSHA:             head,
		ExcludePullRequests: true,
		ListOptions:         gh.ListOptions{PerPage: ciHeadRunsPerPage},
	})
	if err != nil {
		return nil, fmt.Errorf("list workflow runs for head %s: %w", shortSHA(head), err)
	}
	seen := map[int64]bool{}
	var runs []*gh.WorkflowRun
	for _, r := range bySHA.WorkflowRuns {
		if r == nil || seen[r.GetID()] || !strings.EqualFold(r.GetHeadSHA(), head) {
			continue
		}
		seen[r.GetID()] = true
		runs = append(runs, r)
	}
	if headRef != "" {
		var pushed time.Time
		if pr != nil {
			pushed = c.headPushedAt(ctx, owner, repo, pr.GetNumber(), head, pr)
		}
		byBranch, _, err := c.gh.Actions.ListRepositoryWorkflowRuns(caller, owner, repo, &gh.ListWorkflowRunsOptions{
			Branch:              headRef,
			ExcludePullRequests: true,
			ListOptions:         gh.ListOptions{PerPage: ciBranchRunsPerPage},
		})
		if err != nil {
			return nil, fmt.Errorf("list workflow runs for branch %s: %w", headRef, err)
		}
		for _, r := range byBranch.WorkflowRuns {
			if r == nil || seen[r.GetID()] || !ciBranchRunCounts(r, head, headRepo, pushed) {
				continue
			}
			seen[r.GetID()] = true
			runs = append(runs, r)
		}
	}
	cache.mu.Lock()
	if cache.heads == nil || len(cache.heads) > ciCacheMaxEntries {
		cache.heads = map[string]ciHeadRunsEntry{}
	}
	cache.heads[key] = ciHeadRunsEntry{runs: runs, at: now}
	cache.mu.Unlock()
	return runs, nil
}

// ciBranchRunCounts reports whether a run listed for the head branch is about
// this head: it ran on the head SHA, or it was created after the head was
// pushed from the PR's own head repository (a branch of the same name in
// another fork is someone else's).
func ciBranchRunCounts(r *gh.WorkflowRun, head, headRepo string, pushed time.Time) bool {
	if strings.EqualFold(r.GetHeadSHA(), head) {
		return true
	}
	if pushed.IsZero() || !r.GetCreatedAt().After(pushed) {
		return false
	}
	runRepo := strings.ToLower(r.GetHeadRepository().GetFullName())
	return headRepo != "" && runRepo == headRepo
}

// ciRunInFlight reports a run that has not finished.
func ciRunInFlight(r *gh.WorkflowRun) bool {
	switch strings.ToLower(strings.TrimSpace(r.GetStatus())) {
	case "queued", "in_progress", "waiting", "requested", "pending":
		return true
	}
	return false
}

// ciRunFailed reports a completed run whose conclusion holds a merge. A
// pull_request_target run GitHub's default block refused before any job
// (cistatus.BlockedPullRequestTargetRun) is GitHub's refusal, not the head's
// failure, and does not count.
func ciRunFailed(r *gh.WorkflowRun) (string, bool) {
	if !strings.EqualFold(r.GetStatus(), "completed") {
		return "", false
	}
	conclusion := strings.ToLower(strings.TrimSpace(r.GetConclusion()))
	switch conclusion {
	case "failure", "cancelled", "timed_out", cistatus.ConclusionStartupFailure:
		if cistatus.BlockedPullRequestTargetRun(r.GetEvent(), conclusion) {
			return "", false
		}
		return conclusion, true
	}
	return "", false
}

func ciWorkflowName(r *gh.WorkflowRun) string {
	if name := strings.TrimSpace(r.GetName()); name != "" {
		return name
	}
	if p := strings.TrimSpace(r.GetPath()); p != "" {
		return path.Base(p)
	}
	return fmt.Sprintf("workflow-%d", r.GetWorkflowID())
}

func ciWorkflowIgnored(name, workflowPath string, ignore []string) bool {
	if len(ignore) == 0 {
		return false
	}
	name = strings.ToLower(strings.TrimSpace(name))
	base := strings.ToLower(path.Base(strings.TrimSpace(workflowPath)))
	// A run's path may carry a ref suffix (".github/workflows/x.yml@refs/...").
	base, _, _ = strings.Cut(base, "@")
	for _, ig := range ignore {
		if ig == name || (base != "" && base != "." && ig == base) {
			return true
		}
	}
	return false
}

func ciWorkflowKey(r *gh.WorkflowRun) string {
	if id := r.GetWorkflowID(); id != 0 {
		return fmt.Sprintf("id:%d", id)
	}
	return "name:" + strings.ToLower(ciWorkflowName(r))
}

// ciRunClass is how an in-flight run on the head relates to the repository's
// required checks.
type ciRunClass int

const (
	// ciRunRequired: the run's workflow produced a check in the required
	// set, or the gate cannot tell. It holds the merge without bound.
	ciRunRequired ciRunClass = iota
	// ciRunAdvisory: the run's workflow produced checks on the head and
	// none of them is required. It holds the merge at most MaxAdvisoryHold.
	ciRunAdvisory
	// ciRunUnrelated: the run's workflow produced no check on the head at
	// all, so it can neither satisfy nor fail a required check. It holds
	// nothing.
	ciRunUnrelated
)

// ciClassifyRun decides how an in-flight run relates to the required set,
// without reading branch protection. required and requiredKnown are the
// operator-declared set; checks is the head's check-run inventory. An unknown
// inventory, or an unknown required set, keeps the run required: the gate
// fails toward holding, exactly as it did before the bound existed.
func ciClassifyRun(r *gh.WorkflowRun, checks ciHeadChecks, required map[string]bool, requiredKnown bool) ciRunClass {
	if !checks.known {
		return ciRunRequired
	}
	names := checks.bySuite[r.GetCheckSuiteID()]
	if len(names) == 0 {
		return ciRunUnrelated
	}
	if !requiredKnown {
		return ciRunRequired
	}
	for _, name := range names {
		if required[strings.ToLower(strings.TrimSpace(name))] {
			return ciRunRequired
		}
	}
	return ciRunAdvisory
}

// ciRunStartedAt is when the run began, which is how long the merge has been
// held on it. A re-run moves run_started_at forward.
func ciRunStartedAt(r *gh.WorkflowRun) time.Time {
	if t := r.GetRunStartedAt().Time; !t.IsZero() {
		return t
	}
	return r.GetCreatedAt().Time
}

// ciAdvisoryRelease is an advisory hold the gate let go because the run
// outlived MaxAdvisoryHold.
type ciAdvisoryRelease struct {
	Workflow string
	Held     time.Duration
	Bound    time.Duration
}

// ciRunsReason is the gate's verdict over a head's runs: in flight first,
// then the latest run per workflow failed ("" when neither holds), and the
// advisory holds released at the bound so the caller can log them once.
//
// In-flight runs split by ciClassifyRun: a required run holds without bound; an
// advisory run holds while it is younger than MaxAdvisoryHold and is released
// after; an unrelated run holds nothing. Advisory names carry their bound in
// the reason — `ci-in-flight:mutation (advisory, held 12m/30m)` — so an
// operator sees why the merge waits and how long it can.
func ciRunsReason(runs []*gh.WorkflowRun, checks ciHeadChecks, required map[string]bool, requiredKnown bool, policy CIAwarenessPolicy, now time.Time) (string, []ciAdvisoryRelease) {
	if policy.MaxAdvisoryHold <= 0 {
		policy.MaxAdvisoryHold = DefaultCIAwarenessMaxAdvisoryHold
	}
	requiredInFlight := map[string]bool{}
	advisoryInFlight := map[string]time.Duration{}
	var released []ciAdvisoryRelease
	latest := map[string]*gh.WorkflowRun{}
	for _, r := range runs {
		name := ciWorkflowName(r)
		if ciWorkflowIgnored(name, r.GetPath(), policy.IgnoreWorkflows) {
			continue
		}
		if ciRunInFlight(r) {
			switch ciClassifyRun(r, checks, required, requiredKnown) {
			case ciRunUnrelated:
				// Not a check on this head: nothing to wait for.
			case ciRunAdvisory:
				held := now.Sub(ciRunStartedAt(r))
				if held < 0 {
					held = 0
				}
				if held >= policy.MaxAdvisoryHold {
					released = append(released, ciAdvisoryRelease{Workflow: name, Held: held, Bound: policy.MaxAdvisoryHold})
					break
				}
				if prev, ok := advisoryInFlight[name]; !ok || held > prev {
					advisoryInFlight[name] = held
				}
			default:
				requiredInFlight[name] = true
			}
		}
		key := ciWorkflowKey(r)
		if prev, ok := latest[key]; !ok || ciRunNewer(r, prev) {
			latest[key] = r
		}
	}
	if len(requiredInFlight) > 0 || len(advisoryInFlight) > 0 {
		names := sortedKeys(requiredInFlight)
		names = append(names, sortedKeys(advisoryInFlight)...)
		reason := prstage.CIAwarenessReasonInFlight + ":" + ciJoinNames(names)
		if len(advisoryInFlight) > 0 {
			var held time.Duration
			for _, elapsed := range advisoryInFlight {
				if elapsed > held {
					held = elapsed
				}
			}
			reason += fmt.Sprintf(" (advisory, held %s/%s)", fmtMinutes(held), fmtMinutes(policy.MaxAdvisoryHold))
		}
		return reason, released
	}
	if !policy.BlockOnFailedRuns {
		return "", released
	}
	var failed []string
	for _, r := range latest {
		if conclusion, ok := ciRunFailed(r); ok {
			failed = append(failed, ciWorkflowName(r)+"="+conclusion)
		}
	}
	if len(failed) == 0 {
		return "", released
	}
	sort.Strings(failed)
	return prstage.CIAwarenessReasonFailedRun + ":" + ciJoinNames(failed), released
}

func ciRunNewer(a, b *gh.WorkflowRun) bool {
	at, bt := a.GetCreatedAt().Time, b.GetCreatedAt().Time
	if !at.Equal(bt) {
		return at.After(bt)
	}
	return a.GetID() > b.GetID()
}

func sortedKeys[V any](set map[string]V) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ciJoinNames keeps a reason short and stable: at most ciReasonMaxNames
// names, then "+N".
func ciJoinNames(names []string) string {
	if len(names) <= ciReasonMaxNames {
		return strings.Join(names, ",")
	}
	return strings.Join(names[:ciReasonMaxNames], ",") + fmt.Sprintf(",+%d", len(names)-ciReasonMaxNames)
}

// ciAdaptiveSoakFor computes the adaptive soak for head from the head's runs
// (read through the cache the gate filled) and the repository's run-time
// statistics. Candidates are the workflows that ran on the head (any event)
// and the workflows that normally run for pull requests. A failed statistics
// read yields no adaptive soak (the configured soak stands) and is logged;
// the in-flight and failed-run checks are what fail closed.
func (c *Engine) ciAdaptiveSoakFor(ctx context.Context, owner, repo string, pr *gh.PullRequest, head string) ciAdaptiveSoak {
	policy := c.currentCIAwarenessPolicy()
	if !policy.Enabled {
		return ciAdaptiveSoak{}
	}
	out := ciAdaptiveSoak{Percentile: policy.Percentile, Margin: policy.Margin}
	runs, err := c.ciHeadRuns(ctx, owner, repo, pr, head)
	if err != nil {
		c.debug("ci awareness: adaptive soak without the head's runs", "repo", owner+"/"+repo, "head", head, "error", err)
	}
	stats, err := c.ciRepoStats(ctx, owner, repo, policy)
	if err != nil {
		c.warn("ci awareness: could not read the repository's CI run times; the configured soak stands", "repo", owner+"/"+repo, "error", err)
	}
	candidates := map[int64]ciWorkflowStat{}
	for id, st := range stats {
		if st.PR && !ciWorkflowIgnored(st.Name, st.Path, policy.IgnoreWorkflows) {
			candidates[id] = st
		}
	}
	extraReads := 0
	reread := map[int64]bool{}
	for _, r := range runs {
		id := r.GetWorkflowID()
		if id == 0 || ciWorkflowIgnored(ciWorkflowName(r), r.GetPath(), policy.IgnoreWorkflows) {
			continue
		}
		// A window without a measured pull request run of the workflow does
		// not say how long this pull request run takes: read the workflow's
		// own history, and keep the window's figure if that read fails.
		forPR := ciPullRequestEvent(r)
		if st, ok := candidates[id]; ok && (!forPR || st.PRSamples > 0 || reread[id]) {
			continue
		}
		if st, ok := stats[id]; ok && st.Samples > 0 {
			candidates[id] = st
			if !forPR || st.PRSamples > 0 {
				continue
			}
		}
		if extraReads >= ciMaxWorkflowStatReads {
			continue
		}
		extraReads++
		reread[id] = true
		st, err := c.ciWorkflowStat(ctx, owner, repo, id, policy)
		if err != nil {
			c.warn("ci awareness: could not read a workflow's run times", "repo", owner+"/"+repo, "workflow", ciWorkflowName(r), "error", err)
			continue
		}
		if st.Name == "" {
			st.Name = ciWorkflowName(r)
		}
		candidates[id] = st
	}
	for _, st := range candidates {
		if st.Samples == 0 || st.Typical <= 0 {
			continue
		}
		if st.Typical > out.Typical || (st.Typical == out.Typical && st.Name < out.Workflow) {
			out.Workflow, out.Typical, out.Samples = st.Name, st.Typical, st.Samples
		}
	}
	if out.Typical <= 0 {
		return ciAdaptiveSoak{}
	}
	out.Soak = out.Typical + policy.Margin
	if out.Soak > policy.MaxSoak {
		out.Soak, out.Capped = policy.MaxSoak, true
	}
	return out
}

// ciRepoStats reads the repository's last LookbackRuns completed runs and
// derives per-workflow statistics. Cached for ciStatsTTL.
func (c *Engine) ciRepoStats(ctx context.Context, owner, repo string, policy CIAwarenessPolicy) (map[int64]ciWorkflowStat, error) {
	key := fmt.Sprintf("repo:%s|%d|%d", strings.ToLower(owner+"/"+repo), policy.LookbackRuns, policy.Percentile)
	return c.ciCachedStats(key, func() (map[int64]ciWorkflowStat, error) {
		runs, _, err := c.gh.Actions.ListRepositoryWorkflowRuns(hgithub.WithRESTCaller(ctx, "hive:automerge_ci_awareness"), owner, repo, &gh.ListWorkflowRunsOptions{
			Status:              "completed",
			ExcludePullRequests: true,
			ListOptions:         gh.ListOptions{PerPage: policy.LookbackRuns},
		})
		if err != nil {
			return nil, err
		}
		return ciStatsFromRuns(runs.WorkflowRuns, policy.Percentile), nil
	})
}

// ciWorkflowStat reads one workflow's last LookbackRuns completed runs: a
// workflow that ran on the head but not in the repository-wide window (a
// nightly suite someone dispatched on the PR branch). Cached for ciStatsTTL.
func (c *Engine) ciWorkflowStat(ctx context.Context, owner, repo string, id int64, policy CIAwarenessPolicy) (ciWorkflowStat, error) {
	key := fmt.Sprintf("wf:%s#%d|%d|%d", strings.ToLower(owner+"/"+repo), id, policy.LookbackRuns, policy.Percentile)
	stats, err := c.ciCachedStats(key, func() (map[int64]ciWorkflowStat, error) {
		runs, _, err := c.gh.Actions.ListWorkflowRunsByID(hgithub.WithRESTCaller(ctx, "hive:automerge_ci_awareness"), owner, repo, id, &gh.ListWorkflowRunsOptions{
			Status:              "completed",
			ExcludePullRequests: true,
			ListOptions:         gh.ListOptions{PerPage: policy.LookbackRuns},
		})
		if err != nil {
			return nil, err
		}
		return ciStatsFromRuns(runs.WorkflowRuns, policy.Percentile), nil
	})
	if err != nil {
		return ciWorkflowStat{}, err
	}
	return stats[id], nil
}

func (c *Engine) ciCachedStats(key string, read func() (map[int64]ciWorkflowStat, error)) (map[int64]ciWorkflowStat, error) {
	cache := c.ciCache()
	now := c.clock()
	cache.mu.Lock()
	if e, ok := cache.stats[key]; ok && !e.at.After(now) {
		ttl := ciStatsTTL
		if e.err != nil {
			ttl = ciStatsErrTTL
		}
		if now.Sub(e.at) < ttl {
			cache.mu.Unlock()
			return e.stats, e.err
		}
	}
	cache.mu.Unlock()
	if c.cautionEngaged() {
		return nil, errCIAwarenessDeferred
	}
	if c.gh == nil {
		return nil, hgithub.ErrNoGitHubClient
	}
	stats, err := read()
	cache.mu.Lock()
	if cache.stats == nil || len(cache.stats) > ciCacheMaxEntries {
		cache.stats = map[string]ciStatsEntry{}
	}
	cache.stats[key] = ciStatsEntry{stats: stats, err: err, at: now}
	cache.mu.Unlock()
	return stats, err
}

// ciPullRequestEvent reports whether r ran for a pull request.
func ciPullRequestEvent(r *gh.WorkflowRun) bool {
	switch strings.ToLower(r.GetEvent()) {
	case "pull_request", "pull_request_target":
		return true
	}
	return false
}

// ciPostMergeEvent reports whether r ran for a branch, not for a pull request:
// a push to it, or a timer.
func ciPostMergeEvent(r *gh.WorkflowRun) bool {
	switch strings.ToLower(r.GetEvent()) {
	case "push", "schedule":
		return true
	}
	return false
}

// ciStatsFromRuns groups completed runs by workflow and takes the given
// percentile of their durations. Only runs that ran to a verdict (success or
// failure) measure how long the workflow takes; a cancelled or skipped run
// was cut short. Any pull_request(_target) run marks the workflow as one that
// normally runs for pull requests. Such a workflow can do far more work after
// a merge than on a pull request, so once one of its pull request runs is
// measured its push and schedule runs are left out.
func ciStatsFromRuns(runs []*gh.WorkflowRun, percentile int) map[int64]ciWorkflowStat {
	all := map[int64][]time.Duration{}
	beforeMerge := map[int64][]time.Duration{}
	stats := map[int64]ciWorkflowStat{}
	for _, r := range runs {
		id := r.GetWorkflowID()
		if r == nil || id == 0 {
			continue
		}
		st := stats[id]
		st.ID = id
		if st.Name == "" {
			st.Name = ciWorkflowName(r)
			st.Path = r.GetPath()
		}
		if ciPullRequestEvent(r) {
			st.PR = true
		}
		stats[id] = st
		switch strings.ToLower(r.GetConclusion()) {
		case "success", "failure":
		default:
			continue
		}
		start := r.GetRunStartedAt().Time
		if start.IsZero() {
			start = r.GetCreatedAt().Time
		}
		end := r.GetUpdatedAt().Time
		if start.IsZero() || !end.After(start) {
			continue
		}
		all[id] = append(all[id], end.Sub(start))
		if !ciPostMergeEvent(r) {
			beforeMerge[id] = append(beforeMerge[id], end.Sub(start))
		}
		if ciPullRequestEvent(r) {
			st.PRSamples++
			stats[id] = st
		}
	}
	for id, ds := range all {
		st := stats[id]
		if st.PRSamples > 0 {
			ds = beforeMerge[id]
		}
		st.Typical, st.Samples = percentileDuration(ds, percentile), len(ds)
		stats[id] = st
	}
	return stats
}

// percentileDuration is the nearest-rank percentile of ds.
func percentileDuration(ds []time.Duration, percentile int) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), ds...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	rank := int(math.Ceil(float64(percentile) / 100 * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}

// noteContributorSoak records the effective soak the contributor lane holds
// head for, so the stage pass shows the same window.
func (c *Engine) noteContributorSoak(owner, repo string, number int, head string, soak ciAdaptiveSoak) {
	cache := c.ciCache()
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.soaks == nil || len(cache.soaks) > ciCacheMaxEntries {
		cache.soaks = map[string]ciAdaptiveSoak{}
	}
	cache.soaks[contributorSoakKey(owner, repo, number, head)] = soak
}

// contributorSoakWindow is the soak the contributor lane holds head for: the
// configured soak, or the adaptive soak last computed for head when longer.
// It reads the cache only, never GitHub.
func (c *Engine) contributorSoakWindow(owner, repo string, number int, head string) time.Duration {
	window := c.currentContributorLanePolicy().Soak
	cache := c.ciCache()
	cache.mu.Lock()
	adaptive, ok := cache.soaks[contributorSoakKey(owner, repo, number, head)]
	cache.mu.Unlock()
	if ok && adaptive.Soak > window {
		return adaptive.Soak
	}
	return window
}

// effectiveContributorSoak folds the adaptive soak into the configured one:
// the longer wins, and the note says why when the adaptive one does.
func effectiveContributorSoak(configured time.Duration, adaptive ciAdaptiveSoak) (time.Duration, string) {
	if adaptive.Soak > configured {
		return adaptive.Soak, adaptive.Note()
	}
	return configured, ""
}

// ciAwarenessMergeGate is ciAwarenessGate in the shape the lanes' merge steps
// use: the skip reason, and the read error when the gate failed closed.
func (c *Engine) ciAwarenessMergeGate(ctx context.Context, owner, repo string, pr *gh.PullRequest, head string) (string, error) {
	v, err := c.ciAwarenessGate(ctx, owner, repo, pr, head)
	if v.Reason != "" {
		c.debug("ci awareness holds the merge", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "head", head, "reason", v.Reason, "error", err)
	}
	return v.Reason, err
}

// ciAwarenessAuthorize wraps a serialized-lane authorize with the gate, so a
// PR that waited in the lane is re-checked at the front for the exact head.
func (c *Engine) ciAwarenessAuthorize(owner, repo string, authorize func(context.Context, string) error) func(context.Context, string) error {
	return func(ctx context.Context, head string) error {
		if authorize != nil {
			if err := authorize(ctx, head); err != nil {
				return err
			}
		}
		reason, err := c.ciAwarenessMergeGate(ctx, owner, repo, nil, head)
		if err != nil {
			return fmt.Errorf("ci awareness (%s): %w", reason, err)
		}
		if reason != "" {
			return fmt.Errorf("ci awareness: %s", reason)
		}
		return nil
	}
}

// ciAdvisoryAnnotation returns the annotation ciRunsReason puts on an
// in-flight reason that carries at least one advisory run
// (" (advisory, held 12m/30m)"), or "" when the hold is required-only.
func ciAdvisoryAnnotation(reason string) string {
	const marker = " (advisory, held "
	if i := strings.Index(reason, marker); i >= 0 {
		return reason[i:]
	}
	return ""
}

// ciAwarenessRefusalDetail is the relay refusal's parenthetical for a
// CI-awareness reason, or "" for any other reason.
func ciAwarenessRefusalDetail(reason string) string {
	switch {
	case strings.HasPrefix(reason, prstage.CIAwarenessReasonInFlight):
		if ciAdvisoryAnnotation(reason) != "" {
			return " (auto_merge.ci_awareness: an advisory workflow run on the head (one whose workflow produced no required check) is still running; it holds the merge at most auto_merge.ci_awareness.max_advisory_hold_minutes, then the lane proceeds on the required checks)"
		}
		return " (auto_merge.ci_awareness: a workflow run on the head is still running; the lane merges it itself once every run has finished green)"
	case strings.HasPrefix(reason, prstage.CIAwarenessReasonFailedRun):
		return " (auto_merge.ci_awareness: the latest run of a workflow on the head failed; re-run it green or push a fix)"
	case strings.HasPrefix(reason, prstage.MergeHoldReasonPrefix):
		return " (auto_merge.ci_awareness: a maintainer's hold label or title marker; remove it to release the merge)"
	case strings.HasPrefix(reason, prstage.CIAwarenessReasonUnreadable), strings.HasPrefix(reason, prstage.CIAwarenessReasonDeferred):
		return " (auto_merge.ci_awareness could not read the head's workflow runs; it fails closed and retries)"
	}
	return ""
}

// contributorLaneSoak is the soak a merge comment reports: the window the
// head sat green, why it was longer than soak_minutes (Note, from
// auto_merge.ci_awareness's adaptive soak), and whether the CI-awareness gate
// checked every workflow run on the head (CIChecked).
type contributorLaneSoak struct {
	Soak      time.Duration
	Note      string
	CIChecked bool
}

// clause is the comment's parenthetical after "CI green for ≥Nm".
func (s contributorLaneSoak) clause() string {
	var parts []string
	if s.Note != "" {
		parts = append(parts, "adaptive soak: "+s.Note)
	}
	if s.CIChecked {
		parts = append(parts, "no workflow run on the head in flight or failed")
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, "; ") + ")"
}

// mergeSoak is the soak the merge comment reports for this evaluation.
func (e contributorLaneEval) mergeSoak(policy ContributorLanePolicy) contributorLaneSoak {
	soak := e.soak
	if soak <= 0 {
		soak = policy.Soak
	}
	return contributorLaneSoak{Soak: soak, Note: e.soakNote, CIChecked: e.ciChecked}
}
