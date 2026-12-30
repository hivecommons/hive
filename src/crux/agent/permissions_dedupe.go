package agent

import (
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"syscall"
)

// Warning dedupe for the permissions watcher.
//
// Everything here used to live in permissions_watcher.go; it moved to its own
// file when the watcher crossed the 800-line non-test file ratchet (#28626).
// The machinery is pinned by permissions_dedupe_test.go.

// maxDedupedWarnKeys bounds the per-path failure-dedupe map. The watcher walks
// agent workspaces whose contents churn, so without a cap a long-lived pod with
// many transient unfixable entries would grow the map forever.
//
// Reaching the cap does NOT reset the map. It used to, and that defeated the
// deduper entirely on exactly the tree it mattered most for: one agent repo
// checkout is ~27k paths, so a map capped at 4096 was cleared on every tick and
// every path was re-logged at WARN every PermissionFixInterval (#7087). Past the
// cap the deduper falls back to suppressing by ERROR CLASS instead — see
// maxDedupedWarnClasses.
const maxDedupedWarnKeys = 4096

// maxDedupedWarnClasses bounds the fallback map used once the per-path map is
// saturated. A "class" is (operation, errno) — deliberately NOT the error text,
// because the text embeds the path ("chown /data/…/x: operation not permitted")
// and would therefore be as unbounded as the paths themselves. The distinct
// (op, errno) combinations a watcher can produce is tiny, so this stays small.
const maxDedupedWarnClasses = 64

// warnDeduper suppresses repeats of an identical per-path repair failure.
//
// The watcher's failure arms fire on EVERY tick for a condition the watcher
// itself cannot clear: an entry it lacks permission to chown/chmod (EPERM
// after the entrypoint's privilege drop) triggers the same warning every
// PermissionFixInterval, indefinitely — six WARN lines every 10 seconds
// dominated a healthy standalone Hive's log (#4488). The deduper keeps the
// first failure per (operation, path) at WARN and demotes identical repeats
// to DEBUG. The entry is cleared when the repair succeeds or the path stops
// needing one, so a NEW failure on the same path warns again; a failure whose
// error text changes also warns again, because it is new information.
//
// Once more than maxDedupedWarnKeys distinct paths are failing, per-path
// tracking is saturated and the deduper degrades to one WARN per (op, errno)
// class rather than discarding its memory. That keeps an unfixable tree of any
// size bounded to a handful of WARN lines total instead of one per path per
// tick.
type warnDeduper struct {
	mu      sync.Mutex
	seen    map[string]string   // (op + "\x00" + path) -> last error text
	classes map[string]struct{} // (op + "\x00" + errno) -> already warned
}

// shouldWarn records the failure and reports whether it is new. It also reports
// whether per-path tracking is saturated, so the caller can tell the operator
// that further detail is being suppressed by class rather than by path.
func (d *warnDeduper) shouldWarn(key, errText, class string) (warn, saturated bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seen == nil {
		d.seen = make(map[string]string)
	}
	if prev, ok := d.seen[key]; ok {
		// Known path: warn only if this is genuinely new information.
		if prev == errText {
			return false, false
		}
		d.seen[key] = errText
		return true, false
	}
	if len(d.seen) < maxDedupedWarnKeys {
		d.seen[key] = errText
		return true, false
	}
	// Saturated: we cannot afford to remember this path individually, and we
	// must not forget the ones we already know. Suppress by class instead.
	if d.classes == nil {
		d.classes = make(map[string]struct{})
	}
	if _, ok := d.classes[class]; ok {
		return false, true
	}
	if len(d.classes) < maxDedupedWarnClasses {
		d.classes[class] = struct{}{}
	}
	return true, true
}

// clear forgets a key so the next failure on it warns at WARN again. Called
// when a repair succeeds or the path no longer needs one — the condition
// changed, so a future failure is a new finding, not a repeat.
func (d *warnDeduper) clear(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.seen, key)
}

// dedupeKey builds the (operation, path) key. The op is part of the key so a
// path failing both chown and chmod gets one WARN for each distinct problem.
func dedupeKey(op, path string) string { return op + "\x00" + path }

// dedupeClass builds the (operation, errno) key used once per-path tracking is
// saturated. It unwraps to the syscall errno deliberately: err.Error() embeds
// the offending path, so classing on the text would create one "class" per path
// and suppress nothing. Errors that carry no errno collapse to a single
// "unclassified" bucket, which is still bounded.
func dedupeClass(op string, err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return op + "\x00" + errno.Error()
	}
	return op + "\x00" + "unclassified"
}

// permWarnDedupe is the watcher's shared dedupe state. Package-level because
// fixEntry keeps its (path, fi, logger) signature; reset by tests via
// resetPermWarnDedupe.
var permWarnDedupe = &warnDeduper{}

// resetPermWarnDedupe restores pristine dedupe state. Tests only.
func resetPermWarnDedupe() { permWarnDedupe = &warnDeduper{} }

// warnDeduped logs a repair failure: WARN the first time this op fails on
// this path with this error, DEBUG on identical repeats. The message text is
// unchanged from the pre-dedupe watcher so operator greps keep working.
func warnDeduped(logger *slog.Logger, op, msg, path string, err error) {
	warn, saturated := permWarnDedupe.shouldWarn(dedupeKey(op, path), err.Error(), dedupeClass(op, err))
	if warn {
		note := "identical repeats logged at debug until this changes"
		if saturated {
			note = "more than " + strconv.Itoa(maxDedupedWarnKeys) +
				" paths are failing this repair; further failures of this kind are logged at debug"
		}
		logger.Warn(msg,
			"path", path,
			"error", err,
			"note", note,
		)
		return
	}
	logger.Debug(msg, "path", path, "error", err)
}
