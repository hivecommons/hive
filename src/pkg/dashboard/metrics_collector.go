package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	gogithub "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/crux/metricscache"
	"github.com/hivecommons/hive/pkg/forgestate"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

const (
	metricsCollectInterval = 5 * time.Minute
	httpTimeout            = 10 * time.Second
	metricsCacheFile       = metricscache.Path
	mttrCacheFile          = "/data/metrics/issue-to-merge.json"
	prIssueCountsCacheFile = "/data/metrics/pr-issue-counts.json"

	// forgeCountCacheTTLEnv overrides forgeCountCacheTTLDefault (Go duration,
	// e.g. "30m"): how long the Search-API count queries (hive-attributed
	// merged PRs / closed issues per repo, outreach PR counts) are reused
	// before being re-asked. They move slowly, and every refresh is two
	// Search calls per repo against a ~30 req/min secondary limit shared
	// with everything else the hive does; re-asking on every collect tripped
	// that limit on the hosted hive (2026-10-21) and darkened the sweeps.
	forgeCountCacheTTLEnv     = "HIVE_FORGE_COUNT_CACHE_TTL"
	forgeCountCacheTTLDefault = 20 * time.Minute
	// forgeCountRetryBackoff is how long a FAILED count refresh waits before
	// the next attempt; the last-good value is served meanwhile. Shorter than
	// the TTL so a brief refusal recovers within a couple of collects, long
	// enough not to hammer a tripped secondary limit.
	forgeCountRetryBackoff = 10 * time.Minute
	// forgeCountErrorLogInterval bounds the WARN for a failing count refresh;
	// repeats inside the window log at DEBUG.
	forgeCountErrorLogInterval = 15 * time.Minute

	// repoMetadataRefreshInterval is how long one GET /repos/{owner}/{repo}
	// answer serves the collector: the outreach card's stars and forks and
	// the Issues-disabled banner's has_issues/fork. Reading every watched
	// repo on every collect cost 189 calls an hour on the 20-repo
	// projectbluefin hive (2026-11-08), 177 of them charged, for numbers
	// that move a few times a day. A failed read is not held, so the next
	// collect asks again. The advisory issue's create path keeps its own
	// fresh has_issues check (ProbeIssuesDisabled).
	repoMetadataRefreshInterval = time.Hour
	// collectRepoSpacingEnv overrides collectRepoSpacingDefault (Go duration):
	// the pause between per-repo GitHub calls inside one collect (issue
	// activity listings, has_issues probes), so a pod start with many watched
	// repos does not fire them back to back and trip GitHub's secondary limit.
	collectRepoSpacingEnv     = "HIVE_METRICS_REPO_SPACING"
	collectRepoSpacingDefault = time.Second
	// collectRepoSpacingJitterDiv bounds the extra random pause to
	// spacing/div so replicas do not phase-lock.
	collectRepoSpacingJitterDiv = 2
)

// repoMetadataEntry is one repo's metadata as last read, and when.
type repoMetadataEntry struct {
	repo *gogithub.Repository
	at   time.Time
}

