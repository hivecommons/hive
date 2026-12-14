package dashboard

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/upstreamwatch"
)

// upstreamWatchStatePath is the upstream watch's durable state, written by
// the eval-tick pass in cmd/hive/upstream_watch.go. The dashboard only ever
// READS it. Production always uses this path; a var (not const) only so tests
// can redirect it via SetUpstreamWatchStatePathForTest, mirroring
// SetFleetReportStatePathForTest.
var upstreamWatchStatePath = "/data/upstream-watch.json"

// upstreamWatchRecentLimit caps the recent-items list per repo so a long-lived
// watch cannot grow the response without bound.
const upstreamWatchRecentLimit = 20

// SetUpstreamWatchStatePathForTest redirects the upstream-watch state the
// dashboard reads to path for the lifetime of t.
func SetUpstreamWatchStatePathForTest(t interface {
	Helper()
	Cleanup(func())
}, path string) {
	t.Helper()
	old := upstreamWatchStatePath
	upstreamWatchStatePath = path
	t.Cleanup(func() { upstreamWatchStatePath = old })
}

// UpstreamWatchItem is one recent upstream ref as the divergence view renders
// it: what upstream change it was, which fork issue carries it, and where the
// ref stands (hivecommons/hive#9969).
type UpstreamWatchItem struct {
	// Ref is the watch's dedupe key: "upstream#<pr>" or "release:<tag>".
	Ref string `json:"ref"`
	// UpstreamRef is the human-readable upstream-qualified form,
	// "owner/repo#123" or "owner/repo@<tag>".
	UpstreamRef string `json:"upstream_ref,omitempty"`
	// UpstreamURL links the upstream PR or release; DiffURL is the upstream
	// patch a porting agent reads, empty for a release.
	UpstreamURL string `json:"upstream_url,omitempty"`
	DiffURL     string `json:"diff_url,omitempty"`
	// Status is the recorded outcome: filed / skipped / ported / dismissed.
	Status string `json:"status"`
	// State is the divergence state the panel groups by: surfaced (a fork
	// issue is open for it), ported, dismissed or skipped.
	State string `json:"state"`
	// IssueNumber / IssueURL are the fork issue, zero/empty when none was
	// opened (a skipped ref).
	IssueNumber int    `json:"issue_number,omitempty"`
	IssueURL    string `json:"issue_url,omitempty"`
	// RecordedAt is when the watch last recorded this ref.
	RecordedAt string `json:"recorded_at,omitempty"`
}

// UpstreamWatchRepo is one watched fork's divergence from its upstream.
type UpstreamWatchRepo struct {
	Repo     string `json:"repo"`
	Upstream string `json:"upstream,omitempty"`
	// Watermark is the upstream timestamp everything at or before which has
	// been handled; LastRunAt is when the watch last polled this repo. Both
	// are empty when the repo is configured but has never run.
	Watermark string `json:"watermark,omitempty"`
	LastRunAt string `json:"last_run_at,omitempty"`
	// Surfaced counts refs that produced a fork issue; the rest count by
	// recorded status.
	Surfaced  int `json:"surfaced"`
	Ported    int `json:"ported"`
	Dismissed int `json:"dismissed"`
	Skipped   int `json:"skipped"`
	// Recent lists refs newest-first, capped at upstreamWatchRecentLimit.
	Recent []UpstreamWatchItem `json:"recent,omitempty"`
	// Config is the repo's upstream_watch.repos entry as configured, so the
	// Features-tab editor can prefill it. Upstream above is the resolved
	// value; Config.Upstream stays empty when the fork parent is used.
	Config config.UpstreamWatchRepo `json:"config"`
	// Candidates is the upstream-candidates list view (hivecommons/hive#23142),
	// nil when the setting is off and the pass has never run for the repo.
	Candidates *UpstreamWatchCandidates `json:"candidates,omitempty"`
}

