package lfxinsights

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "lfi_test-secret-token-value"

var testNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// fakeAPI is an httptest stand-in for the LFX Insights API. It records each
// request's path, query and Authorization header.
type fakeAPI struct {
	mu       sync.Mutex
	requests []*http.Request
	auths    []string
	handler  http.HandlerFunc
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r.Clone(context.Background()))
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	h := f.handler
	f.mu.Unlock()
	h(w, r)
}

func (f *fakeAPI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *fakeAPI) request(i int) (*http.Request, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[i], f.auths[i]
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newTestClient(t *testing.T, h http.HandlerFunc, mutate func(*Options)) (*Client, *fakeAPI, *clock) {
	t.Helper()
	api := &fakeAPI{handler: h}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	clk := &clock{t: testNow}
	o := Options{BaseURL: srv.URL + "/", Token: testToken, HTTPClient: srv.Client(), Now: clk.now}
	if mutate != nil {
		mutate(&o)
	}
	return New(o), api, clk
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func TestBearerAuthHeaderAndRoute(t *testing.T) {
	c, api, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, `{"slug":"example-corp","name":"Example Corp","website":"https://example.com","domain":"example.com","membership":"Gold"}`)
	}, nil)
	org, err := c.Organization(context.Background(), "example-corp")
	if err != nil {
		t.Fatal(err)
	}
	if org.Name != "Example Corp" || org.Membership != "Gold" || org.Domain != "example.com" {
		t.Fatalf("org = %+v", org)
	}
	if api.count() != 1 {
		t.Fatalf("requests = %d, want 1", api.count())
	}
	r, auth := api.request(0)
	if auth != "Bearer "+testToken {
		t.Fatalf("Authorization = %q", auth)
	}
	if r.URL.Path != "/v1-alpha/organizations/example-corp" {
		t.Fatalf("path = %q", r.URL.Path)
	}
	if ua := r.Header.Get("User-Agent"); ua != userAgent {
		t.Fatalf("User-Agent = %q", ua)
	}
}

func TestNoTokenMakesNoRequest(t *testing.T) {
	c, api, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, `{}`)
	}, func(o *Options) { o.Token = "  " })
	if _, err := c.Organization(context.Background(), "x"); !errors.Is(err, ErrNoToken) {
		t.Fatalf("err = %v, want ErrNoToken", err)
	}
	if api.count() != 0 {
		t.Fatal("a request was sent without a token")
	}
}

func TestProjectContributorsFollowsCursor(t *testing.T) {
	c, api, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1-alpha/projects/hive/contributors/contributor-leaderboard" {
			writeJSON(w, http.StatusNotFound, `{}`)
			return
		}
		switch r.URL.Query().Get("cursor") {
		case "":
			writeJSON(w, http.StatusOK, `{"data":[{"name":"A","contributions":9,"roles":["maintainer"],"githubHandles":["alice"]}],"pageSize":2,"nextCursor":"Mg"}`)
		case "Mg":
			writeJSON(w, http.StatusOK, `{"data":[{"name":"B","contributions":3,"roles":[],"githubHandles":["Bob-Dev"]}],"pageSize":2,"nextCursor":null}`)
		default:
			t.Errorf("unexpected cursor %q", r.URL.Query().Get("cursor"))
		}
	}, func(o *Options) { o.PageSize = 2 })
	got, err := c.ProjectContributors(context.Background(), "hive")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].Name != "B" {
		t.Fatalf("contributors = %+v", got)
	}
	if api.count() != 2 {
		t.Fatalf("requests = %d, want 2", api.count())
	}
	if first, _ := api.request(0); first.URL.Query().Get("pageSize") != "2" {
		t.Fatalf("pageSize = %q", first.URL.Query().Get("pageSize"))
	}
	if second, auth := api.request(1); second.URL.Query().Get("cursor") != "Mg" || auth != "Bearer "+testToken {
		t.Fatalf("second page cursor = %q, auth set = %v", second.URL.Query().Get("cursor"), auth != "")
	}
	if ct, ok := FindContributor(got, "bob-dev"); !ok || ct.Contributions != 3 {
		t.Fatalf("FindContributor = %+v, %v", ct, ok)
	}
	if _, ok := FindContributor(got, "nobody"); ok {
		t.Fatal("matched an unknown login")
	}
	if _, ok := FindContributor(got, " "); ok {
		t.Fatal("matched an empty login")
	}
	// Cached: a second read sends nothing.
	if _, err := c.ProjectContributors(context.Background(), "hive"); err != nil {
		t.Fatal(err)
	}
	if api.count() != 2 {
		t.Fatalf("cached read sent a request (%d)", api.count())
	}
}