// pauseBetweenRepos waits the configured spacing plus jitter before the next
// per-repo call. It reports false when ctx ended first.
func (mc *MetricsCollector) pauseBetweenRepos(ctx context.Context) bool {
	d := mc.repoSpacing
	if d <= 0 {
		return ctx.Err() == nil
	}
	d += time.Duration(rand.Int63n(int64(d)/collectRepoSpacingJitterDiv + 1)) // #nosec G404 -- request-spacing jitter, not security-sensitive
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// forgeCountCacheTTL is the configured reuse window for Search-API counts.
func forgeCountCacheTTL() time.Duration {
	return durationFromEnv(forgeCountCacheTTLEnv, forgeCountCacheTTLDefault)
}

type MetricsCollector struct {
	ghClient *ghpkg.Client
	// clientFn, when set, supplies the GitHub client on every collect instead
	// of ghClient, so a client rebuilt after an App credential change (or
	// first delivered after an App-less boot) is used without a restart
	// (#9621). See SetGitHubClientProvider.
	clientFn      func() *ghpkg.Client
	scopeMu       sync.RWMutex
	org           string
	repo          string
	repos         []string
	badgeURL      string
	aiAuthor      string
	projectName   string
	logger        *slog.Logger
	mu            sync.RWMutex
	metrics       map[string]any
	mttrMu        sync.RWMutex
	mttr          *ghpkg.MTTRResult
	prIssueMu     sync.RWMutex
	prIssueCounts *ghpkg.PRIssueCounts
	// prIssueErr is why the last hive-attributed count refresh failed (or
	// was partial), kept even when there are no counts to mark stale so
	// /api/cost can say why the tile has no attributed figure.
	prIssueErr string
	// prIssueRefresh gates how often the PR/issue count searches run and
	// rate-limits the failure log; see forgeCountCacheTTL.
	prIssueRefresh forgeCountRefreshGate
	// outreachCounts caches the two outreach PR searches the same way.
	outreachMu         sync.Mutex
	outreachOpen       int
	outreachMerged     int
	outreachHaveCounts bool
	outreachRefresh    forgeCountRefreshGate
	forgeCountTTL      func() time.Duration
	rateLimitCautious  func() bool
	now                func() time.Time
	// forgeCounts, when set, replaces the per-collect Search-API count
	// queries: merged / closed counters move on webhook events and the
	// search path only runs as the hourly reconcile (hivecommons/hive#13376).
	forgeCounts *forgestate.Counts
	// prIssueUnsupportedLogged records that the "no repo is on GitHub"
	// DEBUG line was written, so it is logged once rather than every collect.
	prIssueUnsupportedLogged bool
	// repoOnGitHubFn reports whether a repo is on GitHub; nil means every
	// repo is. See SetRepoOnGitHubProvider. Guarded by scopeMu.
	repoOnGitHubFn func(repo string) bool

	// coverageTargetFn supplies the configured coverage goal on every collect so
	// an edit from the hub applies without a restart; nil means the default.
	coverageTargetFn func() int
	// reviewEvidenceVerifier supplies the dashboard's current evidence trust
	// policy. It is loaded once per evidence collection, never per bundle.
	reviewEvidenceVerifier func() (ghpkg.ReviewEvidenceVerifier, error)

	// Optional override for isolated disk-cache tests; empty uses /data/metrics.
	prIssueCachePath string
	// issueActivityCachePath overrides issueActivityPath in tests.
	issueActivityCachePath string
	// issueJourneyFn stamps the issue rollup (issue_activity_rollup.go). Guarded by scopeMu.
	issueJourneyFn func() issueJourney
	// ciRecoveryCachePath overrides ciRecoveryPath in tests.
	ciRecoveryCachePath string
	// prIssueWindowStart, when set, returns the first cost-history timestamp so
	// cost-per-outcome divisors use the same persisted window as the numerator.
	prIssueWindowStart func() time.Time
	// issuesDisabled is the latest proactive has_issues probe over every
	// watched repo (#9972); the dashboard banner renders it.
	issuesDisabledMu sync.RWMutex
	issuesDisabled   []IssuesDisabledRepo

	// repoMeta holds each repo's metadata for repoMetadataRefreshInterval,
	// keyed by lower-cased owner/name; see repoMetadata.
	repoMetaMu sync.Mutex
	repoMeta   map[string]repoMetadataEntry
	// perRepoCov caches the per-repo quality-coverage scan (per_repo_coverage.go)
	// for perRepoCoverageRefreshInterval; the scan walks every watched repo's
	// CI, far too dear to repeat on each five-minute collect.
	perRepoCovMu sync.Mutex
	perRepoCov   map[string]any
	perRepoCovAt time.Time
	// codecovBaseURL overrides the public codecov API base in tests.
	codecovBaseURL string
	// repoSpacing is the pause between per-repo GitHub calls in one collect.
	repoSpacing time.Duration
}

func NewMetricsCollector(ghClient *ghpkg.Client, org, primaryRepo, badgeURL, aiAuthor, projectName string, logger *slog.Logger) *MetricsCollector {
	mc := &MetricsCollector{
		ghClient:    ghClient,
		org:         org,
		repo:        primaryRepo,
		badgeURL:    badgeURL,
		aiAuthor:    aiAuthor,
		projectName: projectName,
		logger:      logger,
		metrics:     make(map[string]any),
		repoSpacing: durationFromEnv(collectRepoSpacingEnv, collectRepoSpacingDefault),
	}
	if projectName == "" {
		logger.Warn("project.name is empty — outreach PR counts will be zero (set project.name in config)")
	}
	mc.loadFromDisk()
	mc.loadMTTRFromDisk()
	mc.loadPRIssueCountsFromDisk()
	return mc
}

// SetGitHubClientProvider makes the collector read its GitHub client through
// fn on every use instead of the pointer it was constructed with. The hive
// swaps its client when App credentials change or first arrive over the
// heartbeat; a captured pointer would keep collecting with the old (or
// absent) client until the pod restarted (#9621). Call before Start.
func (mc *MetricsCollector) SetGitHubClientProvider(fn func() *ghpkg.Client) {
	if mc == nil {
		return
	}
	mc.clientFn = fn
}

// SetCoverageTargetProvider makes the collector read the coverage goal
// (governor.coverage_target) through fn on every collect.
func (mc *MetricsCollector) SetCoverageTargetProvider(fn func() int) {
	if mc == nil {
		return
	}
	mc.coverageTargetFn = fn
}

// SetReviewEvidenceVerifierProvider makes evidence-derived metrics reject
// bundles whose configured signature or unsigned-mode hash does not verify.
func (mc *MetricsCollector) SetReviewEvidenceVerifierProvider(fn func() (ghpkg.ReviewEvidenceVerifier, error)) {
	if mc == nil {
		return
	}
	mc.reviewEvidenceVerifier = fn
}

// effectiveCoverageTarget is the configured goal, or the default when no
// provider is installed or it reports a non-positive value.
func (mc *MetricsCollector) effectiveCoverageTarget() int {
	if mc != nil && mc.coverageTargetFn != nil {
		if t := mc.coverageTargetFn(); t > 0 {
			return t
		}
	}
	return coverageTarget
}

func (mc *MetricsCollector) SetPRIssueWindowStartProvider(fn func() time.Time) {
	if mc == nil {
		return
	}
	mc.prIssueWindowStart = fn
}

// EnableForgeCounts switches the merged-PR / closed-issue counts onto the
// forgestate counters: webhook deliveries increment them (see
// Server.noteForgeOutcome) and the Search API is asked only every
// forgestate.CountsReconcileInterval. open, when non-nil, is the cache the
// Overview's open issue / PR totals are read from (a *forgestate.Store).
// Call after SetProjectScope and before Start.
func (mc *MetricsCollector) EnableForgeCounts(open forgestate.OpenSource) *forgestate.Counts {
	if mc == nil {
		return nil
	}
	c := forgestate.NewCounts(forgestate.CountsOptions{
		Repos:     mc.githubCountRepos(mc.countReposQualified()),
		Open:      open,
		Reconcile: mc.reconcileOutcomeCounts,
		Author:    mc.countAuthor(),
	})
	mc.prIssueMu.Lock()
	mc.forgeCounts = c
	mc.prIssueMu.Unlock()
	return c
}

// ForgeCounts returns the forgestate counters, or nil when the collector
// still asks the Search API on every collect.
func (mc *MetricsCollector) ForgeCounts() *forgestate.Counts {
	if mc == nil {
		return nil
	}
	mc.prIssueMu.RLock()
	defer mc.prIssueMu.RUnlock()
	return mc.forgeCounts
}

// reconcileOutcomeCounts is the forgestate counters' hourly authoritative
// check: the same two Search-API queries per repo the collector used to run
// on every collect. A count GitHub could not produce (missing author,
// incomplete result) is an error so it never overwrites the counters.
//
// A repo on another forge has no Search API to ask. It is answered with
// zero and no error: the counters never publish it (collectPRIssueCountsFromForge
// aggregates over GitHub repos only), and an error would log a warning every
// hour for a count that can never exist (hivecommons/hive#20179).
func (mc *MetricsCollector) reconcileOutcomeCounts(ctx context.Context, repo string) (int, int, error) {
	if !mc.repoOnGitHub(repo) {
		return 0, 0, nil
	}
	gh := mc.client()
	if gh == nil {
		return 0, 0, fmt.Errorf("github client not configured")
	}
	var since time.Time
	if mc.prIssueWindowStart != nil {
		since = mc.prIssueWindowStart()
	}
	result, err := gh.ComputePRIssueCountsSince(ctx, repo, mc.countAuthor(), since)
	if err != nil {
		return 0, 0, err
	}
	if result == nil || result.Status != "fresh" {
		status := "no result"
		if result != nil {
			status = result.Status
		}
		return 0, 0, fmt.Errorf("counts %s", status)
	}
	return result.MergedPRs, result.ClosedIssues, nil
}

// client returns the GitHub client to use now: the provider's current client
// when one is installed, otherwise the constructor's.
func (mc *MetricsCollector) client() *ghpkg.Client {
	if mc.clientFn != nil {
		return mc.clientFn()
	}
	return mc.ghClient
}

func (mc *MetricsCollector) Start(ctx context.Context) {
	mc.collect(ctx)
	ticker := time.NewTicker(metricsCollectInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			mc.collect(ctx)
		}
	}
}

