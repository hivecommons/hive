package github

import (
	"context"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// ORG-WIDE JOBS READING (hivecommons/hive#22936).
//
// A GitHub-hosted runner cap is a per-org cap on concurrent JOBS, shared by
// every repository of the org. The per-repo probe (ProbeCIPressure) counts
// queued and in-progress RUNS on the hive's own repositories only, so a hive
// whose repos show three queued runs can sit behind an org-wide queue of
// hundreds of jobs and still grade itself normal. This probe reads the jobs
// across the org with a bounded, cached number of calls. It runs only under
// governor.ci_pressure.scope org with a jobs threshold set.

// CIPressureOrgJobs is one org-wide jobs reading.
type CIPressureOrgJobs struct {
	// RunningJobs / QueuedJobs are the org's in-progress and queued jobs.
	// Lower bounds when Truncated: an in-progress run whose jobs were not
	// listed counts as one running job, and a queued run as one queued job.
	RunningJobs int
	QueuedJobs  int
	// ReposScanned is how many repositories were read; Truncated is true
	// when a repository or run-expansion cap cut the reading short.
	ReposScanned int
	Truncated    bool
	ObservedAt   time.Time
}

const (
	// CIPressureOrgJobsTTL is how long one org-wide reading is reused.
	CIPressureOrgJobsTTL = 5 * time.Minute
	// ciPressureOrgRepoListTTL is how long the org's repository list is reused.
	ciPressureOrgRepoListTTL = time.Hour
	// CIPressureOrgJobsMaxRepos caps the repositories one reading scans (the
	// hive's active repos first, then the org's most recently pushed).
	CIPressureOrgJobsMaxRepos = 25
	// CIPressureOrgJobsMaxRunExpansions caps the in-progress runs whose jobs
	// one reading lists.
	CIPressureOrgJobsMaxRunExpansions = 25
)

// CIPressureOrgJobsMaxCalls is the worst-case API calls of one uncached
// reading: one repository-list page, two run lists per repository and one
// jobs list per expanded run.
const CIPressureOrgJobsMaxCalls = 1 + 2*CIPressureOrgJobsMaxRepos + CIPressureOrgJobsMaxRunExpansions

var ciPressureOrgJobsCache = struct {
	sync.Mutex
	org       string
	reading   CIPressureOrgJobs
	repos     []string
	reposAt   time.Time
	hasRecent bool
}{}

// ProbeCIPressureOrgJobs returns the org-wide jobs reading, from the cache
// when it is younger than CIPressureOrgJobsTTL. active names the hive's own
// repositories (bare or owner/name); they are always scanned first. A failed
// reading falls back to a cached one up to twice the TTL old.
func (c *Client) ProbeCIPressureOrgJobs(ctx context.Context, active []string, now time.Time) (CIPressureOrgJobs, error) {
	cache := &ciPressureOrgJobsCache
	cache.Lock()
	defer cache.Unlock()
	if cache.org != c.org {
		cache.org, cache.hasRecent, cache.repos, cache.reposAt = c.org, false, nil, time.Time{}
	}
	if cache.hasRecent && now.Sub(cache.reading.ObservedAt) < CIPressureOrgJobsTTL {
		return cache.reading, nil
	}
	if cache.repos == nil || now.Sub(cache.reposAt) >= ciPressureOrgRepoListTTL {
		repos, err := c.listOrgReposByPush(ctx)
		if err == nil {
			cache.repos, cache.reposAt = repos, now
		} else if cache.repos == nil {
			return c.staleOrgJobs(now, err)
		}
	}
	repos, truncated := orgJobsScanOrder(active, cache.repos, CIPressureOrgJobsMaxRepos)
	reading, err := c.readOrgJobs(ctx, repos)
	if err != nil {
		return c.staleOrgJobs(now, err)
	}
	reading.Truncated = reading.Truncated || truncated
	reading.ObservedAt = now
	cache.reading, cache.hasRecent = reading, true
	return reading, nil
}

// staleOrgJobs is the fallback of a failed reading; the cache lock is held.
func (c *Client) staleOrgJobs(now time.Time, err error) (CIPressureOrgJobs, error) {
	cache := &ciPressureOrgJobsCache
	if cache.hasRecent && now.Sub(cache.reading.ObservedAt) < 2*CIPressureOrgJobsTTL {
		return cache.reading, nil
	}
	return CIPressureOrgJobs{}, err
}

// listOrgReposByPush reads one page of the org's unarchived repositories,
// most recently pushed first.
func (c *Client) listOrgReposByPush(ctx context.Context) ([]string, error) {
	page, _, err := c.client.Repositories.ListByOrg(ctx, c.org, &gh.RepositoryListByOrgOptions{
		Sort: "pushed", Direction: "desc", ListOptions: gh.ListOptions{PerPage: 100},
	})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(page))
	for _, r := range page {
		if r.GetArchived() || r.GetName() == "" {
			continue
		}
		out = append(out, r.GetName())
	}
	return out, nil
}

