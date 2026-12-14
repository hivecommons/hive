package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/fleetreport"
)

// App permission fleet report (hivecommons/hive#22485, step 4 of #22480).
//
// A heartbeat whose installation grant is below the desired-permissions
// manifest already gets permission_recheck (#22483). The same comparison
// also queues the gap here, and a background pass files ONE issue per
// (app slug, permission, manifest version) through the hub's existing
// issue-filing path (the self-report relay's fingerprint search, issue create
// and seen-log comment, with the hub App token minted for a registered hive).
// No new credential is involved.
//
// Dedupe holds across hives, repeat heartbeats and hub restarts:
//   - in memory, an installation already on the issue is never queued again
//     for that key, and the issue number is remembered;
//   - on GitHub, the fingerprint marker in the issue body is searched before
//     anything is created, open or closed, and a remembered issue's state is
//     read again before each write. A closed report is final for its key:
//     only a new manifest version files anew, even when a maintainer closes
//     it while the hub is running.
//
// A failed search never falls through to a create, since that is how a
// duplicate would be filed; the key is retried after permissionReportRetry.

// permissionReportRepoEnv overrides the repository reports are filed in.
const permissionReportRepoEnv = "HIVE_HUB_PERMISSIONS_REPORT_REPO"

const (
	// permissionReportInterval is how often queued gaps are published.
	permissionReportInterval = time.Minute
	// permissionReportRetry spaces attempts for a key whose last one failed.
	permissionReportRetry = 10 * time.Minute
	// permissionReportRunTimeout bounds one publishing pass.
	permissionReportRunTimeout = 2 * time.Minute
)

// permissionReportKey is the dedupe key of one fleet report.
type permissionReportKey struct {
	AppSlug         string
	Permission      string
	ManifestVersion int
}

// permissionReportPending is one installation waiting to be reported, with
// the hive whose heartbeat found it (a token candidate).
type permissionReportPending struct {
	install fleetreport.PermissionGapInstallation
	hiveID  string
}

type permissionReportEntry struct {
	req      fleetreport.PermissionGapRequirement
	issue    int
	closed   bool
	retryAt  time.Time
	recorded map[int64]bool
	pending  map[int64]permissionReportPending
}

// permissionReportState is the in-memory report ledger. Entries exist only
// for the manifest in force: a new manifest version drops the old ones.
type permissionReportState struct {
	mu      sync.Mutex
	entries map[permissionReportKey]*permissionReportEntry
}

// pruneLocked drops entries that do not belong to manifest m.
func (st *permissionReportState) pruneLocked(m *PermissionsManifest) {
	slug := strings.ToLower(m.AppSlug)
	for k := range st.entries {
		if k.AppSlug != slug || k.ManifestVersion != m.Version {
			delete(st.entries, k)
		}
	}
}

// notePermissionGaps queues the installation behind a heartbeat's recheck
// signal for every short permission that is not already on its report.
// account is the hive's org, which permissionRecheckFor has matched against
// the grant's account.
func (s *HubServer) notePermissionGaps(m *PermissionsManifest, rc *PermissionRecheck, hiveID, account string) {
	if m == nil || rc == nil || len(rc.Missing) == 0 {
		return
	}
	st := &s.permissionReports
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.entries == nil {
		st.entries = make(map[permissionReportKey]*permissionReportEntry)
	}
	st.pruneLocked(m)
	for _, gap := range rc.Missing {
		key := permissionReportKey{AppSlug: strings.ToLower(m.AppSlug), Permission: gap.Name, ManifestVersion: m.Version}
		e := st.entries[key]
		if e == nil {
			e = &permissionReportEntry{
				req:      permissionGapRequirement(m, gap),
				recorded: make(map[int64]bool),
				pending:  make(map[int64]permissionReportPending),
			}
			st.entries[key] = e
		}
		if e.closed || e.recorded[rc.InstallationID] {
			continue
		}
		e.pending[rc.InstallationID] = permissionReportPending{
			install: fleetreport.PermissionGapInstallation{Account: account, InstallationID: rc.InstallationID, Granted: gap.Granted},
			hiveID:  hiveID,
		}
	}
}

