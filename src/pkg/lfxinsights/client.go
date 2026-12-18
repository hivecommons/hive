// Package lfxinsights is a small read-only client for the LFX Insights API
// (https://api.insights.linuxfoundation.org), used by the hub's Colony
// affiliation refresh (hivecommons/hive#20878).
//
// The API authenticates every request with a personal access token sent as
// "Authorization: Bearer <token>". The client keeps that token out of every
// error and log line it produces, follows no redirects (so the token is never
// replayed to another host), bounds each request with a timeout, spends at
// most HourlyLimit requests an hour, backs off after a 429 (honouring
// Retry-After) and after a 401 or 403, and caches answers for CacheTTL.
//
// What the API offers today is project, collection and organization
// centric: contributor leaderboards whose entries carry verified GitHub
// handles, and organization profiles. There is no route that takes a GitHub
// login yet (linuxfoundation/insights#2573). ContributorByGitHubLogin is the
// seam for that route: it reports ErrNoLoginRoute until the route exists, and
// callers fall back to matching a login against project leaderboards,
// locally, so no login is ever sent. Likewise there is no route that maps a
// repository to its project: ListProjects reads the project listing, with
// each project's repository URLs, for the caller to match locally.
package lfxinsights

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultBaseURL is the public LFX Insights API.
	DefaultBaseURL = "https://api.insights.linuxfoundation.org"
	// APIVersion is the route prefix the client calls. The /v1 routes are
	// not populated yet; every documented route is under /v1-alpha.
	APIVersion = "v1-alpha"

	// DefaultTimeout bounds one HTTP request.
	DefaultTimeout = 20 * time.Second
	// DefaultHourlyLimit is how many requests the client makes in one hour.
	DefaultHourlyLimit = 200
	// DefaultCacheTTL is how long an answer (or a not-found) is reused.
	DefaultCacheTTL = 24 * time.Hour
	// DefaultMaxPages bounds the pages read from one leaderboard.
	DefaultMaxPages = 10
	// MaxPageSize is the largest pageSize the API accepts.
	MaxPageSize = 200
	// ListPageSize is the pageSize of the project listing. Each project
	// carries its repository URLs, so a page is kept well under the
	// response size bound.
	ListPageSize = 100
	// DefaultListMaxPages bounds the pages read from the project listing.
	DefaultListMaxPages = 100
	// DefaultRateLimitBackoff is the pause after a 429 without a usable
	// Retry-After.
	DefaultRateLimitBackoff = 5 * time.Minute
	// MaxRateLimitBackoff caps the pause a Retry-After can ask for.
	MaxRateLimitBackoff = time.Hour
	// DefaultAuthBackoff is the pause after a 401 or 403, so a revoked or
	// expired token is not retried on every refresh.
	DefaultAuthBackoff = 30 * time.Minute

	// rateWindow is the window HourlyLimit counts over.
	rateWindow = time.Hour
	// maxResponseBytes bounds one response body.
	maxResponseBytes = 4 << 20
	// maxErrorBodyBytes bounds the error body drained before closing.
	maxErrorBodyBytes = 4 << 10
	// maxSlugLen bounds a project or organization slug.
	maxSlugLen = 200
	// maxCacheEntries bounds the answer cache.
	maxCacheEntries = 2000
	// userAgent is generic: it names no hive, hub or user.
	userAgent = "colony-lfx-insights"
	// redacted replaces the token should it ever appear in an error.
	redacted = "[redacted]"
)

var (
	// ErrNoToken: the client was built without a token, so it makes no
	// request.
	ErrNoToken = errors.New("lfx insights: no API token configured")
	// ErrUnauthorized: the API refused the token (401 or 403). The client
	// stops asking until the auth backoff has passed.
	ErrUnauthorized = errors.New("lfx insights: API token refused")
	// ErrRateLimited: the API answered 429, or the client is still inside
	// the pause that followed one.
	ErrRateLimited = errors.New("lfx insights: rate limited")
	// ErrBudgetSpent: the client's own hourly request budget is spent.
	ErrBudgetSpent = errors.New("lfx insights: hourly request budget spent")
	// ErrNotFound: the API answered 404.
	ErrNotFound = errors.New("lfx insights: not found")
	// ErrNoLoginRoute: the API has no per-GitHub-login contributor route
	// yet (linuxfoundation/insights#2573).
	ErrNoLoginRoute = errors.New("lfx insights: no per-login contributor route")
	// ErrInvalidSlug: a slug was empty or too long.
	ErrInvalidSlug = errors.New("lfx insights: invalid slug")
)

// StatusError is an unexpected HTTP status. It names the route, never the
// token or a query string. (A transport error wraps the request URL, which
// holds only the route, pageSize and an opaque cursor, never the token.)
type StatusError struct {
	Status int
	Route  string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("lfx insights: GET %s: HTTP %d", e.Route, e.Status)
}

