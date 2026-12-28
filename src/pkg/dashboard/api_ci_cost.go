package dashboard

import (
	"context"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/github"
)

// CI cost per repo, first slice (hivecommons/hive#22642, part of #22638).
//
// GET /api/ci-cost?repo=owner/name&hours=N reads the repository's workflow
// runs created in the window and reports run wall-minutes per merged PR,
// runs and minutes by head kind, and the share of runs cancelled by a newer
// head on the same branch. It needs no integration_orchestration scope.
//
// API cost is bounded: one runs listing filtered to the window, at most
// ciCostMaxPages pages of ciCostPerPage runs, cached per repo and window for
// ciCostCacheTTL. A window with more runs than the cap is reported with
// truncated=true.
//
// Runner-minutes and job queue wait come from a capped job sample: at most
// ciCostJobSampleRuns completed runs, spread evenly over the window, each
// read with one jobs page of ciCostJobsPerPage. Sampled runner-minutes per
// run are scaled by the window's completed runs into an estimate. The sample
// is cached with the runs listing, so one cache fill costs at most
// ciCostMaxPages + ciCostJobSampleRuns API calls.
//
// Runs and minutes are also split by origin (hivecommons/hive#22733), from
// the run's triggering actor (its actor when GitHub reports none): the
// hive's own App bot, a relay contributor, another bot, or a person. A relay
// contributor's hive pushes under that contributor's own GitHub login, so the
// run data alone cannot tell it from the person pushing by hand; the report
// counts a login with a contributor profile on this hive as a relay
// contributor, the same registry rule pkg/authorkind applies to PR authors.
//
// An empty retrigger (a commit whose tree equals its parent's) is found by a
// capped parent-tree read: at most ciCostTreeReadHeads distinct heads that
// would otherwise count as a change, spread evenly over the window, each read
// with at most two git commit lookups (the head for its first parent, then
// that parent for its tree). The trees are cached with the runs listing.
// Heads beyond the cap stay counted as a change.
//
// PR latency (open→merge and last-green→merge p50/p90) reads one more capped
// listing: closed PRs by last update, newest first, at most ciCostPRMaxPages
// pages of ciCostPRPerPage, stopping at the first PR last updated before the
// window. A failed listing omits latency from the report and is retried at
// most once per ciCostPRRetryBackoff while the cache entry is fresh, so a
// persistently failing listing costs neither an API read nor a WARN per
// dashboard read. Last green comes from the cached runs listing (no extra
// reads).
// The latency report also splits open→merge percentiles and CI runs per
// merged PR by stacked cohort (#22849), from the same two listings: cohort
// from each merged PR's body marker, runs joined by their associated PR
// numbers.
// Main health (the share of the window the default branch is red, and PR
// runs started while it was) also comes from the runs listing alone. One
// cache fill therefore costs at most ciCostMaxPages + ciCostPRMaxPages +
// ciCostJobSampleRuns + 2*ciCostTreeReadHeads API calls.

const (
	ciCostDefaultHours = 24
	ciCostMaxHours     = 7 * 24
	ciCostPerPage      = 100
	ciCostMaxPages     = 3
	ciCostCacheTTL     = 10 * time.Minute
	// ciCostCacheMaxEntries bounds the cache: repos are limited to the managed
	// set and hours to 1..168, so this is a backstop, not a working limit.
	ciCostCacheMaxEntries = 512
	ciCostReadTimeout     = 20 * time.Second

	// ciCostJobSampleRuns caps the runs whose jobs are read per cache fill;
	// each costs one jobs listing of ciCostJobsPerPage.
	ciCostJobSampleRuns  = 20
	ciCostJobsPerPage    = 100
	ciCostJobReadTimeout = 20 * time.Second

	// ciCostTreeReadHeads caps the distinct heads whose parent tree is read
	// per cache fill; each costs at most two git commit lookups.
	ciCostTreeReadHeads   = 15
	ciCostTreeReadTimeout = 20 * time.Second

	// ciCostPRMaxPages caps the closed-PR listing read per cache fill.
	ciCostPRPerPage  = 100
	ciCostPRMaxPages = 2

	// ciCostPRRetryBackoff spaces retries of a failed merged-PR listing
	// while its cache entry is still fresh. Without it every dashboard
	// read re-attempts the listing, so one that keeps failing (a slow
	// repo, a context deadline) warns and spends its API pages per read —
	// five WARNs in ten minutes tripped unclassified_error_repeated
	// (hivecommons/hive#27103).
	ciCostPRRetryBackoff = 5 * time.Minute

	ciCostSource = "github-actions-runs"

	// Head kinds of a workflow run.
	ciHeadKindChange     = "change"
	ciHeadKindBaseSync   = "base_sync"
	ciHeadKindRetrigger  = "retrigger"
	ciHeadKindRerun      = "rerun"
	ciHeadKindMergeGroup = "merge_group"
	ciHeadKindSchedule   = "schedule"
	ciHeadKindOther      = "other"

	// Origins of a workflow run: who triggered it.
	ciOriginHiveApp = "hive_app"
	ciOriginRelay   = "relay_contributor"
	ciOriginPerson  = "person"
	ciOriginBot     = "bot"
	ciOriginUnknown = "unknown"

	// Stacked cohorts of a merged PR, by the stacked-layer marker its
	// body carries (see buildCICostLatency).
	ciCohortStacked = "stacked"
	ciCohortOther   = "other"
)

