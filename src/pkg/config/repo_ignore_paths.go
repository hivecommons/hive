package config

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/hivecommons/hive/pkg/pathignore"
)

// RepoIgnorePaths is the per-repo path ignore list (hivecommons/hive#21574):
// gitignore-style globs for paths the hive treats as out of scope in ONE
// repository, even though the repository itself is watched.
//
// It lives on the existing per-repo sidecar (project.repo_policies) rather
// than turning project.repos from a string list into objects. That keeps
// every existing config valid and every caller of Project.Repos unchanged;
// the operator-facing shape is still "one entry per repo, naming the repo
// and its ignore_paths":
//
//	project:
//	  repo_policies:
//	    - repo: org/flux
//	      ignore_paths:
//	        - clusters/*/apps/personal-*/**
//	        - apps/sandbox/**
//
// Off by default: a repo with no entry, an entry with no ignore_paths, or
// an empty list all compile to an empty matcher, and every call site
// returns its input untouched. See pkg/pathignore for the matcher and the
// safeguards (".github/**" and root metadata are never ignorable; patterns
// that would match the whole tree are rejected).

// RepoIgnorePathsKeySuffix is the yaml/json key the dashboard and operator
// reference use. Kept as a constant so the UI, docs and validation cannot
// drift.
const RepoIgnorePathsKeySuffix = "ignore_paths"

// ValidateRepoIgnorePaths validates one repo's ignore_paths. field names the
// location for the error (e.g. `project.repo_policies[0]`).
func ValidateRepoIgnorePaths(field string, paths []string) error {
	if _, err := pathignore.Compile(paths); err != nil {
		return fmt.Errorf("%s.%s: %w", field, RepoIgnorePathsKeySuffix, err)
	}
	return nil
}

// normalizeIgnorePaths trims, drops empties, and de-duplicates in
// configuration order. It does NOT validate; Compile does.
func normalizeIgnorePaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// RepoIgnorePaths returns repo's declared ignore paths, normalized, or nil.
// An invalid entry (possible only via a path that bypassed Validate) is
// dropped rather than allowed to make the list match something unintended.
func (c *Config) RepoIgnorePaths(repo string) []string {
	if c == nil {
		return nil
	}
	rp, ok := c.RepoPolicyFor(repo)
	if !ok || len(rp.IgnorePaths) == 0 {
		return nil
	}
	return normalizeIgnorePaths(rp.IgnorePaths)
}

// repoIgnoreMatcherCache avoids recompiling the same pattern set for every
// path a lane enumerates (a code index lists thousands). The key is the
// pattern set itself, so a dashboard edit is a different key and applies on
// the next lookup; Validate() refuses an invalid set at load, and an invalid
// set that arrives another way compiles to the empty matcher below.
var repoIgnoreMatcherCache sync.Map // pattern key -> *pathignore.Matcher

const repoIgnoreMatcherCacheMax = 256

func compileRepoIgnorePatterns(paths []string) *pathignore.Matcher {
	key := strings.Join(paths, "\x00")
	if v, ok := repoIgnoreMatcherCache.Load(key); ok {
		return v.(*pathignore.Matcher)
	}
	m, err := pathignore.Compile(paths)
	if err != nil {
		m = &pathignore.Matcher{}
	}
	if n := mapLen(&repoIgnoreMatcherCache); n >= repoIgnoreMatcherCacheMax {
		repoIgnoreMatcherCache.Range(func(k, _ any) bool {
			repoIgnoreMatcherCache.Delete(k)
			return true
		})
	}
	actual, _ := repoIgnoreMatcherCache.LoadOrStore(key, m)
	return actual.(*pathignore.Matcher)
}

// RepoIgnoreFileSource returns the validated patterns of repo's committed
// .hiveignore (hivecommons/hive#22189), or nil when the file is missing,
// empty or unreadable. repo is org-qualified. The GitHub client installs it
// (pkg/github repo_hiveignore.go) and caches the read with a TTL.
type RepoIgnoreFileSource func(repo string) []string

var repoIgnoreFileSource atomic.Pointer[RepoIgnoreFileSource]

