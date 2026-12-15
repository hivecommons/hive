package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Shared, content-addressed Python virtualenv cache for sandboxed kicks
// (hivecommons/hive#21499).
//
// Every sandboxed kick used to build its own .venv inside its per-kick
// workspace: ~53k files and 2.3 GiB for a typical Python repo. Two concurrent
// kicks put /data over its file-count guard on their own, and nothing could
// reclaim the trees because the sandbox root is protected from the data
// janitor. A venv is a deterministic function of the repository and its
// lockfile, so builds for the same revision are identical: one entry per
// (repo, lockfile) can be shared by every kick that needs it.
//
// The cache lives OUTSIDE the protected sandbox tree (default
// /data/cache/sandbox-venvs) so the janitor can evict entries. Each kick
// workspace gets .venv as a symlink to its entry. Both the Job and Podman
// launchers mount the cache at the same absolute path inside the sandbox, so
// the link resolves there without exposing the rest of /data.

const (
	// VenvCacheSubdir is the cache location relative to the hive data root.
	VenvCacheSubdir = "cache/sandbox-venvs"
	// VenvDirName is the per-workspace directory (here, a symlink) the agent
	// and its setup commands treat as the project environment.
	VenvDirName = ".venv"
	// VenvProjectEnvironmentEnv tells uv to write the project environment at
	// the shared path even if a setup command removes or replaces the
	// .venv symlink.
	VenvProjectEnvironmentEnv = "UV_PROJECT_ENVIRONMENT"

	// DefaultVenvCacheMaxEntries bounds the number of cached environments.
	DefaultVenvCacheMaxEntries = 8
	// DefaultVenvCacheMaxBytes bounds the total size of the cache. A typical
	// Python venv is ~2.3 GiB; 16 GiB keeps roughly seven active repos.
	DefaultVenvCacheMaxBytes int64 = 16 << 30
	// retainedTranscriptsKeep is how many success transcripts per agent are
	// kept after the workspace itself is torn down.
	retainedTranscriptsKeep = 5
	// retainedTranscriptsSubdir is the dot-directory under the workspace root
	// holding transcripts moved out of torn-down workspaces. The workspace
	// sweep skips dot entries, and the janitor never selects it.
	retainedTranscriptsSubdir = ".hive-transcripts"
)

// venvLockfiles are read in this order and folded into the cache key. A repo
// with none of them has no Python environment to share.
var venvLockfiles = []string{
	"uv.lock",
	"poetry.lock",
	"Pipfile.lock",
	"requirements.txt",
	"pyproject.toml",
}

// VenvCacheRoot resolves the shared venv cache directory. configured (from
// agent_sandbox.venv_cache.dir) wins when set. Otherwise the cache sits beside
// the agents directory on the data volume: <parent-of-workDir>/cache/sandbox-venvs,
// which is /data/cache/sandbox-venvs for the default workDir /data/agents.
func VenvCacheRoot(configured, workDir string) string {
	if strings.TrimSpace(configured) != "" {
		return filepath.Clean(configured)
	}
	if strings.TrimSpace(workDir) == "" {
		workDir = DefaultWorkDir
	}
	dataRoot := filepath.Dir(filepath.Clean(workDir))
	return filepath.Join(dataRoot, filepath.FromSlash(VenvCacheSubdir))
}

// VenvCacheKey hashes the repo identity, Python lockfiles, and extra key files.
// An absent lockfile or an unreadable or unsafe extra file disables sharing.
// Extra file paths must be relative to and resolve within the workspace.
func VenvCacheKey(repo, workspace string, extraFiles ...string) (key string, ok bool) {
	h := sha256.New()
	wrote := false
	for _, name := range venvLockfiles {
		data, err := os.ReadFile(filepath.Join(workspace, name))
		if err != nil {
			continue
		}
		// Length-prefix each piece so concatenation is unambiguous.
		fmt.Fprintf(h, "%d:%s%d:", len(name), name, len(data))
		_, _ = h.Write(data)
		wrote = true
	}
	if !wrote {
		return "", false
	}
	if len(extraFiles) > 0 {
		root, err := os.OpenRoot(workspace)
		if err != nil {
			return "", false
		}
		defer root.Close()
		for _, name := range extraFiles {
			if !filepath.IsLocal(name) {
				return "", false
			}
			info, err := root.Stat(name)
			if err != nil || !info.Mode().IsRegular() {
				return "", false
			}
			data, err := root.ReadFile(name)
			if err != nil {
				return "", false
			}
			fmt.Fprintf(h, "extra:%d:%s%d:", len(name), name, len(data))
			_, _ = h.Write(data)
		}
	}
	fmt.Fprintf(h, "repo:%s", repo)
	sum := hex.EncodeToString(h.Sum(nil))
	// 16 hex characters (64 bits) is plenty for a per-hive cache; collisions
	// would only share an environment between two dependency-identical repos.
	return sum[:16], true
}