// CICost is the GET /api/ci-cost response.
type CICost struct {
	Repo  string `json:"repo"`
	Hours int    `json:"hours"`
	Since string `json:"since"`
	// Source names the data behind the run counts.
	Source string `json:"source"`
	// Runs counts workflow runs created in the window; CompletedRuns those
	// of them that have finished.
	Runs          int `json:"runs"`
	CompletedRuns int `json:"completed_runs"`
	// WallMinutes sums each completed run's start-to-last-update time. It is
	// run wall time, not billed runner time.
	WallMinutes float64 `json:"wall_minutes"`
	// MergedPRs counts the merges the hive observed for the repo in the
	// window (as /api/pr-throughput does).
	MergedPRs              int      `json:"merged_prs"`
	WallMinutesPerMergedPR *float64 `json:"wall_minutes_per_merged_pr,omitempty"`
	// ByHeadKind splits runs and wall-minutes by what the run's head was:
	// change, base_sync, rerun, merge_group, schedule, other.
	ByHeadKind map[string]CICostKind `json:"by_head_kind"`
	// ByOrigin splits runs and wall-minutes by who triggered the run:
	// hive_app, relay_contributor, person, bot (unknown when GitHub named
	// no actor).
	ByOrigin map[string]CICostKind `json:"by_origin"`
	// RetriggerCheck reports the capped parent-tree read behind the
	// retrigger head kind; omitted when no head needed one.
	RetriggerCheck *CICostRetriggerCheck `json:"retrigger_check,omitempty"`
	// Cancelled counts completed runs concluded cancelled; Superseded those
	// of them with a later run of the same workflow on the same branch at a
	// different head (cancelled by a newer push).
	Cancelled       int      `json:"cancelled"`
	Superseded      int      `json:"superseded"`
	CancelledShare  *float64 `json:"cancelled_share,omitempty"`
	SupersededShare *float64 `json:"superseded_share,omitempty"`
	// Truncated is true when the window held more runs than the read cap.
	Truncated bool `json:"truncated,omitempty"`
	// FetchedAt is when the runs listing was read (it is cached).
	FetchedAt string `json:"fetched_at,omitempty"`
	// JobSample holds runner-minutes and queue wait from the capped job
	// sample; omitted when no completed run was sampled.
	JobSample *CICostJobSample `json:"job_sample,omitempty"`

	// MergeQueue reports merge-queue ejections by reason from the window's
	// merge_group runs; omitted when there are none.
	MergeQueue *CICostMergeQueue `json:"merge_queue,omitempty"`

	// Latency holds open→merge and last-green→merge percentiles for PRs
	// merged in the window; omitted when the PR listing could not be read.
	Latency *CICostLatency `json:"latency,omitempty"`
	// MainHealth holds how long the default branch was red in the window;
	// omitted when no push run on the default branch was seen.
	MainHealth *CICostMainHealth `json:"main_health,omitempty"`
}

// CICostRetriggerCheck counts the distinct heads that would otherwise count
// as a change, those whose parent tree was read (the rest stay a change),
// and those of them found empty (tree equal to the first parent's).
type CICostRetriggerCheck struct {
	Heads   int `json:"heads"`
	Checked int `json:"checked"`
	Empty   int `json:"empty"`
}

// CICostJobSample is the job-level part of the report, read from a capped
// sample of the window's completed runs.
type CICostJobSample struct {
	// SampledRuns counts the runs whose jobs were read; Jobs the jobs of
	// those runs that ran (skipped jobs are left out).
	SampledRuns int `json:"sampled_runs"`
	Jobs        int `json:"jobs"`
	// RunnerMinutes sums the sampled jobs' start-to-completion time: runner
	// occupancy, not billed minutes (no rounding or OS multiplier).
	RunnerMinutes       float64  `json:"runner_minutes"`
	RunnerMinutesPerRun *float64 `json:"runner_minutes_per_run,omitempty"`
	// EstimatedRunnerMinutes scales RunnerMinutesPerRun by the window's
	// completed runs; per merged PR when merges were observed.
	EstimatedRunnerMinutes            *float64 `json:"estimated_runner_minutes,omitempty"`
	EstimatedRunnerMinutesPerMergedPR *float64 `json:"estimated_runner_minutes_per_merged_pr,omitempty"`
	// QueueWait percentiles are each sampled job's created-to-started time.
	QueueWaitP50Seconds *float64 `json:"queue_wait_p50_seconds,omitempty"`
	QueueWaitP90Seconds *float64 `json:"queue_wait_p90_seconds,omitempty"`
}

// CICostLatency is PR latency for the PRs merged in the window.
type CICostLatency struct {
	// MergedPRs counts the PRs GitHub reports merged in the window (from the
	// capped closed-PR listing, so human merges count too).
	MergedPRs int `json:"merged_prs"`
	// OpenToMerge percentiles are each merged PR's created-to-merged time.
	OpenToMergeP50Hours *float64 `json:"open_to_merge_p50_hours,omitempty"`
	OpenToMergeP90Hours *float64 `json:"open_to_merge_p90_hours,omitempty"`
	// LastGreenPRs counts the merged PRs whose last green was found in the
	// runs listing; the LastGreenToMerge percentiles cover those only.
	LastGreenPRs               int      `json:"last_green_prs"`
	LastGreenToMergeP50Minutes *float64 `json:"last_green_to_merge_p50_minutes,omitempty"`
	LastGreenToMergeP90Minutes *float64 `json:"last_green_to_merge_p90_minutes,omitempty"`
	// ByStackedCohort splits open-to-merge percentiles and CI runs per
	// merged PR between PRs whose body carries the stacked-layer marker
	// ("stacked") and the rest ("other"), the comparison #22849 asks
	// for. Absent when no PR merged in the window.
	ByStackedCohort map[string]CICostLatencyCohort `json:"by_stacked_cohort,omitempty"`
	// Truncated is true when the PR listing hit its page cap.
	Truncated bool `json:"truncated,omitempty"`
}

// CICostLatencyCohort is one stacked cohort's share of the latency
// report: PRs merged in the window whose bodies do (or do not) carry
// the stacked-layer marker. Runs counts workflow runs in the window
// that GitHub associates with one of the cohort's PRs; a run naming
// PRs in both cohorts counts in each.
type CICostLatencyCohort struct {
	MergedPRs           int      `json:"merged_prs"`
	OpenToMergeP50Hours *float64 `json:"open_to_merge_p50_hours,omitempty"`
	OpenToMergeP90Hours *float64 `json:"open_to_merge_p90_hours,omitempty"`
	Runs                int      `json:"runs"`
	RunsPerMergedPR     *float64 `json:"runs_per_merged_pr,omitempty"`
}

// CICostMainHealth is the default branch's red time in the window.
type CICostMainHealth struct {
	Branch string `json:"branch"`
	// Runs counts completed push runs on the branch in the window.
	Runs int `json:"runs"`
	// RedMinutes is how long at least one workflow's newest finished push
	// run on the branch had failed; RedShare is that over the window.
	RedMinutes float64 `json:"red_minutes"`
	RedShare   float64 `json:"red_share"`
	// PRRunsDuringRed counts pull_request runs created while the branch was
	// red.
	PRRunsDuringRed int `json:"pr_runs_during_red"`
}

// ciCostPR is the part of a merged pull request the latency report reads.
type ciCostPR struct {
	Number    int
	HeadSHA   string
	CreatedAt time.Time
	MergedAt  time.Time
	// Body is the PR description; the stacked cohort is read from its
	// stacked-layer marker.
	Body string
}

