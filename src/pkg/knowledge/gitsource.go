package knowledge

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux/upstreamproxy"
	"github.com/hivecommons/hive/pkg/netguard"
)

const (
	// gitSourceCloneTimeout caps how long the initial clone can take.
	gitSourceCloneTimeout = 120 * time.Second

	gitAllowedProtocols = "https"

	// gitSourceSyncInterval is how often we pull updates from the remote.
	gitSourceSyncInterval = 5 * time.Minute

	// gitSourceCacheDir is where cloned repos live under the knowledge data dir.
	gitSourceCacheDir = "git-sources"
)

// GitSourceConfig describes a remote git repository (or subdirectory within one)
// that should be indexed as a knowledge source. Any layer can have git sources.
type GitSourceConfig struct {
	Name    string    `yaml:"name"    json:"name"`
	URL     string    `yaml:"url"     json:"url"`
	Branch  string    `yaml:"branch"  json:"branch,omitempty"`
	Subpath string    `yaml:"subpath" json:"subpath,omitempty"`
	Layer   LayerType `yaml:"layer"   json:"layer"`
}

// GitSource manages a single cloned git repository used as a knowledge source.
// It handles cloning, periodic pulling, and exposes the indexed markdown via
// an embedded FileStore.
type GitSource struct {
	config       GitSourceConfig
	cloneDir     string
	indexDir     string
	store        *FileStore
	logger       *slog.Logger
	mu           sync.RWMutex
	syncMu       sync.Mutex
	failureSince time.Time
	historyOnly  bool
	ready        bool
}

// ErrGitSourceHistory marks a sync whose pull and reindex succeeded but whose
// full-history fetch failed: content is current, only freshness is unknown.
// Callers may keep serving pages when errors.Is(err, ErrGitSourceHistory).
var ErrGitSourceHistory = errors.New("fetching history")

// NewGitSource creates a git source. Call Init() to clone the repo and start
// the FileStore. The clone lands under baseDir/git-sources/<slug>.
func NewGitSource(config GitSourceConfig, baseDir string, logger *slog.Logger) *GitSource {
	config.URL = strings.TrimSpace(config.URL)
	slug := gitSourceSlug(config.URL, config.Subpath)
	cloneDir := filepath.Join(baseDir, gitSourceCacheDir, slug)

	indexDir := cloneDir
	if config.Subpath != "" {
		indexDir = filepath.Join(cloneDir, config.Subpath)
	}

	if config.Branch == "" {
		config.Branch = "main"
	}

	return &GitSource{
		config:   config,
		cloneDir: cloneDir,
		indexDir: indexDir,
		logger:   logger,
	}
}

// gitSourcePartialCloneFilter is the object filter used for sparse subpath
// clones; history upgrades must reuse it (see gitSourceHistoryFetchArgs).
const gitSourcePartialCloneFilter = "blob:none"

// Init clones the repo (or reuses an existing clone) and creates the FileStore.
func (g *GitSource) Init(ctx context.Context) error {
	if err := ValidateGitSourceURLContext(ctx, g.config.URL); err != nil {
		return fmt.Errorf("git source %s: invalid url: %w", g.config.Name, err)
	}
	if err := ValidateGitSourceBranch(g.config.Branch); err != nil {
		return fmt.Errorf("git source %s: invalid branch: %w", g.config.Name, err)
	}

	if err := g.ensureCloned(ctx); err != nil {
		return fmt.Errorf("git source %s: clone failed: %w", g.config.Name, err)
	}
	if err := gitSourceEnsureFullHistory(ctx, g.cloneDir, g.config.URL, g.config.Branch); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		g.logger.Warn("git source history unavailable; freshness may be unknown", "name", g.config.Name, "error", err)
	}

	if _, err := os.Stat(g.indexDir); err != nil {
		return fmt.Errorf("git source %s: subpath %q not found after clone: %w",
			g.config.Name, g.config.Subpath, err)
	}

	store, err := newGitSourceFileStore(g.indexDir, g.cloneDir, g.config.Name, g.logger)
	if err != nil {
		return fmt.Errorf("git source %s: index failed: %w", g.config.Name, err)
	}

	g.mu.Lock()
	g.store = store
	g.ready = true
	g.mu.Unlock()

	g.logger.Info("git source ready",
		"name", g.config.Name,
		"url", g.config.URL,
		"subpath", g.config.Subpath,
		"layer", g.config.Layer,
		"pages", store.Stats().TotalPages,
	)
	return nil
}

