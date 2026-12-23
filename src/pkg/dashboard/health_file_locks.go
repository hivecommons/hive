package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/filelock"
)

// healthCheckFileLocks is the check name every health surface uses for the
// state's lock files.
const healthCheckFileLocks = "file_locks"

// fileLockTakeoverNoticeWindow is how long a replaced lock file keeps the
// check at warn, so an operator sees that the hive recovered by itself.
const fileLockTakeoverNoticeWindow = 24 * time.Hour

// fileLockHealth reports the lock files that are held by another holder past
// their wait, or that this process replaced as stale. ok is false when there
// is nothing to report, and the check is then omitted.
func fileLockHealth(now time.Time) (status, detail string, entries []filelock.Status, ok bool) {
	entries = filelock.Health()
	status, detail, ok = fileLockStatus(entries, now)
	if !ok {
		return "", "", nil, false
	}
	return status, detail, entries, true
}

// fileLockStatus turns the lock helper's entries into one check. A busy lock
// fails: the state behind it cannot be written, which used to show only as a
// growing goroutine count. A replacement inside the notice window, or one
// that could not be done, warns.
func fileLockStatus(entries []filelock.Status, now time.Time) (status, detail string, ok bool) {
	var busy, notices []string
	for _, entry := range entries {
		switch {
		case entry.Busy:
			held := time.Duration(entry.BusySeconds * float64(time.Second))
			busy = append(busy, fmt.Sprintf("%s held by another holder for %s", entry.File, held))
		case entry.TakeoverError != "":
			notices = append(notices, fmt.Sprintf("%s could not be replaced: %s", entry.File, entry.TakeoverError))
		case entry.Takeovers > 0 && now.Sub(entry.LastTakeoverAt) < fileLockTakeoverNoticeWindow:
			notices = append(notices, fmt.Sprintf("%s was stale and replaced at %s", entry.File, entry.LastTakeover))
		}
	}
	switch {
	case len(busy) > 0:
		return "fail", strings.Join(append(busy, notices...), "; "), true
	case len(notices) > 0:
		return "warn", strings.Join(notices, "; "), true
	}
	return "", "", false
}

// publicFileLock is one lock file's entry on the health endpoints that need
// no sign-in. STUB (#26437): it is still the full entry, path included.
type publicFileLock = filelock.Status

// publicFileLockStatus is fileLockStatus for the health endpoints that need
// no sign-in. STUB (#26437): it passes every entry through unchanged.
func publicFileLockStatus(entries []filelock.Status, now time.Time) (status, detail string, locks []publicFileLock, ok bool) {
	status, detail, ok = fileLockStatus(entries, now)
	if !ok {
		return "", "", nil, false
	}
	return status, detail, entries, true
}