// UpstreamWatchCandidates is one fork's upstream-candidates list view: the
// merged hive fix PRs the upstream still lacks, and the latest checks.
type UpstreamWatchCandidates struct {
	// Enabled mirrors upstream_watch.repos.<repo>.candidates.
	Enabled bool `json:"enabled"`
	// Label is the label a candidate carries.
	Label string `json:"label"`
	// Since is where the scan started; Cursor is the merge time every hive
	// fix PR up to which has been checked. Backfilling is true while the
	// cursor is still behind EnabledAt, the first pass with the setting on.
	Since       string `json:"since,omitempty"`
	Cursor      string `json:"cursor,omitempty"`
	EnabledAt   string `json:"enabled_at,omitempty"`
	LastRunAt   string `json:"last_run_at,omitempty"`
	Backfilling bool   `json:"backfilling"`
	// Counts is the number of checked PRs per status: candidate, upstream,
	// sent, does_not_apply, no_code.
	Counts map[string]int `json:"counts,omitempty"`
	// Open are the labelled candidates, newest merge first.
	Open []UpstreamCandidateItem `json:"open,omitempty"`
	// Recent are the latest checks of every outcome, newest first, capped at
	// upstreamWatchRecentLimit.
	Recent []UpstreamCandidateItem `json:"recent,omitempty"`
}

// UpstreamCandidateItem is one checked fork PR.
type UpstreamCandidateItem struct {
	PR    int    `json:"pr"`
	PRURL string `json:"pr_url,omitempty"`
	Title string `json:"title,omitempty"`
	// Issue / IssueURL are the fork issue the PR closes, when it names one.
	Issue    int    `json:"issue,omitempty"`
	IssueURL string `json:"issue_url,omitempty"`
	MergedAt string `json:"merged_at,omitempty"`
	// Status is candidate, upstream, sent, does_not_apply or no_code;
	// Reason is the check result in words.
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
	// Labeled is true while the PR carries the label the pass added.
	Labeled bool `json:"labeled"`
	// Backfill is true for a PR merged before the setting was turned on.
	Backfill bool `json:"backfill,omitempty"`
	// UpstreamBranch and UpstreamSHA are the upstream commit last checked.
	UpstreamBranch string `json:"upstream_branch,omitempty"`
	UpstreamSHA    string `json:"upstream_sha,omitempty"`
	// UpstreamPR / UpstreamPRURL are the upstream PR from the fork that
	// carries the change, when one was found.
	UpstreamPR    string `json:"upstream_pr,omitempty"`
	UpstreamPRURL string `json:"upstream_pr_url,omitempty"`
	// Files are the code-only files checked.
	Files     []string `json:"files,omitempty"`
	CheckedAt string   `json:"checked_at,omitempty"`
}

// UpstreamWatchStatus is the GET /api/upstream-watch payload.
type UpstreamWatchStatus struct {
	// Enabled mirrors upstream_watch.enabled; Configured is true when at
	// least one repo is declared. The panel renders its "not configured"
	// shell from these instead of guessing from an empty list.
	Enabled    bool   `json:"enabled"`
	Configured bool   `json:"configured"`
	StatePath  string `json:"state_path"`
	// StateError is a human-readable reason the state file could not be read
	// (a corrupt file stops the watch, and that must be visible here rather
	// than looking like "nothing has happened yet").
	StateError string              `json:"state_error,omitempty"`
	Repos      []UpstreamWatchRepo `json:"repos,omitempty"`
	// Interval is upstream_watch.interval as a Go duration string, empty when
	// unset (the default applies).
	Interval string `json:"interval,omitempty"`
	// ProjectRepos is project.repos: the only repos the editor may add, since
	// validateUpstreamWatch rejects any other key.
	ProjectRepos []string `json:"project_repos,omitempty"`
}