// Store returns the underlying FileStore, or nil if not yet initialized.
func (g *GitSource) Store() *FileStore {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.store
}

// Ready returns true if the git source has been cloned and indexed.
func (g *GitSource) Ready() bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.ready
}

// Config returns the source configuration.
func (g *GitSource) Config() GitSourceConfig {
	return g.config
}

// CloneDir returns the local filesystem path where the repo is cloned.
func (g *GitSource) CloneDir() string {
	return g.cloneDir
}

// Sync pulls the latest changes and reindexes.
func (g *GitSource) Sync(ctx context.Context) (err error) {
	g.syncMu.Lock()
	defer g.syncMu.Unlock()
	defer func() { g.recordSyncResult(ctx, err) }()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !isGitRepo(g.cloneDir) {
		return fmt.Errorf("clone dir %s is not a git repo", g.cloneDir)
	}

	if err := gitSourcePull(ctx, g.cloneDir, g.config.URL); err != nil {
		return fmt.Errorf("git source %s: pull failed: %w", g.config.Name, err)
	}
	historyErr := gitSourceEnsureFullHistory(ctx, g.cloneDir, g.config.URL, g.config.Branch)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if historyErr != nil {
		g.logger.Warn("git source history unavailable; freshness may be unknown", "name", g.config.Name, "error", historyErr)
	}

	g.mu.RLock()
	store := g.store
	g.mu.RUnlock()

	if store != nil {
		store.Reindex()
	}
	if historyErr != nil {
		return fmt.Errorf("git source %s: %w: %w", g.config.Name, ErrGitSourceHistory, historyErr)
	}
	return nil
}

func (g *GitSource) recordSyncResult(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.historyOnly = errors.Is(err, ErrGitSourceHistory)
	if err == nil {
		g.failureSince = time.Time{}
	} else if g.failureSince.IsZero() {
		g.failureSince = time.Now()
	}
}

func newGitSourceFileStore(indexDir, cloneDir, name string, logger *slog.Logger) (*FileStore, error) {
	absoluteCloneDir, err := filepath.Abs(cloneDir)
	if err != nil {
		return nil, err
	}
	absoluteIndexDir, err := filepath.Abs(indexDir)
	if err != nil {
		return nil, err
	}
	scope, err := filepath.Rel(absoluteCloneDir, absoluteIndexDir)
	if err != nil {
		return nil, err
	}
	times := &gitCommitTimes{cloneDir: absoluteCloneDir, scope: filepath.ToSlash(scope), logger: logger}
	return newFileStore(indexDir, name, logger, times.snapshot)
}

// gitCommitTimes resolves each file's last commit time in a git source clone.
// One history pass per HEAD fills the cache; reindexes at an unchanged HEAD
// reuse it without running git log again.
type gitCommitTimes struct {
	cloneDir string
	scope    string // index dir relative to cloneDir; "." for the whole clone
	logger   *slog.Logger

	// loadMu serializes history passes so concurrent reindexes at a new HEAD
	// run one pass between them. It is never held together with mu.
	loadMu sync.Mutex

	mu    sync.Mutex
	head  string
	times map[string]time.Time // immutable once published for head
}

// snapshot returns a per-reindex lookup pinned to the current HEAD. Freshness
// is unknown (zero) when history is shallow or HEAD cannot be resolved.
func (c *gitCommitTimes) snapshot() func(string) time.Time {
	unknown := func(string) time.Time { return time.Time{} }
	// A shallow boundary attributes unchanged files to the boundary commit.
	if shallow, err := gitIsShallow(c.cloneDir); err != nil || shallow {
		return unknown
	}
	out, err := c.git("rev-parse", "--verify", "HEAD")
	head := strings.TrimSpace(string(out))
	if err != nil || head == "" {
		return unknown
	}
	times := c.timesFor(head)
	return func(path string) time.Time { return c.lookup(times, path) }
}

