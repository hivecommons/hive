package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TypeOpenViking is the OpenViking (github.com/volcengine/OpenViking)
// context-database connector type.
const TypeOpenViking = "openviking"

// OpenViking connector defaults.
const (
	DefaultOpenVikingMaxPages      = 2000
	DefaultOpenVikingFullSyncEvery = 10
	openVikingListLimit            = 1000
	// openVikingCursorOverlap re-reads files modified shortly before the
	// cursor so clock skew between OpenViking and the hive cannot skip an
	// edit. Re-emitted unchanged pages are not rewritten by the fact writer.
	openVikingCursorOverlap = 5 * time.Minute
	openVikingScheme        = "viking://"
)

// openVikingInternalScopes are viking:// top-level scopes OpenViking keeps
// for itself; they never hold operator knowledge.
var openVikingInternalScopes = map[string]bool{"temp": true, "queue": true, "upload": true, "session": true}

// openVikingConnector reads files under operator-selected viking:// roots of
// an OpenViking server through its HTTP API (GET /api/v1/fs/ls and
// GET /api/v1/content/read). It runs in the hive process, so the OpenViking
// credential stays with the connector and agent workers need neither the
// credential nor a network path to the OpenViking service: they read the
// synced facts through hive knowledge like any other vault content.
//
// Scope keys (lists are comma-separated):
//   - base_url (required): the OpenViking server, e.g.
//     http://openviking.openviking.svc:1933.
//   - roots (required): viking:// directories to sync, e.g.
//     viking://resources/acme/runbooks/. Nothing outside them is read:
//     memories, skills and other roots stay out unless listed.
//   - allow_private: true lets this connector reach a private, in-cluster or
//     loopback base_url. Off by default; it affects only this connector.
//   - account / user: X-OpenViking-Account / X-OpenViking-User identity
//     headers for a server in trusted auth mode. Leave unset in api_key mode,
//     where the key carries the identity.
//   - max_pages (default 2000): cap per sync; a capped sync reports truncated.
//   - full_sync_every (default 10): every Nth sync re-reads every file and
//     tombstones files deleted or moved out of the roots upstream.
type openVikingConnector struct {
	cfg  ConnectorConfig
	http *HTTPClient

	mu        sync.Mutex
	syncs     int
	truncated bool
}

func newOpenVikingConnector(cfg ConnectorConfig, deps Deps) (Connector, error) {
	h := deps.HTTP
	if h == nil {
		allow, _ := scopeBool(cfg, "allow_private")
		h = NewHTTPClient(HTTPOptions{AllowPrivate: allow})
	}
	return &openVikingConnector{cfg: cfg, http: h}, nil
}

func (c *openVikingConnector) Type() string { return TypeOpenViking }

// FullListing reports whether the next Sync reads every file under the roots.
func (c *openVikingConnector) FullListing() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.syncs%openVikingFullEvery(c.cfg) == 0
}

// Truncated reports whether the last Sync stopped at max_pages.
func (c *openVikingConnector) Truncated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.truncated
}

func openVikingFullEvery(cfg ConnectorConfig) int {
	n, err := scopeInt(cfg, "full_sync_every", DefaultOpenVikingFullSyncEvery)
	if err != nil {
		return DefaultOpenVikingFullSyncEvery
	}
	return n
}

func openVikingMaxPages(cfg ConnectorConfig) int {
	n, err := scopeInt(cfg, "max_pages", DefaultOpenVikingMaxPages)
	if err != nil {
		return DefaultOpenVikingMaxPages
	}
	return n
}

// openVikingBase parses scope.base_url (no trailing slash).
func openVikingBase(cfg ConnectorConfig) (*url.URL, error) {
	return scopeBaseURL(cfg)
}