func TestProjectContributorsStopsAtMaxPages(t *testing.T) {
	c, api, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, `{"data":[{"name":"x","contributions":1,"githubHandles":["x"]}],"nextCursor":"more"}`)
	}, func(o *Options) { o.MaxPages = 3 })
	got, err := c.ProjectContributors(context.Background(), "endless")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || api.count() != 3 {
		t.Fatalf("got %d entries in %d requests, want 3 and 3", len(got), api.count())
	}
}

func TestCacheExpiresAfterTTL(t *testing.T) {
	c, api, clk := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, `{"slug":"a","name":"A"}`)
	}, func(o *Options) { o.CacheTTL = time.Hour })
	for i := 0; i < 2; i++ {
		if _, err := c.Organization(context.Background(), "a"); err != nil {
			t.Fatal(err)
		}
	}
	if api.count() != 1 {
		t.Fatalf("requests = %d, want 1 inside the TTL", api.count())
	}
	clk.advance(time.Hour)
	if _, err := c.Organization(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if api.count() != 2 {
		t.Fatalf("requests = %d, want 2 after the TTL", api.count())
	}
}

func TestNotFoundIsCached(t *testing.T) {
	c, api, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, `{"statusCode":404,"code":"not_found"}`)
	}, nil)
	for i := 0; i < 2; i++ {
		if _, err := c.Organization(context.Background(), "ghost"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	}
	if api.count() != 1 {
		t.Fatalf("requests = %d, want 1 (negative answer cached)", api.count())
	}
}

func TestUnauthorizedBacksOff(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			c, api, clk := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, status, `{"statusCode":401,"message":"bad token `+testToken+`"}`)
			}, func(o *Options) { o.AuthBackoff = 10 * time.Minute })
			_, err := c.Organization(context.Background(), "a")
			if !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("err = %v, want ErrUnauthorized", err)
			}
			if strings.Contains(err.Error(), testToken) {
				t.Fatal("token in error")
			}
			// Inside the backoff nothing is sent.
			if _, err := c.ProjectContributors(context.Background(), "p"); !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("err = %v, want ErrUnauthorized during backoff", err)
			}
			if api.count() != 1 {
				t.Fatalf("requests = %d, want 1", api.count())
			}
			clk.advance(10 * time.Minute)
			_, _ = c.Organization(context.Background(), "b")
			if api.count() != 2 {
				t.Fatalf("requests = %d, want 2 after the backoff", api.count())
			}
		})
	}
}

func TestRateLimitedHonoursRetryAfter(t *testing.T) {
	c, api, clk := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		writeJSON(w, http.StatusTooManyRequests, `{}`)
	}, nil)
	if _, err := c.Organization(context.Background(), "a"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	clk.advance(119 * time.Second)
	if _, err := c.Organization(context.Background(), "b"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited inside Retry-After", err)
	}
	if api.count() != 1 {
		t.Fatalf("requests = %d, want 1 inside Retry-After", api.count())
	}
	clk.advance(time.Second)
	_, _ = c.Organization(context.Background(), "c")
	if api.count() != 2 {
		t.Fatalf("requests = %d, want 2 after Retry-After", api.count())
	}
}