// timesFor returns the per-file commit times for head, running the history
// pass only when head has no cached result yet.
func (c *gitCommitTimes) timesFor(head string) map[string]time.Time {
	if times, ok := c.cached(head); ok {
		return times
	}
	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	if times, ok := c.cached(head); ok {
		return times
	}
	times, err := c.loadHistory(head)
	// History is immutable for a pinned HEAD, so a failed pass is cached as
	// unknown too and logged once per HEAD instead of once per reindex.
	if err != nil {
		c.logger.Warn("git source file history unavailable; freshness unknown until HEAD changes", "head", head, "error", err)
		times = map[string]time.Time{}
	}
	c.mu.Lock()
	c.head = head
	c.times = times
	c.mu.Unlock()
	return times
}

func (c *gitCommitTimes) cached(head string) (map[string]time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.head == head && c.times != nil {
		return c.times, true
	}
	return nil, false
}

// gitHistoryHeaderToken is the empty token %x00 puts before each commit in
// `git log -z` output. Git never emits an empty path, so it is unambiguous.
const gitHistoryHeaderToken = ""

// loadHistory walks the history of head once, newest commit first, and keeps
// the first commit time seen for each path under scope.
func (c *gitCommitTimes) loadHistory(head string) (map[string]time.Time, error) {
	args := []string{"--literal-pathspecs", "log", "-z", "--no-renames", "--no-show-signature", "--format=%x00%ct", "--name-only", head}
	if c.scope != "" && c.scope != "." {
		args = append(args, "--", c.scope)
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitPullTimeout)
	defer cancel()
	cmd := c.command(ctx, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	times, parseErr := parseGitHistoryTimes(stdout)
	if parseErr != nil {
		// Drain so git is not blocked writing to a pipe nobody reads.
		_, _ = io.Copy(io.Discard, stdout)
	}
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	if parseErr != nil {
		return nil, parseErr
	}
	return times, nil
}

// parseGitHistoryTimes reads `git log -z --format=%x00%ct --name-only` output:
// each commit is an empty token, its committer time, then its paths, the first
// of which carries a leading newline.
func parseGitHistoryTimes(r io.Reader) (map[string]time.Time, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, 0); i >= 0 {
			return i + 1, data[:i], nil
		}
		if atEOF && len(data) > 0 {
			return len(data), data, nil
		}
		return 0, nil, nil
	})
	times := make(map[string]time.Time)
	var current time.Time
	expectTime, firstPath := false, false
	for scanner.Scan() {
		token := scanner.Text()
		switch {
		case expectTime:
			seconds, err := strconv.ParseInt(strings.TrimSpace(token), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("parsing commit time %q: %w", token, err)
			}
			current = time.Unix(seconds, 0).UTC()
			expectTime, firstPath = false, true
		case token == gitHistoryHeaderToken:
			expectTime = true
		default:
			if firstPath {
				token = strings.TrimPrefix(token, "\n")
				firstPath = false
			}
			if _, seen := times[token]; !seen {
				times[token] = current
			}
		}
	}
	return times, scanner.Err()
}

func (c *gitCommitTimes) lookup(times map[string]time.Time, path string) time.Time {
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return time.Time{}
	}
	rel, err := filepath.Rel(c.cloneDir, absolutePath)
	if err != nil {
		return time.Time{}
	}
	return times[filepath.ToSlash(rel)]
}

// git runs a local-only git command against the clone: no lazy fetches and
// no transport protocols, so reads never reach the network.
func (c *gitCommitTimes) git(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitPullTimeout)
	defer cancel()
	return c.command(ctx, args...).Output()
}