func (mc *MetricsCollector) Get() map[string]any {
	mc.mu.RLock()
	defer mc.mu.RUnlock()
	result := make(map[string]any, len(mc.metrics))
	for k, v := range mc.metrics {
		result[k] = v
	}
	return result
}

// GetMTTR returns the latest MTTR result, or nil if no data is available.
func (mc *MetricsCollector) GetMTTR() *ghpkg.MTTRResult {
	mc.mttrMu.RLock()
	defer mc.mttrMu.RUnlock()
	return mc.mttr
}

// GetPRIssueCounts returns the latest merged-PR / closed-issue counts, or nil
// if no data is available yet.
func (mc *MetricsCollector) GetPRIssueCounts() *ghpkg.PRIssueCounts {
	mc.prIssueMu.RLock()
	defer mc.prIssueMu.RUnlock()
	if mc.prIssueCounts == nil {
		return nil
	}
	cp := *mc.prIssueCounts
	return &cp
}

// SetRepos scopes count-style dashboard metrics to every configured repo.
// primaryRepo remains the compatibility fallback for single-repo hives.
func (mc *MetricsCollector) SetRepos(repos []string) {
	if mc == nil {
		return
	}
	mc.scopeMu.Lock()
	defer mc.scopeMu.Unlock()
	mc.repos = append([]string(nil), repos...)
}

// SetProjectScope refreshes the repo and effective author values cached by
// count-style collectors after config reloads or hub-delivered project updates.
func (mc *MetricsCollector) SetProjectScope(org, primaryRepo string, repos []string, aiAuthor string) {
	if mc == nil {
		return
	}
	mc.scopeMu.Lock()
	defer mc.scopeMu.Unlock()
	mc.org = org
	mc.repo = primaryRepo
	mc.repos = append([]string(nil), repos...)
	mc.aiAuthor = aiAuthor
}

func (mc *MetricsCollector) collect(ctx context.Context) {
	// Dashboard metrics are housekeeping against the pacer: they stand down
	// for the governor's enumeration while a caution window is engaged.
	ctx = ghpkg.WithPacingClass(ctx, ghpkg.PacingLow)
	ctx = ghpkg.WithRESTCaller(ctx, "hive:metrics_collector")
	metrics := make(map[string]any)

	outreach := mc.collectOutreach(ctx)
	metrics["outreach"] = outreach

	coveragePct, coverageOK, coverageStatus := mc.measureCoverage(ctx)
	target := mc.effectiveCoverageTarget()
	ciMaintainer := ciMaintainerCoverageMetrics(coveragePct, coverageOK, target)
	metrics[metricscache.CIMaintainerKey] = ciMaintainer
	quality := qualityCoverageMetrics(coveragePct, coverageOK, coverageStatus, target)
	// One row per watched repo (per_repo_coverage.go), beside the primary
	// repo's own figure above: the dashboard's org-wide coverage section.
	if perRepo := mc.collectPerRepoCoverage(ctx, coveragePct, coverageOK); len(perRepo) > 0 {
		quality[perRepoCoverageKey] = perRepo
	}
	metrics[qualityAgentName] = quality

	architect := mc.collectArchitect()
	metrics["architect"] = architect

	mc.collectMTTR(ctx)
	mc.collectPRIssueCounts(ctx)
	mc.collectIssueActivity(ctx)
	mc.collectCIRecovery(ctx)
	mc.collectIssuesDisabled(ctx)

	mc.mu.Lock()
	mc.metrics = metrics
	mc.mu.Unlock()

	mc.saveToDisk(metrics)
	mc.logger.Info("agent metrics collected",
		"stars", outreach["stars"],
		"coverage", ciMaintainer["coverage"],
	)
}

// collectMTTR computes issue-to-merge time from recently merged PRs with
// "Fixes #N" references, persists the result to disk, and stores it in memory.
func (mc *MetricsCollector) collectMTTR(ctx context.Context) {
	gh := mc.client()
	repo := mc.primaryRepo()
	if gh == nil || repo == "" {
		return
	}

	result, err := gh.ComputeMTTR(ctx, repo)
	if err != nil {
		mc.logger.Warn("failed to compute MTTR", "error", err)
		return
	}

	mc.mttrMu.Lock()
	mc.mttr = result
	mc.mttrMu.Unlock()

	mc.saveMTTRToDisk(result)
	mc.logger.Info("MTTR computed",
		"avg_minutes", result.AvgMinutes,
		"median_minutes", result.MedianMinutes,
		"count", result.Count,
	)
}

// collectPRIssueCounts fetches the hive-attributed merged-PR and closed-issue
// counts for the primary repo, persists the result to disk, and stores it in
// memory. Used by the dashboard's Cost section to derive cost-per-PR /
// cost-per-issue.
func (mc *MetricsCollector) collectPRIssueCounts(ctx context.Context) {
	if fc := mc.ForgeCounts(); fc != nil {
		mc.collectPRIssueCountsFromForge(ctx, fc)
		return
	}
	all := mc.countRepos()
	if len(all) == 0 {
		return
	}
	repos := mc.githubCountRepos(all)
	if len(repos) == 0 {
		mc.noteCountsUnsupported(len(all))
		return
	}
	gh := mc.client()
	if gh == nil {
		return
	}

	now := mc.clock()
	mc.prIssueMu.Lock()
	haveCached := prIssueCountsTotal(mc.prIssueCounts) > 0
	due := mc.prIssueRefresh.due(now)
	mc.prIssueMu.Unlock()
	// Inside the TTL after a success, or the backoff after a failure, the
	// cached counts (fresh or stale) keep serving without a Search call.
	if !due {
		return
	}
	// Optional housekeeping stands down while GitHub is pacing us after a
	// rate-limit refusal, as long as there is something cached to serve.
	if haveCached && mc.cautious() {
		mc.logger.Debug("PR/issue count refresh deferred while rate-limit caution window is engaged")
		return
	}

	var since time.Time
	if mc.prIssueWindowStart != nil {
		since = mc.prIssueWindowStart()
	}
	result, err := gh.ComputePRIssueCountsForReposSince(ctx, repos, mc.countAuthor(), since)
	if err != nil {
		mc.prIssueMu.Lock()
		logNow := mc.prIssueRefresh.failed(now)
		mc.prIssueMu.Unlock()
		if logNow {
			mc.logger.Warn("failed to compute PR/issue counts; serving last-good counts until the next retry",
				"error", err, "retry_in", forgeCountRetryBackoff.String())
		} else {
			mc.logger.Debug("failed to compute PR/issue counts (repeat)", "error", err)
		}
		mc.markPRIssueCountsStale(err)
		return
	}
	mc.storePRIssueCounts(result)
}