// Options configures a Client. Zero values take the defaults above.
type Options struct {
	BaseURL     string
	Token       string
	HTTPClient  *http.Client
	Timeout     time.Duration
	HourlyLimit int
	CacheTTL    time.Duration
	MaxPages    int
	PageSize    int
	AuthBackoff time.Duration
	// Now is the clock; tests replace it.
	Now func() time.Time
}

// Contributor is one entry of a contributor leaderboard.
type Contributor struct {
	Name          string   `json:"name"`
	Contributions int      `json:"contributions"`
	Roles         []string `json:"roles"`
	GitHubHandles []string `json:"githubHandles"`
}

// Organization is an organization profile. Nullable API fields arrive as "".
type Organization struct {
	Slug       string `json:"slug"`
	Name       string `json:"name"`
	Website    string `json:"website"`
	Domain     string `json:"domain"`
	Membership string `json:"membership"`
}

type page[T any] struct {
	Data       []T     `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

type cacheEntry struct {
	value any
	err   error
	until time.Time
}

// Client is safe for concurrent use.
type Client struct {
	base        string
	token       string
	http        *http.Client
	timeout     time.Duration
	hourlyLimit int
	cacheTTL    time.Duration
	maxPages    int
	pageSize    int
	authBackoff time.Duration
	now         func() time.Time

	mu           sync.Mutex
	spent        []time.Time
	blockedUntil time.Time
	blockedErr   error
	cache        map[string]cacheEntry
	// inflight shares one fetch of a key among concurrent callers, so many
	// refreshes on a cold cache read a leaderboard once.
	inflight map[string]*call
}

// call is one fetch in flight; done closes when val and err are set.
type call struct {
	done chan struct{}
	val  any
	err  error
}

// New builds a Client. A token is required for any request; without one
// every call reports ErrNoToken.
func New(o Options) *Client {
	c := &Client{
		base:        strings.TrimRight(strings.TrimSpace(o.BaseURL), "/"),
		token:       strings.TrimSpace(o.Token),
		timeout:     o.Timeout,
		hourlyLimit: o.HourlyLimit,
		cacheTTL:    o.CacheTTL,
		maxPages:    o.MaxPages,
		pageSize:    o.PageSize,
		authBackoff: o.AuthBackoff,
		now:         o.Now,
		cache:       make(map[string]cacheEntry),
		inflight:    make(map[string]*call),
	}
	if c.base == "" {
		c.base = DefaultBaseURL
	}
	if c.timeout <= 0 {
		c.timeout = DefaultTimeout
	}
	if c.hourlyLimit <= 0 {
		c.hourlyLimit = DefaultHourlyLimit
	}
	if c.cacheTTL <= 0 {
		c.cacheTTL = DefaultCacheTTL
	}
	if c.maxPages <= 0 {
		c.maxPages = DefaultMaxPages
	}
	if c.pageSize <= 0 || c.pageSize > MaxPageSize {
		c.pageSize = MaxPageSize
	}
	if c.authBackoff <= 0 {
		c.authBackoff = DefaultAuthBackoff
	}
	if c.now == nil {
		c.now = time.Now
	}
	base := o.HTTPClient
	if base == nil {
		base = &http.Client{}
	}
	// A copy, so the caller's client keeps its own redirect policy. The
	// token is never replayed to a redirect target.
	hc := *base
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.http = &hc
	return c
}

// ContributorByGitHubLogin is the seam for a per-login contributor route.
// The API has none yet (linuxfoundation/insights#2573), so it always reports
// ErrNoLoginRoute and sends nothing. Callers fall back to
// ProjectContributors and FindContributor.
func (c *Client) ContributorByGitHubLogin(context.Context, string) (Contributor, error) {
	return Contributor{}, ErrNoLoginRoute
}

// ProjectContributors reads a project's contributor leaderboard, all time,
// following nextCursor for up to MaxPages pages. An unknown project is an
// empty list, as the API answers it.
func (c *Client) ProjectContributors(ctx context.Context, projectSlug string) ([]Contributor, error) {
	slug, err := checkSlug(projectSlug)
	if err != nil {
		return nil, err
	}
	v, err := c.shared(ctx, "project-contributors:"+slug, func() (any, error) {
		return c.fetchProjectContributors(ctx, slug)
	})
	out, _ := v.([]Contributor)
	return out, err
}

func (c *Client) fetchProjectContributors(ctx context.Context, slug string) ([]Contributor, error) {
	key := "project-contributors:" + slug
	route := "/" + APIVersion + "/projects/" + url.PathEscape(slug) + "/contributors/contributor-leaderboard"
	var out []Contributor
	cursor := ""
	for i := 0; i < c.maxPages; i++ {
		q := url.Values{}
		q.Set("pageSize", strconv.Itoa(c.pageSize))
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var p page[Contributor]
		if err := c.get(ctx, route, q, &p); err != nil {
			return nil, err
		}
		out = append(out, p.Data...)
		if p.NextCursor == nil || *p.NextCursor == "" {
			break
		}
		cursor = *p.NextCursor
	}
	c.store(key, out, nil)
	return out, nil
}

// Organization reads an organization profile by its LFX Insights slug. An
// unknown organization is ErrNotFound, and that answer is cached too.
func (c *Client) Organization(ctx context.Context, orgSlug string) (Organization, error) {
	slug, err := checkSlug(orgSlug)
	if err != nil {
		return Organization{}, err
	}
	v, err := c.shared(ctx, "organization:"+slug, func() (any, error) {
		return c.fetchOrganization(ctx, slug)
	})
	out, _ := v.(Organization)
	return out, err
}

func (c *Client) fetchOrganization(ctx context.Context, slug string) (Organization, error) {
	key := "organization:" + slug
	var out Organization
	err := c.get(ctx, "/"+APIVersion+"/organizations/"+url.PathEscape(slug), nil, &out)
	switch {
	case errors.Is(err, ErrNotFound):
		c.store(key, Organization{}, ErrNotFound)
		return Organization{}, ErrNotFound
	case err != nil:
		return Organization{}, err
	}
	c.store(key, out, nil)
	return out, nil
}

// ProjectRepositories is one project of the project listing with the URLs of
// its repositories, the part the hub needs to map a repo to its project.
type ProjectRepositories struct {
	Slug         string              `json:"slug"`
	Name         string              `json:"name"`
	Repositories []ProjectRepository `json:"repositories"`
}

// ProjectRepository is one repository of a project.
type ProjectRepository struct {
	URL string `json:"url"`
}

// ListProjects reads the project listing (GET /v1-alpha/projects), each
// project with its repository URLs, following nextCursor for up to maxPages
// pages of ListPageSize. Pages are read one after another, each one spending
// a request from the hourly budget. The API has no route that maps one
// repository to its project, so callers match repository URLs against this
// listing locally: nothing about the caller's repositories is sent.
//
// The answer is not cached here; the caller owns its refresh period.
// truncated reports that maxPages ran out while the API had more pages. Any
// failed page fails the whole listing, so a caller never mistakes half a
// listing for the full one.
func (c *Client) ListProjects(ctx context.Context, maxPages int) (projects []ProjectRepositories, truncated bool, err error) {
	if maxPages <= 0 {
		maxPages = DefaultListMaxPages
	}
	chunk, err := c.ListProjectsFrom(ctx, "", maxPages)
	if err != nil {
		return nil, false, err
	}
	return chunk.Projects, chunk.NextCursor != "", nil
}

// ProjectListChunk is a run of pages of the project listing.
type ProjectListChunk struct {
	// Projects are the projects of the pages read.
	Projects []ProjectRepositories
	// NextCursor is where the listing continues: the cursor of the first
	// page not read. Empty when the listing is done.
	NextCursor string
	// Pages is the number of pages read, each one request.
	Pages int
}

// ListProjectsFrom reads up to maxPages pages of the project listing,
// starting at cursor ("" for the first page). It lets a caller walk a
// listing larger than one hour's budget across several calls: pass the
// returned NextCursor back to continue. The API's cursor is a row offset
// that stays valid from one call to the next.
//
// On a failed page the chunk still holds the pages read before it, and
// NextCursor is the failed page's cursor, so the caller can keep that
// progress and retry from there.
func (c *Client) ListProjectsFrom(ctx context.Context, cursor string, maxPages int) (ProjectListChunk, error) {
	route := "/" + APIVersion + "/projects"
	chunk := ProjectListChunk{NextCursor: cursor}
	for chunk.Pages < maxPages {
		q := url.Values{}
		q.Set("pageSize", strconv.Itoa(ListPageSize))
		if chunk.NextCursor != "" {
			q.Set("cursor", chunk.NextCursor)
		}
		var p page[ProjectRepositories]
		if err := c.get(ctx, route, q, &p); err != nil {
			return chunk, err
		}
		chunk.Pages++
		chunk.Projects = append(chunk.Projects, p.Data...)
		if p.NextCursor == nil || *p.NextCursor == "" {
			chunk.NextCursor = ""
			return chunk, nil
		}
		chunk.NextCursor = *p.NextCursor
	}
	return chunk, nil
}

// FindContributor returns the entry whose verified GitHub handles include
// login, ignoring case. The match runs locally; nothing is sent.
func FindContributor(list []Contributor, login string) (Contributor, bool) {
	login = strings.TrimSpace(login)
	if login == "" {
		return Contributor{}, false
	}
	for _, ct := range list {
		for _, h := range ct.GitHubHandles {
			if strings.EqualFold(strings.TrimSpace(h), login) {
				return ct, true
			}
		}
	}
	return Contributor{}, false
}

// Slugify turns an organization name into the slug form LFX Insights uses
// for organization pages: lower case, runs of anything but letters and
// digits collapsed to one hyphen, no leading or trailing hyphen. It is a
// guess; callers confirm it by comparing the profile's name.
func Slugify(name string) string {
	var b strings.Builder
	hyphen := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			hyphen = false
			continue
		}
		if !hyphen && b.Len() > 0 {
			b.WriteByte('-')
			hyphen = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

func checkSlug(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxSlugLen {
		return "", ErrInvalidSlug
	}
	return s, nil
}

// shared answers key from the cache, or joins a fetch of it already in
// flight, or runs fetch itself and shares its result with any caller that
// arrives meanwhile. A waiting caller still honours its own ctx.
func (c *Client) shared(ctx context.Context, key string, fetch func() (any, error)) (any, error) {
	c.mu.Lock()
	if e, ok := c.cache[key]; ok && c.now().Before(e.until) {
		c.mu.Unlock()
		return e.value, e.err
	}
	if cl, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-cl.done:
			return cl.val, cl.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	cl := &call{done: make(chan struct{})}
	c.inflight[key] = cl
	c.mu.Unlock()
	cl.val, cl.err = fetch()
	c.mu.Lock()
	delete(c.inflight, key)
	c.mu.Unlock()
	close(cl.done)
	return cl.val, cl.err
}

func (c *Client) store(key string, v any, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if len(c.cache) >= maxCacheEntries {
		for k, e := range c.cache {
			if !now.Before(e.until) {
				delete(c.cache, k)
			}
		}
		if len(c.cache) >= maxCacheEntries {
			c.cache = make(map[string]cacheEntry)
		}
	}
	c.cache[key] = cacheEntry{value: v, err: err, until: now.Add(c.cacheTTL)}
}

// admit checks the backoff and spends one request from the hourly budget.
func (c *Client) admit() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if now.Before(c.blockedUntil) {
		return c.blockedErr
	}
	kept := c.spent[:0]
	for _, at := range c.spent {
		if now.Sub(at) < rateWindow {
			kept = append(kept, at)
		}
	}
	c.spent = kept
	if len(kept) >= c.hourlyLimit {
		return ErrBudgetSpent
	}
	c.spent = append(c.spent, now)
	return nil
}

func (c *Client) block(d time.Duration, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	until := c.now().Add(d)
	if until.After(c.blockedUntil) {
		c.blockedUntil = until
		c.blockedErr = err
	}
}

// get sends one GET and decodes a 200 body into out.
func (c *Client) get(ctx context.Context, route string, q url.Values, out any) error {
	if c.token == "" {
		return ErrNoToken
	}
	if err := c.admit(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	target := c.base + route
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return c.scrub(fmt.Errorf("lfx insights: GET %s: %w", route, err))
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return c.scrub(fmt.Errorf("lfx insights: GET %s: %w", route, err))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(out); err != nil {
			return c.scrub(fmt.Errorf("lfx insights: GET %s: decode: %w", route, err))
		}
		return nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		drain(resp.Body)
		c.block(c.authBackoff, ErrUnauthorized)
		return fmt.Errorf("%w (HTTP %d on %s)", ErrUnauthorized, resp.StatusCode, route)
	case resp.StatusCode == http.StatusTooManyRequests:
		drain(resp.Body)
		c.block(retryAfter(resp.Header.Get("Retry-After"), c.now()), ErrRateLimited)
		return fmt.Errorf("%w (HTTP %d on %s)", ErrRateLimited, resp.StatusCode, route)
	case resp.StatusCode == http.StatusNotFound:
		drain(resp.Body)
		return ErrNotFound
	default:
		drain(resp.Body)
		return &StatusError{Status: resp.StatusCode, Route: route}
	}
}

// retryAfter reads a Retry-After value (seconds or an HTTP date) as a pause,
// clamped to MaxRateLimitBackoff. A missing or unusable value is the
// default pause.
func retryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	d := time.Duration(0)
	if secs, err := strconv.Atoi(v); err == nil {
		d = time.Duration(secs) * time.Second
	} else if at, err := http.ParseTime(v); err == nil {
		d = at.Sub(now)
	}
	if d <= 0 {
		return DefaultRateLimitBackoff
	}
	if d > MaxRateLimitBackoff {
		return MaxRateLimitBackoff
	}
	return d
}

func drain(r io.Reader) {
	_, _ = io.Copy(io.Discard, io.LimitReader(r, maxErrorBodyBytes))
}

// scrub keeps the token out of an error, should a transport ever echo it.
func (c *Client) scrub(err error) error {
	if err == nil || c.token == "" || !strings.Contains(err.Error(), c.token) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), c.token, redacted))
}