func (c *gitCommitTimes) command(ctx context.Context, args ...string) *exec.Cmd {
	base := []string{"--git-dir=" + filepath.Join(c.cloneDir, gitDirName), "--work-tree=" + c.cloneDir, "--no-replace-objects"}
	cmd := exec.CommandContext(ctx, "git", append(base, args...)...)
	cmd.Dir = c.cloneDir
	cmd.Env = append(gitSourceEnv(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	return cmd
}

// StartSyncLoop runs periodic git pull + reindex until ctx is cancelled.
func (g *GitSource) StartSyncLoop(ctx context.Context) {
	ticker := time.NewTicker(gitSourceSyncInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := g.Sync(ctx); err != nil {
				g.logger.Warn("git source sync failed",
					"name", g.config.Name,
					"error", err,
				)
			} else {
				g.logger.Debug("git source synced", "name", g.config.Name)
			}
		}
	}
}

// ensureCloned does a fresh clone or reuses an existing one.
func (g *GitSource) ensureCloned(ctx context.Context) error {
	if isGitRepo(g.cloneDir) {
		g.logger.Info("git source already cloned, pulling latest",
			"name", g.config.Name,
			"dir", g.cloneDir,
		)
		return gitSourcePull(ctx, g.cloneDir, g.config.URL)
	}

	if err := os.MkdirAll(filepath.Dir(g.cloneDir), 0o755); err != nil {
		return fmt.Errorf("creating parent dir: %w", err)
	}

	cloneCtx, cancel := context.WithTimeout(ctx, gitSourceCloneTimeout)
	defer cancel()

	args := []string{"clone", "--branch", g.config.Branch}

	if g.config.Subpath != "" {
		args = append(args, "--filter="+gitSourcePartialCloneFilter, "--sparse")
	}

	args = append(args, "--", g.config.URL, g.cloneDir)

	pin, err := gitSourcePinArgs(cloneCtx, g.config.URL)
	if err != nil {
		return fmt.Errorf("git clone: %w", err)
	}
	cmd := exec.CommandContext(cloneCtx, "git", gitCmdArgs(append(pin, args...)...)...)
	cmd.Env = gitSourceEnv()

	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git clone: %s: %w", strings.TrimSpace(string(output)), err)
	}

	if g.config.Subpath != "" {
		if err := g.setupSparseCheckout(cloneCtx); err != nil {
			return err
		}
	}

	g.logger.Info("git source cloned",
		"name", g.config.Name,
		"url", g.config.URL,
		"branch", g.config.Branch,
		"dir", g.cloneDir,
	)
	return nil
}

// gitSourceLsRemote runs `git ls-remote --symref <url> HEAD`; a var so tests
// can fake the remote.
var gitSourceLsRemote = func(ctx context.Context, url string) ([]byte, error) {
	lsCtx, cancel := context.WithTimeout(ctx, gitSourceLookupTimeout*2)
	defer cancel()
	pin, err := gitSourcePinArgs(lsCtx, url)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(lsCtx, "git", gitCmdArgs(append(pin, "ls-remote", "--symref", "--", url, "HEAD")...)...)
	cmd.Env = gitSourceEnv()
	return cmd.CombinedOutput()
}

// parseGitSymrefHead extracts <name> from the `ref: refs/heads/<name>\tHEAD`
// line of `git ls-remote --symref` output.
func parseGitSymrefHead(out string) string {
	for _, line := range strings.Split(out, "\n") {
		ref, rest, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || strings.TrimSpace(rest) != "HEAD" || !strings.HasPrefix(ref, "ref: refs/heads/") {
			continue
		}
		return strings.TrimPrefix(ref, "ref: refs/heads/")
	}
	return ""
}

// resolveGitSourceDefaultBranch returns the remote's default branch. It falls
// back to "main" only when the remote answers without a HEAD symref; a failing
// ls-remote (unreachable, auth, not found) is returned to the caller.
func resolveGitSourceDefaultBranch(ctx context.Context, url string) (string, error) {
	out, err := gitSourceLsRemote(ctx, url)
	if err != nil {
		return "", fmt.Errorf("git ls-remote: %s: %w", strings.TrimSpace(string(out)), err)
	}
	if branch := parseGitSymrefHead(string(out)); branch != "" {
		return branch, nil
	}
	return "main", nil
}