// ciCostJob is the part of a workflow job the cost report reads.
type ciCostJob struct {
	Status      string
	Conclusion  string
	CreatedAt   time.Time
	StartedAt   time.Time
	CompletedAt time.Time
}

func ciCostJobFromGitHub(j *gh.WorkflowJob) ciCostJob {
	return ciCostJob{
		Status:      j.GetStatus(),
		Conclusion:  j.GetConclusion(),
		CreatedAt:   j.GetCreatedAt().Time,
		StartedAt:   j.GetStartedAt().Time,
		CompletedAt: j.GetCompletedAt().Time,
	}
}

// CICostKind is one head kind's share of the window.
type CICostKind struct {
	Runs        int     `json:"runs"`
	WallMinutes float64 `json:"wall_minutes"`
}

// ciCostRun is the part of a workflow run the cost report reads.
type ciCostRun struct {
	RunID      int64
	WorkflowID int64
	Event      string
	HeadBranch string
	HeadSHA    string
	// Base is the branch the run's head is measured against: the PR's base,
	// else the repository's default branch.
	Base string
	// DefaultBranch is the repository's default branch.
	DefaultBranch string
	Message       string
	// TreeID is the head commit's tree; ParentTreeID its first parent's
	// tree when known (empty otherwise). Equal trees mean an empty change.
	TreeID       string
	ParentTreeID string
	// Actor and ActorType are the run's triggering actor (its actor when
	// GitHub reports none): login and GitHub account type ("User", "Bot").
	Actor      string
	ActorType  string
	Attempt    int
	Status     string
	Conclusion string
	CreatedAt  time.Time
	StartedAt  time.Time
	UpdatedAt  time.Time

	// WorkflowName is the run's workflow name (merge-queue ejections).
	WorkflowName string
	// PullRequestNumbers are the PRs GitHub associates with this run.
	// Runs with none (merge groups, pushes) attribute to no PR.
	PullRequestNumbers []int
}

func ciCostRunFromGitHub(r *gh.WorkflowRun) ciCostRun {
	out := ciCostRun{
		RunID:      r.GetID(),
		WorkflowID: r.GetWorkflowID(),
		Event:      r.GetEvent(),
		HeadBranch: r.GetHeadBranch(),
		HeadSHA:    r.GetHeadSHA(),
		Attempt:    r.GetRunAttempt(),
		Status:     r.GetStatus(),
		Conclusion: r.GetConclusion(),
		CreatedAt:  r.GetCreatedAt().Time,
		StartedAt:  r.GetRunStartedAt().Time,
		UpdatedAt:  r.GetUpdatedAt().Time,
	}
	actor := r.GetTriggeringActor()
	if actor.GetLogin() == "" {
		actor = r.GetActor()
	}
	out.Actor, out.ActorType = actor.GetLogin(), actor.GetType()
	out.WorkflowName = r.GetName()
	if hc := r.GetHeadCommit(); hc != nil {
		out.Message = hc.GetMessage()
		out.TreeID = hc.GetTreeID()
	}
	for _, pr := range r.PullRequests {
		if out.Base == "" {
			out.Base = pr.GetBase().GetRef()
		}
		if n := pr.GetNumber(); n > 0 {
			out.PullRequestNumbers = append(out.PullRequestNumbers, n)
		}
	}
	out.DefaultBranch = r.GetRepository().GetDefaultBranch()
	if out.Base == "" {
		out.Base = out.DefaultBranch
	}
	return out
}

// classifyCIHeadKind names what a run's head was. Event-level kinds win,
// then a rerun attempt, then the head commit's content.
func classifyCIHeadKind(r ciCostRun) string {
	switch r.Event {
	case "merge_group":
		return ciHeadKindMergeGroup
	case "schedule":
		return ciHeadKindSchedule
	}
	if r.Attempt > 1 {
		return ciHeadKindRerun
	}
	switch r.Event {
	case "push", "pull_request", "pull_request_target":
	default:
		return ciHeadKindOther
	}
	if isBaseSyncMessage(r.Message, r.Base) {
		return ciHeadKindBaseSync
	}
	if r.TreeID != "" && r.ParentTreeID != "" && r.TreeID == r.ParentTreeID {
		return ciHeadKindRetrigger
	}
	return ciHeadKindChange
}

// isBaseSyncMessage reports whether a commit message is a merge of base into
// the branch: GitHub's "Update branch" ("Merge branch 'main' into x"), a
// local pull ("Merge remote-tracking branch 'origin/main'"), or the hive's
// own merge-forward ("Merge main into x").
func isBaseSyncMessage(message, base string) bool {
	base = strings.ToLower(strings.TrimSpace(base))
	if base == "" {
		return false
	}
	subject, _, _ := strings.Cut(strings.TrimSpace(message), "\n")
	subject = strings.ToLower(strings.TrimSpace(subject))
	if strings.HasPrefix(subject, "merge branch '"+base+"'") ||
		strings.HasPrefix(subject, "merge "+base+" into ") {
		return true
	}
	if rest, ok := strings.CutPrefix(subject, "merge remote-tracking branch '"); ok {
		ref, _, _ := strings.Cut(rest, "'")
		return ref == base || strings.HasSuffix(ref, "/"+base)
	}
	return false
}

// ciCostOrigins holds what origin classification needs beyond the run: the
// hive's App bot login and the contributor registry lookup.
type ciCostOrigins struct {
	AppLogin   string
	RelayKnown func(login string) bool
}

// classifyCIOrigin names who triggered a run: the hive's own App bot, any
// other bot account ("[bot]" login or Bot type), a login with a contributor
// profile on this hive (a relay contributor), else a person.
func classifyCIOrigin(r ciCostRun, o ciCostOrigins) string {
	login := strings.TrimSpace(r.Actor)
	if login == "" {
		return ciOriginUnknown
	}
	norm := func(v string) string { return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(v)), "[bot]") }
	if app := norm(o.AppLogin); app != "" && norm(login) == app {
		return ciOriginHiveApp
	}
	if strings.EqualFold(r.ActorType, "Bot") || strings.HasSuffix(strings.ToLower(login), "[bot]") {
		return ciOriginBot
	}
	if o.RelayKnown != nil && o.RelayKnown(login) {
		return ciOriginRelay
	}
	return ciOriginPerson
}

