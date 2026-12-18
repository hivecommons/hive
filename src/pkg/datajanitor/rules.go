package datajanitor

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/sandbox"
)

// Rule names, used as keys in Report.Rules and in log lines.
const (
	RuleWorktrees   = "worktrees"
	RuleCaches      = "caches"
	RuleTmp         = "tmp"
	RuleLogs        = "logs"
	RuleTranscripts = "transcripts"
	RuleOrphans     = "orphan_agents"
	RuleNodeModules = "node_modules"
	RuleCodex       = "codex_sessions"
	RuleIdleClones  = "idle_clones"
	// RuleAgentNodeModules prunes the dependency trees inside a configured but
	// idle agent's home (hivecommons/hive#22446).
	RuleAgentNodeModules = "agent_node_modules"
)

// candidate is one path a rule selected for removal.
type candidate struct {
	rule string
	path string
	// repo is set for worktree candidates: after removal the janitor runs
	// `git worktree prune` there so the clone forgets the checkout.
	repo string
}

// selector is the context every rule shares.
type selector struct {
	s Settings
	// rootResolved is DataRoot with symlinks resolved; see noLinksBelowRoot.
	rootResolved string
	git          Git
	known        map[string]bool // configured agents
	removed      map[string]bool // tombstoned agents (config removed_agents)
	now          time.Time
	warn         func(msg string, args ...any)
	// agentBusy reports whether an agent must be treated as live (a tmux
	// session is up or a kick is running). Nil means the caller could not
	// supply liveness, so the agent_node_modules rule selects nothing: it must
	// never prune a dependency tree it cannot prove idle.
	agentBusy func(name string) bool
	// prune collects repos with worktree metadata for missing directories.
	prune map[string]bool
	// picked records paths another rule already selected this run, so a
	// dry-run does not report (and count) the same tree twice.
	picked map[string]bool
	// clones are the idle clones selected this run; their node_modules go
	// with them and are not selected separately.
	clones []string
}

// noLinksBelowRoot reports whether no path component of path below the data
// root is a symlink. A rule root such as /data/home/.cache that is a link
// could otherwise point a removal outside /data or into a protected tree that
// the textual guard does not recognise.
func (sel *selector) noLinksBelowRoot(path string) bool {
	rel, err := filepath.Rel(filepath.Clean(sel.s.DataRoot), path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	return resolved == filepath.Join(sel.rootResolved, rel)
}

// roots expands patterns to real directories under the data root with no
// symlinked component, sorted and de-duplicated.
func (sel *selector) roots(patterns []string) []string {
	var out []string
	for _, m := range expandGlobs(patterns) {
		if sel.noLinksBelowRoot(m) {
			out = append(out, m)
		}
	}
	return out
}

// expandGlobs resolves each pattern to existing real directories (no
// symlinks), sorted and de-duplicated.
func expandGlobs(patterns []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, pat := range patterns {
		matches, err := filepath.Glob(pat)
		if err != nil {
			continue
		}
		for _, m := range matches {
			info, err := os.Lstat(m)
			if err != nil || !info.IsDir() || seen[m] {
				continue
			}
			seen[m] = true
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out
}

// newestModTime returns the latest mtime anywhere below path, including path
// itself. A directory's own mtime does not change when a file inside it is
// rewritten, so deciding on it alone would delete live trees.
func newestModTime(path string) (time.Time, error) {
	var newest time.Time
	err := filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if mt := info.ModTime(); mt.After(newest) {
			newest = mt
		}
		return nil
	})
	return newest, err
}

// idleSince reports whether nothing under path was written after cutoff. Any
// error keeps the path: a transient read failure must never become a delete.
func idleSince(path string, cutoff time.Time) bool {
	idle := true
	err := filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.ModTime().Before(cutoff) {
			idle = false
			return fs.SkipAll // one live file settles it; do not stat the rest
		}
		return nil
	})
	return err == nil && idle
}