// setupSparseCheckout configures sparse-checkout so only the subpath is
// materialized on disk. This avoids downloading the full repo contents.
func (g *GitSource) setupSparseCheckout(ctx context.Context) error {
	initCmd := exec.CommandContext(ctx, "git", "sparse-checkout", "init", "--cone")
	initCmd.Dir = g.cloneDir
	initCmd.Env = gitSourceEnv()
	if out, err := initCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("sparse-checkout init: %s: %w", strings.TrimSpace(string(out)), err)
	}

	setCmd := exec.CommandContext(ctx, "git", "sparse-checkout", "set", g.config.Subpath)
	setCmd.Dir = g.cloneDir
	setCmd.Env = gitSourceEnv()
	if out, err := setCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("sparse-checkout set: %s: %w", strings.TrimSpace(string(out)), err)
	}

	return nil
}

// ValidateGitSourceURL enforces the transports permitted for git-backed knowledge sources.
// It also blocks private/loopback destinations to prevent SSRF via git clone.
func ValidateGitSourceURL(raw string) error {
	return ValidateGitSourceURLContext(context.Background(), raw)
}

// ValidateGitSourceURLContext is ValidateGitSourceURL with a caller-supplied
// context, so the SSRF DNS lookup inherits the request's deadline and
// cancellation instead of running unbounded on a background context.
func ValidateGitSourceURLContext(ctx context.Context, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("git URL is required")
	}
	if strings.HasPrefix(trimmed, "-") {
		return fmt.Errorf("git URL must not start with '-'")
	}
	if isSCPStyleGitURL(trimmed) {
		return fmt.Errorf("git URL scp-like syntax is not allowed")
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("git URL is invalid")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && (scheme != "http" || !allowPrivateGitSource()) {
		if scheme == "" {
			return fmt.Errorf("git URL scheme is required")
		}
		return fmt.Errorf("git URL scheme %q is not allowed", scheme)
	}
	if parsed.Host == "" {
		return fmt.Errorf("git URL host is required")
	}
	if gitURLContainsTransportHelperSeparator(trimmed) {
		return fmt.Errorf("git URL must not contain git transport helper separator")
	}

	// SSRF: reject private/loopback/link-local hosts so a git knowledge source
	// can't be pointed at the pod network, internal services, or the cloud
	// metadata endpoint (169.254.169.254). Mirrors the document-import guard.
	// Operators running a legitimately-internal Git server (e.g. an in-cluster
	// GitLab) set HIVE_ALLOW_PRIVATE_GIT_SOURCE=true to opt in; default is
	// fail-closed.
	if !allowPrivateGitSource() && gitSourceHostResolvesPrivate(ctx, parsed.Hostname()) {
		return fmt.Errorf("git URL host resolves to a private/internal address (set HIVE_ALLOW_PRIVATE_GIT_SOURCE=true for an internal Git server)")
	}

	return nil
}

// gitSourceResolver is the DNS lookup used by the SSRF check, replaceable in
// tests. Mirrors the dashboard's privateURLResolver seam.
var gitSourceResolver = func(ctx context.Context, host string) ([]string, error) {
	return net.DefaultResolver.LookupHost(ctx, host)
}

// gitSourceLookupTimeout bounds the SSRF DNS lookup so a slow or hostile
// resolver cannot stall the request that triggered validation.
const gitSourceLookupTimeout = 5 * time.Second

