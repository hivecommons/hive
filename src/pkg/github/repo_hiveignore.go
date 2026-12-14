package github

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/pathignore"
)

// HiveignorePath is the committed per-repo ignore file
// (hivecommons/hive#22189), read from the repository root on the default
// branch. Its patterns are added to repo_policies[].ignore_paths as a union.
const HiveignorePath = ".hiveignore"

// HiveignoreTTL is how long a read of .hiveignore (including "no such file")
// is reused before the next lookup reads it again. Every listing asks per
// path, so without the cache one tree walk would be thousands of reads.
var HiveignoreTTL = 10 * time.Minute

// hiveignoreErrorTTL is the shorter reuse for a failed read, so a transient
// API error neither hammers the API nor hides the file for long.
var hiveignoreErrorTTL = time.Minute

// hiveignoreFetchTimeout bounds one read. The lookup runs on the path a
// lane enumerates, so a slow API must not stall it.
const hiveignoreFetchTimeout = 10 * time.Second

type hiveignoreCache struct {
	mu      sync.Mutex
	entries map[string]*hiveignoreEntry
}

type hiveignoreEntry struct {
	patterns  []string
	fetchedAt time.Time
	ttl       time.Duration
	// loading is non-nil while a read is in flight; other callers for the
	// same repo wait on it instead of issuing their own read.
	loading chan struct{}
}

// RepoHiveignorePatterns returns the valid patterns of repo's committed
// .hiveignore, or nil when the file is missing, empty or cannot be read.
// Every failure is fail-open: the caller then applies only the operator's
// ignore_paths, which is the behaviour before the file existed. Invalid
// lines are logged and skipped; the rest of the file still applies. The
// returned slice is shared with the cache and must not be modified.
func (c *Client) RepoHiveignorePatterns(repo string) []string {
	if c == nil || c.client == nil {
		return nil
	}
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return nil
	}
	owner, name := c.splitRepo(repo)
	key := strings.ToLower(owner + "/" + name)

	hc := &c.hiveignore
	hc.mu.Lock()
	if hc.entries == nil {
		hc.entries = make(map[string]*hiveignoreEntry)
	}
	if e := hc.entries[key]; e != nil {
		if e.loading != nil {
			ch := e.loading
			hc.mu.Unlock()
			<-ch
			hc.mu.Lock()
			patterns := e.patterns
			hc.mu.Unlock()
			return patterns
		}
		if time.Since(e.fetchedAt) < e.ttl {
			patterns := e.patterns
			hc.mu.Unlock()
			return patterns
		}
	}
	e := &hiveignoreEntry{loading: make(chan struct{})}
	hc.entries[key] = e
	hc.mu.Unlock()

	patterns, ok := c.fetchHiveignore(owner, name)
	ttl := HiveignoreTTL
	if !ok {
		ttl = hiveignoreErrorTTL
	}
	hc.mu.Lock()
	e.patterns = patterns
	e.fetchedAt = time.Now()
	e.ttl = ttl
	ch := e.loading
	e.loading = nil
	hc.mu.Unlock()
	close(ch)
	return patterns
}

// fetchHiveignore reads and parses .hiveignore from the default branch. ok
// is false only for a read error other than "not found".
func (c *Client) fetchHiveignore(owner, name string) (patterns []string, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), hiveignoreFetchTimeout)
	defer cancel()
	content, err := c.GetFileContentRef(WithRESTCaller(ctx, "hive:hiveignore"), owner, name, HiveignorePath, "")
	if err != nil {
		var ghErr *gh.ErrorResponse
		if errors.As(err, &ghErr) && ghErr.Response != nil && ghErr.Response.StatusCode == http.StatusNotFound {
			return nil, true
		}
		if c.logger != nil {
			c.logger.Warn("repo .hiveignore: read failed; applying only the configured ignore_paths",
				"repo", owner+"/"+name, "error", err)
		}
		return nil, false
	}
	patterns, invalid := pathignore.ParseFile(content)
	if c.logger != nil {
		for _, inv := range invalid {
			c.logger.Warn("repo .hiveignore: skipped invalid pattern",
				"repo", owner+"/"+name, "line", inv.Line, "pattern", inv.Text, "error", inv.Err)
		}
	}
	return patterns, true
}