// ciCostTreeCandidate reports whether r's head kind turns on its parent
// tree: it would otherwise count as a change and its head tree is known.
func ciCostTreeCandidate(r ciCostRun) bool {
	return r.HeadSHA != "" && r.TreeID != "" && r.ParentTreeID == "" && classifyCIHeadKind(r) == ciHeadKindChange
}

// ciCostTreeReadSHAs picks at most limit distinct candidate heads (see
// ciCostTreeCandidate) of runs created at or after since, spread evenly over
// the window by first creation time, and reports how many there were.
func ciCostTreeReadSHAs(runs []ciCostRun, since time.Time, limit int) (shas []string, heads int) {
	sorted := make([]ciCostRun, 0, len(runs))
	for _, r := range runs {
		if !r.CreatedAt.Before(since) && ciCostTreeCandidate(r) {
			sorted = append(sorted, r)
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].CreatedAt.Before(sorted[j].CreatedAt) })
	seen := map[string]bool{}
	var all []string
	for _, r := range sorted {
		if !seen[r.HeadSHA] {
			seen[r.HeadSHA] = true
			all = append(all, r.HeadSHA)
		}
	}
	n := len(all)
	if limit <= 0 || n == 0 {
		return nil, n
	}
	if n <= limit {
		return all, n
	}
	shas = make([]string, limit)
	for i := range shas {
		shas[i] = all[i*n/limit]
	}
	return shas, n
}

// ciCostWithParentTrees returns a copy of runs with ParentTreeID filled from
// parents (head SHA to first parent's tree) and the retrigger check counts.
func ciCostWithParentTrees(runs []ciCostRun, parents map[string]string, since time.Time) ([]ciCostRun, *CICostRetriggerCheck) {
	_, heads := ciCostTreeReadSHAs(runs, since, 0)
	out := make([]ciCostRun, len(runs))
	copy(out, runs)
	checked, empty := map[string]bool{}, map[string]bool{}
	for i := range out {
		r := &out[i]
		if r.CreatedAt.Before(since) || !ciCostTreeCandidate(*r) {
			continue
		}
		pt, ok := parents[r.HeadSHA]
		if !ok {
			continue
		}
		checked[r.HeadSHA] = true
		r.ParentTreeID = pt
		if pt != "" && pt == r.TreeID {
			empty[r.HeadSHA] = true
		}
	}
	if heads == 0 {
		return out, nil
	}
	return out, &CICostRetriggerCheck{Heads: heads, Checked: len(checked), Empty: len(empty)}
}

// buildCICost aggregates the runs created in [since, now) against merged.
func buildCICost(runs []ciCostRun, merged int, repo string, hours int, since time.Time, origins ciCostOrigins) CICost {
	out := CICost{
		Repo:       repo,
		Hours:      hours,
		Since:      since.UTC().Format(time.RFC3339),
		Source:     ciCostSource,
		MergedPRs:  merged,
		ByHeadKind: map[string]CICostKind{},
		ByOrigin:   map[string]CICostKind{},
	}
	// The registry lookup can scan profiles on disk: once per login.
	if relay := origins.RelayKnown; relay != nil {
		known := map[string]bool{}
		origins.RelayKnown = func(login string) bool {
			key := strings.ToLower(login)
			v, ok := known[key]
			if !ok {
				v = relay(login)
				known[key] = v
			}
			return v
		}
	}
	inWindow := make([]ciCostRun, 0, len(runs))
	for _, r := range runs {
		if !r.CreatedAt.Before(since) {
			inWindow = append(inWindow, r)
		}
	}
	sort.SliceStable(inWindow, func(i, j int) bool { return inWindow[i].CreatedAt.Before(inWindow[j].CreatedAt) })
	for i, r := range inWindow {
		out.Runs++
		kind := classifyCIHeadKind(r)
		k := out.ByHeadKind[kind]
		k.Runs++
		origin := classifyCIOrigin(r, origins)
		o := out.ByOrigin[origin]
		o.Runs++
		if r.Status == "completed" {
			out.CompletedRuns++
			mins := ciCostWallMinutes(r)
			out.WallMinutes += mins
			k.WallMinutes += mins
			o.WallMinutes += mins
			if r.Conclusion == "cancelled" {
				out.Cancelled++
				if ciCostSuperseded(inWindow, i) {
					out.Superseded++
				}
			}
		}
		out.ByHeadKind[kind] = k
		out.ByOrigin[origin] = o
	}
	if merged > 0 {
		v := out.WallMinutes / float64(merged)
		out.WallMinutesPerMergedPR = &v
	}
	if out.CompletedRuns > 0 {
		c := float64(out.Cancelled) / float64(out.CompletedRuns)
		s := float64(out.Superseded) / float64(out.CompletedRuns)
		out.CancelledShare, out.SupersededShare = &c, &s
	}
	return out
}

func ciCostWallMinutes(r ciCostRun) float64 {
	start := r.StartedAt
	if start.IsZero() {
		start = r.CreatedAt
	}
	if start.IsZero() || !r.UpdatedAt.After(start) {
		return 0
	}
	return r.UpdatedAt.Sub(start).Minutes()
}

// ciCostLastGreen returns when the checks on head last went green before
// mergedAt: the latest finish among the newest finished run of each
// workflow on head, provided each of those concluded success, skipped or
// neutral and at least one succeeded. ok is false when no finished run on
// head is in byHead or one of the newest ones did not pass.
func ciCostLastGreen(byHead map[string][]ciCostRun, head string, mergedAt time.Time) (green time.Time, ok bool) {
	latest := map[int64]ciCostRun{}
	for _, r := range byHead[head] {
		if r.Status != "completed" || r.UpdatedAt.After(mergedAt) {
			continue
		}
		if prev, seen := latest[r.WorkflowID]; !seen || r.UpdatedAt.After(prev.UpdatedAt) {
			latest[r.WorkflowID] = r
		}
	}
	for _, r := range latest {
		switch r.Conclusion {
		case "success":
			ok = true
		case "skipped", "neutral":
		default:
			return time.Time{}, false
		}
		if r.UpdatedAt.After(green) {
			green = r.UpdatedAt
		}
	}
	if !ok {
		return time.Time{}, false
	}
	return green, true
}