// gitSourceHostResolvesPrivate reports whether host is private either as an IP
// literal or by DNS resolution.
//
// SECURITY (audit F8, CWE-918): the literal check alone was the whole defense,
// and its comment argued DNS was skipped "to avoid a rebinding TOCTOU". That
// reasoning is inverted — declining to resolve does not avoid rebinding, it
// removes the check altogether, so `http://internal.attacker.tld/` resolving to
// 169.254.169.254 validated cleanly. Resolving narrows the window to a genuine
// rebind race; not resolving leaves the front door open.
//
// Fails CLOSED on lookup error.
func gitSourceHostResolvesPrivate(ctx context.Context, host string) bool {
	if gitSourceHostIsPrivate(host) {
		return true
	}
	// An IP literal was fully decided above; no DNS to consult. This must also
	// recognise the legacy IPv4 encodings (single-integer, octal, hex,
	// shortened dotted) that gitSourceHostIsPrivate accepts but net.ParseIP
	// rejects — otherwise a public literal like "010.010.010.010" falls through
	// to a DNS lookup that cannot resolve, and the fail-closed branch below
	// misreports it as private.
	if net.ParseIP(strings.Trim(host, "[]")) != nil {
		return false
	}
	if _, ok := parseGitSourceIPv4Literal(strings.Trim(host, "[]")); ok {
		return false
	}
	lookupCtx, cancel := context.WithTimeout(ctx, gitSourceLookupTimeout)
	defer cancel()
	addrs, err := gitSourceResolver(lookupCtx, host)
	if err != nil {
		return true
	}
	for _, addr := range addrs {
		if gitSourceHostIsPrivate(addr) {
			return true
		}
	}
	return false
}

// ValidateGitSourceBranch rejects branch values that git could parse as
// command-line options when passed as the argument to `git clone --branch`.
func ValidateGitSourceBranch(branch string) error {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return fmt.Errorf("git branch is required")
	}
	if strings.HasPrefix(branch, "-") {
		return fmt.Errorf("git branch must not start with '-'")
	}
	return nil
}

// allowPrivateGitSource reports whether a git knowledge source pointing at a
// private/internal address is permitted. Default false (fail-closed).
func allowPrivateGitSource() bool {
	return os.Getenv("HIVE_ALLOW_PRIVATE_GIT_SOURCE") == "true"
}

// gitSourceHostIsPrivate reports whether host is a loopback/private/link-local
// literal IP or "localhost". It also recognizes legacy IPv4 encodings accepted
// by libcurl/git (single-integer, octal, hex, and shortened dotted forms). A DNS
// name is treated as public here; DNS resolution at validation time cannot
// prevent a later rebinding before git clone resolves the host.
func gitSourceHostIsPrivate(host string) bool {
	host = strings.ToLower(strings.Trim(host, "[]"))
	if zoneStart := strings.LastIndex(host, "%"); zoneStart > -1 && strings.Contains(host, ":") {
		host = host[:zoneStart]
	}
	if host == "" || host == "localhost" {
		return host == "localhost"
	}
	ip := net.ParseIP(host)
	if ip == nil {
		var ok bool
		ip, ok = parseGitSourceIPv4Literal(host)
		if !ok {
			return false
		}
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
		if v4[0] == 0 {
			return true
		}
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()
}

func parseGitSourceIPv4Literal(host string) (net.IP, bool) {
	if strings.Contains(host, ":") {
		return nil, false
	}
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return nil, false
	}

	nums := make([]uint64, len(parts))
	for i, part := range parts {
		if part == "" {
			return nil, false
		}
		n, err := strconv.ParseUint(part, 0, 32)
		if err != nil {
			return nil, false
		}
		nums[i] = n
	}

	var value uint64
	switch len(nums) {
	case 1:
		value = nums[0]
	case 2:
		if nums[0] > 0xff || nums[1] > 0xffffff {
			return nil, false
		}
		value = nums[0]<<24 | nums[1]
	case 3:
		if nums[0] > 0xff || nums[1] > 0xff || nums[2] > 0xffff {
			return nil, false
		}
		value = nums[0]<<24 | nums[1]<<16 | nums[2]
	case 4:
		for _, n := range nums {
			if n > 0xff {
				return nil, false
			}
		}
		value = nums[0]<<24 | nums[1]<<16 | nums[2]<<8 | nums[3]
	default:
		return nil, false
	}
	if value > 0xffffffff {
		return nil, false
	}

	return net.IPv4(byte(value>>24), byte(value>>16), byte(value>>8), byte(value)), true // #nosec G115 -- value <= 0xffffffff is checked above; each shift-and-truncate extracts one octet by design
}

