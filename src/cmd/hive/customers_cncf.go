package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/colony/devstats"
	"github.com/hivecommons/colony/fetch"

	"github.com/hivecommons/hive/pkg/config"
)

// CNCF-project detection decides the devstats enrichment default
// (customers.enrichment.devstats.enabled unset): on when at least one of the
// hive's managed repos belongs to a CNCF project, off otherwise. The answer
// comes from the public CNCF devstats repository list, the same API the
// colony devstats provider uses: one request for the whole project and repo
// list, which carries nothing about any person. Detection fails closed: until
// it succeeds the default is off. See src/docs/customers-enrichment.md.

const (
	// customersCNCFRefresh is how long a detection result is reused before
	// the devstats repo list is fetched again.
	customersCNCFRefresh = 24 * time.Hour
	// customersCNCFRetry is how soon a failed detection is retried.
	customersCNCFRetry = time.Hour
	// customersCNCFMaxStale is how long a successful result for the same
	// managed repos is kept when a refresh fails, so a short devstats outage
	// does not switch devstats off and delete stored activity. Past it, a
	// failure fails closed.
	customersCNCFMaxStale = 3 * customersCNCFRefresh

	// devstatsReposAPI is the devstats API that lists every repo with its
	// repository group (CNCF project).
	devstatsReposAPI = "Repos"
	// devstatsAllProjectsDB is the All CNCF database.
	devstatsAllProjectsDB = "all"
	// devstatsAllRepoGroups asks for the repos of every repository group.
	devstatsAllRepoGroups = "All"
)

// devstatsNonProjectGroups are devstats repository groups that are not a
// CNCF project: unassigned repos and the foundation's own repos.
var devstatsNonProjectGroups = map[string]bool{
	"not specified": true,
	"cncf":          true,
	"cncf toc":      true,
}

// isCNCFProjectGroup reports whether a devstats repository group names a
// CNCF project.
func isCNCFProjectGroup(group string) bool {
	g := strings.ToLower(strings.TrimSpace(group))
	return g != "" && !devstatsNonProjectGroups[g]
}

// devstatsReposRequest is the devstats API request body.
type devstatsReposRequest struct {
	API     string               `json:"api"`
	Payload devstatsReposPayload `json:"payload"`
}

type devstatsReposPayload struct {
	Project         string   `json:"project"`
	RepositoryGroup []string `json:"repository_group"`
}

// devstatsReposResponse pairs repos[i] with repo_groups[i].
type devstatsReposResponse struct {
	RepoGroups []string `json:"repo_groups"`
	Repos      []string `json:"repos"`
	Error      string   `json:"error"`
}

// errDevstatsRepos marks a devstats repo list that could not be used.
var errDevstatsRepos = errors.New("devstats repo list unusable")

// fetchDevstatsRepos downloads the public devstats repo list and returns it
// as lower-cased "owner/repo" to repository group.
func fetchDevstatsRepos(ctx context.Context) (map[string]string, error) {
	client := fetch.New(fetch.Options{})
	var out devstatsReposResponse
	req := devstatsReposRequest{API: devstatsReposAPI, Payload: devstatsReposPayload{
		Project: devstatsAllProjectsDB, RepositoryGroup: []string{devstatsAllRepoGroups}}}
	if err := client.PostJSON(ctx, devstats.DefaultBaseURL, nil, req, &out); err != nil {
		return nil, err
	}
	return parseDevstatsRepos(out)
}

// parseDevstatsRepos checks a devstats Repos answer and indexes it.
func parseDevstatsRepos(out devstatsReposResponse) (map[string]string, error) {
	if out.Error != "" {
		return nil, fmt.Errorf("%w: %s", errDevstatsRepos, out.Error)
	}
	if len(out.Repos) == 0 || len(out.Repos) != len(out.RepoGroups) {
		return nil, fmt.Errorf("%w: %d repos, %d groups", errDevstatsRepos, len(out.Repos), len(out.RepoGroups))
	}
	m := make(map[string]string, len(out.Repos))
	for i, r := range out.Repos {
		if key := strings.ToLower(strings.TrimSpace(r)); key != "" {
			m[key] = strings.TrimSpace(out.RepoGroups[i])
		}
	}
	return m, nil
}

// repoOwner is the owner part of "owner/repo".
func repoOwner(slug string) string {
	owner, _, _ := strings.Cut(slug, "/")
	return owner
}

