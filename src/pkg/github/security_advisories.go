package github

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// The dashboard's security advisory count (hivecommons/hive#24076): how many
// repository security advisories each managed repo holds, by state, so a
// maintainer sees a waiting private report without opening GitHub. Only
// counts leave this file. Advisory objects (summary, description, GHSA id,
// credits, severity) are read to be counted and are never stored or
// returned, so the dashboard needs no auth path of its own: the details stay
// on GitHub behind GitHub's own permissions.

// securityAdvisoryTTL is how long one reading is served before GitHub is
// asked again. Reports arrive rarely, so a slow cadence keeps the cost to a
// few calls per repo per quarter hour.
const securityAdvisoryTTL = 15 * time.Minute

// securityAdvisoryFetchTimeout bounds one refresh of every repo.
const securityAdvisoryFetchTimeout = 30 * time.Second

// securityAdvisoryMaxPages bounds the listing per repo. A repo with more
// advisories than this reads as unknown rather than as an undercount.
const securityAdvisoryMaxPages = 10

// securityAdvisoryPerPage is the listing page size (GitHub's maximum); a var
// so a test can page a small fixture.
var securityAdvisoryPerPage = 100

// SecurityAdvisoryPermission is the GitHub App permission that lets an
// installation list every repository advisory.
const SecurityAdvisoryPermission = "repository_advisories"

// SecurityAdvisoryStates counts advisories by GitHub state. Open is the
// number a maintainer acts on: triage plus draft.
type SecurityAdvisoryStates struct {
	Open      int `json:"open"`
	Triage    int `json:"triage"`
	Draft     int `json:"draft"`
	Published int `json:"published"`
	Closed    int `json:"closed"`
}

func (s *SecurityAdvisoryStates) add(o SecurityAdvisoryStates) {
	s.Open += o.Open
	s.Triage += o.Triage
	s.Draft += o.Draft
	s.Published += o.Published
	s.Closed += o.Closed
}

// SecurityAdvisoryRepoCount is one repo's reading. When Known is false the
// counts are zero and Reason says why; a client shows "—", never 0.
type SecurityAdvisoryRepoCount struct {
	Repo   string `json:"repo"`
	Known  bool   `json:"known"`
	Reason string `json:"reason,omitempty"`
	SecurityAdvisoryStates
}

// SecurityAdvisoryCounts is GET /api/security-advisories. The totals are
// Known only when every repo is: one unreadable repo makes the total unknown
// rather than an undercount.
type SecurityAdvisoryCounts struct {
	Known  bool   `json:"known"`
	Reason string `json:"reason,omitempty"`
	SecurityAdvisoryStates
	// CheckedAt is when GitHub was last asked; zero before the first read.
	CheckedAt time.Time                   `json:"checked_at,omitzero"`
	Repos     []SecurityAdvisoryRepoCount `json:"repos"`
}

type securityAdvisoryCache struct {
	mu        sync.Mutex
	counts    SecurityAdvisoryCounts
	repoSet   string
	checkedAt time.Time
}

// SecurityAdvisoryCounts returns the per-state advisory counts of every
// configured repo, read from GitHub at most once per securityAdvisoryTTL.
// While the API budget is not normal it serves the last reading, or unknown
// when there is none yet.
func (c *Client) SecurityAdvisoryCounts(ctx context.Context, now time.Time) SecurityAdvisoryCounts {
	if c == nil || c.client == nil {
		return unknownSecurityAdvisoryCounts("the hive has no GitHub client")
	}
	repos := c.Repositories()
	repoSet := fmt.Sprint(repos)
	cache := &c.securityAdvisories
	cache.mu.Lock()
	defer cache.mu.Unlock()
	fresh := !cache.checkedAt.IsZero() && cache.repoSet == repoSet && now.Sub(cache.checkedAt) < securityAdvisoryTTL
	if fresh {
		return cache.counts.clone()
	}
	if mode, _ := c.APIBudgetMode(); mode != APIBudgetNormal {
		if !cache.checkedAt.IsZero() && cache.repoSet == repoSet {
			return cache.counts.clone()
		}
		return unknownSecurityAdvisoryCounts("the GitHub API budget is low, so the hive has not checked yet")
	}
	ctx, cancel := context.WithTimeout(WithRESTCaller(ctx, "hive:security_advisories"), securityAdvisoryFetchTimeout)
	defer cancel()
	counts := SecurityAdvisoryCounts{Known: true, Repos: make([]SecurityAdvisoryRepoCount, 0, len(repos)), CheckedAt: now}
	for _, repo := range repos {
		rc := c.securityAdvisoryRepoCount(ctx, repo)
		if !rc.Known {
			counts.Known = false
		} else {
			counts.add(rc.SecurityAdvisoryStates)
		}
		counts.Repos = append(counts.Repos, rc)
	}
	if len(repos) == 0 {
		counts.Known = false
		counts.Reason = "the hive manages no repositories"
	}
	if !counts.Known {
		counts.SecurityAdvisoryStates = SecurityAdvisoryStates{}
		if counts.Reason == "" {
			counts.Reason = "some repositories could not be counted"
		}
	}
	// A cut-short read (deadline) is not cached: the next request retries.
	if ctx.Err() == nil {
		cache.counts, cache.repoSet, cache.checkedAt = counts, repoSet, now
	}
	return counts.clone()
}