func gitURLContainsTransportHelperSeparator(raw string) bool {
	inIPv6Literal := false
	for i := 0; i < len(raw)-1; i++ {
		switch raw[i] {
		case '[':
			inIPv6Literal = true
		case ']':
			inIPv6Literal = false
		}
		if !inIPv6Literal && raw[i] == ':' && raw[i+1] == ':' {
			return true
		}
	}
	return false
}

func isSCPStyleGitURL(raw string) bool {
	if strings.Contains(raw, "://") {
		return false
	}
	at := strings.Index(raw, "@")
	colon := strings.Index(raw, ":")
	return at > 0 && colon > at+1
}

// gitNoRedirectArgs are the leading `git -c …` overrides that forbid a remote
// from bouncing a fetch to a different host AFTER the URL has passed validation.
//
// AUDIT F8 (residual). The DNS-pinning fix closed the "resolve the validated
// hostname to 127.0.0.1" hole, but validation still only inspects the URL the
// operator configured. git follows HTTP 3xx by default, so a public, allow-listed
// remote can answer the very first request with `302 Location:
// http://169.254.169.254/…` (or any in-cluster service) and git will happily
// re-issue the request there — with credentials, and with every URL/DNS check
// already behind it. `http.followRedirects=false` makes git treat a redirect as
// an error instead of a destination, so a validated URL is the ONLY URL fetched.
//
// This is passed as `-c` args rather than an env var because there is no
// GIT_HTTP_FOLLOW_REDIRECTS; http.followRedirects is config-only, and repo-local
// config is attacker-influenced on a re-used clone dir whereas `-c` on the
// command line wins over every config file.
var gitNoRedirectArgs = []string{"-c", "http.followRedirects=false"}

// gitCmdArgs prefixes a git argument list with the redirect suppression above.
// Every git invocation that talks to a REMOTE must go through this.
func gitCmdArgs(args ...string) []string {
	return append(append([]string{}, gitNoRedirectArgs...), args...)
}

const (
	// gitHTTPSPort and gitHTTPPort are the ports git dials for a remote URL
	// that names none.
	gitHTTPSPort = "443"
	gitHTTPPort  = "80"

	// gitCurlResolveConfig is the git config key (git 2.37+) that hands
	// libcurl a CURLOPT_RESOLVE entry, so curl connects to the listed
	// addresses for host:port instead of looking the name up itself.
	gitCurlResolveConfig = "http.curloptResolve"
)

// gitSourceOptInRefusedReasons are the address classes refused even when the
// operator set HIVE_ALLOW_PRIVATE_GIT_SOURCE. The opt-in exists for an
// internal Git server on a private, loopback or carrier-grade NAT address; no
// Git server lives on link-local (cloud instance metadata), multicast or an
// unspecified address, so those stay refused.
var gitSourceOptInRefusedReasons = map[string]bool{
	netguard.ReasonLinkLocal:   true,
	netguard.ReasonMulticast:   true,
	netguard.ReasonUnspecified: true,
	netguard.ReasonThisNetwork: true,
	netguard.ReasonBroadcast:   true,
}

// gitSourceRefuse is the dial-time check for a resolved "ip:port" target.
// By default every class netguard names is refused; with the operator opt-in
// only gitSourceOptInRefusedReasons are.
func gitSourceRefuse(_ context.Context, target string) bool {
	host, _, err := net.SplitHostPort(target)
	if err != nil {
		return true
	}
	addr, ok := netguard.ParseHostLiteral(host)
	if !ok {
		return true
	}
	reason := netguard.DenyReason(addr)
	if allowPrivateGitSource() {
		return gitSourceOptInRefusedReasons[reason]
	}
	return reason != ""
}