// normalizeVikingRoot validates one scope.roots entry and returns it with a
// trailing slash, so prefix checks cannot match a sibling directory
// (viking://resources/a/ must not admit viking://resources/ab/x.md).
func normalizeVikingRoot(raw string) (string, error) {
	r := strings.TrimSpace(raw)
	if !strings.HasPrefix(r, openVikingScheme) {
		return "", fmt.Errorf("scope.roots: %q must start with %s", raw, openVikingScheme)
	}
	rest := strings.Trim(strings.TrimPrefix(r, openVikingScheme), "/")
	if rest == "" {
		return "", fmt.Errorf("scope.roots: %q selects every viking:// scope; name a directory such as viking://resources/<project>/", raw)
	}
	if strings.ContainsAny(rest, "?#\\ \t\r\n\x00") {
		return "", fmt.Errorf("scope.roots: %q must be a plain viking:// directory path", raw)
	}
	parts := strings.Split(rest, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", fmt.Errorf("scope.roots: %q must not contain empty, . or .. segments", raw)
		}
	}
	if openVikingInternalScopes[parts[0]] {
		return "", fmt.Errorf("scope.roots: %q is an internal OpenViking scope", raw)
	}
	return openVikingScheme + rest + "/", nil
}

func openVikingRoots(cfg ConnectorConfig) ([]string, error) {
	raw := scopeList(cfg, "roots")
	if len(raw) == 0 {
		return nil, fmt.Errorf("scope.roots is required (comma-separated viking:// directories)")
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		n, err := normalizeVikingRoot(r)
		if err != nil {
			return nil, err
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out, nil
}

// vikingURIUnder reports whether uri is a clean path inside root (which ends
// in "/"). It rejects dot segments so a crafted listing entry cannot climb
// out of a selected root.
func vikingURIUnder(uri, root string) bool {
	if !strings.HasPrefix(uri, root) || len(uri) == len(root) {
		return false
	}
	for _, p := range strings.Split(strings.TrimPrefix(uri, root), "/") {
		if p == "." || p == ".." {
			return false
		}
	}
	return true
}

func (c *openVikingConnector) Validate(cfg ConnectorConfig) error {
	if _, err := openVikingBase(cfg); err != nil {
		return err
	}
	if _, err := openVikingRoots(cfg); err != nil {
		return err
	}
	if !cfg.Auth.Configured() {
		return fmt.Errorf("auth.env or auth.file is required (an OpenViking user or admin API key)")
	}
	if _, err := scopeBool(cfg, "allow_private"); err != nil {
		return err
	}
	for _, k := range []string{"account", "user"} {
		if v := cfg.ScopeValue(k); strings.ContainsAny(v, "\r\n\x00") {
			return fmt.Errorf("scope.%s must be a single line", k)
		}
	}
	if _, err := scopeInt(cfg, "max_pages", DefaultOpenVikingMaxPages); err != nil {
		return err
	}
	if _, err := scopeInt(cfg, "full_sync_every", DefaultOpenVikingFullSyncEvery); err != nil {
		return err
	}
	return nil
}

func (c *openVikingConnector) header() (http.Header, error) {
	key, err := c.cfg.Auth.Secret()
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set("X-API-Key", key)
	h.Set("Accept", "application/json")
	if v := c.cfg.ScopeValue("account"); v != "" {
		h.Set("X-OpenViking-Account", v)
	}
	if v := c.cfg.ScopeValue("user"); v != "" {
		h.Set("X-OpenViking-User", v)
	}
	return h, nil
}

// openVikingEntry is one `output=original` fs/ls entry.
type openVikingEntry struct {
	URI     string `json:"uri"`
	Name    string `json:"name"`
	IsDir   bool   `json:"isDir"`
	ModTime string `json:"modTime"`
	Access  string `json:"access"`
}

type openVikingList struct {
	Status  string            `json:"status"`
	Result  []openVikingEntry `json:"result"`
	HasMore bool              `json:"has_more"`
}

type openVikingRead struct {
	Status string `json:"status"`
	Result string `json:"result"`
}

// openVikingFile is a listed file that passed the root and access checks.
type openVikingFile struct {
	root    string
	uri     string
	name    string
	modTime time.Time
}

func parseVikingTime(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// list returns every readable file under root, recursively.
func (c *openVikingConnector) list(ctx context.Context, base *url.URL, header http.Header, root string) ([]openVikingFile, error) {
	var out []openVikingFile
	for offset := 0; ; {
		q := url.Values{}
		q.Set("uri", root)
		q.Set("recursive", "true")
		q.Set("output", "original")
		q.Set("node_limit", strconv.Itoa(openVikingListLimit))
		q.Set("offset", strconv.Itoa(offset))
		resp, err := c.http.Get(ctx, strings.TrimRight(base.String(), "/")+"/api/v1/fs/ls?"+q.Encode(), header)
		if err != nil {
			return nil, fmt.Errorf("openviking ls %s: %w", root, err)
		}
		var res openVikingList
		if err := json.Unmarshal(resp.Body, &res); err != nil {
			return nil, fmt.Errorf("openviking ls %s: decoding response: %w", root, err)
		}
		if res.Status != "" && res.Status != "ok" {
			return nil, fmt.Errorf("openviking ls %s: status %q", root, res.Status)
		}
		for _, e := range res.Result {
			if e.IsDir || e.Access == "denied" || strings.HasPrefix(e.Name, ".") || strings.HasPrefix(path.Base(e.URI), ".") {
				continue
			}
			if !vikingURIUnder(e.URI, root) {
				continue
			}
			name := e.Name
			if name == "" {
				name = path.Base(e.URI)
			}
			out = append(out, openVikingFile{root: root, uri: e.URI, name: name, modTime: parseVikingTime(e.ModTime)})
		}
		if !res.HasMore || len(res.Result) == 0 {
			return out, nil
		}
		offset += len(res.Result)
	}
}

// read fetches a file's text. ok is false for a file OpenViking will not
// serve as text (binary types answer 400), which is skipped, not fatal.
func (c *openVikingConnector) read(ctx context.Context, base *url.URL, header http.Header, uri string) (string, bool, error) {
	q := url.Values{}
	q.Set("uri", uri)
	resp, err := c.http.Get(ctx, strings.TrimRight(base.String(), "/")+"/api/v1/content/read?"+q.Encode(), header)
	if err != nil {
		var se *StatusError
		if errors.As(err, &se) && (se.StatusCode == http.StatusBadRequest || se.StatusCode == http.StatusNotFound) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("openviking read %s: %w", uri, err)
	}
	var res openVikingRead
	if err := json.Unmarshal(resp.Body, &res); err != nil {
		return "", false, fmt.Errorf("openviking read %s: decoding response: %w", uri, err)
	}
	if res.Status != "" && res.Status != "ok" {
		return "", false, fmt.Errorf("openviking read %s: status %q", uri, res.Status)
	}
	return res.Result, true, nil
}

func (c *openVikingConnector) Sync(ctx context.Context, cur Cursor, emit func(Page) error) (Cursor, error) {
	full := cur == "" || c.FullListing()
	c.mu.Lock()
	c.syncs++
	c.truncated = false
	c.mu.Unlock()

	base, err := openVikingBase(c.cfg)
	if err != nil {
		return cur, err
	}
	roots, err := openVikingRoots(c.cfg)
	if err != nil {
		return cur, err
	}
	header, err := c.header()
	if err != nil {
		return cur, err
	}
	curPos := parseOpenVikingCursor(cur)
	var since time.Time
	if !full && !curPos.at.IsZero() {
		since = curPos.at.Add(-openVikingCursorOverlap)
	}
	maxPages := openVikingMaxPages(c.cfg)
	seen := map[string]bool{}
	// fresh files lie past the cursor; overlap files are re-reads (inside the
	// clock-skew window, or with no modification time).
	var fresh, overlap []openVikingFile
	for _, root := range roots {
		files, err := c.list(ctx, base, header, root)
		if err != nil {
			return cur, err
		}
		for _, f := range files {
			if seen[f.uri] {
				continue
			}
			seen[f.uri] = true
			if !since.IsZero() && !f.modTime.IsZero() && f.modTime.Before(since) {
				continue
			}
			if full || !curPos.set() || curPos.before(openVikingPos{at: f.modTime, uri: f.uri}) {
				fresh = append(fresh, f)
			} else {
				overlap = append(overlap, f)
			}
		}
	}
	// Read fresh files oldest first (ties by URI), so a sync stopped by
	// max_pages returns a cursor that passes only files it read: the next
	// incremental sync resumes at the first file it did not reach. Overlap
	// re-reads come last, so they can never use up the budget and stall the
	// cursor.
	sort.SliceStable(fresh, func(i, j int) bool {
		return openVikingPos{at: fresh[i].modTime, uri: fresh[i].uri}.before(openVikingPos{at: fresh[j].modTime, uri: fresh[j].uri})
	})
	last := curPos
	emitted := 0
	for i, f := range append(fresh, overlap...) {
		if emitted >= maxPages {
			if i >= len(fresh) {
				// Only best-effort re-reads are left: the pass is complete.
				break
			}
			c.mu.Lock()
			c.truncated = true
			c.mu.Unlock()
			return last.cursor(true, cur), nil
		}
		body, ok, err := c.read(ctx, base, header, f.uri)
		if err != nil {
			return cur, err
		}
		if ok {
			if err := emit(openVikingPage(f, body)); err != nil {
				return cur, err
			}
			emitted++
		}
		// Files with no modification time sort first and advance the cursor
		// by URI alone, so a capped first or full sync made of them resumes
		// past the ones it read instead of re-reading the same pages.
		if i < len(fresh) && (!last.set() || last.before(openVikingPos{at: f.modTime, uri: f.uri})) {
			last = openVikingPos{at: f.modTime, uri: f.uri}
		}
	}
	return last.cursor(false, cur), nil
}

// openVikingPos is a position in the (modification time, URI) order fresh
// files are read in. The cursor stores one: the time alone after a complete
// pass, time and URI after a sync stopped by max_pages, so files sharing the
// last timestamp read are not re-read from the start or skipped.
type openVikingPos struct {
	at  time.Time
	uri string
}

func (p openVikingPos) before(q openVikingPos) bool {
	if !p.at.Equal(q.at) {
		return p.at.Before(q.at)
	}
	// A time-only position covers every file at that time.
	return p.uri != "" && p.uri < q.uri
}

// set reports whether p names a position: a time, a URI, or both. A
// position with no time but a URI lies among the files that have no
// modification time, which sort before every timed file.
func (p openVikingPos) set() bool {
	return !p.at.IsZero() || p.uri != ""
}

func (p openVikingPos) cursor(withURI bool, cur Cursor) Cursor {
	if !p.set() {
		return cur
	}
	s := p.at.UTC().Format(time.RFC3339Nano)
	// A position among files with no modification time needs its URI even
	// after a complete pass: the zero time alone would cover none of them.
	if (withURI || p.at.IsZero()) && p.uri != "" {
		s += " " + p.uri
	}
	return Cursor(s)
}

func parseOpenVikingCursor(cur Cursor) openVikingPos {
	ts, uri, _ := strings.Cut(string(cur), " ")
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return openVikingPos{}
	}
	return openVikingPos{at: t, uri: uri}
}

func openVikingPage(f openVikingFile, body string) Page {
	title := strings.TrimSuffix(f.name, path.Ext(f.name))
	if title == "" {
		title = f.name
	}
	rel := strings.TrimPrefix(f.uri, f.root)
	dirs := []string{strings.TrimSuffix(f.root, "/")}
	if d := path.Dir(rel); d != "." && d != "/" {
		dirs = append(dirs, strings.Split(d, "/")...)
	}
	return Page{
		ID:        f.uri,
		Title:     title,
		URL:       f.uri,
		Markdown:  body,
		UpdatedAt: f.modTime,
		Path:      dirs,
		Attrs:     map[string]string{"viking_uri": f.uri, "viking_root": f.root},
	}
}