// collectPRIssueCountsFromForge publishes the forgestate counters as the
// PR/issue counts. The Search API is asked only when the hourly reconcile is
// due; between reconciles the counters are whatever the webhooks moved them
// to. A failed reconcile keeps the last-good counts and carries stale_since.
func (mc *MetricsCollector) collectPRIssueCountsFromForge(ctx context.Context, fc *forgestate.Counts) {
	all := mc.countReposQualified()
	if len(all) == 0 {
		return
	}
	repos := mc.githubCountRepos(all)
	if len(repos) == 0 {
		// Every repo is on another forge: there is nothing to reconcile
		// against, so the Search API is never asked.
		mc.noteCountsUnsupported(len(all))
		return
	}
	if fc.ReconcileDue() {
		if err := fc.Reconcile(ctx); err != nil {
			mc.logger.Warn("forgestate outcome count reconcile failed; serving last-good counts", "error", err)
		}
	}
	out := fc.Outcomes(repos...)
	if !out.Ready && !out.Partial {
		// No baseline yet (first reconcile refused): the disk-loaded
		// last-good counts, if any, stay up and are marked stale.
		reason := out.StaleReason
		if reason == "" {
			reason = fmt.Sprintf("no repo has a hive-attributed baseline yet (%d pending)", fc.ReconcilePending())
		}
		mc.markPRIssueCountsStale(fmt.Errorf("%s", reason))
		return
	}
	windowStart := ""
	if mc.prIssueWindowStart != nil {
		if since := mc.prIssueWindowStart(); !since.IsZero() {
			windowStart = since.UTC().Format(time.RFC3339)
		}
	}
	result := &ghpkg.PRIssueCounts{
		MergedPRs:    out.MergedPRs,
		ClosedIssues: out.ClosedIssues,
		UpdatedAt:    mc.clock().UTC().Format(time.RFC3339),
		Author:       mc.countAuthor(),
		Basis:        "hive-attributed",
		WindowStart:  windowStart,
		Status:       "fresh",
		Source:       "forgestate",
	}
	if out.Partial {
		// Some repos are still waiting for their first reconcile pass; the
		// total covers the rest and says so rather than showing "—".
		result.Partial = true
		result.Status = fmt.Sprintf("partial: %d of %d repos counted", out.ReposReady, out.ReposTotal)
		result.Error = out.StaleReason
	}
	if out.Stale {
		result.Stale = true
		result.StaleSince = out.StaleSince.UTC().Format(time.RFC3339)
		result.Status = "stale: GitHub unavailable"
		if strings.Contains(strings.ToLower(out.StaleReason), "rate") {
			result.Status = "stale: GitHub rate-limited"
		}
		if out.Partial {
			result.Status += fmt.Sprintf(" (partial: %d of %d repos counted)", out.ReposReady, out.ReposTotal)
		}
		result.Error = out.StaleReason
	}
	mc.storePRIssueCounts(result)
}

// storePRIssueCounts installs result as the current counts and persists it,
// unless it is an all-zero answer while last-good counts exist: that is far
// more often a refused query than a hive with no outcomes. A partial result
// (some repos' queries failed) likewise never replaces a complete last-good
// count; the cached count is served stale with the partial refresh as the
// reason. Partial beats nothing, so it is installed when there is no
// complete count to keep.
func (mc *MetricsCollector) storePRIssueCounts(result *ghpkg.PRIssueCounts) {
	mc.prIssueMu.Lock()
	mc.prIssueRefresh.succeeded(mc.clock(), mc.effectiveForgeCountTTL())
	mc.prIssueErr = result.Error
	if result.Partial && mc.prIssueCounts != nil && !mc.prIssueCounts.Partial && prIssueCountsTotal(mc.prIssueCounts) > 0 {
		mc.prIssueCounts.Stale = true
		mc.prIssueCounts.Status = "stale: " + result.Status
		mc.prIssueCounts.Error = result.Error
		if mc.prIssueCounts.StaleSince == "" {
			mc.prIssueCounts.StaleSince = time.Now().UTC().Format(time.RFC3339)
		}
		mc.prIssueMu.Unlock()
		mc.logger.Warn("partial PR/issue counts kept out of a complete last-good count",
			"merged_prs", result.MergedPRs,
			"closed_issues", result.ClosedIssues,
			"status", result.Status,
			"error", result.Error,
		)
		return
	}
	if prIssueCountsTotal(result) == 0 && prIssueCountsTotal(mc.prIssueCounts) > 0 {
		mc.prIssueCounts.Stale = true
		mc.prIssueCounts.Status = "stale: zero response ignored"
		if mc.prIssueCounts.StaleSince == "" {
			mc.prIssueCounts.StaleSince = time.Now().UTC().Format(time.RFC3339)
		}
		mc.prIssueMu.Unlock()
		mc.logger.Warn("ignored zero PR/issue counts while last-good counts exist",
			"merged_prs", result.MergedPRs,
			"closed_issues", result.ClosedIssues,
		)
		return
	}
	if result.Status == "" {
		result.Status = "fresh"
	}
	mc.prIssueCounts = result
	mc.prIssueMu.Unlock()

	mc.savePRIssueCountsToDisk(result)
	mc.logger.Info("PR/issue counts computed",
		"merged_prs", result.MergedPRs,
		"closed_issues", result.ClosedIssues,
		"source", result.Source,
		"stale", result.Stale,
	)
}