// matchCNCFProject returns the CNCF project and the managed repo that belongs
// to it, or "" for both. An exact repo match wins; otherwise a managed repo
// whose owner's devstats repos all belong to a single CNCF project matches
// that project (a new repo devstats has not listed yet). Managed repos are
// tried in order, so the answer is deterministic.
func matchCNCFProject(managed []string, repos map[string]string) (project, repo string) {
	for _, slug := range managed {
		if g, ok := repos[strings.ToLower(slug)]; ok && isCNCFProjectGroup(g) {
			return g, slug
		}
	}
	owners := map[string]string{}
	for r, g := range repos {
		if !isCNCFProjectGroup(g) {
			continue
		}
		o := repoOwner(r)
		if prev, seen := owners[o]; !seen {
			owners[o] = g
		} else if prev != g {
			owners[o] = ""
		}
	}
	for _, slug := range managed {
		if g := owners[strings.ToLower(repoOwner(slug))]; g != "" {
			return g, slug
		}
	}
	return "", ""
}

// cncfDetector caches CNCF-project detection for the enrichment sweep and
// publishes the result through config.SetCustomersCNCFProject.
type cncfDetector struct {
	mu sync.Mutex
	// fetch returns the devstats repo index; tests replace it.
	fetch func(ctx context.Context) (map[string]string, error)
	// key is the managed repo set the last result was computed for.
	key string
	// next is when the result is due for a refresh.
	next time.Time
	// last is the last published result; lastGood the last successful one.
	last, lastGood config.CustomersCNCFProjectStatus
	// failing is true while fetches fail, so a failure is logged once.
	failing bool
}

func newCNCFDetector() *cncfDetector {
	return &cncfDetector{fetch: fetchDevstatsRepos}
}

// managedRepoKey is a stable key for a set of managed repos.
func managedRepoKey(managed []string) string {
	keys := make([]string, len(managed))
	for i, m := range managed {
		keys[i] = strings.ToLower(m)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// detect refreshes the detection when it is due or the managed repos
// changed. It runs only while enrichment is on and the devstats switch is
// unset, since only then does the result decide anything.
func (d *cncfDetector) detect(ctx context.Context, cfg *config.Config, now time.Time, logger *slog.Logger) {
	if d == nil || !cfg.CustomersEnrichmentEnabled() || !cfg.CustomersEnrichmentDevstatsDefaultApplies() {
		return
	}
	managed := cfg.ManagedRepoSlugs()
	key := managedRepoKey(managed)
	d.mu.Lock()
	defer d.mu.Unlock()
	if key == d.key && now.Before(d.next) {
		return
	}
	st := config.CustomersCNCFProjectStatus{State: config.CNCFProjectNone, CheckedAt: now}
	d.next = now.Add(customersCNCFRefresh)
	var fetchErr error
	if len(managed) > 0 {
		repos, err := d.fetch(ctx)
		switch {
		case err != nil:
			fetchErr = err
			d.next = now.Add(customersCNCFRetry)
			if key == d.key && d.lastGood.State != config.CNCFProjectPending && now.Sub(d.lastGood.CheckedAt) < customersCNCFMaxStale {
				// Keep the recent answer for the same repos through a
				// short outage.
				st = d.lastGood
			} else {
				st.State = config.CNCFProjectUnavailable
			}
		default:
			if project, repo := matchCNCFProject(managed, repos); project != "" {
				st.State, st.Project, st.Repo = config.CNCFProjectDetected, project, repo
			}
		}
	}
	if fetchErr == nil {
		d.lastGood = st
	}
	d.key = key
	changed := st.State != d.last.State || st.Project != d.last.Project || st.Repo != d.last.Repo
	d.last = st
	config.SetCustomersCNCFProject(st)
	failedNow := fetchErr != nil && !d.failing
	d.failing = fetchErr != nil
	if logger == nil {
		return
	}
	if failedNow {
		logger.Warn("[customers] CNCF project detection failed", "error", fetchErr, "devstats_default_on", st.Detected())
	}
	if !changed {
		return
	}
	switch st.State {
	case config.CNCFProjectDetected:
		logger.Info("[customers] CNCF project detected; devstats enrichment defaults on", "project", st.Project, "repo", st.Repo)
	case config.CNCFProjectNone:
		logger.Info("[customers] no CNCF project repos; devstats enrichment defaults off", "repos", len(managed))
	case config.CNCFProjectUnavailable:
		logger.Info("[customers] CNCF project unknown; devstats enrichment defaults off")
	}
}
