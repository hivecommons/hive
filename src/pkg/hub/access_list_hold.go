package hub

import (
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

// Bounded hold on the hub's access-list delivery (hivecommons/hive#25035).
//
// Since #25023, a user-store scan that cannot read or parse one record is
// incomplete, and an incomplete scan holds EVERY hive's access list: the list
// a short read would produce reads as a revocation on the spoke, and one
// short list was enough for a hive to adopt an owner's PR (#25018). But the
// hold had no end: while it lasted, real revocations stalled too — a person
// removed from a hive kept access on every hive until someone noticed and
// repaired the bad file, and the scan covers the whole store, so a corrupt
// record for a user with no access to a given hive froze that hive's list
// all the same.
//
// The hold here is bounded BY TIME, not by scans: the user store is scanned
// once per heartbeat of every hive, so a scan count runs out within one
// heartbeat round on a hub with many hives, and one fast-beating spoke would
// end the hold for all of them. Once the hold has lasted HIVE_HUB_ACCESS_HOLD_FOR
// (default 30m, matching the spoke's owner grace in cmd/hive owner_grace.go,
// which still covers the shorter list on the spoke's side), the hub delivers
// the list built from the records that COULD be read and raises an
// admin-visible alert naming the unreadable files and how long the hold has
// lasted. The alert clears on the next complete scan.
//
// One case never ends the hold: when the user-store DIRECTORY cannot be read,
// no record was read at all, and the "readable" list would be the owner
// alone, which every spoke would read as revoking every other member. The
// hold then lasts until the directory reads again; past the bound the admin
// alert is raised all the same, saying the lists are still held.

// accessHoldForEnv is the env var bounding how long incomplete user-store
// scans hold the access lists (a Go duration). 0 delivers the readable list
// on the first incomplete scan; an invalid or negative value is the default.
const accessHoldForEnv = "HIVE_HUB_ACCESS_HOLD_FOR"

// defaultAccessHoldFor is the hold bound when the env var is unset: the
// spoke's 30-minute owner grace, long enough that a transient read failure
// repairs itself, short enough that a revocation is not frozen for long.
const defaultAccessHoldFor = 30 * time.Minute

// maxAccessHoldFor caps the configured bound: a day-long freeze of every
// revocation is no longer a hold.
const maxAccessHoldFor = 24 * time.Hour

// accessHoldFor resolves the hold bound from the environment on every scan
// (a var-style read so tests can move it with t.Setenv).
func accessHoldFor() time.Duration {
	return envDuration(accessHoldForEnv, defaultAccessHoldFor, 0, maxAccessHoldFor)
}

// accessHoldNow is the hold's clock; tests move it.
var accessHoldNow = time.Now

// accessScanFailure names one user record the scan could not read or parse,
// for the WARN log and the admin alert.
type accessScanFailure struct {
	// File is the record's name in the user store directory ("carol.json").
	File string `json:"file"`
	// Key is the identity key the filename decodes to ("" when unknown).
	Key string `json:"key,omitempty"`
	// Error is why the record could not be read or parsed.
	Error string `json:"error"`
}

// maxNamedUnreadableRecords bounds how many unreadable records the alert's
// reason sentence and JSON records list carry. A store with thousands of
// records must not produce a paragraph-sized alert; the count still names the
// true total.
const maxNamedUnreadableRecords = 3

// accessListHold is the hub-process-wide state of the bounded hold. One scan
// of the user store serves every hive's heartbeat, so the hold is hub-wide
// exactly like the incompleteness that arms it, and it is measured in time
// since the first incomplete scan, so how many hives beat (or how fast) does
// not move it.
type accessListHold struct {
	// mu is a leaf lock: nothing here calls back into HubServer.
	mu sync.Mutex
	// heldSince is the first incomplete scan since the last complete one.
	// Zero while scans are complete.
	heldSince time.Time
	// failures / dirError describe the MOST RECENT incomplete scan, so a
	// record repaired mid-hold drops out of the alert without waiting for a
	// complete scan.
	failures []accessScanFailure
	// dirError is non-empty when the user-store directory itself could not
	// be read (no per-record failures then).
	dirError string
	// lastScanAt is the most recent incomplete scan, for the elapsed time
	// the alert reports.
	lastScanAt time.Time
	// alertSince is when the hold passed its bound and the admin alert went
	// up. Zero before.
	alertSince time.Time
	// delivering is whether the last incomplete scan delivered the readable
	// records' list (true) or held (false), so each change is logged once.
	delivering bool
}

// hubAccessListHold is the process-wide hold state, fed by
// authorizedUsersAndNamesForHiveID on every heartbeat scan and read by the
// my-hives payload for the admin alert.
var hubAccessListHold = &accessListHold{}

// reset clears all hold state. Tests use it so package-shared state never
// leaks between test cases.
func (h *accessListHold) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clearLocked()
}

// clearLocked zeroes every field but the lock; h.mu must be held.
func (h *accessListHold) clearLocked() {
	h.heldSince = time.Time{}
	h.failures = nil
	h.dirError = ""
	h.lastScanAt = time.Time{}
	h.alertSince = time.Time{}
	h.delivering = false
}