func (mc *MetricsCollector) countRepos() []string {
	if mc == nil {
		return nil
	}
	mc.scopeMu.RLock()
	defer mc.scopeMu.RUnlock()
	repos := append([]string(nil), mc.repos...)
	if mc.repo != "" {
		repos = append([]string{mc.repo}, repos...)
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(repos))
	for _, repo := range repos {
		repo = strings.TrimSpace(repo)
		if repo == "" {
			continue
		}
		key := strings.ToLower(repo)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, repo)
	}
	return out
}

// SetRepoOnGitHubProvider installs the check that says whether a repo lives
// on GitHub (config.Config.RepoOnGitHub). The merged-PR / closed-issue counts
// come from the GitHub Search API, so repos on another forge are left out of
// them. Nil, the default, treats every repo as GitHub. Call before
// EnableForgeCounts so the counters are built from the GitHub repos only.
func (mc *MetricsCollector) SetRepoOnGitHubProvider(fn func(repo string) bool) {
	if mc == nil {
		return
	}
	mc.scopeMu.Lock()
	defer mc.scopeMu.Unlock()
	mc.repoOnGitHubFn = fn
}

func (mc *MetricsCollector) repoOnGitHub(repo string) bool {
	if mc == nil {
		return true
	}
	mc.scopeMu.RLock()
	fn := mc.repoOnGitHubFn
	mc.scopeMu.RUnlock()
	return fn == nil || fn(repo)
}

// githubCountRepos filters repos to those on GitHub.
func (mc *MetricsCollector) githubCountRepos(repos []string) []string {
	out := make([]string, 0, len(repos))
	for _, repo := range repos {
		if mc.repoOnGitHub(repo) {
			out = append(out, repo)
		}
	}
	return out
}

// prIssueCountsUnsupported is the count error a hive with no GitHub repo
// reports: its forge has no source for the hive-attributed counts yet.
const prIssueCountsUnsupported = "unsupported: no configured repo is on GitHub, and merged-PR / closed-issue counts come from the GitHub Search API"

// noteCountsUnsupported records that no repo can be counted, so the
// dashboard shows the counts as unsupported rather than 0 or a GitHub
// outage. It logs once, at DEBUG: this is configuration, not a failure.
func (mc *MetricsCollector) noteCountsUnsupported(skipped int) {
	mc.prIssueMu.Lock()
	mc.prIssueErr = prIssueCountsUnsupported
	first := !mc.prIssueUnsupportedLogged
	mc.prIssueUnsupportedLogged = true
	mc.prIssueMu.Unlock()
	if first {
		mc.logger.Debug("PR/issue counts skipped: every repo is on another forge", "repos", skipped)
	}
}

// countReposQualified is countRepos with bare names qualified by the
// project org, the owner/name form webhook deliveries and the forgestate
// cache key repos by.
func (mc *MetricsCollector) countReposQualified() []string {
	repos := mc.countRepos()
	mc.scopeMu.RLock()
	org := mc.org
	mc.scopeMu.RUnlock()
	out := make([]string, 0, len(repos))
	for _, repo := range repos {
		if !strings.Contains(repo, "/") && org != "" {
			repo = org + "/" + repo
		}
		out = append(out, repo)
	}
	return out
}

func (mc *MetricsCollector) countAuthor() string {
	if mc == nil {
		return ""
	}
	mc.scopeMu.RLock()
	defer mc.scopeMu.RUnlock()
	return mc.aiAuthor
}

func (mc *MetricsCollector) primaryRepo() string {
	if mc == nil {
		return ""
	}
	mc.scopeMu.RLock()
	defer mc.scopeMu.RUnlock()
	return mc.repo
}

func (mc *MetricsCollector) projectScope() (org, primaryRepo, aiAuthor string) {
	if mc == nil {
		return "", "", ""
	}
	mc.scopeMu.RLock()
	defer mc.scopeMu.RUnlock()
	return mc.org, mc.repo, mc.aiAuthor
}

func prIssueCountsTotal(c *ghpkg.PRIssueCounts) int {
	if c == nil {
		return 0
	}
	return c.MergedPRs + c.ClosedIssues
}

// GetPRIssueCountError returns why the most recent hive-attributed count
// refresh failed or was partial ("" when it succeeded). Unlike the counts
// themselves it is recorded even when there is nothing cached, so the
// dashboard can explain an empty tile.
func (mc *MetricsCollector) GetPRIssueCountError() string {
	if mc == nil {
		return ""
	}
	mc.prIssueMu.RLock()
	defer mc.prIssueMu.RUnlock()
	return mc.prIssueErr
}

func (mc *MetricsCollector) markPRIssueCountsStale(err error) {
	mc.prIssueMu.Lock()
	defer mc.prIssueMu.Unlock()
	if err != nil {
		mc.prIssueErr = err.Error()
	}
	if prIssueCountsTotal(mc.prIssueCounts) == 0 {
		return
	}
	status := "stale: GitHub unavailable"
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "rate") {
		status = "stale: GitHub rate-limited"
	}
	mc.prIssueCounts.Stale = true
	mc.prIssueCounts.Status = status
	if err != nil {
		mc.prIssueCounts.Error = err.Error()
	}
	if mc.prIssueCounts.StaleSince == "" {
		mc.prIssueCounts.StaleSince = time.Now().UTC().Format(time.RFC3339)
	}
}

func (mc *MetricsCollector) collectOutreach(ctx context.Context) map[string]any {
	result := map[string]any{
		"stars":          0,
		"forks":          0,
		"contributors":   0,
		"adopters":       0,
		"acmm":           0,
		"outreachOpen":   0,
		"outreachMerged": 0,
	}

	gh := mc.client()
	if gh == nil {
		return result
	}

	org, primaryRepo, _ := mc.projectScope()
	repoFull := org + "/" + primaryRepo
	parts := strings.SplitN(repoFull, "/", 2)
	if len(parts) != 2 {
		return result
	}

	repo, err := mc.repoMetadata(ctx, gh, parts[0], parts[1])
	if err == nil {
		result["stars"] = repo.GetStargazersCount()
		result["forks"] = repo.GetForksCount()
	}

	contribs, err := gh.GetContributorCount(ctx, parts[0], parts[1])
	if err == nil {
		result["contributors"] = contribs
	}

	// Adopters/ACMM/outreach are flagship-project counters. The repo moved to
	// the "hivecommons" org (org transfer), but hives configured before the
	// transfer still report org "kubestellar" — accept BOTH so the migration
	// does not silently zero these panels on older configs.
	if org == "kubestellar" || org == "hivecommons" {
		adopters := mc.countAdopters(ctx, org, primaryRepo)
		result["adopters"] = adopters

		acmm := mc.countACMM(ctx, org, primaryRepo)
		result["acmm"] = acmm

		open, merged := mc.countOutreachPRs(ctx)
		result["outreachOpen"] = open
		result["outreachMerged"] = merged
	}

	return result
}