// selectCacheUnits emits whole cache entries (see CacheUnit) that nothing
// wrote to since cutoff, skipping the newest KeepNewest entries of each
// parent directory.
func (sel *selector) selectCacheUnits(ctx context.Context, cutoff time.Time, emit func(candidate)) {
	type unit struct {
		path   string
		newest time.Time
	}
	for _, cu := range sel.s.CacheUnits {
		byParent := map[string][]unit{}
		for _, p := range sel.roots([]string{cu.Glob}) {
			if ctx.Err() != nil {
				return
			}
			if cu.KeepNewest <= 0 {
				if idleSince(p, cutoff) {
					emit(candidate{rule: RuleCaches, path: p})
				}
				continue
			}
			newest, err := newestModTime(p)
			if err != nil {
				continue // unreadable: keep
			}
			byParent[filepath.Dir(p)] = append(byParent[filepath.Dir(p)], unit{p, newest})
		}
		for _, units := range byParent {
			sort.Slice(units, func(a, b int) bool { return units[a].newest.After(units[b].newest) })
			for i, u := range units {
				if i >= cu.KeepNewest && u.newest.Before(cutoff) {
					emit(candidate{rule: RuleCaches, path: u.path})
				}
			}
		}
	}
}

// selectWorktrees picks linked worktrees whose branch was merged or deleted
// upstream and that nobody has written to within the retention. Detached,
// locked and dirty worktrees are kept, as are those of a branch that still
// exists upstream and is not merged: that is in-progress work.
func (sel *selector) selectWorktrees(ctx context.Context, emit func(candidate)) {
	if sel.s.WorktreeRetention <= 0 || sel.git == nil {
		return
	}
	cutoff := sel.now.Add(-sel.s.WorktreeRetention)
	for _, repo := range sel.roots(sel.s.RepoGlobs) {
		if ctx.Err() != nil {
			return
		}
		// Only a real clone (".git" directory) owns worktrees. A linked
		// worktree has a ".git" file and is reached through its clone.
		gitDir, err := os.Lstat(filepath.Join(repo, ".git"))
		if err != nil || !gitDir.IsDir() {
			continue
		}
		wts, err := sel.git.Worktrees(ctx, repo)
		if err != nil {
			sel.warn("data janitor: listing worktrees failed, skipping repo", "repo", repo, "err", err)
			continue
		}
		for i, wt := range wts {
			if i == 0 || wt.Bare {
				continue // the main checkout is the clone itself
			}
			if wt.Prunable {
				sel.prune[repo] = true
				continue
			}
			if wt.Locked || wt.Detached || wt.Branch == "" {
				continue
			}
			if !idleSince(wt.Path, cutoff) {
				continue
			}
			state, err := sel.git.BranchState(ctx, repo, wt.Branch)
			if err != nil || state == BranchActive {
				continue
			}
			dirty, err := sel.git.Dirty(ctx, wt.Path)
			if err != nil || dirty {
				continue
			}
			emit(candidate{rule: RuleWorktrees, path: wt.Path, repo: repo})
		}
	}
}

// selectOldFiles emits every regular file or symlink below each root whose
// mtime is before cutoff and for which match (if non-nil) is true. Sockets,
// FIFOs and devices are never selected: a live lock or socket can be old.
func (sel *selector) selectOldFiles(ctx context.Context, roots []string, rule string, cutoff time.Time, match func(name string) bool, emit func(candidate)) {
	for _, root := range sel.roots(roots) {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return fs.SkipAll
			}
			if err != nil {
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if t := d.Type(); !t.IsRegular() && t&fs.ModeSymlink == 0 {
				return nil
			}
			if match != nil && !match(d.Name()) {
				return nil
			}
			info, err := d.Info()
			if err != nil || !info.ModTime().Before(cutoff) {
				return nil
			}
			emit(candidate{rule: rule, path: path})
			return nil
		})
	}
}

// rotatedLogPattern matches log files that are no longer written: numbered
// rotations (app.log.1), compressed archives, and names carrying a date stamp
// (lumberjack's app-2026-11-01T00-00-00.000.log, errors-2026-11-01.log, the
// per-kick archives). The active file of each log never carries one.
var rotatedLogPattern = regexp.MustCompile(`(\.log\.\d+$)|(\.gz$)|(\d{4}-\d{2}-\d{2})`)

func isRotatedLog(name string) bool { return rotatedLogPattern.MatchString(name) }

func isTranscript(name string) bool { return strings.HasSuffix(name, ".jsonl") }