// PrepareVenv links workspace/.venv to its content-addressed cache entry and
// touches the entry's last-use time for LRU pruning. It reports the cache
// directory when a shared environment applies. A pre-existing real .venv
// (checked into the repo, or created before hive linked it) is left alone:
// clobbering a repository's own environment is worse than missing the cache.
func PrepareVenv(workspace, cacheRoot, repo string, now time.Time, extraFiles ...string) (string, bool, error) {
	if strings.TrimSpace(cacheRoot) == "" {
		return "", false, nil
	}
	key, ok := VenvCacheKey(repo, workspace, extraFiles...)
	if !ok {
		return "", false, nil
	}
	dir := filepath.Join(cacheRoot, key)
	if err := os.MkdirAll(dir, 0o770); err != nil {
		return "", false, fmt.Errorf("sandbox venv cache: create %s: %w", dir, err)
	}
	if now.IsZero() {
		now = time.Now()
	}
	// The entry's mtime is its LRU stamp. Touch it on every use, including a
	// hit, so the janitor evicts the least recently used environment. A
	// failed touch only costs eviction order; it must not fail the kick.
	_ = os.Chtimes(dir, now, now)

	link := filepath.Join(workspace, VenvDirName)
	if st, err := os.Lstat(link); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			if target, rerr := os.Readlink(link); rerr == nil && filepath.Clean(target) == dir {
				excludeVenv(workspace)
				return dir, true, nil
			}
		}
		// A real directory (or a link elsewhere) belongs to the repo.
		return "", false, nil
	}
	if err := os.Symlink(dir, link); err != nil {
		return "", false, fmt.Errorf("sandbox venv cache: link %s -> %s: %w", link, dir, err)
	}
	excludeVenv(workspace)
	return dir, true, nil
}

// excludeVenv adds .venv to the clone's local exclude file so the environment
// link is never swept into the kick's commits by the push broker. Best effort:
// a linked worktree (.git is a file) has no per-worktree exclude, and the repo
// almost always ignores .venv anyway.
func excludeVenv(workspace string) {
	gitDir := filepath.Join(workspace, ".git")
	if st, err := os.Lstat(gitDir); err != nil || !st.IsDir() {
		return
	}
	infoDir := filepath.Join(gitDir, "info")
	if err := os.MkdirAll(infoDir, 0o770); err != nil {
		return
	}
	path := filepath.Join(infoDir, "exclude")
	data, _ := os.ReadFile(path)
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == VenvDirName || strings.TrimSpace(line) == "/"+VenvDirName {
			return
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o660)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = io.WriteString(f, "\n# hive shared venv cache (hivecommons/hive#21499)\n/"+VenvDirName+"\n")
}

// RetainedTranscriptsKeep is how many success transcripts per agent survive
// workspace teardown.
func RetainedTranscriptsKeep() int { return retainedTranscriptsKeep }

// RetainedTranscriptDir is where a torn-down workspace's transcript is kept so
// the dashboard's job-terminal pane can still show the last run.
func RetainedTranscriptDir(root string) string {
	return filepath.Join(root, retainedTranscriptsSubdir)
}

// RetainTranscript copies a workspace's transcript to the retained directory,
// pruning older retained transcripts for the same agent. A missing transcript
// is not an error: the run may have failed before one was written.
func RetainTranscript(root, agent, workspace string, keep int) (string, error) {
	slug := AgentSlug(agent)
	src := filepath.Join(workspace, filepath.FromSlash(TranscriptRelPath))
	data, err := os.ReadFile(src)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	dir := RetainedTranscriptDir(root)
	if err := os.MkdirAll(dir, 0o770); err != nil {
		return "", err
	}
	stamp := retainedStamp(workspace, slug)
	dst := filepath.Join(dir, slug+"-"+stamp+".log")
	// #nosec G703 -- dst is the configured workspace root, a sanitized agent
	// slug (AgentSlug) and a numeric unixnano stamp; no untrusted component.
	if err := os.WriteFile(dst, data, 0o660); err != nil {
		return "", err
	}
	pruneRetainedTranscripts(dir, slug, keep)
	return dst, nil
}

// retainedStamp derives the kick's unixnano suffix from its workspace name so
// the retained transcript keeps the same ordering key.
func retainedStamp(workspace, slug string) string {
	base := filepath.Base(workspace)
	if rest, ok := strings.CutPrefix(base, slug+"-"); ok {
		if _, err := strconv.ParseInt(rest, 10, 64); err == nil {
			return rest
		}
	}
	return strconv.FormatInt(time.Now().UnixNano(), 10)
}

// pruneRetainedTranscripts keeps the newest keep transcripts for slug.
func pruneRetainedTranscripts(dir, slug string, keep int) {
	if keep <= 0 {
		keep = retainedTranscriptsKeep
	}
	matches, err := filepath.Glob(filepath.Join(dir, slug+"-*.log"))
	if err != nil || len(matches) <= keep {
		return
	}
	type cand struct {
		path string
		mod  time.Time
	}
	cands := make([]cand, 0, len(matches))
	for _, p := range matches {
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		cands = append(cands, cand{p, st.ModTime()})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].mod.After(cands[j].mod) })
	for i := keep; i < len(cands); i++ {
		_ = os.Remove(cands[i].path)
	}
}

// RemoveWorkspaceTree removes a per-kick workspace. It is the executor's
// teardown path, not a reaper: failures are returned to the caller to log, and
// the workspace sweep still owns anything left behind.
func RemoveWorkspaceTree(workspace string) error {
	if strings.TrimSpace(workspace) == "" {
		return nil
	}
	return os.RemoveAll(workspace)
}

// venvLocks serializes kicks that share one cache entry. Two concurrent kicks
// for the same repo+lockfile would otherwise run uv/pip into the same tree at
// once and corrupt it. Keyed by cache directory; the lock is held for the
// whole kick because the environment is being written throughout setup.
var venvLocks sync.Map // string -> *sync.Mutex

// LockVenv takes the exclusive lock for a cache entry and returns its
// release. A kick that links to the entry must hold it until the sandbox has
// finished.
func LockVenv(dir string) func() {
	if strings.TrimSpace(dir) == "" {
		return func() {}
	}
	mu, _ := venvLocks.LoadOrStore(filepath.Clean(dir), &sync.Mutex{})
	m := mu.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}