// noteIncomplete records one incomplete scan and reports whether the caller
// should still HOLD the access list (false) or deliver the list built from
// the records that could be read (true). It is true once the hold has lasted
// accessHoldFor(), unless the user-store directory itself is unreadable, which
// holds for as long as it lasts. The first complete scan resets it.
func (h *accessListHold) noteIncomplete(scan saasUserScan, now time.Time) bool {
	h.mu.Lock()
	if h.heldSince.IsZero() {
		h.heldSince = now
	}
	h.lastScanAt = now
	h.failures = scan.Failures
	h.dirError = scan.DirError
	heldFor := now.Sub(h.heldSince)
	expired := heldFor >= accessHoldFor()
	justAlerted := expired && h.alertSince.IsZero()
	if justAlerted {
		h.alertSince = now
	}
	deliver := expired && scan.DirError == ""
	changed := expired && (justAlerted || deliver != h.delivering)
	h.delivering = deliver
	heldSince := h.heldSince
	h.mu.Unlock()

	if changed {
		// The audit trail an operator can grep: what is unreadable, since
		// when, and whether lists now go out without it. The admin-page alert
		// carries the same facts.
		attrs := []any{"held_for", accessHoldDurationText(heldFor),
			"held_since", heldSince.UTC().Format(time.RFC3339),
			"unreadable", accessHoldUnreadableText(scan.Failures, scan.DirError)}
		if deliver {
			slog.Warn("audit: access-list hold expired; lists are now sent from the readable user records only", attrs...)
		} else {
			slog.Warn("audit: user store directory unreadable past the access-list hold bound; lists stay held until it reads again", attrs...)
		}
	}
	return deliver
}

// noteComplete records a complete scan: the hold re-arms and the admin alert
// clears. It returns true when an alert was live, so the caller can log the
// recovery. A hold that had not yet expired is reset too: a later incomplete
// scan starts a new hold, it does not inherit the earlier one's time.
func (h *accessListHold) noteComplete() bool {
	h.mu.Lock()
	wasAlerting := !h.alertSince.IsZero()
	h.clearLocked()
	h.mu.Unlock()
	if wasAlerting {
		slog.Info("audit: user-store scan complete again; access-list hold cleared and lists are whole")
	}
	return wasAlerting
}

// accessHoldAlertView is the admin-page shape of the hold alert: it rides the
// my-hives payload (admin-only) once the hold has passed its bound and is
// absent once a scan completes.
type accessHoldAlertView struct {
	// Reason is a human-readable sentence naming what is unreadable, for how
	// long, and what the hub is doing about it.
	Reason string `json:"reason"`
	// Since is when the hold began (the first incomplete scan).
	Since time.Time `json:"since"`
	// HeldSeconds is how long the hold had lasted at the last scan.
	HeldSeconds int64 `json:"held_seconds"`
	// Delivering is true when lists go out from the readable records, false
	// when they are still held (an unreadable user-store directory).
	Delivering bool `json:"delivering"`
	// Records names the unreadable records of the most recent scan (bounded).
	Records []accessScanFailure `json:"records"`
}

// alertView returns the live admin alert, or nil when the hold has not
// passed its bound (or has cleared). The records list is bounded so a
// store-wide failure cannot balloon the payload.
func (h *accessListHold) alertView() *accessHoldAlertView {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.alertSince.IsZero() {
		return nil
	}
	heldFor := h.lastScanAt.Sub(h.heldSince)
	return &accessHoldAlertView{
		Reason:      accessHoldAlertReason(h.failures, h.dirError, heldFor),
		Since:       h.heldSince,
		HeldSeconds: int64(heldFor / time.Second),
		Delivering:  h.delivering,
		Records:     namedUnreadableRecords(h.failures, maxNamedUnreadableRecords),
	}
}

// accessHoldDurationText renders a hold's length for people: "45s", "42m",
// "3h05m".
func accessHoldDurationText(d time.Duration) string {
	switch {
	case d < time.Minute:
		return itoa(int(d/time.Second)) + "s"
	case d < time.Hour:
		return itoa(int(d/time.Minute)) + "m"
	}
	m := int(d / time.Minute)
	mm := itoa(m % 60)
	if len(mm) == 1 {
		mm = "0" + mm
	}
	return itoa(m/60) + "h" + mm + "m"
}

// accessHoldUnreadableText names what the scan could not read, bounded.
func accessHoldUnreadableText(failures []accessScanFailure, dirError string) string {
	if dirError != "" {
		return saasUsersDir + ": " + dirError
	}
	var parts []string
	for _, f := range namedUnreadableRecords(failures, maxNamedUnreadableRecords) {
		parts = append(parts, f.File+" ("+strings.TrimSpace(f.Error)+")")
	}
	out := strings.Join(parts, ", ")
	if extra := len(failures) - maxNamedUnreadableRecords; extra > 0 {
		out += " (+" + itoa(extra) + " more)"
	}
	return out
}

// accessHoldAlertReason builds the alert's reason sentence. Deterministic
// (records sorted by file name, then key) so the alert does not appear to
// churn between polls.
func accessHoldAlertReason(failures []accessScanFailure, dirError string, heldFor time.Duration) string {
	held := accessHoldDurationText(heldFor)
	if dirError != "" {
		return "The user store directory has been unreadable for " + held +
			", so every hive's access list is held until it reads again: " + dirError
	}
	sorted := make([]accessScanFailure, len(failures))
	copy(sorted, failures)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].File != sorted[j].File {
			return sorted[i].File < sorted[j].File
		}
		return sorted[i].Key < sorted[j].Key
	})
	noun := "user record"
	if len(sorted) != 1 {
		noun = "user records"
	}
	return itoa(len(sorted)) + " " + noun + " could not be read for " + held +
		", so access lists are being sent without them. Repair or remove: " +
		accessHoldUnreadableText(sorted, "")
}

// namedUnreadableRecords returns at most limit failures, order preserved.
func namedUnreadableRecords(failures []accessScanFailure, limit int) []accessScanFailure {
	if len(failures) <= limit {
		return failures
	}
	return failures[:limit]
}