// replicaSuffix matches the "-<n>" a replica appends to its base agent name.
var replicaSuffix = regexp.MustCompile(`-\d+$`)

// matchesAgent reports whether name is one of set or a replica ("-<n>") of
// one.
func matchesAgent(set map[string]bool, name string) bool {
	if set[name] {
		return true
	}
	return set[replicaSuffix.ReplaceAllString(name, "")]
}

// sortOldestFirst orders orphan candidates by directory mtime so a capped
// run drains the oldest orphans first. A stat failure leaves the entry in
// place; the cap still bounds the run.
func sortOldestFirst(paths []string) {
	mod := make(map[string]time.Time, len(paths))
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil {
			mod[p] = st.ModTime()
		}
	}
	sort.SliceStable(paths, func(i, j int) bool {
		ti, iok := mod[paths[i]]
		tj, jok := mod[paths[j]]
		if !iok || !jok {
			return false
		}
		return ti.Before(tj)
	})
}

// selectOrphans picks per-agent directories of agents the operator removed
// (config removed_agents, the tombstones) that are not configured again and
// have been idle past the retention. It needs that positive evidence: a
// directory that merely is not named after a configured agent may be shared
// crux state (sandbox, runs, gates, ...) and is left alone. It also refuses a
// directory holding anything that looks like a credential, and a root where it
// would remove more than the configured share of directories at once.
func (sel *selector) selectOrphans(ctx context.Context, emit func(candidate)) {
	if sel.s.OrphanAgentRetention <= 0 || len(sel.removed) == 0 {
		return
	}
	cutoff := sel.now.Add(-sel.s.OrphanAgentRetention)
	for _, root := range sel.roots(sel.s.AgentRoots) {
		if ctx.Err() != nil {
			return
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		var dirs int
		var picked []string
		for _, e := range entries {
			// Dot entries are shared caches and tool state, not agents.
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			dirs++
			if !matchesAgent(sel.removed, e.Name()) || matchesAgent(sel.known, e.Name()) {
				continue
			}
			path := filepath.Join(root, e.Name())
			if !idleSince(path, cutoff) || containsCredential(path) {
				continue
			}
			picked = append(picked, path)
		}
		const percent = 100
		if len(picked) > 0 && len(picked)*percent > dirs*sel.s.OrphanMaxFractionPercent {
			// Drain instead of skip: the old all-or-nothing guard protected
			// a root with its own backlog — a spoke whose agents dir had
			// drifted to mostly orphans never reclaimed any of them, because
			// the guard tripped on every run. Cap this run at the configured
			// share of the root's agent dirs, oldest first; each subsequent
			// run drains the rest, so the backlog always shrinks.
			max := dirs * sel.s.OrphanMaxFractionPercent / percent
			if max < 1 {
				max = 1
			}
			sortOldestFirst(picked)
			sel.warn("data janitor: orphan rule capping removals to drain root gradually",
				"root", root, "orphans", len(picked), "removing", max, "dirs", dirs, "max_percent", sel.s.OrphanMaxFractionPercent)
			picked = picked[:max]
		}
		for _, p := range picked {
			emit(candidate{rule: RuleOrphans, path: p})
		}
	}
}

// lockfiles mark a project whose node_modules can be restored by an install.
var lockfiles = []string{"package-lock.json", "yarn.lock", "pnpm-lock.yaml", "bun.lockb", "bun.lock", "npm-shrinkwrap.json"}

func hasLockfile(dir string) bool {
	for _, n := range lockfiles {
		if _, err := os.Lstat(filepath.Join(dir, n)); err == nil {
			return true
		}
	}
	return false
}

// projectIdle reports whether nothing in a project was written after cutoff,
// ignoring node_modules (an install touches it) and .git/objects (large and
// written only with other .git activity). Any error keeps the project.
func projectIdle(dir string, cutoff time.Time) bool {
	idle := true
	objects := filepath.Join(dir, ".git", "objects")
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || path == objects) {
			return fs.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.ModTime().Before(cutoff) {
			idle = false
			return fs.SkipAll
		}
		return nil
	})
	return err == nil && idle
}