func TestRetryAfterParsing(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"", DefaultRateLimitBackoff},
		{"junk", DefaultRateLimitBackoff},
		{"0", DefaultRateLimitBackoff},
		{"-5", DefaultRateLimitBackoff},
		{"30", 30 * time.Second},
		{"999999", MaxRateLimitBackoff},
		{testNow.Add(90 * time.Second).Format(http.TimeFormat), 90 * time.Second},
		{testNow.Add(-time.Minute).Format(http.TimeFormat), DefaultRateLimitBackoff},
	}
	for _, tc := range cases {
		if got := retryAfter(tc.in, testNow); got != tc.want {
			t.Errorf("retryAfter(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestHourlyBudget(t *testing.T) {
	c, api, clk := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, `{"slug":"s","name":"S"}`)
	}, func(o *Options) { o.HourlyLimit = 2 })
	for _, slug := range []string{"a", "b"} {
		if _, err := c.Organization(context.Background(), slug); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.Organization(context.Background(), "c"); !errors.Is(err, ErrBudgetSpent) {
		t.Fatalf("err = %v, want ErrBudgetSpent", err)
	}
	if api.count() != 2 {
		t.Fatalf("requests = %d, want 2", api.count())
	}
	clk.advance(time.Hour)
	if _, err := c.Organization(context.Background(), "c"); err != nil {
		t.Fatalf("err = %v after the window", err)
	}
}

func TestUnexpectedStatusAndBadBody(t *testing.T) {
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/broken") {
			writeJSON(w, http.StatusOK, `{not json`)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/moved") {
			http.Redirect(w, r, "https://elsewhere.invalid/steal", http.StatusFound)
			return
		}
		writeJSON(w, http.StatusBadGateway, `{}`)
	}, nil)
	_, err := c.Organization(context.Background(), "down")
	var se *StatusError
	if !errors.As(err, &se) || se.Status != http.StatusBadGateway || se.Route != "/v1-alpha/organizations/down" {
		t.Fatalf("err = %v, want StatusError 502", err)
	}
	if _, err := c.Organization(context.Background(), "broken"); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Fatalf("err = %v, want decode error", err)
	}
	// A redirect is not followed, so the token is never sent to its target.
	if _, err := c.Organization(context.Background(), "moved"); !errors.As(err, &se) || se.Status != http.StatusFound {
		t.Fatalf("err = %v, want StatusError 302", err)
	}
	// A failing page is not cached.
	if _, err := c.ProjectContributors(context.Background(), "p"); !errors.As(err, &se) {
		t.Fatalf("err = %v, want StatusError", err)
	}
}

func TestTransportErrorAndTimeout(t *testing.T) {
	c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}, func(o *Options) { o.Timeout = 50 * time.Millisecond })
	_, err := c.Organization(context.Background(), "slow")
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("err = %v, want a timeout without the token", err)
	}
	bad := New(Options{BaseURL: "http://[::1]:namedport", Token: testToken})
	if _, err := bad.Organization(context.Background(), "x"); err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("err = %v, want a request error without the token", err)
	}
}

func TestInvalidSlugAndLoginSeam(t *testing.T) {
	c := New(Options{Token: testToken})
	if _, err := c.Organization(context.Background(), " "); !errors.Is(err, ErrInvalidSlug) {
		t.Fatalf("err = %v", err)
	}
	if _, err := c.ProjectContributors(context.Background(), strings.Repeat("a", maxSlugLen+1)); !errors.Is(err, ErrInvalidSlug) {
		t.Fatalf("err = %v", err)
	}
	if _, err := c.ContributorByGitHubLogin(context.Background(), "octocat"); !errors.Is(err, ErrNoLoginRoute) {
		t.Fatalf("err = %v, want ErrNoLoginRoute", err)
	}
}

func TestDefaults(t *testing.T) {
	c := New(Options{PageSize: MaxPageSize + 1})
	if c.base != DefaultBaseURL || c.timeout != DefaultTimeout || c.hourlyLimit != DefaultHourlyLimit ||
		c.cacheTTL != DefaultCacheTTL || c.maxPages != DefaultMaxPages || c.pageSize != MaxPageSize ||
		c.authBackoff != DefaultAuthBackoff || c.now == nil || c.http.CheckRedirect == nil {
		t.Fatalf("defaults not applied: %+v", c)
	}
}