// handleUpstreamWatch serves the upstream-watch divergence view: per watched
// fork, the upstream it follows, the watermark and last-run time, how much has
// been surfaced / ported / dismissed, and the recent refs with their fork
// issue. It is strictly read-only — it reads the config and the state file the
// eval-tick pass writes, and never polls GitHub, so it is cheap enough to sit
// behind a panel refresh. Writes go through handleUpstreamWatchConfigPut.
func (s *Server) handleUpstreamWatch(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var cfg *config.Config
	if s != nil && s.deps != nil {
		cfg = s.deps.Config
	}
	if cfg == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	out := UpstreamWatchStatus{
		Enabled:    cfg.UpstreamWatch.Enabled,
		Configured: len(cfg.UpstreamWatch.Repos) > 0,
		StatePath:  upstreamWatchStatePath,
	}
	if cfg.UpstreamWatch.Interval > 0 {
		out.Interval = cfg.UpstreamWatch.Interval.String()
	}
	out.ProjectRepos = append(out.ProjectRepos, cfg.Project.Repos...)
	state, err := upstreamwatch.NewFileStore(upstreamWatchStatePath).Load()
	if err != nil {
		out.StateError = err.Error()
		state = upstreamwatch.State{}
	}
	keys := make([]string, 0, len(cfg.UpstreamWatch.Repos))
	for key := range cfg.UpstreamWatch.Repos {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		out.Repos = append(out.Repos, upstreamWatchRepoView(cfg, key, state))
	}
	jsonResponse(w, out)
}

// upstreamWatchRepoView projects one configured repo plus its recorded state
// into the response shape. A repo the watch has never run for still appears,
// with zero counts, so "configured but idle" is distinguishable from "not
// configured at all".
func upstreamWatchRepoView(cfg *config.Config, key string, state upstreamwatch.State) UpstreamWatchRepo {
	rc := cfg.UpstreamWatch.Repos[key]
	view := UpstreamWatchRepo{Repo: key, Upstream: strings.TrimSpace(rc.Upstream), Config: rc}
	view.Candidates = upstreamCandidatesView(cfg, key, rc, state)
	sum, ok := state.Summary(key, upstreamWatchRecentLimit)
	if !ok {
		return view
	}
	if sum.Upstream != "" {
		// The resolved upstream (fork parent) wins over the configured one:
		// an empty upstream in config is the common case.
		view.Upstream = sum.Upstream
	}
	if !sum.Watermark.IsZero() {
		view.Watermark = sum.Watermark.UTC().Format(time.RFC3339)
	}
	if !sum.LastRunAt.IsZero() {
		view.LastRunAt = sum.LastRunAt.UTC().Format(time.RFC3339)
	}
	view.Surfaced, view.Ported = sum.Surfaced, sum.Ported
	view.Dismissed, view.Skipped = sum.Dismissed, sum.Skipped
	forkOwner, forkRepo, forkOK := upstreamWatchForkRepo(cfg, key)
	for _, rec := range sum.Recent {
		item := UpstreamWatchItem{
			Ref:         rec.Ref,
			Status:      string(rec.Status),
			State:       upstreamWatchState(rec.Status),
			IssueNumber: rec.IssueNumber,
		}
		if !rec.FiledAt.IsZero() {
			item.RecordedAt = rec.FiledAt.UTC().Format(time.RFC3339)
		}
		if view.Upstream != "" {
			item.UpstreamRef = upstreamwatch.UpstreamRef(view.Upstream, rec.Ref)
			item.UpstreamURL = upstreamwatch.UpstreamURL(view.Upstream, rec.Ref)
			item.DiffURL = upstreamwatch.DiffURL(view.Upstream, rec.Ref)
		}
		if forkOK && rec.IssueNumber > 0 {
			item.IssueURL = "https://github.com/" + forkOwner + "/" + forkRepo + "/issues/" + strconv.Itoa(rec.IssueNumber)
		}
		view.Recent = append(view.Recent, item)
	}
	return view
}