// selectNodeModules picks the node_modules directory of a project that has a
// package.json and a lockfile and has been idle for the retention.
func (sel *selector) selectNodeModules(ctx context.Context, emit func(candidate)) {
	if sel.s.NodeModulesRetention <= 0 {
		return
	}
	cutoff := sel.now.Add(-sel.s.NodeModulesRetention)
	for _, dir := range sel.roots(sel.s.RepoGlobs) {
		if ctx.Err() != nil {
			return
		}
		nm := filepath.Join(dir, "node_modules")
		if info, err := os.Lstat(nm); err != nil || !info.IsDir() {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, "package.json")); err != nil || !hasLockfile(dir) {
			continue
		}
		if sel.inSelectedClone(nm) || !projectIdle(dir, cutoff) {
			continue
		}
		sel.pick(nm)
		emit(candidate{rule: RuleNodeModules, path: nm})
	}
}

// pick marks path as selected this run and reports whether it was new. It lets
// two rules that overlap on one tree (a project's node_modules and the agent
// dependency rule) count it once, which matters in dry-run where nothing is
// deleted and the second rule would otherwise report it again.
func (sel *selector) pick(path string) bool {
	if sel.picked == nil {
		sel.picked = map[string]bool{}
	}
	if sel.picked[path] {
		return false
	}
	sel.picked[path] = true
	return true
}

// agentDepRootParts is the number of leading path segments before a dependency
// tree's own path (agents/<name>); agentDepProjectParts is the segment count of
// a tree nested one project level down.
const (
	agentDepRootParts    = 2
	agentDepProjectParts = 2
)

// isAgentDepTreeRel reports whether rel (slash-separated, relative to the data
// root) names exactly a dependency tree inside an agent home:
// agents/<name>/node_modules, agents/<name>/<project>/node_modules,
// agents/<name>/web/.next or agents/<name>/.cache. The agent home itself,
// anything under src/, and anything deeper are never dependency trees.
func isAgentDepTreeRel(rel string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) <= agentDepRootParts || parts[0] != "agents" {
		return false
	}
	rest := parts[agentDepRootParts:]
	for _, p := range rest {
		if p == "src" {
			return false
		}
	}
	// Accepted shapes: <tree> at the agent home, or <project>/<tree> one level
	// down. Anything deeper (node_modules/<pkg>/...) is not a tree root.
	switch {
	case len(rest) == 1 && (rest[0] == "node_modules" || rest[0] == ".cache"):
		return true
	case len(rest) == agentDepProjectParts && rest[0] == "web" && rest[1] == ".next":
		return true
	case len(rest) == agentDepProjectParts && rest[1] == "node_modules" && !strings.HasPrefix(rest[0], "."):
		return true
	}
	return false
}

// agentDepTreePaths lists the dependency trees directly inside one agent home.
// Only real directories are returned: DirEntry.IsDir is false for a symlink, so
// a linked tree never becomes a candidate.
func agentDepTreePaths(agentDir string) []string {
	paths := []string{
		filepath.Join(agentDir, "node_modules"),
		filepath.Join(agentDir, "web", ".next"),
		filepath.Join(agentDir, ".cache"),
	}
	entries, err := os.ReadDir(agentDir)
	if err != nil {
		return paths
	}
	for _, e := range entries {
		name := e.Name()
		// src is the agent's own checkout, never dependency output. A dot
		// directory is tool state, and web's build output (.next) is listed
		// above; its node_modules is still a project tree.
		if !e.IsDir() || strings.HasPrefix(name, ".") || name == "src" {
			continue
		}
		paths = append(paths, filepath.Join(agentDir, name, "node_modules"))
	}
	return paths
}

