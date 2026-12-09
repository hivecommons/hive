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
// truncated=true. No job reads are made, so runner-minutes and queue wait
// are not reported yet.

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

	ciCostSource = "github-actions-runs"

	// Head kinds of a workflow run.
	ciHeadKindChange     = "change"
	ciHeadKindBaseSync   = "base_sync"
	ciHeadKindRetrigger  = "retrigger"
	ciHeadKindRerun      = "rerun"
	ciHeadKindMergeGroup = "merge_group"
	ciHeadKindSchedule   = "schedule"
	ciHeadKindOther      = "other"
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
}

// CICostKind is one head kind's share of the window.
type CICostKind struct {
	Runs        int     `json:"runs"`
	WallMinutes float64 `json:"wall_minutes"`
}

// ciCostRun is the part of a workflow run the cost report reads.
type ciCostRun struct {
	WorkflowID int64
	Event      string
	HeadBranch string
	HeadSHA    string
	// Base is the branch the run's head is measured against: the PR's base,
	// else the repository's default branch.
	Base    string
	Message string
	// TreeID is the head commit's tree; ParentTreeID its first parent's
	// tree when known (empty otherwise). Equal trees mean an empty change.
	TreeID       string
	ParentTreeID string
	Attempt      int
	Status       string
	Conclusion   string
	CreatedAt    time.Time
	StartedAt    time.Time
	UpdatedAt    time.Time
}

func ciCostRunFromGitHub(r *gh.WorkflowRun) ciCostRun {
	out := ciCostRun{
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
	if hc := r.GetHeadCommit(); hc != nil {
		out.Message = hc.GetMessage()
		out.TreeID = hc.GetTreeID()
	}
	for _, pr := range r.PullRequests {
		if ref := pr.GetBase().GetRef(); ref != "" {
			out.Base = ref
			break
		}
	}
	if out.Base == "" {
		out.Base = r.GetRepository().GetDefaultBranch()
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

// buildCICost aggregates the runs created in [since, now) against merged.
func buildCICost(runs []ciCostRun, merged int, repo string, hours int, since time.Time) CICost {
	out := CICost{
		Repo:       repo,
		Hours:      hours,
		Since:      since.UTC().Format(time.RFC3339),
		Source:     ciCostSource,
		MergedPRs:  merged,
		ByHeadKind: map[string]CICostKind{},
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
		if r.Status == "completed" {
			out.CompletedRuns++
			mins := ciCostWallMinutes(r)
			out.WallMinutes += mins
			k.WallMinutes += mins
			if r.Conclusion == "cancelled" {
				out.Cancelled++
				if ciCostSuperseded(inWindow, i) {
					out.Superseded++
				}
			}
		}
		out.ByHeadKind[kind] = k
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

type ciCostCacheEntry struct {
	runs      []ciCostRun
	truncated bool
	fetchedAt time.Time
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
	if ok && now.Sub(cached.fetchedAt) < ciCostCacheTTL {
		return cached, nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	ctx, cancel := context.WithTimeout(ctx, ciCostReadTimeout)
	defer cancel()
	runs, truncated, err := ciCostListRuns(ctx, s, owner, name, now.Add(-time.Duration(hours)*time.Hour))
	if err != nil {
		return ciCostCacheEntry{}, err
	}
	entry := ciCostCacheEntry{runs: runs, truncated: truncated, fetchedAt: now}
	ciCostCacheMu.Lock()
	for k, e := range ciCostCache {
		if now.Sub(e.fetchedAt) >= ciCostCacheTTL {
			delete(ciCostCache, k)
		}
	}
	if len(ciCostCache) >= ciCostCacheMaxEntries {
		ciCostCache = map[string]ciCostCacheEntry{}
	}
	ciCostCache[key] = entry
	ciCostCacheMu.Unlock()
	return entry, nil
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
	out := buildCICost(runs.runs, counts.Merged, repo, hours, since)
	out.Truncated = runs.truncated
	out.FetchedAt = runs.fetchedAt.UTC().Format(time.RFC3339)
	jsonResponse(w, out)
}