// SetRepoIgnoreFileSource installs (or, with nil, removes) the .hiveignore
// reader. Unset is the default and means only the operator list applies.
func SetRepoIgnoreFileSource(fn RepoIgnoreFileSource) {
	if fn == nil {
		repoIgnoreFileSource.Store(nil)
		return
	}
	repoIgnoreFileSource.Store(&fn)
}

// RepoIgnoreFilePaths returns the patterns repo's committed .hiveignore
// adds, normalized, or nil when no source is installed or the file declares
// nothing. Patterns already on the operator list are not repeated, so the
// dashboard can show the file's contribution next to the editable list.
func (c *Config) RepoIgnoreFilePaths(repo string) []string {
	if c == nil {
		return nil
	}
	fn := repoIgnoreFileSource.Load()
	if fn == nil {
		return nil
	}
	full := QualifyRepo(c.Project.Org, strings.TrimSpace(repo))
	if full == "" {
		return nil
	}
	file := normalizeIgnorePaths((*fn)(full))
	if len(file) == 0 {
		return nil
	}
	operator := make(map[string]bool)
	for _, p := range c.RepoIgnorePaths(repo) {
		operator[p] = true
	}
	out := make([]string, 0, len(file))
	for _, p := range file {
		if !operator[p] {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// EffectiveRepoIgnorePaths is the union of repo's operator list
// (repo_policies[].ignore_paths) and its committed .hiveignore, operator
// entries first. A union only ever adds patterns, so neither source can
// widen the hive's scope by removing the other's entries, and with no file
// the result is exactly the operator list.
func (c *Config) EffectiveRepoIgnorePaths(repo string) []string {
	operator := c.RepoIgnorePaths(repo)
	file := c.RepoIgnoreFilePaths(repo)
	if len(file) == 0 {
		return operator
	}
	out := make([]string, 0, len(operator)+len(file))
	out = append(out, operator...)
	return append(out, file...)
}

// RepoIgnoreMatcher compiles repo's ignore list: the operator list plus the
// committed .hiveignore. A repo with neither returns an empty matcher whose
// Match always answers false, so callers need no nil check and the
// default-off path is a no-op.
func (c *Config) RepoIgnoreMatcher(repo string) *pathignore.Matcher {
	paths := c.EffectiveRepoIgnorePaths(repo)
	if len(paths) == 0 {
		return &pathignore.Matcher{}
	}
	return compileRepoIgnorePatterns(paths)
}

// RepoPathIgnored reports whether path is out of scope in repo.
//
// It is the live predicate every lane enumeration goes through (the GitHub
// client and the prior-art index are wired to it), so it is also where a
// skip becomes visible: the first time a pattern skips a path in a repo,
// one line names the repo, the pattern and that path. Later hits on the
// same pattern are silent, so a lane that lists the same tree on every
// kick does not repeat the line (hivecommons/hive#21574).
func (c *Config) RepoPathIgnored(repo, path string) bool {
	if c == nil {
		return false
	}
	pattern, ok := c.RepoIgnoreMatcher(repo).MatchPattern(path)
	if ok {
		logIgnoredPatternOnce(repoPauseKey(c.Project.Org, repo), pattern, path)
	}
	return ok
}

// ignoredPatternLogged dedupes the per-pattern skip line RepoPathIgnored
// emits, keyed by repo and pattern for the life of the process.
var (
	ignoredPatternLogged sync.Map
	ignoredPatternMu     sync.Mutex
)

func logIgnoredPatternOnce(repo, pattern, path string) {
	key := repo + "\x00" + pattern
	if _, seen := ignoredPatternLogged.Load(key); seen {
		return
	}
	ignoredPatternMu.Lock()
	if _, seen := ignoredPatternLogged.Load(key); seen {
		ignoredPatternMu.Unlock()
		return
	}
	// Patterns are few per repo; the bound only guards against a caller
	// that cycles through many lists on a long-lived hive.
	if n := mapLen(&ignoredPatternLogged); n >= 1024 {
		ignoredPatternLogged.Range(func(k, _ any) bool {
			ignoredPatternLogged.Delete(k)
			return true
		})
	}
	ignoredPatternLogged.Store(key, true)
	ignoredPatternMu.Unlock()

	slog.Default().Info("repo path ignore list: pattern is skipping out-of-scope paths",
		"repo", repo,
		"pattern", pattern,
		"first_path", path,
	)
}

// RepoIgnoredPathsAmong returns the subset of paths that are ignored in repo,
// preserving order. Nil means nothing was ignored.
func (c *Config) RepoIgnoredPathsAmong(repo string, paths []string) []string {
	if c == nil {
		return nil
	}
	return c.RepoIgnoreMatcher(repo).Ignored(paths)
}

// FilterRepoIgnoredPaths splits paths into the in-scope set and the ignored
// set, preserving order, and logs one line per distinct ignored set naming
// the paths that were skipped. The dedupe is per process: a lane that lists
// the same tree on every kick must not repeat the line on every kick.
//
// With no configured list, kept is paths itself (not a copy) and ignored is
// nil - byte-identical behaviour to the pre-feature code.
func (c *Config) FilterRepoIgnoredPaths(repo string, paths []string) (kept, ignored []string) {
	if c == nil {
		return paths, nil
	}
	m := c.RepoIgnoreMatcher(repo)
	if m.Empty() {
		return paths, nil
	}
	kept = m.Filter(paths)
	ignored = m.Ignored(paths)
	if len(ignored) > 0 {
		logIgnoredPathsOnce(repo, ignored)
	}
	return kept, ignored
}

// ignoredPathLogCap bounds how many paths one skip line names. The count is
// always accurate; the list is a sample so a thousand-file directory does
// not produce a thousand-entry log line.
const ignoredPathLogCap = 20

var (
	ignoredPathLogged sync.Map
	ignoredPathMu     sync.Mutex
)

func logIgnoredPathsOnce(repo string, ignored []string) {
	key := strings.ToLower(strings.TrimSpace(repo)) + "\x00" + strings.Join(ignored, "\x00")
	ignoredPathMu.Lock()
	if _, seen := ignoredPathLogged.Load(key); seen {
		ignoredPathMu.Unlock()
		return
	}
	ignoredPathLogged.Store(key, true)
	// Keep the dedupe map from growing without bound on a long-lived hive:
	// path sets are few per repo, but a pathological caller could vary them.
	if n := mapLen(&ignoredPathLogged); n > 1024 {
		ignoredPathLogged.Range(func(k, _ any) bool {
			ignoredPathLogged.Delete(k)
			return true
		})
		ignoredPathLogged.Store(key, true)
	}
	ignoredPathMu.Unlock()

	sample := ignored
	truncated := 0
	if len(sample) > ignoredPathLogCap {
		truncated = len(sample) - ignoredPathLogCap
		sample = sample[:ignoredPathLogCap]
	}
	args := []any{
		"repo", repo,
		"skipped", len(ignored),
		"paths", sample,
	}
	if truncated > 0 {
		args = append(args, "paths_omitted", truncated)
	}
	slog.Default().Info("repo path ignore list: skipped out-of-scope paths", args...)
}

func mapLen(m *sync.Map) int {
	n := 0
	m.Range(func(_, _ any) bool {
		n++
		return true
	})
	return n
}

// SetRepoIgnorePathsForRepoAndSave replaces one repo's ignore list and
// persists the config under the same save lock every other saver takes.
// Empty paths clears the list and removes the repo policy row when it
// carries nothing else. Invalid or overbroad patterns are refused before
// anything is written.
func (c *Config) SetRepoIgnorePathsForRepoAndSave(repo string, paths []string) (bool, error) {
	if c == nil {
		return false, fmt.Errorf("no config loaded")
	}
	name := strings.TrimSpace(repo)
	if name == "" {
		return false, fmt.Errorf("repo is required")
	}
	next := normalizeIgnorePaths(paths)
	if err := ValidateRepoIgnorePaths(fmt.Sprintf("repo %q", name), next); err != nil {
		return false, err
	}
	name, _ = NormalizeRepoForOrg(c.Project.Org, name)

	saveMu.Lock()
	defer saveMu.Unlock()

	key := repoPauseKey(c.Project.Org, name)
	repoPauseMu.Lock()
	idx := -1
	for i, rp := range c.Project.RepoPolicies {
		if repoPauseKey(c.Project.Org, rp.Repo) == key {
			idx = i
			break
		}
	}
	changed := false
	switch {
	case len(next) == 0 && idx >= 0 && len(c.Project.RepoPolicies[idx].IgnorePaths) > 0:
		c.Project.RepoPolicies[idx].IgnorePaths = nil
		if repoPolicyHasNoOverrides(c.Project.RepoPolicies[idx]) {
			c.Project.RepoPolicies = append(c.Project.RepoPolicies[:idx:idx], c.Project.RepoPolicies[idx+1:]...)
		}
		changed = true
	case len(next) > 0 && idx >= 0:
		if !stringSlicesEqual(c.Project.RepoPolicies[idx].IgnorePaths, next) {
			c.Project.RepoPolicies[idx].IgnorePaths = next
			changed = true
		}
	case len(next) > 0 && idx < 0:
		c.Project.RepoPolicies = append(c.Project.RepoPolicies, RepoPolicy{Repo: name, IgnorePaths: next})
		changed = true
	}
	repoPauseMu.Unlock()

	if !changed {
		return false, nil
	}
	return true, c.saveLocked()
}

// adoptOverlayRepoIgnorePaths carries the dashboard overlay's per-repo
// ignore_paths onto cfg (same shape as adoptOverlayRepoOpenPRs): Settings →
// Repos saves them into the overlay, and a reload that starts from the seed
// must not drop them. Only ignore_paths of each repo policy is copied, and
// only for a repo the hive still watches, so the config file's other
// per-repo fields stay authoritative.
func adoptOverlayRepoIgnorePaths(cfg, overlay *Config) {
	if cfg == nil || overlay == nil {
		return
	}
	org := cfg.Project.Org
	for _, orp := range overlay.Project.RepoPolicies {
		paths := normalizeIgnorePaths(orp.IgnorePaths)
		if len(paths) == 0 {
			continue
		}
		key := repoPauseKey(org, orp.Repo)
		if key == "" || !watchesRepoKey(cfg, key) {
			continue
		}
		found := false
		for i, rp := range cfg.Project.RepoPolicies {
			if repoPauseKey(org, rp.Repo) == key {
				cfg.Project.RepoPolicies[i].IgnorePaths = paths
				found = true
				break
			}
		}
		if !found {
			cfg.Project.RepoPolicies = append(cfg.Project.RepoPolicies, RepoPolicy{Repo: orp.Repo, IgnorePaths: paths})
		}
	}
}

// IgnorePathsPromptSection renders the out-of-scope paths for a kick, or ""
// when the repo has none. A lane handed this block is told plainly that the
// paths are not its work, so it neither works them nor files issues about
// them. Reviewing a pull request is the one exception (#22244): a changed
// file under these paths is part of the PR being judged, and the block says
// so, because the ignore list must not be able to hide a file from review.
func (c *Config) IgnorePathsPromptSection(repo string) string {
	paths := c.EffectiveRepoIgnorePaths(repo)
	if len(paths) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("OUT-OF-SCOPE PATHS (set by this hive's owner for this repository):\n")
	for _, p := range paths {
		b.WriteString("  " + p + "\n")
	}
	b.WriteString("These paths are deliberately outside this hive's scope. Do not scan, refactor, or file issues or pull requests about files that only these patterns match. Do not \"fix\" them, and do not report them as missing coverage or findings. If a requested change lies entirely inside them, say so and stop rather than working around it. One exception: when you are reviewing a pull request, a file under these paths that the PR changes is still part of that PR. The lanes skip working on it; you must still review it like any other changed file.\n")
	return b.String()
}

// IgnorePathsByRepo returns each repo with a non-empty list, sorted, for
// boot logging and dashboard status. Empty on every hive that does not use
// the feature.
func (c *Config) IgnorePathsByRepo() map[string][]string {
	if c == nil {
		return nil
	}
	out := make(map[string][]string)
	repoPauseMu.RLock()
	names := make([]string, 0, len(c.Project.RepoPolicies))
	for _, rp := range c.Project.RepoPolicies {
		if len(rp.IgnorePaths) > 0 {
			names = append(names, rp.Repo)
		}
	}
	repoPauseMu.RUnlock()
	// Resolve outside the lock: RepoIgnorePaths takes repoPauseMu itself,
	// and re-entering RLock while a writer waits would deadlock.
	for _, name := range names {
		if paths := c.RepoIgnorePaths(name); len(paths) > 0 {
			out[name] = paths
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
