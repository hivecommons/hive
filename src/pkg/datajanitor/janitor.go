// Package datajanitor is the periodic /data janitor for hosted hives
// (hivecommons/hive#20927). It extends pkg/sessionprune's age-bounded approach
// to the other hive-owned bulk on the CephFS /data PVC: stale worktrees and
// clones, regenerable build caches and tmp dirs, rotated logs and transcripts,
// and per-agent directories for agents that no longer exist.
//
// Every decision is conservative. Only an explicit allow-list of paths below
// <Root>/<agent>/ is ever a candidate; config, credentials, beads and the
// knowledge store are never candidates; anything the caller reports as
// referenced is kept; symlinks are never followed; and an unreadable path is
// kept. DryRun reports what would be freed and changes nothing.
package datajanitor

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Defaults for every knob. Zero or negative values in Config fall back to
// these, except where a field documents that 0 disables its rule.
const (
	DefaultWorktreeMaxAgeDays = 14
	DefaultCacheMaxAgeDays    = 14
	DefaultLogMaxAgeDays      = 14
	DefaultOrphanMaxAgeDays   = 7
	DefaultGuardPercent       = 80
)

// Allow-listed candidate locations, relative to an agent directory. Worktree
// rules apply to the children of each entry; cache and log rules to the entry.
var (
	worktreeRels = []string{"worktrees", "clones"}
	cacheRels    = []string{
		".cache",
		"tmp",
		filepath.Join(".npm", "_cacache"),
		filepath.Join("go", "pkg", "mod", "cache"),
		filepath.Join(".cache", "go-build"),
		filepath.Join(".cache", "pip"),
		"build",
	}
	logRels = []string{"logs", "transcripts"}
)

// protectedNames are never removed, at any depth the janitor reaches, even if
// an allow-listed directory somehow contains one as a direct child.
var protectedNames = map[string]bool{
	"config": true, "config.yaml": true, "hive.yaml": true,
	"credentials": true, ".credentials": true, ".claude": true, ".config": true,
	".codex": true, ".gemini": true, ".ssh": true,
	"beads": true, ".beads": true, "knowledge": true, ".knowledge": true,
}

// Config holds every janitor knob. All durations are in days; see the
// Default* constants.
type Config struct {
	Root string // parent of per-agent dirs, e.g. /data/agents
	// PVCBytes is the PVC capacity used by the size guard. 0 disables it.
	PVCBytes int64
	// GuardPercent triggers an immediate run and a warning when usage passes it.
	GuardPercent int

	WorktreeMaxAgeDays int
	CacheMaxAgeDays    int
	LogMaxAgeDays      int
	OrphanMaxAgeDays   int

	DryRun bool

	// AgentExists reports whether an agent directory name belongs to a live
	// agent. nil means every agent exists (orphan rule off).
	AgentExists func(name string) bool
	// Referenced reports whether a path is still referenced (open PR, live
	// branch, running session). nil means nothing is referenced. The hive wiring uses HasUnsavedGitWork.
	Referenced func(path string) bool
}

func days(v, def int) time.Duration {
	if v <= 0 {
		v = def
	}
	return time.Duration(v) * 24 * time.Hour
}

// Result reports one pass.
type Result struct {
	DryRun     bool
	Candidates int
	Removed    int
	Failed     int
	BytesFreed int64 // bytes removed (or, in dry-run, that would be)
	FilesFreed int64
	Removals   []string
}

// Usage is a /data size sample.
type Usage struct {
	Bytes int64
	Files int64
}

// Measure walks root and totals regular-file bytes and entries, without
// following symlinks.
func Measure(root string) Usage {
	var u Usage
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		u.Files++
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				u.Bytes += info.Size()
			}
		}
		return nil
	})
	return u
}

func newest(dir string) (time.Time, error) {
	var n time.Time
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if mt := info.ModTime(); mt.After(n) {
			n = mt
		}
		return nil
	})
	return n, err
}

// Run performs one janitor pass.
func Run(cfg Config, now time.Time, logger *slog.Logger) (Result, error) {
	res := Result{DryRun: cfg.DryRun}
	if cfg.Root == "" {
		return res, nil
	}
	agents, err := os.ReadDir(cfg.Root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return res, nil
		}
		return res, err
	}
	wtCut := now.Add(-days(cfg.WorktreeMaxAgeDays, DefaultWorktreeMaxAgeDays))
	cacheCut := now.Add(-days(cfg.CacheMaxAgeDays, DefaultCacheMaxAgeDays))
	logCut := now.Add(-days(cfg.LogMaxAgeDays, DefaultLogMaxAgeDays))
	orphanCut := now.Add(-days(cfg.OrphanMaxAgeDays, DefaultOrphanMaxAgeDays))

	for _, a := range agents {
		if !a.IsDir() { // symlinks and loose files are not agent dirs
			continue
		}
		dir := filepath.Join(cfg.Root, a.Name())
		if cfg.AgentExists != nil && !cfg.AgentExists(a.Name()) {
			cfg.consider(dir, orphanCut, &res, logger)
			continue
		}
		for _, rel := range worktreeRels {
			base := filepath.Join(dir, rel)
			if isSymlink(base) {
				continue
			}
			kids, err := os.ReadDir(base)
			if err != nil {
				continue
			}
			for _, k := range kids {
				if k.IsDir() {
					cfg.consider(filepath.Join(base, k.Name()), wtCut, &res, logger)
				}
			}
		}
		for _, rel := range cacheRels {
			cfg.consider(filepath.Join(dir, rel), cacheCut, &res, logger)
		}
		for _, rel := range logRels {
			cfg.consider(filepath.Join(dir, rel), logCut, &res, logger)
		}
	}
	return res, nil
}

