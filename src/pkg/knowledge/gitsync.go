package knowledge

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	// gitSyncInterval is how often we pull new commits from the remote.
	gitSyncInterval = 60 * time.Second

	// gitDirName is the hidden directory that marks a git repository.
	gitDirName = ".git"

	// gitPullTimeout bounds one `git pull`, the resolve pin included.
	gitPullTimeout = 30 * time.Second
)

// GitSyncer periodically runs `git pull` on vault directories that are
// git repositories. This picks up changes pushed by Obsidian Git or any
// other editor within one sync cycle.
type GitSyncer struct {
	vaults []*syncedVault
	logger *slog.Logger
}

type syncedVault struct {
	name    string
	rootDir string
	store   *FileStore
}

// NewGitSyncer creates a syncer for the given vaults. Only vaults whose
// root directory contains a .git folder are actually synced.
func NewGitSyncer(logger *slog.Logger) *GitSyncer {
	return &GitSyncer{
		logger: logger,
	}
}

// Add registers a vault for periodic git pull. If the directory is not a
// git repo the vault is still tracked (for reindex) but git pull is skipped.
func (g *GitSyncer) Add(name, rootDir string, store *FileStore) {
	g.vaults = append(g.vaults, &syncedVault{
		name:    name,
		rootDir: rootDir,
		store:   store,
	})
}

// Start runs the sync loop until the context is cancelled.
func (g *GitSyncer) Start(ctx context.Context) {
	if len(g.vaults) == 0 {
		return
	}

	g.logger.Info("git syncer started", "vaults", len(g.vaults), "interval", gitSyncInterval)

	ticker := time.NewTicker(gitSyncInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			g.logger.Info("git syncer stopped")
			return
		case <-ticker.C:
			g.syncAll(ctx)
		}
	}
}

func (g *GitSyncer) syncAll(ctx context.Context) {
	for _, v := range g.vaults {
		if !isGitRepo(v.rootDir) {
			continue
		}
		if err := gitPull(ctx, v.rootDir); err != nil {
			g.logger.Warn("git pull failed",
				"vault", v.name,
				"dir", v.rootDir,
				"error", err,
			)
			continue
		}
		// After a successful pull, force a reindex so new/changed pages
		// are visible immediately rather than waiting for the stale timer.
		v.store.Reindex()
		g.logger.Debug("git sync complete", "vault", v.name)
	}
}

// isGitRepo returns true if the directory contains a .git folder.
func isGitRepo(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, gitDirName))
	return err == nil && info.IsDir()
}

// gitPull runs `git pull --ff-only` in the given directory.
// --ff-only avoids creating merge commits if there are local changes.
func gitPull(ctx context.Context, dir string) error {
	return gitPullWithEnv(ctx, dir, append(os.Environ(), "GIT_TERMINAL_PROMPT=0"))
}

// gitSourcePull pulls a knowledge-source clone from remoteURL, the source's
// configured URL. The remote's host is resolved once and the pull is pinned
// to the checked addresses (gitSourcePinArgs), so a name that rebinds to a
// private address after the source was validated is refused at sync time
// rather than fetched.
func gitSourcePull(ctx context.Context, dir, remoteURL string) error {
	pullCtx, cancel := context.WithTimeout(ctx, gitPullTimeout)
	defer cancel()
	pin, err := gitSourcePinArgs(pullCtx, remoteURL)
	if err != nil {
		return &gitPullError{dir: dir, err: err}
	}
	return gitPullWithEnv(pullCtx, dir, gitSourceEnv(), pin...)
}