// ciCostCohortOf names a merged PR's stacked cohort: "stacked" when its
// body carries the stacked-layer marker the kick writes ("Stacked on
// #N", read with the same parser the stacked-PR veto uses), else
// "other". The marker is the only cohort signal a merged PR still
// carries; work that was held and later merged unstacked reads as
// "other", which is the comparison #22849 asks the report to make
// possible without a separate record of the hold.
func ciCostCohortOf(pr ciCostPR) string {
	if len(github.ParseStackedOn(pr.Body)) > 0 {
		return ciCohortStacked
	}
	return ciCohortOther
}

func ciCostLatencyCohort(merged int, openHours []float64, runs int) CICostLatencyCohort {
	out := CICostLatencyCohort{
		MergedPRs:           merged,
		OpenToMergeP50Hours: percentileHours(openHours, 0.50),
		OpenToMergeP90Hours: percentileHours(openHours, 0.90),
		Runs:                runs,
	}
	if merged > 0 {
		per := float64(runs) / float64(merged)
		out.RunsPerMergedPR = &per
	}
	return out
}

// buildCICostLatency reports open→merge and last-green→merge percentiles for
// the PRs merged in [since, end). Last green is read from runs, so a PR
// whose final head's runs predate the runs listing is left out of the
// last-green percentiles (LastGreenPRs says how many are in). The
// stacked-cohort split reuses the same two listings: cohort from each
// PR's body marker, CI runs joined to PRs by the run's associated PR
// numbers. No extra GitHub reads.
func buildCICostLatency(prs []ciCostPR, runs []ciCostRun, since, end time.Time) *CICostLatency {
	byHead := map[string][]ciCostRun{}
	for _, r := range runs {
		if r.HeadSHA != "" {
			byHead[r.HeadSHA] = append(byHead[r.HeadSHA], r)
		}
	}
	out := &CICostLatency{}
	var openHours, greenMinutes []float64
	cohortMerged := map[string]int{}
	cohortOpen := map[string][]float64{}
	prCohort := map[int]string{}
	for _, pr := range prs {
		if pr.MergedAt.Before(since) || !pr.MergedAt.Before(end) {
			continue
		}
		out.MergedPRs++
		cohort := ciCostCohortOf(pr)
		cohortMerged[cohort]++
		prCohort[pr.Number] = cohort
		if !pr.CreatedAt.IsZero() && !pr.MergedAt.Before(pr.CreatedAt) {
			hours := pr.MergedAt.Sub(pr.CreatedAt).Hours()
			openHours = append(openHours, hours)
			cohortOpen[cohort] = append(cohortOpen[cohort], hours)
		}
		if green, ok := ciCostLastGreen(byHead, pr.HeadSHA, pr.MergedAt); ok {
			out.LastGreenPRs++
			greenMinutes = append(greenMinutes, pr.MergedAt.Sub(green).Minutes())
		}
	}
	out.OpenToMergeP50Hours = percentileHours(openHours, 0.50)
	out.OpenToMergeP90Hours = percentileHours(openHours, 0.90)
	out.LastGreenToMergeP50Minutes = percentileHours(greenMinutes, 0.50)
	out.LastGreenToMergeP90Minutes = percentileHours(greenMinutes, 0.90)
	if out.MergedPRs > 0 {
		cohortRuns := map[string]int{}
		for _, r := range runs {
			touched := map[string]bool{}
			for _, n := range r.PullRequestNumbers {
				if cohort, ok := prCohort[n]; ok {
					touched[cohort] = true
				}
			}
			for cohort := range touched {
				cohortRuns[cohort]++
			}
		}
		out.ByStackedCohort = map[string]CICostLatencyCohort{
			ciCohortStacked: ciCostLatencyCohort(cohortMerged[ciCohortStacked], cohortOpen[ciCohortStacked], cohortRuns[ciCohortStacked]),
			ciCohortOther:   ciCostLatencyCohort(cohortMerged[ciCohortOther], cohortOpen[ciCohortOther], cohortRuns[ciCohortOther]),
		}
	}
	return out
}

// ciCostInterval is a half-open span of time [Start, End).
type ciCostInterval struct {
	Start, End time.Time
}

// ciCostRedIntervals returns when the default branch was red within
// [since, end): at least one workflow's state was failed. A workflow's state
// is the conclusion of its newest-created push run finished so far, so a
// stale run finishing after a newer one does not flip it; cancelled and
// other inconclusive runs leave it unchanged. The state before the first
// run in the listing is unknown and taken as green. main holds completed
// push runs on the branch.
func ciCostRedIntervals(main []ciCostRun, since, end time.Time) []ciCostInterval {
	sorted := append([]ciCostRun(nil), main...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].UpdatedAt.Before(sorted[j].UpdatedAt) })
	type wfState struct {
		red     bool
		created time.Time
	}
	states := map[int64]wfState{}
	redCount := 0
	var start time.Time
	var out []ciCostInterval
	add := func(from, to time.Time) {
		if from.Before(since) {
			from = since
		}
		if to.After(end) {
			to = end
		}
		if from.Before(to) {
			out = append(out, ciCostInterval{Start: from, End: to})
		}
	}
	for _, r := range sorted {
		var red bool
		switch r.Conclusion {
		case "success":
		case "failure", "timed_out", "startup_failure":
			red = true
		default:
			continue
		}
		st, seen := states[r.WorkflowID]
		if seen && r.CreatedAt.Before(st.created) {
			continue
		}
		states[r.WorkflowID] = wfState{red: red, created: r.CreatedAt}
		switch {
		case red && !st.red:
			if redCount == 0 {
				start = r.UpdatedAt
			}
			redCount++
		case !red && st.red:
			redCount--
			if redCount == 0 {
				add(start, r.UpdatedAt)
			}
		}
	}
	if redCount > 0 {
		add(start, end)
	}
	return out
}

// buildCICostMainHealth reports the default branch's red time in [since,
// end) and the pull_request runs created while it was red; nil when runs
// holds no push run on the default branch.
func buildCICostMainHealth(runs []ciCostRun, since, end time.Time) *CICostMainHealth {
	var branch string
	var main []ciCostRun
	for _, r := range runs {
		if r.Event != "push" || r.DefaultBranch == "" || r.HeadBranch != r.DefaultBranch {
			continue
		}
		branch = r.DefaultBranch
		if r.Status == "completed" && !r.CreatedAt.Before(since) {
			main = append(main, r)
		}
	}
	if branch == "" {
		return nil
	}
	out := &CICostMainHealth{Branch: branch, Runs: len(main)}
	red := ciCostRedIntervals(main, since, end)
	var redDur time.Duration
	for _, iv := range red {
		redDur += iv.End.Sub(iv.Start)
	}
	out.RedMinutes = redDur.Minutes()
	if window := end.Sub(since); window > 0 {
		out.RedShare = float64(redDur) / float64(window)
	}
	for _, r := range runs {
		if r.Event != "pull_request" && r.Event != "pull_request_target" {
			continue
		}
		for _, iv := range red {
			if !r.CreatedAt.Before(iv.Start) && r.CreatedAt.Before(iv.End) {
				out.PRRunsDuringRed++
				break
			}
		}
	}
	return out
}