// repoMetadata returns owner/name's GET /repos/{owner}/{repo} answer, reading
// it from GitHub at most once per repoMetadataRefreshInterval. Only a
// successful read is held.
func (mc *MetricsCollector) repoMetadata(ctx context.Context, client *ghpkg.Client, owner, name string) (*gogithub.Repository, error) {
	key := strings.ToLower(owner + "/" + name)
	now := mc.clock()
	mc.repoMetaMu.Lock()
	if e, ok := mc.repoMeta[key]; ok && now.Sub(e.at) < repoMetadataRefreshInterval {
		mc.repoMetaMu.Unlock()
		return e.repo, nil
	}
	mc.repoMetaMu.Unlock()

	if client == nil {
		return nil, ghpkg.ErrNoGitHubClient
	}
	repo, _, err := client.GetRepo(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	if repo == nil {
		return nil, fmt.Errorf("no metadata returned for %s/%s", owner, name)
	}
	mc.repoMetaMu.Lock()
	if mc.repoMeta == nil {
		mc.repoMeta = make(map[string]repoMetadataEntry)
	}
	mc.repoMeta[key] = repoMetadataEntry{repo: repo, at: now}
	mc.repoMetaMu.Unlock()
	return repo, nil
}

// collectCoverage reads the primary repo's test-coverage percentage for the
// ci-maintainer card (and the ACMM advisor's coverage floors). The source is
// badgeURL, which is HIVE_COVERAGE_BADGE_URL: either an http(s) URL to a
// shields-style JSON or SVG badge, or "repo://<ref>/<path>" to read the badge
// file from the hive's own repo via the App client. Nothing configured, or
// anything unreadable, reports 0 — never a number for some OTHER project.
func (mc *MetricsCollector) collectCoverage(ctx context.Context) map[string]any {
	pct, ok, _ := mc.measureCoverage(ctx)
	return ciMaintainerCoverageMetrics(pct, ok, mc.effectiveCoverageTarget())
}

// measureCoverage reads the coverage badge once and reports the parsed
// percentage, with ok=false when no badge is configured or it is unreadable.
// The third return is the degradation status naming WHY no percentage could
// be read (#28644): the badge's own "unknown"/"stale" message, or
// "unreadable" when the badge could not be fetched or parsed. It is empty
// exactly when no badge is configured.
func (mc *MetricsCollector) measureCoverage(ctx context.Context) (int, bool, string) {
	if mc.badgeURL == "" {
		return 0, false, ""
	}
	body, ok := mc.fetchCoverageBadge(ctx)
	if !ok {
		return 0, false, coverageStatusUnreadable
	}
	return parseCoverageBadge(body)
}

// ciMaintainerCoverageMetrics is the ci-maintainer card's coverage map; an
// unknown reading stays 0 there for backwards compatibility.
func ciMaintainerCoverageMetrics(pct int, ok bool, target int) map[string]any {
	result := map[string]any{
		metricscache.CoverageKey:       0,
		metricscache.CoverageTargetKey: target,
	}
	if ok {
		result[metricscache.CoverageKey] = pct
	}
	return result
}

// qualityCoverageSource labels where the quality card's coverage comes from.
const qualityCoverageSource = "coverage badge (HIVE_COVERAGE_BADGE_URL)"

// Coverage badge degradation states (#28644). quality-report.py renders the
// badge's message as "unknown" when no fresh coverage measurement exists and
// "stale" when the newest one is older than its freshness window; those two
// tokens pass through as the status. Anything else that yields no percentage
// (a failed fetch, an unparseable body) is "unreadable".
const (
	coverageStatusUnknown    = "unknown"
	coverageStatusStale      = "stale"
	coverageStatusUnreadable = "unreadable"
)

// coverageStatusKey is the quality metrics field carrying the degradation
// status when the badge read no percentage. Mirrors the "status" field of the
// overviewCoverage payload the dashboard JS reads in overview.js.
const coverageStatusKey = "coverageStatus"

// qualityCoverageMetrics is the quality agent's view of the same coverage
// reading (#11150): the figure the ACMM Level 3 coverage loop drives toward
// the target. Unlike the ci-maintainer map, an unknown reading omits
// "coverage" entirely so the card renders "—" instead of a fabricated 0%.
// A degraded reading keeps its status (#28644) so the Overview tile can show
// the badge's "unknown"/"stale" message instead of quietly disappearing.
func qualityCoverageMetrics(pct int, ok bool, status string, target int) map[string]any {
	result := map[string]any{
		metricscache.CoverageTargetKey: target,
		"coverageSource":               qualityCoverageSource,
	}
	if ok {
		result[metricscache.CoverageKey] = pct
		return result
	}
	if status != "" {
		result[coverageStatusKey] = status
	}
	return result
}

func (mc *MetricsCollector) collectArchitect() map[string]any {
	return map[string]any{
		"prs":    0,
		"closed": 0,
	}
}

func (mc *MetricsCollector) countAdopters(ctx context.Context, owner, repo string) int {
	gh := mc.client()
	if gh == nil {
		return 0
	}
	content, err := gh.GetFileContent(ctx, owner, repo, "ADOPTERS.MD")
	if err != nil {
		content, err = gh.GetFileContent(ctx, owner, repo, "ADOPTERS.md")
		if err != nil {
			return 0
		}
	}
	count := 0
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && strings.HasPrefix(line, "|") && !strings.Contains(line, "---") && !strings.HasPrefix(line, "| Organization") {
			count++
		}
	}
	return count
}