// gitIsShallow reports whether the clone in dir has a shallow history marker.
func gitIsShallow(dir string) (bool, error) {
	_, err := os.Stat(filepath.Join(dir, gitDirName, "shallow"))
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// gitSourceEnsureFullHistory upgrades clones created before file freshness
// required complete history. Fetch only from the validated, pinned source URL.
func gitSourceEnsureFullHistory(ctx context.Context, dir, remoteURL, branch string) error {
	if shallow, err := gitIsShallow(dir); err != nil || !shallow {
		return err
	}
	fetchCtx, cancel := context.WithTimeout(ctx, gitSourceCloneTimeout)
	defer cancel()
	pin, err := gitSourcePinArgs(fetchCtx, remoteURL)
	if err != nil {
		return err
	}
	args := append(pin, gitSourceHistoryFetchArgs(fetchCtx, dir, remoteURL, branch)...)
	cmd := exec.CommandContext(fetchCtx, "git", gitCmdArgs(args...)...)
	cmd.Dir = dir
	cmd.Env = gitSourceEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git fetch history: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// gitSourceHistoryFetchArgs builds the unshallow fetch for dir. Fetching by
// URL bypasses remote.origin.partialclonefilter, so a sparse subpath clone
// (cloned with --filter=blob:none) must pass its filter explicitly or the
// unshallow downloads every historical blob in the repository.
func gitSourceHistoryFetchArgs(ctx context.Context, dir, remoteURL, branch string) []string {
	args := []string{"fetch", "--unshallow"}
	if filter := gitPartialCloneFilter(ctx, dir); filter != "" {
		args = append(args, "--filter="+filter)
	}
	return append(args, "--", remoteURL, branch)
}

// gitPartialCloneFilter returns the clone's recorded partial-clone filter, or
// "" when dir is a full clone. Only the blob:none filter hive itself writes is
// honoured so a tampered config cannot inject fetch options.
func gitPartialCloneFilter(ctx context.Context, dir string) string {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "config", "--get", "remote.origin.partialclonefilter")
	cmd.Env = gitSourceEnv()
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	if filter := strings.TrimSpace(string(out)); filter == gitSourcePartialCloneFilter {
		return filter
	}
	return ""
}

// gitPullWithEnv runs `git pull --ff-only` in dir. extra are leading `-c`
// overrides (a resolve pin) placed before the subcommand.
func gitPullWithEnv(ctx context.Context, dir string, env []string, extra ...string) error {
	pullCtx, cancel := context.WithTimeout(ctx, gitPullTimeout)
	defer cancel()

	// AUDIT F8 (residual): `--ff-only` bounds what git will MERGE, not where it
	// will FETCH FROM. Without redirect suppression the remote can 302 this pull
	// at an internal address after the URL passed validation. See gitNoRedirectArgs.
	cmd := exec.CommandContext(pullCtx, "git", gitCmdArgs(append(append([]string{}, extra...), "pull", "--ff-only")...)...)
	cmd.Dir = dir
	cmd.Env = env

	output, err := cmd.CombinedOutput()
	if err != nil {
		return &gitPullError{dir: dir, output: string(output), err: err}
	}
	return nil
}

type gitPullError struct {
	dir    string
	output string
	err    error
}

func (e *gitPullError) Error() string {
	return "git pull in " + e.dir + ": " + e.err.Error() + " (" + e.output + ")"
}

func (e *gitPullError) Unwrap() error {
	return e.err
}

// InitVaultRepo initializes a vault directory. If a git remote URL is
// configured and the directory does not exist, it clones the repo.
// Otherwise it ensures the directory exists and optionally runs git init.
func InitVaultRepo(path string, logger *slog.Logger) error {
	if _, err := os.Stat(path); err == nil {
		logger.Info("vault directory already exists", "path", path)
		return nil
	}

	if err := os.MkdirAll(path, 0o755); err != nil {
		return err
	}

	logger.Info("vault directory created", "path", path)
	return nil
}

// SeedVaultContent copies seed files into a vault directory if it is empty
// (no .md files present). This provides starter content for new deployments.
func SeedVaultContent(vaultPath, seedDir string, logger *slog.Logger) error {
	// Check if vault already has markdown content
	entries, err := os.ReadDir(vaultPath)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() && (filepath.Ext(e.Name()) == ".md" || filepath.Ext(e.Name()) == ".markdown") {
			logger.Info("vault already has content, skipping seed", "path", vaultPath)
			return nil
		}
	}

	// Check if seed directory exists
	seedEntries, err := os.ReadDir(seedDir)
	if err != nil {
		logger.Info("no seed directory found, skipping", "seed_dir", seedDir)
		return nil
	}

	copied := 0
	for _, e := range seedEntries {
		if e.IsDir() {
			continue
		}
		src := filepath.Join(seedDir, e.Name())
		dst := filepath.Join(vaultPath, e.Name())

		data, err := os.ReadFile(src)
		if err != nil {
			logger.Warn("failed to read seed file", "path", src, "error", err)
			continue
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			logger.Warn("failed to write seed file", "path", dst, "error", err)
			continue
		}
		copied++
	}

	logger.Info("seed content copied to vault", "path", vaultPath, "files", copied)
	return nil
}

// Names returns the registered vault names in registration order.
func (g *GitSyncer) Names() []string {
	out := make([]string, 0, len(g.vaults))
	for _, v := range g.vaults {
		out = append(out, v.name)
	}
	return out
}
