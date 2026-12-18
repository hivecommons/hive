package datajanitor

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// DirCount describes the recursive entry count beneath a directory. Partial
// counts are lower bounds; a partial listing may also omit larger directories.
// Protected marks a tree the janitor may never remove (config, credentials,
// agent workspaces it treats as crux state): no retention change can shrink
// it, so an operator reading the guard message must act on the tree itself.
type DirCount struct {
	Path      string `json:"path"`
	Files     int64  `json:"files"`
	Rule      string `json:"rule"`
	Protected bool   `json:"protected,omitempty"`
	Partial   bool   `json:"partial"`
}

// topDirs makes one bounded traversal, retaining directories at most three
// levels below the root. CephFS provides recursive counts without descending
// below that depth. Links are counted as entries, never followed.
func topDirs(s Settings, ceph bool) []DirCount {
	root := filepath.Clean(s.DataRoot)
	deadline := time.Now().Add(WalkBudget)
	var visited int64
	partial := false
	dirs := make(map[string]*DirCount)
	if ceph {
		var visit func(string, int)
		visit = func(parent string, depth int) {
			entries, err := os.ReadDir(parent)
			if err != nil {
				partial = true
				return
			}
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				if (s.WalkMaxFiles > 0 && visited >= s.WalkMaxFiles) || time.Now().After(deadline) {
					partial = true
					return
				}
				visited++
				path := filepath.Join(parent, entry.Name())
				rel, err := filepath.Rel(root, path)
				if err != nil {
					partial = true
					continue
				}
				count := &DirCount{Path: filepath.ToSlash(rel), Rule: directoryRule(s, path), Protected: pathProtected(s, path)}
				files, filesOK := xattrInt(path, xattrRFiles)
				subdirs, dirsOK := xattrInt(path, xattrRSubdirs)
				if filesOK && files >= 0 {
					count.Files = files
				} else {
					count.Partial = true
				}
				if dirsOK && subdirs >= 0 && subdirs <= maxInt64-count.Files {
					count.Files += subdirs
				} else {
					count.Partial = true
				}
				dirs[path] = count
				if depth < 3 {
					visit(path, depth+1)
				}
			}
		}
		visit(root, 1)
	} else {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				partial = true
				return nil
			}
			if s.WalkMaxFiles > 0 && visited >= s.WalkMaxFiles || visited%walkClockEvery == 0 && time.Now().After(deadline) {
				partial = true
				return errWalkCap
			}
			visited++
			if path == root {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				partial = true
				return nil
			}
			depth := strings.Count(rel, string(filepath.Separator)) + 1
			for parent := filepath.Dir(path); parent != root && parent != "."; parent = filepath.Dir(parent) {
				if count := dirs[parent]; count != nil {
					count.Files++
				}
			}
			if d.IsDir() && depth <= 3 {
				count := &DirCount{Path: filepath.ToSlash(rel), Rule: directoryRule(s, path), Protected: pathProtected(s, path)}
				dirs[path] = count
			}
			return nil
		})
	}
	out := make([]DirCount, 0, len(dirs))
	for _, d := range dirs {
		d.Partial = d.Partial || partial
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Files != out[j].Files {
			return out[i].Files > out[j].Files
		}
		return out[i].Path < out[j].Path
	})
	if len(out) > 10 {
		out = out[:10]
	}
	return out
}

// pathProtected reports whether path is, sits inside, or contains a protected
// or referenced tree: the janitor refuses every candidate there, so no rule
// can reclaim it.
func pathProtected(s Settings, path string) bool {
	for _, paths := range [][]string{s.ProtectedPaths, s.ReferencedPrefix} {
		for _, p := range paths {
			if p == "" {
				continue
			}
			cp := filepath.Clean(p)
			if within(path, cp) || within(cp, path) {
				return true
			}
		}
	}
	return false
}

// directoryRule reports a rule only when its configured root covers this
// directory, not merely when a rule might apply somewhere beneath it. Rules
// with additional dynamic eligibility checks are not inferred from names.
func directoryRule(s Settings, path string) string {
	match := func(patterns []string) bool {
		for _, pattern := range patterns {
			for p := path; within(p, filepath.Clean(s.DataRoot)); p = filepath.Dir(p) {
				if ok, _ := filepath.Match(filepath.Clean(pattern), p); ok {
					return true
				}
				if p == filepath.Clean(s.DataRoot) {
					break
				}
			}
		}
		return false
	}
	// A protected or referenced tree cannot be attributed wholesale. Codex
	// carve-outs only permit individual files, not their root directory.
	if pathProtected(s, path) {
		return ""
	}
	// The agent dependency trees live at a fixed shape under agents/<name>,
	// beside (not inside) the worktree and cache globs, so they are matched
	// structurally rather than through a glob. This sits before the cache
	// check because agents/<name>/.cache also matches the cache roots, and the
	// whole-tree rule is the more complete handler for it.
	if s.AgentNodeModulesRetention > 0 {
		if rel, err := filepath.Rel(filepath.Clean(s.DataRoot), path); err == nil && !strings.HasPrefix(rel, "..") {
			if isAgentDepTreeRel(rel) {
				return RuleAgentNodeModules
			}
		}
	}
	if s.CacheRetention > 0 {
		if match(s.CacheDirs) {
			return RuleCaches
		}
		for _, unit := range s.CacheUnits {
			if match([]string{unit.Glob}) {
				return RuleCaches
			}
		}
	}
	if s.TmpRetention > 0 && match(s.TmpDirs) {
		return RuleTmp
	}
	if s.LogRetention > 0 && match(s.LogDirs) {
		return RuleLogs
	}
	if s.TranscriptRetention > 0 && match(s.TranscriptDirs) {
		return RuleTranscripts
	}
	if s.CodexSessionRetention > 0 && match(s.CodexSessionDirs) {
		return RuleCodex
	}
	return ""
}