func TestSlugify(t *testing.T) {
	cases := map[string]string{
		"Red Hat":           "red-hat",
		"  Example, Inc.  ": "example-inc",
		"IBM":               "ibm",
		"--":                "",
		"Ünïcode Co":        "n-code-co",
	}
	for in, want := range cases {
		if got := Slugify(in); got != want {
			t.Errorf("Slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCacheBounded(t *testing.T) {
	clk := &clock{t: testNow}
	c := New(Options{Token: testToken, Now: clk.now, CacheTTL: time.Minute})
	for i := 0; i < maxCacheEntries; i++ {
		c.store(fmt.Sprint("k", i), i, nil)
	}
	clk.advance(time.Minute)
	c.store("fresh", 1, nil)
	if len(c.cache) != 1 {
		t.Fatalf("expired entries kept: %d", len(c.cache))
	}
	for i := 0; i < maxCacheEntries; i++ {
		c.store(fmt.Sprint("live", i), i, nil)
	}
	if len(c.cache) > maxCacheEntries {
		t.Fatalf("cache grew past its bound: %d", len(c.cache))
	}
}

// TestTokenNeverInErrorsOrLogs drives every failure path with a logger
// attached by the caller and checks the token never appears.
func TestTokenNeverInErrorsOrLogs(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	statuses := []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusNotFound, http.StatusInternalServerError}
	for _, status := range statuses {
		c, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			// A hostile or buggy server echoing the header back.
			writeJSON(w, status, `{"message":"`+r.Header.Get("Authorization")+`"}`)
		}, nil)
		_, err := c.Organization(context.Background(), "a")
		logger.Debug("lookup failed", "error", err)
		_, err = c.ProjectContributors(context.Background(), "p")
		logger.Debug("lookup failed", "error", err)
	}
	if strings.Contains(buf.String(), testToken) {
		t.Fatal("token appeared in a log line")
	}
	c := New(Options{Token: testToken})
	wrapped := c.scrub(fmt.Errorf("transport said Bearer %s", testToken))
	if strings.Contains(wrapped.Error(), testToken) || !strings.Contains(wrapped.Error(), redacted) {
		t.Fatalf("scrub = %q", wrapped)
	}
	if c.scrub(nil) != nil {
		t.Fatal("scrub(nil) != nil")
	}
	plain := errors.New("no secret here")
	if c.scrub(plain) != plain {
		t.Fatal("scrub rewrote an error without the token")
	}
}

// TestConcurrentCallersShareOneFetch: refreshes that start together on a
// cold cache read a leaderboard once, and a waiter honours its own ctx.
func TestConcurrentCallersShareOneFetch(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	c, api, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		writeJSON(w, http.StatusOK, `{"data":[{"name":"a","contributions":1,"githubHandles":["a"]}],"nextCursor":null}`)
	}, nil)
	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := c.ProjectContributors(context.Background(), "hive")
		errs <- err
	}()
	<-started
	for i := 1; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.ProjectContributors(context.Background(), "hive")
			errs <- err
		}()
	}
	// A waiter whose ctx ends gives up without a request of its own.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.ProjectContributors(ctx, "hive"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter err = %v", err)
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if api.count() != 1 {
		t.Fatalf("requests = %d, want 1 shared fetch", api.count())
	}
}

// TestListProjectsPagesAndMatchesNothingRemotely reads the project listing
// page by page with the bearer token, at ListPageSize, and sends no
// repository name: the request carries only pageSize and the cursor.
func TestListProjectsPagesAndMatchesNothingRemotely(t *testing.T) {
	c, api, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1-alpha/projects" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"data":[{"slug":"kubestellar","name":"KubeStellar","repositories":[{"url":"https://github.com/kubestellar/console","archived":false}]}],"nextCursor":"MTAw"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"slug":"llm-d","name":"llm-d","repositories":[{"url":"https://github.com/llm-d/llm-d"}]}],"nextCursor":null}`))
	}, nil)
	got, truncated, err := c.ListProjects(context.Background(), 0)
	if err != nil || truncated {
		t.Fatalf("ListProjects = %v, truncated %v", err, truncated)
	}
	if len(got) != 2 || got[0].Slug != "kubestellar" || got[1].Repositories[0].URL != "https://github.com/llm-d/llm-d" {
		t.Fatalf("projects = %+v", got)
	}
	if api.count() != 2 {
		t.Fatalf("requests = %d, want 2", api.count())
	}
	for i := 0; i < api.count(); i++ {
		r, auth := api.request(i)
		if auth != "Bearer "+testToken {
			t.Fatalf("request %d auth = %q", i, auth)
		}
		q := r.URL.Query()
		if q.Get("pageSize") != fmt.Sprint(ListPageSize) {
			t.Fatalf("pageSize = %q", q.Get("pageSize"))
		}
		for k := range q {
			if k != "pageSize" && k != "cursor" {
				t.Fatalf("unexpected query parameter %q", k)
			}
		}
	}
}