// selectAgentDepTrees prunes the dependency trees inside a configured agent's
// home once the agent is idle and the tree has been untouched for the
// retention (hivecommons/hive#22446). A live agent must keep its node_modules:
// deleting deps mid-kick breaks the work. Liveness comes from the caller
// (WithAgentBusy); with no callback the rule selects nothing, so a wiring bug
// leaves a large tree rather than a broken kick.
func (sel *selector) selectAgentDepTrees(ctx context.Context, emit func(candidate)) {
	if sel.s.AgentNodeModulesRetention <= 0 || sel.agentBusy == nil {
		return
	}
	cutoff := sel.now.Add(-sel.s.AgentNodeModulesRetention)
	for _, root := range sel.roots(sel.s.AgentRoots) {
		if ctx.Err() != nil {
			return
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			// Dot entries are shared caches and tool state, not agents; and a
			// name must belong to a configured agent (replicas included). A
			// tombstoned agent's whole directory is the orphan rule's.
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || !matchesAgent(sel.known, e.Name()) {
				continue
			}
			if sel.agentBusy(e.Name()) {
				continue
			}
			for _, target := range agentDepTreePaths(filepath.Join(root, e.Name())) {
				if ctx.Err() != nil {
					return
				}
				// A symlinked tree is refused: noLinksBelowRoot rejects a path
				// that resolves anywhere but below the data root. The project
				// node_modules rule may have picked the same tree already.
				if !sel.noLinksBelowRoot(target) || !idleSince(target, cutoff) || !sel.pick(target) {
					continue
				}
				emit(candidate{rule: RuleAgentNodeModules, path: target})
			}
		}
	}
}

func (sel *selector) inSelectedClone(path string) bool {
	for _, c := range sel.clones {
		if within(path, c) {
			return true
		}
	}
	return false
}

// selectIdleClones picks whole per-agent clones (opt-in) that are a real
// clone, untouched for the retention, clean, with no unpushed commits or
// stashes, no linked worktrees and nothing named like a credential.
func (sel *selector) selectIdleClones(ctx context.Context, emit func(candidate)) {
	uc, ok := sel.git.(UnpushedChecker)
	if sel.s.IdleCloneRetention <= 0 || sel.git == nil || !ok {
		return
	}
	cutoff := sel.now.Add(-sel.s.IdleCloneRetention)
	for _, dir := range sel.roots(sel.s.CloneGlobs) {
		if ctx.Err() != nil {
			return
		}
		gitDir, err := os.Lstat(filepath.Join(dir, ".git"))
		if err != nil || !gitDir.IsDir() || !idleSince(dir, cutoff) || containsCredential(dir) {
			continue
		}
		wts, err := sel.git.Worktrees(ctx, dir)
		if err != nil || len(wts) > 1 {
			continue
		}
		if dirty, err := sel.git.Dirty(ctx, dir); err != nil || dirty {
			continue
		}
		if unpushed, err := uc.Unpushed(ctx, dir); err != nil || unpushed {
			continue
		}
		sel.clones = append(sel.clones, dir)
		emit(candidate{rule: RuleIdleClones, path: dir})
	}
}

// selectVenvCache evicts shared sandbox venv entries by last use. The
// executor touches an entry's directory mtime every time a kick links to it,
// so mtime is the LRU stamp. Entries used by a running kick are never
// selected. Removal happens when an entry is idle past the retention, or while
// the cache is over max_entries or max_bytes (oldest first).
func (sel *selector) selectVenvCache(ctx context.Context, emit func(candidate)) {
	root := strings.TrimSpace(sel.s.VenvCacheDir)
	if root == "" {
		return
	}
	// Refuse a cache root reached through a symlink, like every other rule
	// root: a link could redirect removal outside the data root or into a
	// protected tree.
	if _, err := os.Stat(root); err != nil || !sel.noLinksBelowRoot(root) {
		return
	}
	dirEntries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	type entry struct {
		path string
		mod  time.Time
		size int64
	}
	all := make([]entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		if ctx.Err() != nil {
			return
		}
		if !de.IsDir() {
			continue
		}
		p := filepath.Join(root, de.Name())
		info, err := de.Info()
		if err != nil {
			continue // unreadable: keep
		}
		all = append(all, entry{path: p, mod: info.ModTime(), size: treeBytes(p)})
	}
	// Oldest (least recently used) first.
	sort.Slice(all, func(i, j int) bool { return all[i].mod.Before(all[j].mod) })

	cutoff := time.Time{}
	if sel.s.VenvCacheRetention > 0 {
		cutoff = sel.now.Add(-sel.s.VenvCacheRetention)
	}
	emitted := map[string]bool{}
	totalEntries := 0
	var totalBytes int64
	for _, e := range all {
		if sandbox.PathActive(e.path) {
			// A live kick owns this entry; it counts toward the cache size but
			// cannot be evicted.
			totalEntries++
			totalBytes += e.size
			continue
		}
		if !cutoff.IsZero() && e.mod.Before(cutoff) {
			emit(candidate{rule: RuleCaches, path: e.path})
			emitted[e.path] = true
			continue
		}
		totalEntries++
		totalBytes += e.size
	}

	// Cap enforcement over the survivors, oldest first.
	survivors := make([]entry, 0, len(all))
	for _, e := range all {
		if emitted[e.path] || sandbox.PathActive(e.path) {
			continue
		}
		survivors = append(survivors, e)
	}
	for len(survivors) > 0 {
		overEntries := sel.s.VenvCacheMaxEntries > 0 && totalEntries > sel.s.VenvCacheMaxEntries
		overBytes := sel.s.VenvCacheMaxBytes > 0 && totalBytes > sel.s.VenvCacheMaxBytes
		if !overEntries && !overBytes {
			return
		}
		e := survivors[0]
		survivors = survivors[1:]
		emit(candidate{rule: RuleCaches, path: e.path})
		totalEntries--
		totalBytes -= e.size
	}
}