func isSymlink(p string) bool {
	i, err := os.Lstat(p)
	return err == nil && i.Mode()&fs.ModeSymlink != 0
}

// consider removes (or, in dry-run, counts) path when it is a real directory,
// not protected, not referenced, and its newest write predates cutoff.
func (c Config) consider(path string, cutoff time.Time, res *Result, logger *slog.Logger) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() { // missing, symlink, or file: skip
		return
	}
	if protectedNames[filepath.Base(path)] {
		return
	}
	if c.Referenced != nil && c.Referenced(path) {
		return
	}
	// A dry run removes nothing, so a nested path (.cache/go-build) would be
	// counted again beneath its already-counted parent (.cache). A real run
	// never sees it because the parent is gone by then.
	for _, done := range res.Removals {
		if strings.HasPrefix(path, done+string(filepath.Separator)) {
			return
		}
	}
	nw, err := newest(path)
	if err != nil || !nw.Before(cutoff) {
		return // unreadable or recent: keep
	}
	u := Measure(path)
	res.Candidates++
	if c.DryRun {
		res.BytesFreed += u.Bytes
		res.FilesFreed += u.Files
		res.Removals = append(res.Removals, path)
		return
	}
	if err := removeAllExceptProtected(path); err != nil {
		res.Failed++
		logger.Warn("data janitor: remove failed", "path", path, "err", err)
		return
	}
	res.Removed++
	res.BytesFreed += u.Bytes
	res.FilesFreed += u.Files
	res.Removals = append(res.Removals, path)
}

// removeAllExceptProtected deletes path, but leaves any protected-name child
// (and its ancestors) in place rather than deleting it with the tree.
func removeAllExceptProtected(path string) error {
	kids, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	kept := false
	for _, k := range kids {
		p := filepath.Join(path, k.Name())
		if protectedNames[strings.ToLower(k.Name())] {
			kept = true
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			return err
		}
	}
	if kept {
		return nil
	}
	return os.Remove(path)
}

// Guard decides whether usage has crossed the configured threshold.
func Guard(used, capacity int64, percent int) (pct float64, over bool) {
	if capacity <= 0 {
		return 0, false
	}
	if percent <= 0 {
		percent = DefaultGuardPercent
	}
	pct = float64(used) * 100 / float64(capacity)
	return pct, pct >= float64(percent)
}

// Status is the snapshot exposed to /api/status and fleet health.
type Status struct {
	LastRun      time.Time `json:"lastRun"`
	DryRun       bool      `json:"dryRun"`
	BytesFreed   int64     `json:"bytesFreed"`
	FilesFreed   int64     `json:"filesFreed"`
	DataBytes    int64     `json:"dataBytes"`
	DataFiles    int64     `json:"dataFiles"`
	PercentUsed  float64   `json:"percentUsed"`
	GuardTripped bool      `json:"guardTripped"`
}

var (
	statusMu sync.RWMutex
	status   Status
)

// CurrentStatus returns the latest snapshot (cumulative freed totals).
func CurrentStatus() Status {
	statusMu.RLock()
	defer statusMu.RUnlock()
	return status
}

// Tick samples /data usage, runs one janitor pass, and records status. A pass
// triggered by the size guard is the same pass, so DryRun still applies. It
// returns the result and whether usage was over the guard before the pass.
func Tick(cfg Config, now time.Time, logger *slog.Logger) (Result, bool, error) {
	before := Measure(cfg.Root)
	pct, over := Guard(before.Bytes, cfg.PVCBytes, cfg.GuardPercent)
	res, err := Run(cfg, now, logger)
	after := before
	if !cfg.DryRun {
		after = Measure(cfg.Root)
	}
	statusMu.Lock()
	status.LastRun = now
	status.DryRun = cfg.DryRun
	if !cfg.DryRun {
		status.BytesFreed += res.BytesFreed
		status.FilesFreed += res.FilesFreed
	}
	status.DataBytes, status.DataFiles = after.Bytes, after.Files
	status.PercentUsed, status.GuardTripped = pct, over
	statusMu.Unlock()
	if over {
		logger.Warn("data janitor: /data over size guard", "percent", pct, "threshold", cfg.GuardPercent)
	}
	logger.Info("data janitor pass", "dry_run", cfg.DryRun, "candidates", res.Candidates,
		"removed", res.Removed, "failed", res.Failed, "bytes_freed", res.BytesFreed, "files_freed", res.FilesFreed)
	return res, over, err
}

// Loop runs Tick every interval, and every guardInterval samples usage and
// runs an immediate Tick when it is over the size guard. It returns when stop
// closes.
func Loop(cfg Config, interval, guardInterval time.Duration, stop <-chan struct{}, logger *slog.Logger) {
	Tick(cfg, time.Now(), logger) //nolint:errcheck // logged inside
	full := time.NewTicker(interval)
	guard := time.NewTicker(guardInterval)
	defer full.Stop()
	defer guard.Stop()
	for {
		select {
		case <-stop:
			return
		case <-full.C:
			Tick(cfg, time.Now(), logger) //nolint:errcheck
		case <-guard.C:
			if _, over := Guard(Measure(cfg.Root).Bytes, cfg.PVCBytes, cfg.GuardPercent); over {
				Tick(cfg, time.Now(), logger) //nolint:errcheck
			}
		}
	}
}