// countACMM counts ACMM badge participants by reading the leaderboard page source
// from the docs repo (kubestellar/docs). It looks for entries in the
// BADGE_PARTICIPANTS Set definition in acmm-leaderboard/page.tsx.
func (mc *MetricsCollector) countACMM(ctx context.Context, owner, repo string) int {
	// ACMM leaderboard lives in the docs repo, not the primary repo
	const acmmLeaderboardPath = "src/app/[locale]/acmm-leaderboard/page.tsx"
	docsOwner := owner
	if docsOwner == "hivecommons" {
		docsOwner = "kubestellar"
	}
	gh := mc.client()
	if gh == nil {
		return 0
	}
	content, err := gh.GetFileContent(ctx, docsOwner, "docs", acmmLeaderboardPath)
	if err != nil {
		mc.logger.Warn("failed to fetch ACMM leaderboard page", "error", err)
		return 0
	}

	// Find the BADGE_PARTICIPANTS = new Set([...]) block and count quoted entries
	inSet := false
	count := 0
	for _, line := range strings.Split(content, "\n") {
		if strings.Contains(line, "BADGE_PARTICIPANTS") && strings.Contains(line, "new Set") {
			inSet = true
			continue
		}
		if inSet {
			trimmed := strings.TrimSpace(line)
			// End of the Set definition
			if strings.Contains(trimmed, "])") || strings.Contains(trimmed, "]);") {
				break
			}
			// Count lines that start with a quoted string (project name entries)
			if strings.HasPrefix(trimmed, "\"") && len(trimmed) > 1 {
				count++
			}
		}
	}
	return count
}

// countOutreachPRs returns the open and merged outreach PR counts. The two
// Search queries behind them run at most once per forgeCountCacheTTL; a
// failed refresh serves the last-good pair and logs at most once per
// forgeCountErrorLogInterval.
func (mc *MetricsCollector) countOutreachPRs(ctx context.Context) (open, merged int) {
	gh := mc.client()
	org, _, author := mc.projectScope()
	if gh == nil || author == "" {
		return 0, 0
	}

	now := mc.clock()
	mc.outreachMu.Lock()
	cachedOpen, cachedMerged, haveCached := mc.outreachOpen, mc.outreachMerged, mc.outreachHaveCounts
	due := mc.outreachRefresh.due(now)
	mc.outreachMu.Unlock()
	// Inside the TTL, or the backoff after a failure, the cached pair (zero
	// if nothing has ever succeeded) serves without a Search call.
	if !due {
		return cachedOpen, cachedMerged
	}
	if haveCached && mc.cautious() {
		mc.logger.Debug("outreach PR count refresh deferred while rate-limit caution window is engaged")
		return cachedOpen, cachedMerged
	}

	openCount, openErr := gh.SearchOutreachPRCount(ctx, author, org, mc.projectName, "open")
	var mergedCount int
	var mergedErr error
	if openErr == nil {
		mergedCount, mergedErr = gh.SearchOutreachPRCount(ctx, author, org, mc.projectName, "merged")
	}
	if openErr != nil || mergedErr != nil {
		which, err := "merged", mergedErr
		if openErr != nil {
			which, err = "open", openErr
		}
		mc.outreachMu.Lock()
		logNow := mc.outreachRefresh.failed(now)
		mc.outreachMu.Unlock()
		if logNow {
			mc.logger.Warn("failed to count "+which+" outreach PRs; serving last-good counts until the next retry",
				"error", err, "retry_in", forgeCountRetryBackoff.String())
		} else {
			mc.logger.Debug("failed to count "+which+" outreach PRs (repeat)", "error", err)
		}
		return cachedOpen, cachedMerged
	}

	mc.outreachMu.Lock()
	mc.outreachOpen, mc.outreachMerged, mc.outreachHaveCounts = openCount, mergedCount, true
	mc.outreachRefresh.succeeded(now, mc.effectiveForgeCountTTL())
	mc.outreachMu.Unlock()
	return openCount, mergedCount
}

// clock is the collector's time source; tests inject one.
func (mc *MetricsCollector) clock() time.Time {
	if mc != nil && mc.now != nil {
		return mc.now()
	}
	return time.Now()
}

// cautious reports whether the GitHub client is in its slow-start caution
// window; tests inject the predicate.
func (mc *MetricsCollector) cautious() bool {
	if mc != nil && mc.rateLimitCautious != nil {
		return mc.rateLimitCautious()
	}
	return ghpkg.RateLimitCautionEngaged()
}

func (mc *MetricsCollector) effectiveForgeCountTTL() time.Duration {
	if mc != nil && mc.forgeCountTTL != nil {
		if ttl := mc.forgeCountTTL(); ttl > 0 {
			return ttl
		}
	}
	return forgeCountCacheTTL()
}

// forgeCountRefreshGate decides when a cached Search-API count is re-asked
// and when a failure is worth a WARN. Callers hold their own lock.
type forgeCountRefreshGate struct {
	nextRefresh time.Time
	lastErrLog  time.Time
}

// due reports whether a refresh should be attempted at now. A zero gate
// (nothing fetched yet) is always due.
func (g *forgeCountRefreshGate) due(now time.Time) bool {
	return g.nextRefresh.IsZero() || !now.Before(g.nextRefresh)
}

func (g *forgeCountRefreshGate) succeeded(now time.Time, ttl time.Duration) {
	g.nextRefresh = now.Add(ttl)
}

// failed schedules the retry and reports whether this failure should be
// logged at WARN (the first in each forgeCountErrorLogInterval).
func (g *forgeCountRefreshGate) failed(now time.Time) (logNow bool) {
	g.nextRefresh = now.Add(forgeCountRetryBackoff)
	if g.lastErrLog.IsZero() || now.Sub(g.lastErrLog) >= forgeCountErrorLogInterval {
		g.lastErrLog = now
		return true
	}
	return false
}

func (mc *MetricsCollector) loadFromDisk() {
	data, err := os.ReadFile(metricsCacheFile)
	if err != nil {
		return
	}
	var metrics map[string]any
	if json.Unmarshal(data, &metrics) == nil {
		mc.metrics = metrics
	}
}

func (mc *MetricsCollector) saveToDisk(metrics map[string]any) {
	data, err := json.Marshal(metrics)
	if err != nil {
		return
	}
	_ = os.MkdirAll("/data/metrics", 0o755)
	tmpPath := metricsCacheFile + ".tmp"
	if os.WriteFile(tmpPath, data, 0o644) == nil {
		_ = os.Rename(tmpPath, metricsCacheFile)
	}
}

func (mc *MetricsCollector) loadMTTRFromDisk() {
	data, err := os.ReadFile(mttrCacheFile)
	if err != nil {
		return
	}
	var result ghpkg.MTTRResult
	if json.Unmarshal(data, &result) == nil && result.Count > 0 {
		mc.mttr = &result
		mc.logger.Info("MTTR loaded from disk cache",
			"median_minutes", result.MedianMinutes,
			"count", result.Count,
		)
	}
}