// TestListProjectsBoundedAndFailsWhole stops at maxPages and reports the
// listing truncated, and a failed page fails the whole listing with the
// token kept out of the error.
func TestListProjectsBoundedAndFailsWhole(t *testing.T) {
	c, api, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"slug":"p","name":"P","repositories":[]}],"nextCursor":"more"}`))
	}, nil)
	got, truncated, err := c.ListProjects(context.Background(), 3)
	if err != nil || !truncated || len(got) != 3 || api.count() != 3 {
		t.Fatalf("got %d projects, truncated %v, err %v, requests %d", len(got), truncated, err, api.count())
	}

	calls := 0
	failing, _, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			_, _ = w.Write([]byte(`{"data":[{"slug":"p","name":"P"}],"nextCursor":"more"}`))
			return
		}
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(r.Header.Get("Authorization")))
	}, nil)
	got, _, err = failing.ListProjects(context.Background(), 5)
	if err == nil || got != nil {
		t.Fatalf("a failed page returned %d projects, err %v", len(got), err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("token in error: %v", err)
	}
	if _, _, err := New(Options{}).ListProjects(context.Background(), 1); !errors.Is(err, ErrNoToken) {
		t.Fatalf("no token = %v", err)
	}
}

// TestListProjectsFromContinuesAcrossCalls walks a listing in chunks: each
// call reads at most maxPages pages from the cursor it is given, and returns
// the cursor to continue from, so a listing larger than one call's budget is
// read in full over several calls. A failed page keeps the pages read before
// it and returns the failed page's cursor.
func TestListProjectsFromContinuesAcrossCalls(t *testing.T) {
	const total = 5
	var mu sync.Mutex
	failAt := -1
	c, api, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		off := 0
		if cur := r.URL.Query().Get("cursor"); cur != "" {
			_, _ = fmt.Sscanf(cur, "off-%d", &off)
		}
		mu.Lock()
		fail := off == failAt
		mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		next := "null"
		if off+1 < total {
			next = fmt.Sprintf(`"off-%d"`, off+1)
		}
		_, _ = fmt.Fprintf(w, `{"data":[{"slug":"p%d","name":"P","repositories":[]}],"nextCursor":%s}`, off, next)
	}, nil)

	var slugs []string
	cursor := ""
	for calls := 0; ; calls++ {
		if calls > total {
			t.Fatal("the walk never finished")
		}
		chunk, err := c.ListProjectsFrom(context.Background(), cursor, 2)
		if err != nil {
			t.Fatalf("chunk %d: %v", calls, err)
		}
		if chunk.Pages > 2 {
			t.Fatalf("chunk %d read %d pages, want at most 2", calls, chunk.Pages)
		}
		for _, p := range chunk.Projects {
			slugs = append(slugs, p.Slug)
		}
		if chunk.NextCursor == "" {
			break
		}
		cursor = chunk.NextCursor
	}
	if want := []string{"p0", "p1", "p2", "p3", "p4"}; fmt.Sprint(slugs) != fmt.Sprint(want) {
		t.Fatalf("walked %v, want %v", slugs, want)
	}
	if api.count() != total {
		t.Fatalf("requests = %d, want %d (one per page)", api.count(), total)
	}

	mu.Lock()
	failAt = 3
	mu.Unlock()
	chunk, err := c.ListProjectsFrom(context.Background(), "off-1", 5)
	if err == nil || chunk.Pages != 2 || len(chunk.Projects) != 2 || chunk.NextCursor != "off-3" {
		t.Fatalf("failed page: chunk %+v, err %v; want the 2 pages before it and its cursor", chunk, err)
	}
}
