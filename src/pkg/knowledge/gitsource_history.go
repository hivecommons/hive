package knowledge

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// gitHistoryTimeout bounds one local history read (rev-parse or log).
	gitHistoryTimeout = 30 * time.Second

	// gitUnshallowRetry is how long a failed unshallow fetch waits before the
	// next sync tries again, so a remote that refuses deep fetches is not hit
	// with a full-history fetch every sync interval.
	gitUnshallowRetry = time.Hour
)

// gitHistoryRun runs a local, read-only git command in dir; a var so tests
// can count history passes. Lazy blob fetches and every transport are
// disabled, so a history read never reaches the network: the later
// GIT_ALLOW_PROTOCOL entry (empty, no protocol allowed) wins over the one
// gitSourceEnv sets.
var gitHistoryRun = func(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-replace-objects", "--literal-pathspecs"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(gitSourceEnv(), "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	return cmd.Output()
}

// gitSourceIsShallow reports whether the clone in dir has truncated history.
func gitSourceIsShallow(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, gitDirName, "shallow"))
	return err == nil
}

// gitCommitTimes maps each file under a git source's index root to the time
// of the last commit that touched it. It reads the whole history in one
// `git log` pass per HEAD and caches the result until HEAD moves.
type gitCommitTimes struct {
	cloneDir string
	subpath  string // slash-separated, relative to cloneDir; "" for the whole repo

	mu    sync.Mutex
	head  string
	times map[string]time.Time
}

func newGitCommitTimes(cloneDir, subpath string) *gitCommitTimes {
	sub := ""
	if subpath != "" {
		sub = strings.Trim(filepath.ToSlash(filepath.Clean(subpath)), "/")
		if sub == "." {
			sub = ""
		}
	}
	return &gitCommitTimes{cloneDir: cloneDir, subpath: sub}
}

// snapshot returns last-commit times keyed by slash-separated path relative
// to the index root. It returns nil when history is unavailable (shallow
// clone, no HEAD, git failure); callers treat a missing entry as unknown
// freshness, never as the clone time.
func (c *gitCommitTimes) snapshot() map[string]time.Time {
	if gitSourceIsShallow(c.cloneDir) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitHistoryTimeout)
	defer cancel()

	out, err := gitHistoryRun(ctx, c.cloneDir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil
	}
	head := strings.TrimSpace(string(out))
	if head == "" {
		return nil
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if head == c.head && c.times != nil {
		return c.times
	}

	pathspec := c.subpath
	if pathspec == "" {
		pathspec = "."
	}
	out, err = gitHistoryRun(ctx, c.cloneDir, "log", "-z", "--no-renames", "--format=%x00%ct", "--name-only", head, "--", pathspec)
	if err != nil {
		return nil
	}
	c.head = head
	c.times = parseGitLogCommitTimes(out, c.subpath)
	return c.times
}

// parseGitLogCommitTimes parses `git log -z --format=%x00%ct --name-only`
// output (newest commit first). Each commit is "\x00<ct>\x00\n" followed by
// NUL-terminated paths, so an empty token marks the next token as a commit
// time. The first time a path appears is its last commit.
func parseGitLogCommitTimes(out []byte, subpath string) map[string]time.Time {
	prefix := ""
	if subpath != "" {
		prefix = subpath + "/"
	}
	times := make(map[string]time.Time)
	var current time.Time
	expectTime := false
	for _, tok := range strings.Split(string(out), "\x00") {
		if tok == "" {
			expectTime = true
			continue
		}
		if expectTime {
			expectTime = false
			if secs, err := strconv.ParseInt(strings.TrimSpace(tok), 10, 64); err == nil {
				current = time.Unix(secs, 0).UTC()
			} else {
				current = time.Time{}
			}
			continue
		}
		path := strings.TrimPrefix(tok, "\n")
		if current.IsZero() || !strings.HasPrefix(path, prefix) {
			continue
		}
		rel := strings.TrimPrefix(path, prefix)
		if _, seen := times[rel]; !seen {
			times[rel] = current
		}
	}
	return times
}

// ensureHistory deepens a shallow clone so last-commit times are available.
// A failure only leaves freshness unknown: it is logged, never returned, so
// the source keeps syncing and emitting pages. After a failure the fetch is
// not retried for gitUnshallowRetry.
func (g *GitSource) ensureHistory(ctx context.Context) {
	if !gitSourceIsShallow(g.cloneDir) {
		return
	}
	g.mu.RLock()
	last := g.unshallowFailedAt
	g.mu.RUnlock()
	if !last.IsZero() && time.Since(last) < gitUnshallowRetry {
		return
	}

	err := gitSourceUnshallow(ctx, g.cloneDir, g.config.URL)

	g.mu.Lock()
	if err != nil {
		g.unshallowFailedAt = time.Now()
	} else {
		g.unshallowFailedAt = time.Time{}
	}
	g.mu.Unlock()
	if err != nil {
		g.logger.Warn("git source history unavailable; freshness unknown",
			"name", g.config.Name,
			"error", err,
		)
	}
}

// gitSourceUnshallow fetches the full history of a shallow knowledge-source
// clone, pinned to the checked addresses like every other remote command. A
// partial clone keeps its recorded filter, so a sparse source still fetches
// commits and trees only.
var gitSourceUnshallow = func(ctx context.Context, dir, remoteURL string) error {
	fetchCtx, cancel := context.WithTimeout(ctx, gitSourceCloneTimeout)
	defer cancel()
	pin, err := gitSourcePinArgs(fetchCtx, remoteURL)
	if err != nil {
		return fmt.Errorf("git fetch --unshallow: %w", err)
	}
	cmd := exec.CommandContext(fetchCtx, "git", gitCmdArgs(append(pin, "fetch", "--unshallow", "--quiet")...)...)
	cmd.Dir = dir
	cmd.Env = gitSourceEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git fetch --unshallow: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}
