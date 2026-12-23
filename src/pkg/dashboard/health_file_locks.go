package dashboard

import (
	"encoding/json"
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

// Reason codes the health endpoints that need no sign-in give for a lock
// file. They stand in for the absolute path and the raw error text, which
// only the signed-in health summary carries (#26437).
const (
	fileLockReasonBusy          = "busy"
	fileLockReasonReplaceFailed = "replace_failed"
	fileLockReasonReplaced      = "replaced"
)

// publicFileLock is one lock file's entry on the health endpoints that need
// no sign-in (GET /api/health and GET /api/health/deep). It has the file's
// base name and a reason code. It has no path and no error text.
type publicFileLock struct {
	File         string  `json:"file"`
	Reason       string  `json:"reason"`
	Busy         bool    `json:"busy"`
	BusySeconds  float64 `json:"busy_seconds,omitempty"`
	BusySince    string  `json:"busy_since,omitempty"`
	Timeouts     int     `json:"timeouts"`
	Takeovers    int     `json:"takeovers"`
	LastTakeover string  `json:"last_takeover,omitempty"`
}

// publicFileLockHealth is fileLockHealth for the health endpoints that need
// no sign-in.
func publicFileLockHealth(now time.Time) (status, detail string, locks []publicFileLock, ok bool) {
	return publicFileLockStatus(filelock.Health(), now)
}

// publicFileLockStatus is fileLockStatus for the health endpoints that need
// no sign-in: the same status and the same wording, with the reason code in
// place of a failed replacement's error text, and entries without a path.
func publicFileLockStatus(entries []filelock.Status, now time.Time) (status, detail string, locks []publicFileLock, ok bool) {
	scrubbed := make([]filelock.Status, 0, len(entries))
	locks = make([]publicFileLock, 0, len(entries))
	for _, entry := range entries {
		locks = append(locks, publicFileLock{File: entry.File, Reason: publicFileLockReason(entry), Busy: entry.Busy,
			BusySeconds: entry.BusySeconds, BusySince: entry.BusySince, Timeouts: entry.Timeouts,
			Takeovers: entry.Takeovers, LastTakeover: entry.LastTakeover})
		// fileLockStatus does not read Path today; clear it anyway so a
		// later change to its wording cannot put the path back here.
		entry.Path = ""
		if entry.TakeoverError != "" {
			entry.TakeoverError = fileLockReasonReplaceFailed
		}
		scrubbed = append(scrubbed, entry)
	}
	status, detail, ok = fileLockStatus(scrubbed, now)
	if !ok {
		return "", "", nil, false
	}
	return status, detail, locks, true
}

// publicFileLockReason is the reason code of one lock entry: busy first, then
// a failed replacement, then any replacement the counter records. It uses if
// statements rather than a tagless switch so coverage counts its conditions
// (the cover tool leaves case expressions outside every block).
func publicFileLockReason(entry filelock.Status) string {
	if entry.Busy {
		return fileLockReasonBusy
	}
	if entry.TakeoverError != "" {
		return fileLockReasonReplaceFailed
	}
	if entry.Takeovers > 0 {
		return fileLockReasonReplaced
	}
	return ""
}

// publicDeepHealth returns a copy of the signed-in health summary (the
// StatusPayload's DeepHealth) for a surface that needs no sign-in, such as
// GET /api/snapshot: the file_locks check carries the public wording of
// publicFileLockHealth instead of the raw error text, which names absolute
// paths (#26437). Every other key and check is kept as it is.
func publicDeepHealth(deepHealth map[string]any, now time.Time) map[string]any {
	if deepHealth == nil {
		return nil
	}
	out := make(map[string]any, len(deepHealth))
	for k, v := range deepHealth {
		out[k] = v
	}
	raw, err := json.Marshal(deepHealth["checks"])
	if err != nil {
		delete(out, "checks")
		return out
	}
	var checks []map[string]any
	if err := json.Unmarshal(raw, &checks); err != nil {
		delete(out, "checks")
		return out
	}
	for _, check := range checks {
		if check["name"] != healthCheckFileLocks {
			continue
		}
		if _, detail, _, ok := publicFileLockHealth(now); ok {
			check["detail"] = detail
		} else {
			delete(check, "detail")
		}
	}
	if checks != nil {
		out["checks"] = checks
	}
	return out
}