// ciCostSuperseded reports whether sorted[i] has a later run of the same
// workflow on the same branch at a different head.
func ciCostSuperseded(sorted []ciCostRun, i int) bool {
	r := sorted[i]
	if r.HeadBranch == "" {
		return false
	}
	for _, later := range sorted[i+1:] {
		if later.WorkflowID == r.WorkflowID && later.HeadBranch == r.HeadBranch && later.HeadSHA != r.HeadSHA {
			return true
		}
	}
	return false
}

// ciCostJobSampleRunIDs picks at most limit completed runs created at or
// after since, spread evenly over the window by creation time, so a burst
// of runs at one end does not fill the sample.
func ciCostJobSampleRunIDs(runs []ciCostRun, since time.Time, limit int) []int64 {
	done := make([]ciCostRun, 0, len(runs))
	for _, r := range runs {
		if r.RunID != 0 && r.Status == "completed" && !r.CreatedAt.Before(since) {
			done = append(done, r)
		}
	}
	sort.SliceStable(done, func(i, j int) bool { return done[i].CreatedAt.Before(done[j].CreatedAt) })
	n := len(done)
	if limit <= 0 || n == 0 {
		return nil
	}
	if n <= limit {
		ids := make([]int64, n)
		for i, r := range done {
			ids[i] = r.RunID
		}
		return ids
	}
	ids := make([]int64, limit)
	for i := range ids {
		ids[i] = done[i*n/limit].RunID
	}
	return ids
}

// buildCICostJobSample aggregates the sampled runs' jobs. completedRuns and
// merged scale the per-run mean into estimates.
func buildCICostJobSample(sample map[int64][]ciCostJob, completedRuns, merged int) *CICostJobSample {
	if len(sample) == 0 {
		return nil
	}
	out := &CICostJobSample{SampledRuns: len(sample)}
	var waits []float64
	for _, jobs := range sample {
		for _, j := range jobs {
			if j.Conclusion == "skipped" || j.StartedAt.IsZero() {
				continue
			}
			out.Jobs++
			if !j.CreatedAt.IsZero() && !j.StartedAt.Before(j.CreatedAt) {
				waits = append(waits, j.StartedAt.Sub(j.CreatedAt).Seconds())
			}
			if j.Status == "completed" && j.CompletedAt.After(j.StartedAt) {
				out.RunnerMinutes += j.CompletedAt.Sub(j.StartedAt).Minutes()
			}
		}
	}
	perRun := out.RunnerMinutes / float64(out.SampledRuns)
	out.RunnerMinutesPerRun = &perRun
	est := perRun * float64(completedRuns)
	out.EstimatedRunnerMinutes = &est
	if merged > 0 {
		v := est / float64(merged)
		out.EstimatedRunnerMinutesPerMergedPR = &v
	}
	out.QueueWaitP50Seconds = percentileHours(waits, 0.50)
	out.QueueWaitP90Seconds = percentileHours(waits, 0.90)
	return out
}

// ciCostListJobs reads one page of a run's jobs (its latest attempt); a
// test seam.
var ciCostListJobs = func(ctx context.Context, s *Server, owner, repo string, runID int64) ([]ciCostJob, error) {
	if s == nil || s.deps == nil || s.deps.GHClient == nil || s.deps.GHClient.GoGitHub() == nil {
		return nil, github.ErrNoGitHubClient
	}
	ctx = github.WithRESTCaller(ctx, "hive:ci_cost")
	list, _, err := s.deps.GHClient.GoGitHub().Actions.ListWorkflowJobs(ctx, owner, repo, runID, &gh.ListWorkflowJobsOptions{
		Filter:      "latest",
		ListOptions: gh.ListOptions{PerPage: ciCostJobsPerPage},
	})
	if err != nil {
		return nil, err
	}
	var jobs []ciCostJob
	if list != nil {
		for _, j := range list.Jobs {
			if j != nil {
				jobs = append(jobs, ciCostJobFromGitHub(j))
			}
		}
	}
	return jobs, nil
}

// ciCostSampleJobs reads the jobs of the sampled runs. A run whose jobs
// cannot be read is left out of the sample rather than failing the report;
// the read stops at the first context error. complete is false when it
// stopped early (timeout or cancelled request), so the caller does not cache
// a sample biased toward the oldest runs.
func (s *Server) ciCostSampleJobs(ctx context.Context, owner, repo string, ids []int64) (sample map[int64][]ciCostJob, complete bool) {
	sample = map[int64][]ciCostJob{}
	ctx, cancel := context.WithTimeout(ctx, ciCostJobReadTimeout)
	defer cancel()
	for _, id := range ids {
		if ctx.Err() != nil {
			return sample, false
		}
		jobs, err := ciCostListJobs(ctx, s, owner, repo, id)
		if err != nil {
			if ctx.Err() != nil {
				return sample, false
			}
			slog.Debug("ci-cost: run jobs unavailable", "repo", owner+"/"+repo, "run", id, "error", err)
			continue
		}
		sample[id] = jobs
	}
	return sample, true
}

// ciCostParentTree returns the tree of sha's first parent, "" when it has
// none; a test seam. It costs at most two git commit lookups.
var ciCostParentTree = func(ctx context.Context, s *Server, owner, repo, sha string) (string, error) {
	if s == nil || s.deps == nil || s.deps.GHClient == nil || s.deps.GHClient.GoGitHub() == nil {
		return "", github.ErrNoGitHubClient
	}
	client := s.deps.GHClient.GoGitHub()
	ctx = github.WithRESTCaller(ctx, "hive:ci_cost")
	head, _, err := client.Git.GetCommit(ctx, owner, repo, sha)
	if err != nil {
		return "", err
	}
	if head == nil || len(head.Parents) == 0 || head.Parents[0].GetSHA() == "" {
		return "", nil
	}
	parent, _, err := client.Git.GetCommit(ctx, owner, repo, head.Parents[0].GetSHA())
	if err != nil {
		return "", err
	}
	return parent.GetTree().GetSHA(), nil
}