// permissionGapRequirement copies the manifest entry a gap refers to.
func permissionGapRequirement(m *PermissionsManifest, gap PermissionGap) fleetreport.PermissionGapRequirement {
	req := fleetreport.PermissionGapRequirement{AppSlug: m.AppSlug, ManifestVersion: m.Version, Permission: gap.Name, Level: gap.Required}
	for _, p := range m.Permissions {
		if p.Name == gap.Name {
			req.Feature, req.Rationale, req.Since, req.MinHiveVersion = p.Feature, p.Rationale, p.Since, p.MinHiveVersion
			break
		}
	}
	return req
}

// startPermissionReports publishes queued gaps every permissionReportInterval
// until ctx ends.
func (s *HubServer) startPermissionReports(ctx context.Context) {
	t := time.NewTicker(permissionReportInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			runCtx, cancel := context.WithTimeout(ctx, permissionReportRunTimeout)
			s.runPermissionReports(runCtx)
			cancel()
		}
	}
}

type permissionReportJob struct {
	key     permissionReportKey
	req     fleetreport.PermissionGapRequirement
	issue   int
	pending []permissionReportPending
}

type permissionReportResult struct {
	issue    int
	closed   bool
	recorded []int64
}

// runPermissionReports makes one publishing pass over the queued gaps.
func (s *HubServer) runPermissionReports(ctx context.Context) {
	now := time.Now()
	st := &s.permissionReports
	var jobs []permissionReportJob
	st.mu.Lock()
	if m := s.currentPermissionsManifest(); m != nil {
		st.pruneLocked(m)
	}
	for k, e := range st.entries {
		if e.closed || len(e.pending) == 0 || now.Before(e.retryAt) {
			continue
		}
		job := permissionReportJob{key: k, req: e.req, issue: e.issue}
		for _, p := range e.pending {
			job.pending = append(job.pending, p)
		}
		sort.Slice(job.pending, func(i, j int) bool {
			return job.pending[i].install.InstallationID < job.pending[j].install.InstallationID
		})
		jobs = append(jobs, job)
	}
	st.mu.Unlock()
	sort.Slice(jobs, func(i, j int) bool {
		if jobs[i].key.Permission != jobs[j].key.Permission {
			return jobs[i].key.Permission < jobs[j].key.Permission
		}
		return jobs[i].key.ManifestVersion < jobs[j].key.ManifestVersion
	})

	for _, job := range jobs {
		res, err := s.publishPermissionReport(ctx, job)
		st.mu.Lock()
		if e := st.entries[job.key]; e != nil {
			if res.issue > 0 {
				e.issue = res.issue
			}
			for _, id := range res.recorded {
				e.recorded[id] = true
				delete(e.pending, id)
			}
			if res.closed {
				e.closed = true
				clear(e.pending)
			}
			if err != nil {
				e.retryAt = now.Add(permissionReportRetry)
			}
		}
		st.mu.Unlock()
		if s.logger == nil {
			continue
		}
		switch {
		case err != nil:
			s.logger.Warn("permission fleet report failed; retrying later",
				"app_slug", job.key.AppSlug, "permission", job.key.Permission, "manifest_version", job.key.ManifestVersion,
				"retry_in", permissionReportRetry, "error", err)
		case res.closed:
			s.logger.Info("permission fleet report closed upstream; not filing again for this manifest version",
				"app_slug", job.key.AppSlug, "permission", job.key.Permission, "manifest_version", job.key.ManifestVersion, "issue", res.issue)
		default:
			s.logger.Info("permission fleet report published",
				"app_slug", job.key.AppSlug, "permission", job.key.Permission, "manifest_version", job.key.ManifestVersion,
				"issue", res.issue, "installations", len(res.recorded))
		}
	}
}