func (mc *MetricsCollector) saveMTTRToDisk(result *ghpkg.MTTRResult) {
	data, err := json.Marshal(result)
	if err != nil {
		return
	}
	_ = os.MkdirAll("/data/metrics", 0o755)
	tmpPath := mttrCacheFile + ".tmp"
	if os.WriteFile(tmpPath, data, 0o644) == nil {
		_ = os.Rename(tmpPath, mttrCacheFile)
	}
}

func (mc *MetricsCollector) prIssueCountsPath() string {
	if mc.prIssueCachePath != "" {
		return mc.prIssueCachePath
	}
	return prIssueCountsCacheFile
}

func (mc *MetricsCollector) loadPRIssueCountsFromDisk() {
	data, err := os.ReadFile(mc.prIssueCountsPath())
	if err != nil {
		return
	}
	var result ghpkg.PRIssueCounts
	if json.Unmarshal(data, &result) == nil && result.UpdatedAt != "" {
		result.Stale = true
		if result.Status == "" || result.Status == "fresh" {
			result.Status = "stale cache"
		}
		if result.Basis == "" {
			result.Basis = "hive-attributed"
		}
		mc.prIssueCounts = &result
		mc.logger.Info("PR/issue counts loaded from disk cache",
			"merged_prs", result.MergedPRs,
			"closed_issues", result.ClosedIssues,
		)
	}
}

func (mc *MetricsCollector) savePRIssueCountsToDisk(result *ghpkg.PRIssueCounts) {
	data, err := json.Marshal(result)
	if err != nil {
		return
	}
	path := mc.prIssueCountsPath()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	tmpPath := path + ".tmp"
	if os.WriteFile(tmpPath, data, 0o644) == nil {
		_ = os.Rename(tmpPath, path)
	}
}

// coverageBadgeRepoScheme is the badge-URL prefix that reads the badge from
// the hive's OWN primary repo through the GitHub App client instead of an
// anonymous HTTP GET: "repo://<ref>/<path>", e.g. "repo://badges/coverage.svg"
// for octocov's default layout. This is the only form that works for a
// private repo — the App has contents access, an unauthenticated fetch of a
// raw.githubusercontent.com URL there is a 404.
const coverageBadgeRepoScheme = "repo://"

// coveragePercentPattern finds the first percentage in badge TEXT. It is
// applied to a shields-style JSON "message" ("85%", "85.3%"), or to the text
// content of any other body once markup is stripped — which is what makes an
// SVG badge (octocov, shields.io) usable directly: the rendered number sits
// in a <text> element. Fractions are truncated because the dashboard renders
// whole percentages.
var coveragePercentPattern = regexp.MustCompile(`(\d{1,3})(?:\.\d+)?\s*%`)

// markupTagPattern strips tags (and with them every attribute) from an SVG
// or HTML badge before the percentage scan. Scanning the raw markup read the
// wrong number: a shields-style badge opens with
// <linearGradient x2="0" y2="100%"> — the gradient's extent, not the
// coverage — so a repo at 98.5% reported 100. Only text nodes carry the
// rendered figure.
var markupTagPattern = regexp.MustCompile(`<[^>]*>`)

// coverageTarget is the default pct-bar target (governor.coverage_target
// unset): the shared metrics-cache contract's default, the same one the Crux
// reader falls back to.
const coverageTarget = metricscache.DefaultCoverageTarget

// fetchCoverageBadge returns the raw badge body for badgeURL, dispatching on
// the scheme: repo:// goes through the GitHub client, anything else is a
// plain HTTP GET (the original behaviour, kept for public gists and badge
// services).
func (mc *MetricsCollector) fetchCoverageBadge(ctx context.Context) (string, bool) {
	if strings.HasPrefix(mc.badgeURL, coverageBadgeRepoScheme) {
		ref, path, ok := strings.Cut(strings.TrimPrefix(mc.badgeURL, coverageBadgeRepoScheme), "/")
		if !ok || ref == "" || path == "" {
			mc.logger.Warn("coverage badge: repo:// form must be repo://<ref>/<path>", "badge_url", mc.badgeURL)
			return "", false
		}
		gh := mc.client()
		org, primaryRepo, _ := mc.projectScope()
		if gh == nil || org == "" || primaryRepo == "" {
			// No App client (or no primary repo) — nothing to read it with.
			return "", false
		}
		content, err := gh.GetFileContentRef(ctx, org, primaryRepo, path, ref)
		if err != nil {
			mc.logger.Warn("coverage badge: could not read from primary repo",
				"repo", org+"/"+primaryRepo, "ref", ref, "path", path, "error", err)
			return "", false
		}
		return content, true
	}

	client := &http.Client{Timeout: httpTimeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mc.badgeURL, nil)
	if err != nil {
		return "", false
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer closeHTTPBody(resp.Body)

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", false
	}
	return string(body), true
}

// parseCoverageBadge extracts a whole-number percentage from a badge body.
// A shields-style JSON badge is read from its "message" field; any other
// body (an SVG badge, plain text) has its markup stripped and its text
// scanned for the first percentage. When no percentage can be extracted, the
// third return names the degradation status (#28644): the badge pipeline's
// own "unknown"/"stale" message when the badge carries one, "unreadable"
// otherwise.
func parseCoverageBadge(body string) (int, bool, string) {
	var badge struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(body), &badge) == nil && badge.Message != "" {
		if pct, ok := coveragePercent(badge.Message); ok {
			return pct, true, ""
		}
		return 0, false, coverageBadgeStatus(badge.Message)
	}
	if pct, ok := coveragePercent(markupTagPattern.ReplaceAllString(body, " ")); ok {
		return pct, true, ""
	}
	return 0, false, coverageStatusUnreadable
}

// coverageBadgeStatus maps a badge message that carries no percentage to the
// status the dashboard reports: the quality-report pipeline's own degraded
// tokens ("unknown", "stale") pass through, anything else means the badge
// could not be read as a coverage figure at all.
func coverageBadgeStatus(message string) string {
	switch strings.ToLower(strings.TrimSpace(message)) {
	case coverageStatusUnknown:
		return coverageStatusUnknown
	case coverageStatusStale:
		return coverageStatusStale
	}
	return coverageStatusUnreadable
}

func coveragePercent(text string) (int, bool) {
	m := coveragePercentPattern.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	var val int
	if _, err := fmt.Sscanf(m[1], "%d", &val); err != nil || val > 100 {
		return 0, false
	}
	return val, true
}