func (s SecurityAdvisoryCounts) clone() SecurityAdvisoryCounts {
	s.Repos = append([]SecurityAdvisoryRepoCount(nil), s.Repos...)
	if s.Repos == nil {
		s.Repos = []SecurityAdvisoryRepoCount{}
	}
	return s
}

func unknownSecurityAdvisoryCounts(reason string) SecurityAdvisoryCounts {
	return SecurityAdvisoryCounts{Reason: reason, Repos: []SecurityAdvisoryRepoCount{}}
}

// securityAdvisoryRepoCount checks the hive can see every advisory of repo,
// then counts them. GitHub answers a caller without full access with only the
// advisories it collaborates on, and no error, so a count is trusted only
// after the access check passes.
func (c *Client) securityAdvisoryRepoCount(ctx context.Context, repo string) SecurityAdvisoryRepoCount {
	owner, name := c.splitRepo(repo)
	out := SecurityAdvisoryRepoCount{Repo: owner + "/" + name}
	if reason := c.securityAdvisoryAccess(ctx, owner, name); reason != "" {
		out.Reason = reason
		return out
	}
	opts := &gh.ListRepositorySecurityAdvisoriesOptions{ListCursorOptions: gh.ListCursorOptions{PerPage: securityAdvisoryPerPage}}
	var states SecurityAdvisoryStates
	for page := 0; ; page++ {
		if page == securityAdvisoryMaxPages {
			out.Reason = fmt.Sprintf("more than %d advisories; the hive stopped counting", securityAdvisoryMaxPages*securityAdvisoryPerPage)
			return out
		}
		list, resp, err := c.client.SecurityAdvisories.ListRepositorySecurityAdvisories(ctx, owner, name, opts)
		if err != nil {
			out.Reason = "listing advisories failed: " + securityAdvisoryErrorText(err)
			return out
		}
		for _, a := range list {
			switch a.GetState() {
			case "triage":
				states.Triage++
			case "draft":
				states.Draft++
			case "published":
				states.Published++
			case "closed":
				states.Closed++
			}
		}
		if resp == nil || resp.After == "" {
			break
		}
		opts.After = resp.After
	}
	states.Open = states.Triage + states.Draft
	out.Known = true
	out.SecurityAdvisoryStates = states
	return out
}

// securityAdvisoryAccess returns "" when the hive's credential sees every
// advisory of owner/name, else why it may not. An App installation needs the
// repository_advisories permission; a token needs repository admin. (A
// security manager also sees every advisory, but GitHub does not report that
// role on the repository, so such a token reads as unknown: never an
// undercount.)
func (c *Client) securityAdvisoryAccess(ctx context.Context, owner, name string) string {
	if c.appAuth != nil {
		level, known := c.InstallationPermission(ctx, SecurityAdvisoryPermission)
		if !known {
			return "the hive could not read its GitHub App's permissions"
		}
		if level == "" {
			return "the hive's GitHub App lacks the repository_advisories: read permission"
		}
		return ""
	}
	r, _, err := c.client.Repositories.Get(ctx, owner, name)
	if err != nil {
		return "checking access failed: " + securityAdvisoryErrorText(err)
	}
	if !r.GetPermissions()["admin"] {
		return "the hive's token is not a repository admin, so GitHub would list only some advisories"
	}
	return ""
}

// securityAdvisoryErrorText names a failure without echoing a URL or body.
func securityAdvisoryErrorText(err error) string {
	var er *gh.ErrorResponse
	if errors.As(err, &er) && er.Response != nil {
		return fmt.Sprintf("GitHub answered HTTP %d", er.Response.StatusCode)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "GitHub did not answer in time"
	}
	return "the request to GitHub failed"
}