// publishPermissionReport files the report for job.key, or adds the pending
// installations to the existing one.
func (s *HubServer) publishPermissionReport(ctx context.Context, job permissionReportJob) (permissionReportResult, error) {
	var res permissionReportResult
	owner, repo := s.permissionReportRepo()
	token, botLogin := s.permissionReportToken(ctx, owner, job.pending)
	if token == "" {
		return res, errors.New("no hub GitHub App token could be minted for the report")
	}
	client := hubFeedbackAuthoringHTTPClient()
	fp := fleetreport.PermissionGapFingerprint(job.key.AppSlug, job.key.Permission, job.key.ManifestVersion)
	now := time.Now()

	issue := job.issue
	if issue > 0 {
		// The cached number skips the search, so read the state directly:
		// a report closed since the last pass must not be written to.
		st, err := fetchHubFeedbackIssueStatus(ctx, client, feedbackGitHubAPIBase, token, owner, repo, issue)
		if err != nil {
			return res, fmt.Errorf("issue #%d state: %w", issue, err)
		}
		if st.State == "closed" {
			res.issue, res.closed = issue, true
			return res, nil
		}
	} else {
		existing, err := findSelfReportIssueByFingerprintAnyState(ctx, client, feedbackGitHubAPIBase, token, owner, repo, fp)
		if err != nil {
			return res, fmt.Errorf("fingerprint search: %w", err)
		}
		if existing.Number > 0 && existing.Closed {
			res.issue, res.closed = existing.Number, true
			return res, nil
		}
		if existing.Number == 0 {
			installs := make([]fleetreport.PermissionGapInstallation, 0, len(job.pending))
			for _, p := range job.pending {
				installs = append(installs, p.install)
			}
			title, body := fleetreport.BuildPermissionGapReport(job.req, installs, now)
			labels := []string{fleetreport.LabelFleetReport, fleetreport.LabelNeedsTriage}
			created, status, err := postHubGitHubIssue(ctx, client, feedbackGitHubAPIBase, token, owner, repo, title, body, labels)
			if err != nil && status == http.StatusUnprocessableEntity {
				// A report repo without these labels: file it unlabelled
				// rather than lose the report.
				created, _, err = postHubGitHubIssue(ctx, client, feedbackGitHubAPIBase, token, owner, repo, title, body, nil)
			}
			if err != nil {
				return res, fmt.Errorf("create issue: %w", err)
			}
			res.issue = created.Number
			for _, p := range job.pending {
				res.recorded = append(res.recorded, p.install.InstallationID)
			}
			return res, nil
		}
		issue = existing.Number
	}
	res.issue = issue
	for _, p := range job.pending {
		sighting := fleetreport.PermissionGapSighting(fp, p.install, now)
		if err := upsertHubSelfReportSeenLog(ctx, client, feedbackGitHubAPIBase, token, owner, repo, issue, botLogin, sighting); err != nil {
			return res, fmt.Errorf("seen log on #%d: %w", issue, err)
		}
		res.recorded = append(res.recorded, p.install.InstallationID)
	}
	return res, nil
}

// permissionReportRepo is the repository reports are filed in:
// HIVE_HUB_PERMISSIONS_REPORT_REPO when it names a valid owner/repo,
// otherwise the self-report relay's default.
func (s *HubServer) permissionReportRepo() (string, string) {
	if v := strings.TrimSpace(os.Getenv(permissionReportRepoEnv)); v != "" {
		owner, repo, err := splitHubRepo(v)
		if err == nil {
			return owner, repo
		}
		if s.logger != nil {
			s.logger.Warn("ignoring invalid permission report repo", "env", permissionReportRepoEnv, "error", err)
		}
	}
	owner, repo, _ := splitHubRepo(selfReportDefaultRepo)
	return owner, repo
}

// permissionReportToken mints the hub App token the report is filed with,
// through the same per-hive mint the self-report relay uses. A registered
// hive of the report repo's own org goes first: its installation covers that
// repo, while the short installation may be the one lacking issues write.
// The hives that found the gap are the fallback.
func (s *HubServer) permissionReportToken(ctx context.Context, owner string, pending []permissionReportPending) (string, string) {
	var candidates []string
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			candidates = append(candidates, id)
		}
	}
	s.mu.RLock()
	for _, h := range s.registry.Hives {
		if strings.EqualFold(h.Org, owner) && h.GitHubAppID != 0 && h.GitHubInstallationID != 0 {
			add(h.ID)
			break
		}
	}
	s.mu.RUnlock()
	for _, p := range pending {
		add(p.hiveID)
	}
	for _, id := range candidates {
		if token, bot := mintHubFeedbackAppToken(ctx, s, id); token != "" {
			return token, bot
		}
	}
	return "", ""
}
