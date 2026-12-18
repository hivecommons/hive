package sandbox

import (
	"path/filepath"
	"strings"
	"sync"
)

// Liveness registry for sandbox workspaces and the shared resources a running
// kick depends on (hivecommons/hive#21499).
//
// The hourly workspace sweep (pkg/dashboard) and the /data janitor
// (pkg/datajanitor) both delete sandbox artifacts by age. Age is a poor proxy
// for "nothing needs this": a kick that runs longer than the sweep's threshold
// still owns its workspace, and a shared venv cache entry is in use for the
// whole kick that links to it. Both reapers call PathActive before deleting
// anything under the sandbox tree.
//
// The registry is in-process because every reaper runs in the hive binary that
// also runs the kick executor. A hive restart kills every kick, so an empty
// registry after a restart is correct.

var activePaths = struct {
	sync.RWMutex
	refs map[string]int
}{refs: map[string]int{}}

// MarkActive records that the caller is using each path. Paths may be files or
// directories; entries are reference counted so overlapping kicks sharing a
// cache entry are each safe.
func MarkActive(paths ...string) {
	activePaths.Lock()
	defer activePaths.Unlock()
	for _, p := range paths {
		if p = cleanPath(p); p != "" {
			activePaths.refs[p]++
		}
	}
}

// ClearActive releases each path marked by MarkActive. Extra clears are
// no-ops, so a defensive double release cannot make a live path look free.
func ClearActive(paths ...string) {
	activePaths.Lock()
	defer activePaths.Unlock()
	for _, p := range paths {
		if p = cleanPath(p); p == "" {
			continue
		}
		if activePaths.refs[p] <= 1 {
			delete(activePaths.refs, p)
			continue
		}
		activePaths.refs[p]--
	}
}

// ActivePaths returns a snapshot of the paths currently in use. Exposed for
// diagnostics and tests.
func ActivePaths() []string {
	activePaths.RLock()
	defer activePaths.RUnlock()
	out := make([]string, 0, len(activePaths.refs))
	for p := range activePaths.refs {
		out = append(out, p)
	}
	return out
}

// PathActive reports whether path is in use by a running kick: it is active
// itself, contains an active path, or sits inside one. The containment checks
// make the answer useful for both directions a reaper can ask from — "is this
// cache entry live?" and "is this whole tree live?".
func PathActive(path string) bool {
	p := cleanPath(path)
	if p == "" {
		return false
	}
	activePaths.RLock()
	defer activePaths.RUnlock()
	for active := range activePaths.refs {
		if withinPath(p, active) || withinPath(active, p) {
			return true
		}
	}
	return false
}

func cleanPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

// withinPath reports whether path equals base or is below it. Kept local (the
// datajanitor has an identical helper) so crux/sandbox does not depend on
// pkg/datajanitor.
func withinPath(path, base string) bool {
	return path == base || strings.HasPrefix(path, base+string(filepath.Separator))
}