// treeBytes sums the size of regular files below path. Errors leave what was
// counted; the caller only uses the number for a size cap.
func treeBytes(path string) int64 {
	var total int64
	_ = filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// selectAll runs every enabled rule in a fixed order.
func (sel *selector) selectAll(ctx context.Context, emit func(candidate)) {
	sel.selectWorktrees(ctx, emit)
	if sel.s.CacheRetention > 0 {
		cutoff := sel.now.Add(-sel.s.CacheRetention)
		sel.selectOldFiles(ctx, sel.s.CacheDirs, RuleCaches, cutoff, nil, emit)
		sel.selectCacheUnits(ctx, cutoff, emit)
	}
	sel.selectVenvCache(ctx, emit)
	if sel.s.TmpRetention > 0 {
		sel.selectOldFiles(ctx, sel.s.TmpDirs, RuleTmp, sel.now.Add(-sel.s.TmpRetention), nil, emit)
	}
	if sel.s.LogRetention > 0 {
		sel.selectOldFiles(ctx, sel.s.LogDirs, RuleLogs, sel.now.Add(-sel.s.LogRetention), isRotatedLog, emit)
	}
	if sel.s.TranscriptRetention > 0 {
		sel.selectOldFiles(ctx, sel.s.TranscriptDirs, RuleTranscripts, sel.now.Add(-sel.s.TranscriptRetention), isTranscript, emit)
	}
	sel.selectOrphans(ctx, emit)
	if sel.s.CodexSessionRetention > 0 {
		sel.selectOldFiles(ctx, sel.s.CodexSessionDirs, RuleCodex, sel.now.Add(-sel.s.CodexSessionRetention), isTranscript, emit)
	}
	sel.selectIdleClones(ctx, emit)
	sel.selectNodeModules(ctx, emit)
	sel.selectAgentDepTrees(ctx, emit)
}

// emptyDirRules are the rules whose roots may lose now-empty subdirectories
// after a run. Caches are excluded: Go's build cache creates its bucket
// directories once and expects them to stay.
var emptyDirRules = map[string]func(Settings) []string{
	RuleTmp:         func(s Settings) []string { return s.TmpDirs },
	RuleTranscripts: func(s Settings) []string { return s.TranscriptDirs },
	RuleLogs:        func(s Settings) []string { return s.LogDirs },
	RuleCodex:       func(s Settings) []string { return s.CodexSessionDirs },
}

// removeEmptyDirs deletes empty directories strictly below each root, deepest
// first, and returns how many it removed. A directory written to after cutoff
// is kept so a job that just created its scratch dir does not lose it.
func (sel *selector) removeEmptyDirs(roots []string, cutoff time.Time, g guard) int {
	removed := 0
	for _, root := range sel.roots(roots) {
		var dirs []string
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() && path != root {
				dirs = append(dirs, path)
			}
			return nil
		})
		for i := len(dirs) - 1; i >= 0; i-- {
			info, err := os.Lstat(dirs[i])
			if err != nil || !info.ModTime().Before(cutoff) || g.allow(dirs[i]) != "" {
				continue
			}
			// Remove fails on a non-empty directory, which is the point.
			if withParent(sel.s.DataRoot, dirs[i], removeEmptyAnchored) == nil {
				removed++
			}
		}
	}
	return removed
}