// ciCostReadParentTrees reads the first-parent tree of each head in shas.
// Like ciCostSampleJobs, a head that cannot be read is left out, the read
// stops at the first context error, and complete is false when it stopped
// early so the caller does not cache a partial read.
func (s *Server) ciCostReadParentTrees(ctx context.Context, owner, repo string, shas []string) (parents map[string]string, complete bool) {
	parents = map[string]string{}
	ctx, cancel := context.WithTimeout(ctx, ciCostTreeReadTimeout)
	defer cancel()
	for _, sha := range shas {
		if ctx.Err() != nil {
			return parents, false
		}
		tree, err := ciCostParentTree(ctx, s, owner, repo, sha)
		if err != nil {
			if ctx.Err() != nil {
				return parents, false
			}
			slog.Debug("ci-cost: parent tree unavailable", "repo", owner+"/"+repo, "sha", sha, "error", err)
			continue
		}
		parents[sha] = tree
	}
	return parents, true
}

// ciCostListRuns reads the runs created at or after since; a test seam.
// truncated reports that the page cap was reached.
var ciCostListRuns = func(ctx context.Context, s *Server, owner, repo string, since time.Time) (runs []ciCostRun, truncated bool, err error) {
	if s == nil || s.deps == nil || s.deps.GHClient == nil || s.deps.GHClient.GoGitHub() == nil {
		return nil, false, github.ErrNoGitHubClient
	}
	client := s.deps.GHClient.GoGitHub()
	ctx = github.WithRESTCaller(ctx, "hive:ci_cost")
	opts := &gh.ListWorkflowRunsOptions{
		Created:     ">=" + since.UTC().Format("2006-01-02T15:04:05Z"),
		ListOptions: gh.ListOptions{PerPage: ciCostPerPage},
	}
	for page := 0; page < ciCostMaxPages; page++ {
		list, resp, err := client.Actions.ListRepositoryWorkflowRuns(ctx, owner, repo, opts)
		if err != nil {
			return nil, false, err
		}
		if list != nil {
			for _, r := range list.WorkflowRuns {
				if r != nil {
					runs = append(runs, ciCostRunFromGitHub(r))
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return runs, false, nil
		}
		opts.Page = resp.NextPage
	}
	return runs, true, nil
}

// ciCostListMergedPRs reads the PRs merged at or after since from the
// closed-PR listing sorted by last update, newest first; a test seam. It
// stops at the first PR last updated before since (a PR merged in the
// window was updated in it). truncated reports that the page cap was
// reached first.
var ciCostListMergedPRs = func(ctx context.Context, s *Server, owner, repo string, since time.Time) (prs []ciCostPR, truncated bool, err error) {
	if s == nil || s.deps == nil || s.deps.GHClient == nil || s.deps.GHClient.GoGitHub() == nil {
		return nil, false, github.ErrNoGitHubClient
	}
	client := s.deps.GHClient.GoGitHub()
	ctx = github.WithRESTCaller(ctx, "hive:ci_cost")
	opts := &gh.PullRequestListOptions{
		State:       "closed",
		Sort:        "updated",
		Direction:   "desc",
		ListOptions: gh.ListOptions{PerPage: ciCostPRPerPage},
	}
	for range ciCostPRMaxPages {
		list, resp, err := client.PullRequests.List(ctx, owner, repo, opts)
		if err != nil {
			return nil, false, err
		}
		for _, p := range list {
			if p == nil {
				continue
			}
			if p.GetUpdatedAt().Time.Before(since) {
				return prs, false, nil
			}
			if merged := p.GetMergedAt().Time; !merged.IsZero() && !merged.Before(since) {
				prs = append(prs, ciCostPR{
					Number:    p.GetNumber(),
					HeadSHA:   p.GetHead().GetSHA(),
					CreatedAt: p.GetCreatedAt().Time,
					MergedAt:  merged,
					Body:      p.GetBody(),
				})
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return prs, false, nil
		}
		opts.Page = resp.NextPage
	}
	return prs, true, nil
}

// ciCostMergedPRs reads the merged PRs for one cache fill. missing is true
// when the listing failed; the report then omits latency and a later read
// retries the listing once ciCostPRRetryBackoff has passed, so a
// persistently failing listing is neither re-attempted nor warned per
// dashboard read (hivecommons/hive#27103).
func (s *Server) ciCostMergedPRs(ctx context.Context, owner, repo string, since time.Time) (prs []ciCostPR, truncated, missing bool) {
	ctx, cancel := context.WithTimeout(ctx, ciCostReadTimeout)
	defer cancel()
	prs, truncated, err := ciCostListMergedPRs(ctx, s, owner, repo, since)
	if err != nil {
		slog.Warn("ci-cost: merged PRs unavailable", "repo", owner+"/"+repo, "error", err)
		return nil, false, true
	}
	return prs, truncated, false
}

type ciCostCacheEntry struct {
	runs      []ciCostRun
	jobs      map[int64][]ciCostJob
	truncated bool
	fetchedAt time.Time
	// since is the start of the window the runs were listed for.
	since time.Time
	// jobsIncomplete marks a job sample that stopped early; jobs is then
	// nil in the cache and the next read refills it from the cached runs.
	jobsIncomplete bool
	// parents maps a read head SHA to its first parent's tree;
	// parentsIncomplete marks a read that stopped early, refilled like jobs.
	parents           map[string]string
	parentsIncomplete bool
	// prs are the PRs merged since; prsMissing marks a failed listing,
	// which a later read retries once ciCostPRRetryBackoff has passed
	// since prsAttemptedAt.
	prs          []ciCostPR
	prsTruncated bool
	prsMissing   bool
	// prsAttemptedAt is when the merged-PR listing was last attempted for
	// this entry, successful or not; it spaces the retries of a failed
	// listing while the entry is fresh (hivecommons/hive#27103).
	prsAttemptedAt time.Time
}

var (
	ciCostCacheMu sync.Mutex
	ciCostCache   = map[string]ciCostCacheEntry{}
)

func (s *Server) ciCostRuns(ctx context.Context, repo string, hours int, now time.Time) (ciCostCacheEntry, error) {
	key := strings.ToLower(repo) + "|" + strconv.Itoa(hours)
	ciCostCacheMu.Lock()
	cached, ok := ciCostCache[key]
	ciCostCacheMu.Unlock()
	owner, name, _ := strings.Cut(repo, "/")
	if ok && now.Sub(cached.fetchedAt) < ciCostCacheTTL {
		if !cached.jobsIncomplete && !cached.parentsIncomplete && !cached.prsMissing {
			return cached, nil
		}
		served := cached
		if cached.prsMissing && now.Sub(cached.prsAttemptedAt) >= ciCostPRRetryBackoff {
			served.prs, served.prsTruncated, served.prsMissing = s.ciCostMergedPRs(ctx, owner, name, cached.since)
			served.prsAttemptedAt = now
		}
		if cached.jobsIncomplete {
			served.jobs, served.jobsIncomplete = s.ciCostSampleJobsDone(ctx, owner, name, cached.runs, cached.since)
		}
		if cached.parentsIncomplete {
			served.parents, served.parentsIncomplete = s.ciCostParentTreesDone(ctx, owner, name, cached.runs, cached.since)
		}
		stored := served
		if stored.jobsIncomplete {
			stored.jobs = nil
		}
		if stored.parentsIncomplete {
			stored.parents = nil
		}
		ciCostStore(key, stored, now)
		return served, nil
	}
	listCtx, cancel := context.WithTimeout(ctx, ciCostReadTimeout)
	defer cancel()
	since := now.Add(-time.Duration(hours) * time.Hour)
	runs, truncated, err := ciCostListRuns(listCtx, s, owner, name, since)
	if err != nil {
		return ciCostCacheEntry{}, err
	}
	entry := ciCostCacheEntry{runs: runs, truncated: truncated, fetchedAt: now, since: since}
	entry.prs, entry.prsTruncated, entry.prsMissing = s.ciCostMergedPRs(ctx, owner, name, since)
	entry.prsAttemptedAt = now
	entry.jobs, entry.jobsIncomplete = s.ciCostSampleJobsDone(ctx, owner, name, runs, since)
	entry.parents, entry.parentsIncomplete = s.ciCostParentTreesDone(ctx, owner, name, runs, since)
	stored := entry
	// Keep the runs, drop a partial read: this caller gets what was read,
	// the next one refills it instead of a biased copy living for the TTL.
	if stored.jobsIncomplete {
		stored.jobs = nil
	}
	if stored.parentsIncomplete {
		stored.parents = nil
	}
	ciCostStore(key, stored, now)
	return entry, nil
}

// ciCostSampleJobsDone reads the capped job sample for runs; incomplete is
// true when the read stopped early.
func (s *Server) ciCostSampleJobsDone(ctx context.Context, owner, name string, runs []ciCostRun, since time.Time) (map[int64][]ciCostJob, bool) {
	jobs, complete := s.ciCostSampleJobs(ctx, owner, name, ciCostJobSampleRunIDs(runs, since, ciCostJobSampleRuns))
	return jobs, !complete
}

// ciCostParentTreesDone reads the capped parent trees for runs; incomplete
// is true when the read stopped early.
func (s *Server) ciCostParentTreesDone(ctx context.Context, owner, name string, runs []ciCostRun, since time.Time) (map[string]string, bool) {
	shas, _ := ciCostTreeReadSHAs(runs, since, ciCostTreeReadHeads)
	parents, complete := s.ciCostReadParentTrees(ctx, owner, name, shas)
	return parents, !complete
}

// ciCostRelayKnown reports whether login has a contributor profile on this
// hive (it runs a relay targeting it); a test seam.
var ciCostRelayKnown = func(login string) bool {
	_, ok := ContributorTrustTierByLogin(login)
	return ok
}

// ciCostStore writes one cache entry, evicting expired ones first.
func ciCostStore(key string, entry ciCostCacheEntry, now time.Time) {
	ciCostCacheMu.Lock()
	defer ciCostCacheMu.Unlock()
	for k, e := range ciCostCache {
		if now.Sub(e.fetchedAt) >= ciCostCacheTTL {
			delete(ciCostCache, k)
		}
	}
	if len(ciCostCache) >= ciCostCacheMaxEntries {
		ciCostCache = map[string]ciCostCacheEntry{}
	}
	ciCostCache[key] = entry
}

// handleCICost serves GET /api/ci-cost?repo=owner/name&hours=N.
func (s *Server) handleCICost(w http.ResponseWriter, r *http.Request) {
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if !validPRThroughputRepo(repo) {
		jsonError(w, "repo must be owner/name", http.StatusBadRequest)
		return
	}
	if !s.prQueueRepoAllowed(repo) {
		jsonError(w, "repo is not managed by this hive", http.StatusForbidden)
		return
	}
	hours := ciCostDefaultHours
	if raw := strings.TrimSpace(r.URL.Query().Get("hours")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			jsonError(w, "hours must be a positive integer", http.StatusBadRequest)
			return
		}
		hours = n
	}
	if hours > ciCostMaxHours {
		hours = ciCostMaxHours
	}
	now := time.Now().UTC()
	since := now.Add(-time.Duration(hours) * time.Hour)
	runs, err := s.ciCostRuns(r.Context(), repo, hours, now)
	if err != nil {
		slog.Warn("ci-cost: workflow runs unavailable", "repo", repo, "error", err)
		jsonError(w, "workflow runs unavailable", http.StatusBadGateway)
		return
	}
	audit := s.audit
	if audit == nil {
		audit = &AuditLog{}
	}
	entries := qualifyPRThroughputEntries(prThroughputEntries(audit), s.mergedRepoQualifier())
	counts, _, _, _, _, _ := summarizePRThroughput(entries, since, now, repo)
	withTrees, check := ciCostWithParentTrees(runs.runs, runs.parents, since)
	out := buildCICost(withTrees, counts.Merged, repo, hours, since, ciCostOrigins{AppLogin: s.webhookAppLogin(), RelayKnown: ciCostRelayKnown})
	out.RetriggerCheck = check
	out.Truncated = runs.truncated
	out.FetchedAt = runs.fetchedAt.UTC().Format(time.RFC3339)
	out.JobSample = buildCICostJobSample(runs.jobs, out.CompletedRuns, out.MergedPRs)
	out.MergeQueue = buildCICostMergeQueue(runs.runs, since)
	if !runs.prsMissing {
		out.Latency = buildCICostLatency(runs.prs, runs.runs, since, now)
		out.Latency.Truncated = runs.prsTruncated
	}
	out.MainHealth = buildCICostMainHealth(runs.runs, since, now)
	jsonResponse(w, out)
}