// gitSourcePinArgs closes the rebinding window between validating a git
// source URL and git connecting to it (#19221, part of #18986).
// ValidateGitSourceURLContext resolves the host, and git (libcurl) used to
// resolve it again on every clone, ls-remote and pull, so a name whose
// answer changed between the two lookups was checked as public and fetched
// as private. This resolves the host once through gitSourceResolver, refuses
// the fetch when any answer is barred or the lookup fails or comes back empty
// (fail closed), and returns the leading `-c http.curloptResolve=...` override
// that makes curl connect only to the addresses it checked. Redirects are
// already refused by gitNoRedirectArgs, so the pinned host is the only host
// the command talks to.
//
// An IP-literal host needs no pin (curl does not resolve it); it is still
// classified here. Behind an upstream forward proxy (gitSourceEnv) curl
// connects to the proxy and the proxy resolves the target, the same documented
// limit as netguard.PinnedDialer.Transport.
func gitSourcePinArgs(ctx context.Context, rawURL string) ([]string, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("%w: git URL host is required", netguard.ErrRefused)
	}
	host := strings.ToLower(parsed.Hostname())
	port := parsed.Port()
	if port == "" {
		port = gitHTTPSPort
		if strings.EqualFold(parsed.Scheme, "http") {
			port = gitHTTPPort
		}
	}
	lookupCtx, cancel := context.WithTimeout(ctx, gitSourceLookupTimeout)
	defer cancel()
	targets, err := netguard.PinnedDialer{
		Resolve: func(ctx context.Context, h string) ([]string, error) { return gitSourceResolver(ctx, h) },
		Refuse:  gitSourceRefuse,
	}.Targets(lookupCtx, net.JoinHostPort(host, port))
	if err != nil {
		return nil, err
	}
	if _, literal := netguard.ParseHostLiteral(host); literal {
		return nil, nil
	}
	addrs := make([]string, 0, len(targets))
	for _, t := range targets {
		ip, _, err := net.SplitHostPort(t)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", netguard.ErrRefused, err)
		}
		if strings.Contains(ip, ":") {
			ip = "[" + ip + "]"
		}
		addrs = append(addrs, ip)
	}
	return []string{"-c", gitCurlResolveConfig + "=" + host + ":" + port + ":" + strings.Join(addrs, ",")}, nil
}

func gitSourceEnv() []string {
	allowedProtocols := gitAllowedProtocols
	if allowPrivateGitSource() {
		allowedProtocols += ":http"
	}
	env := append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL="+allowedProtocols,
	)
	// Chain knowledge-source clones through the configured upstream forward
	// proxy for the hosts it names (enterprise GitHub behind a corporate
	// proxy); nil selector appends nothing.
	return append(env, upstreamproxy.Default().GitEnv()...)
}

// gitSourceSlug creates a filesystem-safe directory name from a git URL + subpath.
func gitSourceSlug(url, subpath string) string {
	s := url
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimSuffix(s, ".git")
	s = strings.ReplaceAll(s, "/", "_")
	s = strings.ReplaceAll(s, ":", "_")

	if subpath != "" {
		sub := strings.ReplaceAll(subpath, "/", "_")
		s = s + "__" + sub
	}
	return s
}

// GitSourceInfo describes a connected git source for the dashboard.
type GitSourceInfo struct {
	Name         string    `json:"name"`
	URL          string    `json:"url"`
	Branch       string    `json:"branch"`
	Subpath      string    `json:"subpath"`
	Layer        LayerType `json:"layer"`
	CloneDir     string    `json:"clone_dir"`
	Ready        bool      `json:"ready"`
	Pages        int       `json:"pages"`
	FailureSince time.Time `json:"failure_since"`
	// HistoryOnly is true when the latest failure was only the full-history
	// fetch: facts are current, but their freshness is unknown.
	HistoryOnly bool `json:"history_only,omitempty"`
}

// Info returns dashboard-friendly info about this git source.
func (g *GitSource) Info() GitSourceInfo {
	g.mu.RLock()
	info := GitSourceInfo{
		Name:         g.config.Name,
		URL:          g.config.URL,
		Branch:       g.config.Branch,
		Subpath:      g.config.Subpath,
		Layer:        g.config.Layer,
		CloneDir:     g.cloneDir,
		Ready:        g.ready,
		FailureSince: g.failureSince,
		HistoryOnly:  g.historyOnly,
	}
	store := g.store
	g.mu.RUnlock()
	if info.Ready && store != nil {
		info.Pages = store.Stats().TotalPages
	}
	return info
}
