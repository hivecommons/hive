package agent

import (
	"log/slog"
	"os"
	"sync"
)

// unownableHint tells the operator who can actually repair the ownership the
// watcher is reporting.
const unownableHint = "chown needs root (CAP_CHOWN); the watcher runs unprivileged after the entrypoint's privilege drop, so retrying here never helps; the entrypoint regroups agent trees at the next start; until then, as root, run `chgrp -hR node <path>` when only the group is wrong, or `chown -hR <agent-uid>:node <path>` when another uid (root included) owns the entry"

// cannotChown reports whether this process certainly cannot chown an entry
// owned by ownerUID, so attempting it would only ever return EPERM.
//
// chown(2) lets an unprivileged caller change only the GROUP of an inode it
// OWNS (to a group it belongs to); changing the uid, or anything about an
// inode owned by someone else, needs CAP_CHOWN. The hive process drops to dev
// (uid 1001) at the entrypoint, so every entry another uid owns — a root seed,
// or a sandbox kick's workspace under /data/agents/sandbox/<slug>-<nonce>
// written by the Job pod's uid (#18120) — is unrepairable by construction, and
// a surge of kicks mints thousands of such paths between two ticks. Deciding
// that here, before the syscall, is what keeps the failure from being logged
// once per path (4087 WARN lines in ten minutes on hive-tall-frog).
func cannotChown(ownerUID uint32) bool {
	euid := os.Geteuid()
	return euid != 0 && uint32(euid) != ownerUID
}

// unownableGrowthFactor is how much the skipped count must grow over the
// largest count already reported at WARN before the summary warns again. A
// surge of sandbox kicks grows a standing unfixable tree a little on almost
// every tick, so warning on any growth re-warned every tick (10 WARNs in ten
// minutes on marinatedconcrete, count=9447, hivecommons/hive#19791); doubling
// bounds the WARNs to log2(count) for the life of the condition.
const unownableGrowthFactor = 2

// unownableClearTicks is how many consecutive ticks must skip nothing before
// the condition counts as cleared and the high-water mark resets. Sandbox
// workspaces come and go with their kicks, so a single empty tick between two
// waves is not a recovery; requiring a run of them keeps that flicker from
// re-arming a WARN for the next wave.
const unownableClearTicks = 3

// unownableTally counts, per watcher tick, the entries fixEntry skipped
// because cannotChown held, and reports them as ONE summary line per tick
// instead of one line per path. The summary is WARN only when the count at
// least doubles the high-water mark since the condition last cleared, and
// DEBUG otherwise, so a standing unfixable tree costs one WARN when it
// appears, one more each time it doubles, and nothing at WARN in steady state.
type unownableTally struct {
	mu         sync.Mutex
	count      int    // entries skipped this tick
	sample     string // first skipped path this tick, for the operator's grep
	highWater  int    // largest count already reported at WARN; 0 once clear
	clearTicks int    // consecutive ticks that skipped nothing
}

// skipped records one entry the watcher could not own this tick.
func (u *unownableTally) skipped(path string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.count == 0 {
		u.sample = path
	}
	u.count++
}

// flush ends the tick: emits the summary and resets the per-tick counters. It
// returns whether the summary went out at WARN (tests).
func (u *unownableTally) flush(logger *slog.Logger) bool {
	u.mu.Lock()
	count, sample := u.count, u.sample
	u.count, u.sample = 0, ""
	if count == 0 {
		// Condition cleared once it stays clear for a run of ticks: the
		// next appearance after that is a new finding.
		u.clearTicks++
		if u.clearTicks >= unownableClearTicks {
			u.highWater = 0
		}
		u.mu.Unlock()
		return false
	}
	u.clearTicks = 0
	warn := u.highWater == 0 || count >= u.highWater*unownableGrowthFactor
	if warn {
		u.highWater = count
	}
	u.mu.Unlock()

	attrs := []any{
		"count", count,
		"sample_path", sample,
		"watcher_uid", os.Geteuid(),
		"hint", unownableHint,
	}
	if warn {
		logger.Warn("permissions watcher: entries need a chown this process cannot perform (owned by another uid, or regroup not permitted); skipped without retrying",
			append(attrs, "note", "one summary per tick; logged at debug until the count doubles or the condition clears")...)
		return true
	}
	logger.Debug("permissions watcher: entries needing an unperformable chown skipped (unchanged)", attrs...)
	return false
}

// permUnownable is the watcher's shared tally. Package-level for the same
// reason as permWarnDedupe: fixEntry keeps its (path, fi, logger) signature.
var permUnownable = &unownableTally{}

// resetPermUnownable restores pristine tally state. Tests only.
func resetPermUnownable() { permUnownable = &unownableTally{} }

// maxPerPathChownEPERM is how many distinct paths may log an individual chown
// EPERM failure before further ones are folded into the per-tick summary and
// never retried. An entry the watcher owns but cannot regroup (or any EPERM
// cannotChown could not predict) used to log one WARN per path until the
// deduper saturated at maxDedupedWarnKeys: 4087 lines in ten minutes under
// ~/.gemini/antigravity-cli/log (hivecommons/hive#21429).
const maxPerPathChownEPERM = 32

// chownGaveUp remembers paths whose chown failed with EPERM after the per-path
// budget was spent, keyed to the uid/gid seen then, so later ticks skip the
// syscall until the entry's ownership actually changes.
type chownGaveUp struct {
	mu     sync.Mutex
	paths  map[string][2]uint32
	warned map[string]struct{}
}

// spend reports whether a failing path may still log individually. A path
// already inside the budget keeps its slot (the deduper demotes repeats); a
// new one past maxPerPathChownEPERM is recorded as gave up and folds into
// the summary. The budget is counted here, not off the deduper, so unrelated
// deduper clears cannot hand the slots back. Once the gave-up set itself is
// saturated, a new path folds into the summary too: individually warning it
// would hand it to the deduper, which still grants one first WARN per path
// for another maxDedupedWarnKeys paths (#25877).
func (g *chownGaveUp) spend(path string, uid, gid uint32) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.warned[path]; ok {
		return true
	}
	if len(g.warned) < maxPerPathChownEPERM {
		if g.warned == nil {
			g.warned = make(map[string]struct{})
		}
		g.warned[path] = struct{}{}
		return true
	}
	if g.paths == nil {
		g.paths = make(map[string][2]uint32)
	}
	if _, ok := g.paths[path]; !ok && len(g.paths) >= maxDedupedWarnKeys {
		// The gave-up set is full and this path cannot be recorded for
		// skipping — but letting it log individually re-opens the per-path
		// flood the budget exists to cap: with more than
		// maxDedupedWarnKeys distinct EPERM-failing paths in one tree, every
		// path past the set warned once through the deduper's own capacity
		// (4087 WARN lines in ten minutes on hive-tall-frog, #25877). Fold
		// it into the per-tick summary like any other path past the budget.
		// It is retried next tick, which costs one syscall and no log line.
		return false
	}
	g.paths[path] = [2]uint32{uid, gid}
	return false
}

// skip reports whether the chown for this path should not be retried.
func (g *chownGaveUp) skip(path string, uid, gid uint32) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	got, ok := g.paths[path]
	if ok && got != [2]uint32{uid, gid} {
		delete(g.paths, path)
		return false
	}
	return ok
}

func (g *chownGaveUp) forget(path string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.paths, path)
	delete(g.warned, path)
}

var permChownGaveUp = &chownGaveUp{}

// resetPermChownGaveUp restores pristine state. Tests only.
func resetPermChownGaveUp() { permChownGaveUp = &chownGaveUp{} }
