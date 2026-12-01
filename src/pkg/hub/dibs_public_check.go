package hub

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// dibsPublicCheckTTL is how long a definitive verdict (public or not) is
	// trusted before re-verification. Positive AND negative verdicts are
	// cached: a repo flipping visibility is picked up within one TTL, and the
	// unauthenticated GitHub rate limit (60/h) comfortably covers the fleet's
	// ~30 real repos re-checked once per hour.
	dibsPublicCheckTTL = time.Hour
	// dibsPublicCheckErrTTL is the retry-after for a TRANSIENT failure
	// (network error, 5xx, rate limit): the prior verdict — or the
	// excluded-by-default when there is none — is kept, and the next check
	// happens sooner than a full TTL so an outage does not pin a stale answer
	// for an hour.
	dibsPublicCheckErrTTL = 5 * time.Minute
	// dibsPublicCheckTimeout bounds one GitHub API round-trip. Checks are
	// background work; a hung connection must release its concurrency slot
	// promptly rather than pile up goroutines.
	dibsPublicCheckTimeout = 5 * time.Second
	// dibsPublicCheckParallel bounds concurrent GitHub API checks so a cold
	// cache over the whole fleet cannot open dozens of simultaneous
	// connections. Repos over the bound are retried on the next poll.
	dibsPublicCheckParallel = 4
)

// dibsPublicVerdict is one cached answer: whether the repo was public when
// last checked, and when the answer stops being trusted.
type dibsPublicVerdict struct {
	public  bool
	expires time.Time
	// unverified marks the excluded placeholder a transient failure leaves
	// when there was no prior verdict: excluded, but not a known answer.
	unverified bool
}

// dibsPublicChecker is the mutex-guarded verdict cache plus the background
// refresh machinery. One per HubServer, created lazily by dibsChecker.
type dibsPublicChecker struct {
	mu       sync.Mutex
	verdicts map[string]dibsPublicVerdict
	inflight map[string]bool
	// sem bounds concurrent background checks (dibsPublicCheckParallel). A
	// slot is acquired under mu in isPublic and released by refresh.
	sem     chan struct{}
	apiBase string // test seam; production is https://api.github.com
	client  *http.Client
	logger  *slog.Logger
	now     func() time.Time // test seam for TTL expiry
}

func newDibsPublicChecker(logger *slog.Logger) *dibsPublicChecker {
	return &dibsPublicChecker{
		verdicts: map[string]dibsPublicVerdict{},
		inflight: map[string]bool{},
		sem:      make(chan struct{}, dibsPublicCheckParallel),
		apiBase:  "https://api.github.com",
		client:   hubGitHubHTTPClient(),
		logger:   logger,
		now:      time.Now,
	}
}

// dibsChecker returns the server's lazily-created public-repo checker. Tests
// pre-set s.dibsPublic (pointing apiBase at a fake GitHub API) before the
// first call and the Once respects it.
func (s *HubServer) dibsChecker() *dibsPublicChecker {
	s.dibsPublicOnce.Do(func() {
		if s.dibsPublic == nil {
			s.dibsPublic = newDibsPublicChecker(s.logger)
		}
	})
	return s.dibsPublic
}

// isPublic answers from the cache and NEVER blocks: a missing or expired
// verdict schedules one deduplicated background refresh (subject to the
// concurrency bound) and reports the current best answer — the stale verdict
// if one exists, otherwise excluded.
func (c *dibsPublicChecker) isPublic(repoID string) bool {
	c.mu.Lock()
	v, known := c.verdicts[repoID]
	fresh := known && c.now().Before(v.expires)
	launch := !fresh && !c.inflight[repoID]
	if launch {
		select {
		case c.sem <- struct{}{}:
			c.inflight[repoID] = true
		default:
			// Bound reached: skip this round; the next poll retries.
			launch = false
		}
	}
	c.mu.Unlock()
	if launch {
		go c.refresh(repoID)
	}
	return known && v.public
}