// orgJobsScanOrder is the bare repository names one reading scans: active
// first, then the org's list, deduplicated and capped at limit. truncated is
// true when the cap left a repository out.
func orgJobsScanOrder(active, org []string, limit int) (repos []string, truncated bool) {
	seen := map[string]bool{}
	add := func(name string) {
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		name = strings.TrimSpace(name)
		key := strings.ToLower(name)
		if name == "" || seen[key] {
			return
		}
		seen[key] = true
		if len(repos) >= limit {
			truncated = true
			return
		}
		repos = append(repos, name)
	}
	for _, r := range active {
		add(r)
	}
	for _, r := range org {
		add(r)
	}
	return repos, truncated
}

// readOrgJobs reads the queued and in-progress runs of each repository and
// lists the jobs of up to CIPressureOrgJobsMaxRunExpansions in-progress runs.
// A repository whose runs cannot be read is skipped; only a reading that
// could read none fails.
func (c *Client) readOrgJobs(ctx context.Context, repos []string) (CIPressureOrgJobs, error) {
	var out CIPressureOrgJobs
	var firstErr error
	expansions := 0
	for _, repo := range repos {
		queued, _, err := c.client.Actions.ListRepositoryWorkflowRuns(ctx, c.org, repo, &gh.ListWorkflowRunsOptions{
			Status: "queued", ListOptions: gh.ListOptions{PerPage: 1},
		})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		running, _, err := c.client.Actions.ListRepositoryWorkflowRuns(ctx, c.org, repo, &gh.ListWorkflowRunsOptions{
			Status: "in_progress", ListOptions: gh.ListOptions{PerPage: 100},
		})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		out.ReposScanned++
		// A queued run has not started a job yet: one queued job at least.
		out.QueuedJobs += queued.GetTotalCount()
		if running.GetTotalCount() > len(running.WorkflowRuns) {
			out.Truncated = true
			out.RunningJobs += running.GetTotalCount() - len(running.WorkflowRuns)
		}
		for _, run := range running.WorkflowRuns {
			if expansions >= CIPressureOrgJobsMaxRunExpansions {
				out.Truncated = true
				out.RunningJobs++
				continue
			}
			expansions++
			jobs, _, err := c.client.Actions.ListWorkflowJobs(ctx, c.org, repo, run.GetID(), &gh.ListWorkflowJobsOptions{
				Filter: "latest", ListOptions: gh.ListOptions{PerPage: 100},
			})
			if err != nil {
				out.Truncated = true
				out.RunningJobs++
				continue
			}
			r, q := countRunJobs(jobs.Jobs)
			out.RunningJobs += r
			out.QueuedJobs += q
		}
	}
	if out.ReposScanned == 0 && firstErr != nil {
		return out, firstErr
	}
	return out, nil
}

// countRunJobs counts one run's in-progress and waiting jobs.
func countRunJobs(jobs []*gh.WorkflowJob) (running, queued int) {
	for _, j := range jobs {
		switch j.GetStatus() {
		case "in_progress":
			running++
		case "queued", "waiting", "pending", "requested":
			queued++
		}
	}
	return running, queued
}
