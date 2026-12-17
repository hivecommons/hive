package proxy

import (
	"bytes"
	"container/list"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Shared cache and per-kick budget for the sandbox read relay (#24715).
//
// Every enrolled Job reads GitHub through one read token, so the REST limit
// (5000/hr) is shared by all of them. Two mechanisms keep many agents from
// burning it:
//
//   - A response cache keyed by URL and the negotiating headers. A fresh entry
//     is served without contacting GitHub; a stale one is revalidated with
//     If-None-Match / If-Modified-Since, and GitHub does not count a 304
//     against the rate limit. The cache is shared across kicks only because
//     they all use the same read identity; nothing the Job sends (including its
//     own Authorization) takes part in a lookup.
//   - A token bucket per kick on requests that actually reach api.github.com,
//     so one runaway Job cannot drain the budget of the others.
const (
	sandboxReadCacheMaxEntries    = 512
	sandboxReadCacheMaxBodyBytes  = 1 << 20
	sandboxReadCacheMaxTotalBytes = 64 << 20
	// sandboxReadCacheFreshFor is how long an entry is served without asking
	// GitHub. GitHub itself sends max-age=60 on most REST reads.
	sandboxReadCacheFreshFor = 30 * time.Second

	// SandboxReadDefaultRequestsPerHour is the per-kick budget of requests that
	// reach api.github.com when SandboxReadRelayOptions.RequestsPerHour is 0.
	SandboxReadDefaultRequestsPerHour = 600
	sandboxReadRateBurst              = 200
	secondsPerHour                    = 3600.0

	sandboxReadCacheHeader = "X-Hive-Relay-Cache"
	sandboxReadAPIHost     = "api.github.com"
	sandboxReadRawHost     = "raw.githubusercontent.com"
)

type sandboxReadCacheEntry struct {
	key     string
	header  http.Header
	body    []byte
	etag    string
	lastMod string
	stored  time.Time
	elem    *list.Element
}

type sandboxReadCache struct {
	mu    sync.Mutex
	items map[string]*sandboxReadCacheEntry
	lru   *list.List // front = most recently used
	bytes int
}

func newSandboxReadCache() *sandboxReadCache {
	return &sandboxReadCache{items: map[string]*sandboxReadCacheEntry{}, lru: list.New()}
}

// get returns a snapshot of the entry so the caller never races a put.
func (c *sandboxReadCache) get(key string) (sandboxReadCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.items[key]
	if !ok {
		return sandboxReadCacheEntry{}, false
	}
	c.lru.MoveToFront(e.elem)
	return sandboxReadCacheEntry{key: e.key, header: e.header, body: e.body, etag: e.etag, lastMod: e.lastMod, stored: e.stored}, true
}

func (c *sandboxReadCache) put(key string, header http.Header, body []byte, now time.Time) {
	etag, lastMod := header.Get("ETag"), header.Get("Last-Modified")
	if (etag == "" && lastMod == "") || strings.Contains(strings.ToLower(header.Get("Cache-Control")), "no-store") {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.items[key]; ok {
		c.removeLocked(old)
	}
	e := &sandboxReadCacheEntry{key: key, header: header.Clone(), body: body, etag: etag, lastMod: lastMod, stored: now}
	e.elem = c.lru.PushFront(e)
	c.items[key] = e
	c.bytes += len(body)
	for (len(c.items) > sandboxReadCacheMaxEntries || c.bytes > sandboxReadCacheMaxTotalBytes) && c.lru.Len() > 1 {
		c.removeLocked(c.lru.Back().Value.(*sandboxReadCacheEntry))
	}
}

// refresh marks an entry current after a 304.
func (c *sandboxReadCache) refresh(key string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[key]; ok {
		e.stored = now
	}
}

func (c *sandboxReadCache) removeLocked(e *sandboxReadCacheEntry) {
	c.lru.Remove(e.elem)
	delete(c.items, e.key)
	c.bytes -= len(e.body)
}

// sandboxReadCacheKey returns the cache key for req, or "" when the request
// must go to GitHub untouched: not a credentialed GET, a host the cache does
// not serve, or a Job-supplied conditional or range request.
func sandboxReadCacheKey(host string, req *http.Request, d SandboxReadDecision) string {
	if req.Method != http.MethodGet || !d.Allowed || !d.Inject || d.Basic {
		return ""
	}
	if host != sandboxReadAPIHost && host != sandboxReadRawHost {
		return ""
	}
	// Only repository content is cached. Account-scoped and volatile API paths
	// (/user, /notifications, /rate_limit, /installation, /search ...) are never
	// stored or served from the cache.
	if host == sandboxReadAPIHost && !strings.HasPrefix(req.URL.Path, "/repos/") {
		return ""
	}
	for _, h := range []string{"If-None-Match", "If-Modified-Since", "If-Match", "If-Unmodified-Since", "If-Range", "Range"} {
		if req.Header.Get(h) != "" {
			return ""
		}
	}
	return host + "\x00" + req.URL.RequestURI() + "\x00" + req.Header.Get("Accept") + "\x00" + req.Header.Get("Accept-Encoding")
}

// writeCachedResponse answers req from e as a 200. state is "hit" for a fresh
// entry or "revalidated" after GitHub confirmed it with a 304.
func writeCachedResponse(w io.Writer, req *http.Request, e sandboxReadCacheEntry, state string) error {
	resp := &http.Response{
		Status: "200 OK", StatusCode: http.StatusOK,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header:        e.header.Clone(),
		Body:          io.NopCloser(bytes.NewReader(e.body)),
		ContentLength: int64(len(e.body)),
		Request:       req,
	}
	resp.Header.Set(sandboxReadCacheHeader, state)
	return resp.Write(w)
}

// readCacheableBody reads resp's body when it is small enough to cache and
// restores it for forwarding. It returns nil, nil when the response should
// be streamed instead.
func readCacheableBody(resp *http.Response) ([]byte, error) {
	if resp.StatusCode != http.StatusOK || resp.ContentLength < 0 || resp.ContentLength > sandboxReadCacheMaxBodyBytes {
		return nil, nil
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return body, nil
}

// sandboxReadBudget is one kick's token bucket.
type sandboxReadBudget struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

// take spends one request. When the bucket is empty it reports how long until
// the next request is admitted. perHour <= 0 means unlimited.
func (b *sandboxReadBudget) take(now time.Time, perHour int) (bool, time.Duration) {
	if perHour <= 0 {
		return true, 0
	}
	rate := float64(perHour) / secondsPerHour
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.last.IsZero() {
		b.tokens = sandboxReadRateBurst
	} else {
		b.tokens += now.Sub(b.last).Seconds() * rate
		if b.tokens > sandboxReadRateBurst {
			b.tokens = sandboxReadRateBurst
		}
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) / rate * float64(time.Second))
}

// writeRelayRateLimited answers 429 and leaves the tunnel open, so the Job can
// retry after the wait without re-establishing it.
func writeRelayRateLimited(w io.Writer, wait time.Duration, perHour int) error {
	retry := int(wait.Seconds()) + 1
	msg := fmt.Sprintf(`{"message":"blocked by hive: this Job used its GitHub read budget of %d requests per hour through the sandbox read relay; retry in %d seconds and prefer the PR snapshot or the checkout"}`, perHour, retry)
	_, err := fmt.Fprintf(w, "HTTP/1.1 429 Too Many Requests\r\nContent-Type: application/json\r\nRetry-After: %s\r\nContent-Length: %d\r\n\r\n%s", strconv.Itoa(retry), len(msg), msg)
	return err
}