// refresh performs one GitHub API check and records the verdict. It runs
// holding a sem slot and an inflight mark (acquired by isPublic or
// verifyUnknown) and releases both. definitive=false is a transient failure.
func (c *dibsPublicChecker) refresh(repoID string) (definitive bool) {
	public, definitive := c.check(repoID)
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.inflight, repoID)
	<-c.sem
	now := c.now()
	if definitive {
		c.verdicts[repoID] = dibsPublicVerdict{public: public, expires: now.Add(dibsPublicCheckTTL)}
		return true
	}
	// Transient failure: fall back to the prior verdict (zero value = excluded
	// when there is none) and retry sooner than a full TTL.
	prior, had := c.verdicts[repoID]
	c.verdicts[repoID] = dibsPublicVerdict{
		public:     prior.public,
		expires:    now.Add(dibsPublicCheckErrTTL),
		unverified: !had || prior.unverified,
	}
	return false
}

// verdict reads the cache and schedules nothing. known reports whether a
// real verdict exists, fresh or stale (a stale one is still the best answer,
// as isPublic gives it). The excluded placeholder a transient failure leaves
// is not a known answer.
func (c *dibsPublicChecker) verdict(repoID string) (public, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.verdicts[repoID]
	return v.public, ok && !v.unverified
}

// verifyUnknownMaxFailures is how many transient failures in a row end a
// verifyUnknown call: enough that one repo GitHub always fails on cannot
// block the rest, few enough that a rate limit or outage stops it quickly.
const verifyUnknownMaxFailures = 3

// verifyUnknown checks, in the caller's goroutine, the repos that have no
// real verdict (none yet, or only a failed check past its retry-after), so
// a background caller (the LFX Insights project derivation) does not wait on
// lazy isPublic refreshes that a cold cache admits only
// dibsPublicCheckParallel at a time. Never-checked repos go before failed
// ones due a retry, so one repo GitHub always fails on cannot starve the
// rest. It checks at most limit repos, one at a time through the same
// concurrency bound, and stops after verifyUnknownMaxFailures transient
// failures in a row (rate limit, outage), so a cold cache never hammers
// GitHub: the rest are left for a later call. A repo with a check already in
// flight is skipped. It returns the number of repos checked.
func (c *dibsPublicChecker) verifyUnknown(ctx context.Context, repoIDs []string, limit int) int {
	var fresh, retry []string
	c.mu.Lock()
	now := c.now()
	for _, repoID := range repoIDs {
		v, had := c.verdicts[repoID]
		switch {
		case c.inflight[repoID]:
		case !had:
			fresh = append(fresh, repoID)
		case v.unverified && !now.Before(v.expires):
			retry = append(retry, repoID)
		}
	}
	c.mu.Unlock()
	checked, failures := 0, 0
	for _, repoID := range append(fresh, retry...) {
		if checked >= limit || failures >= verifyUnknownMaxFailures || ctx.Err() != nil {
			break
		}
		c.mu.Lock()
		// A lazy check may have answered since the snapshot above.
		if v, had := c.verdicts[repoID]; c.inflight[repoID] || (had && (!v.unverified || c.now().Before(v.expires))) {
			c.mu.Unlock()
			continue
		}
		c.inflight[repoID] = true
		c.mu.Unlock()
		select {
		case c.sem <- struct{}{}:
		case <-ctx.Done():
			c.mu.Lock()
			delete(c.inflight, repoID)
			c.mu.Unlock()
			return checked
		}
		checked++
		if c.refresh(repoID) {
			failures = 0
		} else {
			failures++
		}
	}
	return checked
}

// check asks the GitHub API whether repoID ("owner/name") is a public repo.
// definitive=false means a transient failure the caller must not cache for a
// full TTL.
func (c *dibsPublicChecker) check(repoID string) (public, definitive bool) {
	owner, name, ok := strings.Cut(repoID, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		// Not an owner/repo pair at all — permanently excludable, no API call.
		return false, true
	}
	ctx, cancel := context.WithTimeout(hubGitHubCallerContext(context.Background(), "dibs_public_check"), dibsPublicCheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.apiBase+"/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil)
	if err != nil {
		return false, true
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	authGitHubRequest(req)
	resp, err := c.client.Do(req)
	if err != nil {
		c.logger.Warn("dibs public check: github unreachable", "repo", repoID, "error", err)
		return false, false
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		var payload struct {
			Private *bool `json:"private"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil || payload.Private == nil {
			// A 200 without a parseable private field is not a verdict.
			return false, false
		}
		return !*payload.Private, true
	case http.StatusNotFound:
		// GitHub 404s both "private" and "nonexistent" to callers without
		// access — either way, not publicly listable.
		return false, true
	default:
		// 403/429 (rate limit), 5xx — transient; keep the prior verdict.
		return false, false
	}
}
