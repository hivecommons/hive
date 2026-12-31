package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	gogithub "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Per-repo quality coverage: the dashboard's org-wide coverage section.
//
// overviewCoverage reports the primary repo alone, through the coverage badge
// (HIVE_COVERAGE_BADGE_URL). This file extends the same quality-agent metrics
// with one entry per WATCHED repo — the hive's own project.repos list, not a
// hardcoded org list, so every hive deployment reports the projects it
// actually watches (the main hive's buzzsaw/crux/quorum/..., the console
// hive's kubestellar/* repos). For each repo the collector records the latest
// coverage percentage the repo itself publishes: codecov's public API where
// the repo uploads there, otherwise the figure the repo's own green CI run
// states in its job logs. A repo nothing could read reports status "unknown"
// with the reason — never a guessed number — and renders as "no coverage
// reporting" (the #28644 badge staleness is one such case, surfaced per repo
// instead of blanking the whole card).

const (
	// perRepoCoverageTargetDefault is the owner's quality floor: coverage
	// must be ABOVE 85% (90%+ fine, no ceiling). It is the green/amber/red
	// line the dashboard section draws, independent of the governor's
	// coverage_target that drives the primary repo's ACMM loop.
	perRepoCoverageTargetDefault = 85
	// perRepoCoverageTargetEnv overrides the floor.
	perRepoCoverageTargetEnv = "HIVE_PER_REPO_COVERAGE_TARGET"
	// perRepoCoverageWorkflowsEnv overrides perRepoCoverageWorkflowsDefault
	// (comma-separated workflow file names): the CI workflows whose green
	// runs a repo's coverage is read from, tried in order.
	perRepoCoverageWorkflowsEnv     = "HIVE_PER_REPO_COVERAGE_WORKFLOWS"
	perRepoCoverageWorkflowsDefault = "ci.yml,vitest.yml"
	// perRepoCoverageRefreshEnv overrides perRepoCoverageRefreshDefault (Go
	// duration): how long one per-repo scan serves. The collector runs every
	// five minutes; the figures move at each repo's CI cadence, and every
	// scan walks runs, jobs and logs per watched repo.
	perRepoCoverageRefreshEnv     = "HIVE_PER_REPO_COVERAGE_REFRESH"
	perRepoCoverageRefreshDefault = 6 * time.Hour
	// perRepoCoverageScanBudgetEnv overrides perRepoCoverageScanBudgetDefault
	// (Go duration): the overall deadline one scan carries. The scan runs
	// inline on the collector's five-minute collect goroutine, and only
	// per-request timeouts bound it otherwise — a worst-case repo (two
	// workflows, two green runs each, twelve job-log fetches per run, every
	// fetch a redirect plus a 30s capped download) could hold every other
	// metric hostage for hours. When the budget ends, the walk stops where
	// it is: in-flight requests fail soft and the repos past the break keep
	// their last-good entries until the next scan, exactly as a walk cut
	// short by shutdown does. A hive whose watched repos cannot all be
	// walked inside the budget serves last-good figures for the tail; raise
	// the budget (or lower the refresh cadence) to cover them.
	perRepoCoverageScanBudgetEnv     = "HIVE_PER_REPO_COVERAGE_SCAN_BUDGET"
	perRepoCoverageScanBudgetDefault = 10 * time.Minute
	// perRepoCoverageStaleWindow is how old a measurement may be before the
	// entry is marked "stale" — slow repos can go a week between green runs.
	perRepoCoverageStaleWindow = 14 * 24 * time.Hour
	// perRepoCoverageRunsTried bounds the green runs walked per workflow.
	perRepoCoverageRunsTried = 2
	// perRepoCoverageJobsScanned bounds the job logs read per run, so a wide
	// matrix cannot make one scan unbounded.
	perRepoCoverageJobsScanned = 12
	// perRepoCoverageLogByteCap bounds one job log read (bytes): coverage
	// statements sit in test-step output, and verbose lanes run to megabytes.
	perRepoCoverageLogByteCap = 16 << 20
	// perRepoCoverageCodecovAPI is codecov's public per-repo totals endpoint
	// (no token): repos that upload there (forager) are read from it before
	// any CI log is walked.
	perRepoCoverageCodecovAPI = "https://api.codecov.io/api/v2/github/"
	// perRepoCoverageMaxRedirects bounds GetWorkflowJobLogs' redirect walk.
	perRepoCoverageMaxRedirects = 3
)