// upstreamCandidatesView projects one repo's candidates state. It is nil when
// the setting is off and the pass has never run; a repo with the setting on
// and no pass yet gets an empty view so "on but not run" is visible.
func upstreamCandidatesView(cfg *config.Config, key string, rc config.UpstreamWatchRepo, state upstreamwatch.State) *UpstreamWatchCandidates {
	sum, ran := state.CandidateSummary(key, upstreamWatchRecentLimit)
	if !rc.Candidates && !ran {
		return nil
	}
	view := &UpstreamWatchCandidates{Enabled: rc.Candidates, Label: config.UpstreamCandidateLabel}
	if !ran {
		return view
	}
	view.Since = formatUpstreamWatchTime(sum.Since)
	view.Cursor = formatUpstreamWatchTime(sum.Cursor)
	view.EnabledAt = formatUpstreamWatchTime(sum.EnabledAt)
	view.LastRunAt = formatUpstreamWatchTime(sum.LastRunAt)
	view.Backfilling = sum.Backfilling
	if len(sum.Counts) > 0 {
		view.Counts = make(map[string]int, len(sum.Counts))
		for status, n := range sum.Counts {
			view.Counts[string(status)] = n
		}
	}
	upstream := strings.TrimSpace(rc.Upstream)
	if rs := state[key]; rs != nil && rs.Upstream != "" {
		upstream = rs.Upstream
	}
	forkOwner, forkRepo, forkOK := upstreamWatchForkRepo(cfg, key)
	item := func(rec upstreamwatch.CandidateRecord) UpstreamCandidateItem {
		it := UpstreamCandidateItem{
			PR: rec.PR, PRURL: rec.URL, Title: rec.Title, Issue: rec.Issue,
			MergedAt: formatUpstreamWatchTime(rec.MergedAt),
			Status:   string(rec.Status), Reason: rec.Reason,
			Labeled: rec.Labeled, Backfill: rec.Backfill,
			UpstreamBranch: rec.Branch, UpstreamSHA: rec.UpstreamSHA,
			Files:     rec.Files,
			CheckedAt: formatUpstreamWatchTime(rec.CheckedAt),
		}
		if forkOK {
			base := "https://github.com/" + forkOwner + "/" + forkRepo
			if it.PRURL == "" {
				it.PRURL = base + "/pull/" + strconv.Itoa(rec.PR)
			}
			if rec.Issue > 0 {
				it.IssueURL = base + "/issues/" + strconv.Itoa(rec.Issue)
			}
		}
		if rec.UpstreamPR > 0 && upstream != "" {
			it.UpstreamPR = upstream + "#" + strconv.Itoa(rec.UpstreamPR)
			it.UpstreamPRURL = "https://github.com/" + upstream + "/pull/" + strconv.Itoa(rec.UpstreamPR)
		}
		return it
	}
	for _, rec := range sum.Open {
		view.Open = append(view.Open, item(rec))
	}
	for _, rec := range sum.Recent {
		view.Recent = append(view.Recent, item(rec))
	}
	return view
}

// formatUpstreamWatchTime renders t as RFC 3339 UTC, empty for the zero time.
func formatUpstreamWatchTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// upstreamWatchState maps a recorded ref status onto the divergence state the
// panel groups by. A ref that was filed has an open fork issue until the watch
// records it ported or dismissed, so "filed" reads as "surfaced".
func upstreamWatchState(status upstreamwatch.RefStatus) string {
	switch status {
	case upstreamwatch.StatusFiled:
		return "surfaced"
	case upstreamwatch.StatusPorted:
		return "ported"
	case upstreamwatch.StatusDismissed:
		return "dismissed"
	case upstreamwatch.StatusSkipped:
		return "skipped"
	default:
		return string(status)
	}
}

// upstreamWatchForkRepo resolves an upstream_watch.repos key to the fork's
// owner/repo the same way the eval-tick pass does: an org-qualified key is
// split, a bare one is qualified with project.org.
func upstreamWatchForkRepo(cfg *config.Config, key string) (owner, repo string, ok bool) {
	if strings.Contains(key, "/") {
		return upstreamwatch.SplitRepo(key)
	}
	org := strings.TrimSpace(cfg.Project.Org)
	key = strings.TrimSpace(key)
	if org == "" || key == "" {
		return "", "", false
	}
	return org, key, true
}