// perRepoCoverageKey is the quality-agent metrics sub-map name and the
// /api/status payload field that carries the per-repo entries.
const perRepoCoverageKey = "perRepoCoverage"

// perRepoCoverageWorkflows is the ordered workflow file list to walk.
func perRepoCoverageWorkflows() []string {
	raw := strings.TrimSpace(os.Getenv(perRepoCoverageWorkflowsEnv))
	if raw == "" {
		raw = perRepoCoverageWorkflowsDefault
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// perRepoCoverageTarget is the configured quality floor.
func perRepoCoverageTarget() int {
	raw := strings.TrimSpace(os.Getenv(perRepoCoverageTargetEnv))
	if raw == "" {
		return perRepoCoverageTargetDefault
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 || n > 100 {
		return perRepoCoverageTargetDefault
	}
	return n
}

// perRepoCoverageRefreshInterval is how long one scan serves.
func perRepoCoverageRefreshInterval() time.Duration {
	return durationFromEnv(perRepoCoverageRefreshEnv, perRepoCoverageRefreshDefault)
}

// perRepoCoverageScanBudget is the overall deadline one scan carries, so the
// inline walk can never stall the collect loop that hosts it.
func perRepoCoverageScanBudget() time.Duration {
	return durationFromEnv(perRepoCoverageScanBudgetEnv, perRepoCoverageScanBudgetDefault)
}

// watchedRepos returns the hive's watched repo names — project.repos plus the
// primary repo, de-duplicated in configuration order. Entries keep the
// configured spelling (bare name, or owner/name for another org's repo).
func (mc *MetricsCollector) watchedRepos() []string {
	if mc == nil {
		return nil
	}
	mc.scopeMu.RLock()
	primary := mc.repo
	repos := append([]string(nil), mc.repos...)
	mc.scopeMu.RUnlock()
	out := make([]string, 0, len(repos)+1)
	seen := make(map[string]bool, len(repos)+1)
	if primary != "" {
		out = append(out, primary)
		seen[primary] = true
	}
	for _, repo := range repos {
		if repo == "" || seen[repo] {
			continue
		}
		out = append(out, repo)
		seen[repo] = true
	}
	return out
}

// collectPerRepoCoverage assembles the per-repo coverage map for the quality
// agent's metrics: one entry per watched repo. The primary repo reuses the
// badge measurement this collect already took, so the per-repo map and
// overviewCoverage can never disagree about it. The other repos come from the
// cached scan, refreshed per perRepoCoverageRefreshInterval; between scans
// the last-good entries serve, and a repo whose re-scan could not be read
// keeps its last-good entry rather than flapping to unknown on a transient
// refusal.
func (mc *MetricsCollector) collectPerRepoCoverage(ctx context.Context, coveragePct int, coverageOK bool) map[string]any {
	primary := perRepoPrimaryEntry(coveragePct, coverageOK)
	primaryName := ""
	if mc != nil {
		_, primaryName, _ = mc.projectScope()
	}
	watched := mc.watchedRepos()
	out := make(map[string]any, len(watched))
	if primaryName != "" {
		out[primaryName] = primary
	}
	now := mc.clock()

	mc.perRepoCovMu.Lock()
	fresh := mc.perRepoCov != nil && now.Sub(mc.perRepoCovAt) < perRepoCoverageRefreshInterval()
	cached := mc.perRepoCov
	mc.perRepoCovMu.Unlock()
	if fresh {
		for repo, entry := range cached {
			if repo != primaryName {
				out[repo] = entry
			}
		}
		return out
	}

	// The scan runs inline on the Start ticker's collect goroutine, so it
	// carries its own deadline: per-request timeouts alone bound the walk,
	// and one slow repo could otherwise hold every other metric hostage for
	// hours. A walk the budget cuts short leaves the repos past the break
	// their last-good entries (perRepoMergeUnscanned below), like any
	// interrupted walk.
	scanCtx, cancel := context.WithTimeout(ctx, perRepoCoverageScanBudget())
	defer cancel()
	scan := make(map[string]any, len(watched))
	for _, repo := range watched {
		if repo == primaryName {
			continue
		}
		if !mc.repoOnGitHub(repo) {
			scan[repo] = perRepoUnknownEntry("repo is not on GitHub")
			continue
		}
		entry, ok := mc.measureRepoCoverage(scanCtx, repo)
		if !ok {
			// An unreadable repo keeps its last-good figure; the
			// lastMeasured date keeps the honesty about its age.
			if prev, had := cached[repo]; had {
				scan[repo] = prev
				continue
			}
		}
		scan[repo] = entry
		if !mc.pauseBetweenRepos(scanCtx) {
			break
		}
	}
	perRepoMergeUnscanned(scan, cached, watched, primaryName)
	mc.perRepoCovMu.Lock()
	mc.perRepoCov = scan
	mc.perRepoCovAt = now
	mc.perRepoCovMu.Unlock()
	for repo, entry := range scan {
		if repo != primaryName {
			out[repo] = entry
		}
	}
	return out
}

// perRepoMergeUnscanned keeps a last-good cached entry for every watched
// repo a scan left out. A walk cut short mid-scan — the context ended
// between two repos — must not blank the repos after the break for a whole
// refresh interval: they keep their cached tiles until the next full scan.
// Only repos still on the watched list are merged, so a repo removed from
// project.repos is not resurrected by an in-flight scan.
func perRepoMergeUnscanned(scan, cached map[string]any, watched []string, primaryName string) {
	for _, repo := range watched {
		if repo == primaryName {
			continue
		}
		if _, have := scan[repo]; have {
			continue
		}
		if prev, had := cached[repo]; had {
			scan[repo] = prev
		}
	}
}

// perRepoPrimaryEntry is the primary repo's per-repo row: the badge
// measurement, labelled with the badge source. The badge carries no
// timestamp, so lastMeasured stays empty and the row's staleness reads from
// the badge pipeline itself (#28644).
func perRepoPrimaryEntry(coveragePct int, coverageOK bool) map[string]any {
	if !coverageOK {
		return perRepoUnknownEntry("coverage badge unreadable or not configured (see hivecommons/hive#28644)")
	}
	return map[string]any{
		"coverage": float64(coveragePct),
		"status":   "ok",
		"source":   qualityCoverageSource,
	}
}

func perRepoUnknownEntry(reason string) map[string]any {
	return map[string]any{
		"status": "unknown",
		"reason": reason,
		"source": qualityCoverageSource,
	}
}

// measureRepoCoverage reads one watched repo's latest coverage figure:
// codecov's public totals first, then the coverage statement in the repo's
// own latest green CI run. ok=false means nothing could be read this pass.
func (mc *MetricsCollector) measureRepoCoverage(ctx context.Context, repo string) (map[string]any, bool) {
	org, name := perRepoOwnerName(mc, repo)
	if name == "" {
		return perRepoUnknownEntry("repo name is empty"), false
	}
	if entry, ok := mc.perRepoCodecovEntry(ctx, org, name); ok {
		return entry, true
	}
	entry, ok := mc.perRepoCIEntry(ctx, org, name)
	if !ok {
		return perRepoUnknownEntry("no coverage statement found in the latest CI runs' job logs"), false
	}
	return entry, true
}

// perRepoOwnerName splits a configured repo name into owner and repo. A bare
// name belongs to the hive's org; an owner/name spelling keeps its owner.
func perRepoOwnerName(mc *MetricsCollector, repo string) (string, string) {
	owner, name, found := strings.Cut(strings.TrimSpace(repo), "/")
	if !found {
		if mc != nil {
			owner, _, _ = mc.projectScope()
		}
		return owner, strings.TrimSpace(repo)
	}
	return strings.TrimSpace(owner), strings.TrimSpace(name)
}

// perRepoCodecovEntry reads codecov's public per-repo totals (no token):
// {"totals": {"coverage": 91.54}, "updatestamp": "..."}. Repos that do not
// upload there answer 404 and the caller falls through to CI logs.
func (mc *MetricsCollector) perRepoCodecovEntry(ctx context.Context, owner, repo string) (map[string]any, bool) {
	if owner == "" {
		return nil, false
	}
	base := perRepoCoverageCodecovAPI
	if mc != nil && mc.codecovBaseURL != "" {
		// Test seam: a local server standing in for codecov.
		base = mc.codecovBaseURL
	}
	target := strings.TrimSuffix(base, "/") + "/" + url.PathEscape(owner) + "/repos/" + url.PathEscape(repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Accept", "application/json")
	client := &http.Client{Timeout: httpTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer closeHTTPBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, false
	}
	var payload struct {
		Totals struct {
			Coverage float64 `json:"coverage"`
		} `json:"totals"`
		Updatestamp string `json:"updatestamp"`
	}
	if json.Unmarshal(body, &payload) != nil || payload.Totals.Coverage <= 0 {
		return nil, false
	}
	entry := map[string]any{
		"coverage": payload.Totals.Coverage,
		"status":   "ok",
		"source":   "codecov.io",
	}
	if measured := perRepoParseTime(payload.Updatestamp); !measured.IsZero() {
		entry["lastMeasured"] = perRepoStampStatus(measured, entry)
	}
	return entry, true
}

// perRepoCIEntry walks the configured CI workflows' latest green runs on the
// repo's default branch and scans each run's job logs for a coverage
// statement. A repo that prints only per-package figures reports its weakest
// package — the same figure its per-package floors gate.
func (mc *MetricsCollector) perRepoCIEntry(ctx context.Context, owner, repo string) (map[string]any, bool) {
	gh := mc.client()
	if gh == nil || owner == "" {
		return nil, false
	}
	raw := gh.GoGitHub()
	if raw == nil {
		return nil, false
	}
	meta, err := mc.repoMetadata(ctx, gh, owner, repo)
	if err != nil || meta == nil {
		return nil, false
	}
	branch := meta.GetDefaultBranch()
	if branch == "" {
		return nil, false
	}
	ctx = ghpkg.WithRESTCaller(ctx, perRepoCoverageRESTCaller)
	for _, workflow := range perRepoCoverageWorkflows() {
		runs, _, err := raw.Actions.ListWorkflowRunsByFileName(ctx, owner, repo, workflow, &gogithub.ListWorkflowRunsOptions{
			Branch: branch,
			Status: "completed",
			ListOptions: gogithub.ListOptions{
				PerPage: perRepoCoverageRunsTried * 3,
			},
		})
		if err != nil || runs == nil {
			continue
		}
		tried := 0
		for _, run := range runs.WorkflowRuns {
			if tried >= perRepoCoverageRunsTried {
				break
			}
			if run == nil || run.GetConclusion() != "success" || run.GetEvent() == "pull_request" {
				continue
			}
			tried++
			if entry, ok := mc.perRepoRunEntry(ctx, raw, owner, repo, run); ok {
				return entry, true
			}
		}
	}
	return nil, false
}

// perRepoCoverageRESTCaller labels the collector's Actions reads in the
// REST accounting the rate-limit budget reads.
const perRepoCoverageRESTCaller = "hive:metrics_per_repo_coverage"

func (mc *MetricsCollector) perRepoRunEntry(ctx context.Context, raw *gogithub.Client, owner, repo string, run *gogithub.WorkflowRun) (map[string]any, bool) {
	jobs, _, err := raw.Actions.ListWorkflowJobs(ctx, owner, repo, run.GetID(), &gogithub.ListWorkflowJobsOptions{
		Filter: "latest",
		ListOptions: gogithub.ListOptions{
			PerPage: 50,
		},
	})
	if err != nil || jobs == nil {
		return nil, false
	}
	var (
		totalPct    float64
		totalDetail string
		packages    []float64
		haveTotal   bool
	)
	scanned := 0
	for _, job := range jobs.Jobs {
		if scanned >= perRepoCoverageJobsScanned {
			break
		}
		if job == nil || job.GetConclusion() != "success" {
			continue
		}
		// Count the attempt, not the successful read: a run whose log
		// fetches keep failing must not walk an unbounded job list.
		scanned++
		logText, ok := mc.perRepoJobLog(ctx, raw, owner, repo, job.GetID())
		if !ok {
			continue
		}
		if !haveTotal {
			if pct, detail := coverageTotalFromLog(logText); pct != nil {
				totalPct, totalDetail, haveTotal = *pct, detail, true
			}
		}
		if !haveTotal {
			packages = append(packages, coveragePackagesFromLog(logText)...)
		}
	}
	measured := time.Time{}
	if updated := run.GetUpdatedAt(); !updated.IsZero() {
		measured = updated.Time
	}
	if haveTotal {
		return perRepoMeasuredEntry(totalPct, measured, run.GetHTMLURL(), totalDetail), true
	}
	if len(packages) > 0 {
		weakest := packages[0]
		for _, p := range packages[1:] {
			if p < weakest {
				weakest = p
			}
		}
		return perRepoMeasuredEntry(weakest, measured, run.GetHTMLURL(),
			fmt.Sprintf("weakest of %d per-package figures; the repo gates per-package floors", len(packages))), true
	}
	return nil, false
}

// perRepoJobLog downloads one job's log text, following the redirect URL
// GitHub's logs endpoint hands out, capped at perRepoCoverageLogByteCap.
func (mc *MetricsCollector) perRepoJobLog(ctx context.Context, raw *gogithub.Client, owner, repo string, jobID int64) (string, bool) {
	redirect, _, err := raw.Actions.GetWorkflowJobLogs(ctx, owner, repo, jobID, perRepoCoverageMaxRedirects)
	if err != nil || redirect == nil {
		return "", false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, redirect.String(), nil)
	if err != nil {
		return "", false
	}
	client := &http.Client{Timeout: httpTimeout * 3}
	resp, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer closeHTTPBody(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, perRepoCoverageLogByteCap))
	if err != nil {
		return "", false
	}
	return string(body), true
}

func perRepoMeasuredEntry(pct float64, measured time.Time, source, detail string) map[string]any {
	entry := map[string]any{
		"coverage": pct,
		"status":   "ok",
		"source":   source,
	}
	if detail != "" {
		entry["detail"] = detail
	}
	if !measured.IsZero() {
		entry["lastMeasured"] = perRepoStampStatus(measured, entry)
	}
	return entry
}

// perRepoStampStatus stamps the RFC3339 measurement time and flips a
// too-old entry to "stale", keeping the value: the date is what makes the
// staleness visible in the dashboard.
func perRepoStampStatus(measured time.Time, entry map[string]any) string {
	if time.Since(measured) > perRepoCoverageStaleWindow {
		entry["status"] = "stale"
	}
	return measured.UTC().Format(time.RFC3339)
}

func perRepoParseTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.999999", "2006-01-02"} {
		if t, err := time.Parse(layout, value); err == nil {
			return t
		}
	}
	return time.Time{}
}

// ---- job-log parsing (pure; the shapes every org repo's CI prints) -----------

// A job-log line opens with "2026-12-30T14:36:40.4561907Z " and may carry
// ANSI colour codes around the text; both are stripped before matching.
var (
	perRepoLogTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T[\d:.]+Z ?`)
	perRepoANSICodes    = regexp.MustCompile("\x1b\\[[0-9;]*m")
	// Authoritative whole-run totals, in priority order: the first one a
	// repo's logs state wins, because it is the figure the repo's own gate
	// enforces.
	perRepoTotalStatement = regexp.MustCompile(`Total statement coverage \(measured\):\s*([\d.]+)%`)
	perRepoTotalCoverage  = regexp.MustCompile(`(?i)total coverage:\s*([\d.]+)%`)
	perRepoCoverFuncTotal = regexp.MustCompile(`(?m)^total:\s*\(statements\)\s*([\d.]+)%`)
	// jest's coverage summary echo prints one percentage per kind per line.
	perRepoJestSummary = regexp.MustCompile(`(?m)^(lines|statements|branches|functions):\s*([\d.]+)%$`)
	// pytest's coverage report ends with a TOTAL row whose first percentage
	// is that section's statement coverage.
	perRepoPytestTotal = regexp.MustCompile(`(?m)^TOTAL\b.*?([\d.]+)%`)
	// vitest / node --test print an "all files" table row of pipe-separated
	// percentages; the lines column is the headline figure. The row may
	// carry a leading glyph (node --test's ℹ), so the match starts at the
	// words and requires the table's first pipe.
	perRepoAllFiles  = regexp.MustCompile(`(?im)\ball files\b[^|\n]*\|(.*)$`)
	perRepoTablePct  = regexp.MustCompile(`([\d.]+)\s*\|`)
	perRepoGoPackage = regexp.MustCompile(`coverage:\s*([\d.]+)% of statements`)
)

// perRepoCleanLog strips timestamp prefixes and ANSI codes from every line.
func perRepoCleanLog(logText string) string {
	lines := strings.Split(logText, "\n")
	for i, line := range lines {
		line = perRepoANSICodes.ReplaceAllString(line, "")
		lines[i] = perRepoLogTimestamp.ReplaceAllString(line, "")
	}
	return strings.Join(lines, "\n")
}

// coverageTotalFromLog returns the whole-run coverage percentage a job log
// states, with a detail naming the tool whose output was read, or nil when
// the log states no total.
func coverageTotalFromLog(logText string) (*float64, string) {
	text := perRepoCleanLog(logText)
	if m := perRepoTotalStatement.FindStringSubmatch(text); m != nil {
		return perRepoPct(m[1]), "the run's measured statement total (go tool cover)"
	}
	if m := perRepoTotalCoverage.FindStringSubmatch(text); m != nil {
		return perRepoPct(m[1]), "the run's total coverage line"
	}
	if m := perRepoCoverFuncTotal.FindStringSubmatch(text); m != nil {
		return perRepoPct(m[1]), "go tool cover -func total"
	}
	kinds := map[string]string{}
	for _, m := range perRepoJestSummary.FindAllStringSubmatch(text, -1) {
		kinds[m[1]] = m[2]
	}
	for _, kind := range []string{"lines", "statements"} {
		if v, ok := kinds[kind]; ok {
			return perRepoPct(v), "jest coverage-summary " + kind
		}
	}
	if m := perRepoPytestTotal.FindStringSubmatch(text); m != nil {
		return perRepoPct(m[1]), "pytest coverage TOTAL row"
	}
	for _, row := range perRepoAllFiles.FindAllStringSubmatch(text, -1) {
		pcts := perRepoTablePct.FindAllStringSubmatch(row[1], -1)
		if len(pcts) >= 3 {
			// vitest prints Stmts|Branch|Funcs|Lines (4 columns, lines
			// last); node --test prints lines|branches|functions (3,
			// lines first). Either way the lines column is the figure.
			col := pcts[0][1]
			if len(pcts) >= 4 {
				col = pcts[len(pcts)-1][1]
			}
			return perRepoPct(col), "the lines column of the coverage table's all-files row"
		}
	}
	return nil, ""
}

// coveragePackagesFromLog returns every per-package go test coverage figure
// in a job log, for repos whose CI prints no run total.
func coveragePackagesFromLog(logText string) []float64 {
	text := perRepoCleanLog(logText)
	out := []float64{}
	for _, m := range perRepoGoPackage.FindAllStringSubmatch(text, -1) {
		if pct := perRepoPct(m[1]); pct != nil {
			out = append(out, *pct)
		}
	}
	return out
}

func perRepoPct(raw string) *float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || v < 0 || v > 100 {
		return nil
	}
	return &v
}

// ---- payload assembly --------------------------------------------------------

// buildPerRepoCoverage projects the quality agent's per-repo coverage
// metrics onto the /api/status payload map. Every watched repo keeps a row:
// an unmeasured one carries no coverage figure and its reason, which the UI
// renders as "no coverage reporting" rather than a fake number.
func buildPerRepoCoverage(agentMetrics map[string]any, cfg *config.Config) map[string]FrontendPerRepoCoverage {
	quality, _ := agentMetrics[qualityAgentName].(map[string]any)
	if quality == nil {
		return nil
	}
	raw, _ := quality[perRepoCoverageKey].(map[string]any)
	if len(raw) == 0 {
		return nil
	}
	target := perRepoCoverageTarget()
	out := make(map[string]FrontendPerRepoCoverage, len(raw))
	for repo, entry := range raw {
		fields, _ := entry.(map[string]any)
		if fields == nil {
			continue
		}
		row := FrontendPerRepoCoverage{
			Target: target,
			Status: perRepoString(fields["status"]),
			Reason: perRepoString(fields["reason"]),
			Source: perRepoString(fields["source"]),
		}
		if pct := perRepoFloat(fields["coverage"]); pct != nil {
			row.Coverage = pct
		}
		if measured := perRepoString(fields["lastMeasured"]); measured != "" {
			row.LastMeasured = measured
			// Re-stamp at assembly: staleness was judged when the entry was
			// measured, so a last-good figure the fail-soft path keeps serving
			// must still flip to "stale" once it ages past the window — the
			// value and date stay, the status is what the tile renders.
			if t := perRepoParseTime(measured); !t.IsZero() && time.Since(t) > perRepoCoverageStaleWindow {
				row.Status = "stale"
			}
		}
		out[repo] = row
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// perRepoReposOrder lists the payload's perRepoCoverage rows in display
// order: measured repos weakest-first (the repo furthest below the floor
// leads), then unmeasured repos alphabetically — the gaps the section exists
// to expose.
func perRepoReposOrder(rows map[string]FrontendPerRepoCoverage) []string {
	measured := make([]string, 0, len(rows))
	unmeasured := make([]string, 0, len(rows))
	for repo, row := range rows {
		if row.Coverage != nil {
			measured = append(measured, repo)
		} else {
			unmeasured = append(unmeasured, repo)
		}
	}
	sort.Slice(measured, func(i, j int) bool {
		a, b := rows[measured[i]], rows[measured[j]]
		if a.Coverage != nil && b.Coverage != nil && *a.Coverage != *b.Coverage {
			return *a.Coverage < *b.Coverage
		}
		return measured[i] < measured[j]
	})
	sort.Strings(unmeasured)
	return append(measured, unmeasured...)
}

// perRepoString reads a metrics field that may have round-tripped JSON.
func perRepoString(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

// perRepoFloat reads a numeric metrics field that may have round-tripped
// JSON (float64 after a disk reload, json.Number under some decoders).
func perRepoFloat(v any) *float64 {
	switch n := v.(type) {
	case float64:
		return &n
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return &f
		}
	case int:
		f := float64(n)
		return &f
	}
	return nil
}
