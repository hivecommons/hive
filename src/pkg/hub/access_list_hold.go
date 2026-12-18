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
// The hold here is bounded: after a configurable number of consecutive
// incomplete scans the hub delivers the list built from the records that
// COULD be read, and raises an admin-visible alert naming the unreadable
// files. The spoke's 30-minute owner grace (cmd/hive owner_grace.go) still
// covers the transition: for that window a login the shorter list drops
// counts as an owner for PR protection, so the bounded hold cannot replay
// #25018 — it only ends the revocation freeze. The alert clears on the next
// complete scan.

// accessHoldMaxScansEnv is the env var bounding how many consecutive
// incomplete user-store scans hold the access lists. 1 means a single
// incomplete scan trips the hold (lists go out from the readable records at
// once); values below 1 are ignored in favor of the default.
const accessHoldMaxScansEnv = "HIVE_HUB_ACCESS_HOLD_SCANS"

// defaultAccessHoldMaxScans is the hold bound when the env var is unset: 3
// consecutive incomplete scans, per the issue's suggestion — long enough that
// a transient read failure repairs itself on the next scan, short enough that
// a revocation cannot be frozen behind one bad file for long.
const defaultAccessHoldMaxScans = 3

// accessHoldMaxScans resolves the hold bound from the environment on every
// scan (a var-style read so tests can move it with t.Setenv).
func accessHoldMaxScans() int {
	return envInt(accessHoldMaxScansEnv, defaultAccessHoldMaxScans)
}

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
// exactly like the incompleteness that arms it: there is no per-hive counter
// to keep in sync, and a record that cannot be read cannot say which hives
// its membership would have touched.
type accessListHold struct {
	// mu is a leaf lock: nothing here calls back into HubServer.
	mu sync.Mutex
	// consecutive counts back-to-back incomplete scans. Any complete scan
	// resets it to zero.
	consecutive int
	// failures / dirError describe the MOST RECENT incomplete scan, so a
	// record repaired mid-hold drops out of the alert without waiting for a
	// complete scan.
	failures []accessScanFailure
	// dirError is non-empty when the user-store directory itself could not
	// be read (no per-record failures then).
	dirError string
	// trippedAt is when the bounded hold expired and the hub began sending
	// lists built from the readable records. Zero while the hold is armed.
	trippedAt time.Time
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
	h.consecutive = 0
	h.failures = nil
	h.dirError = ""
	h.trippedAt = time.Time{}
}

// noteIncomplete records one incomplete scan and reports whether the caller
// should still HOLD the access list (false) or deliver the list built from
// the records that could be read (true). The verdict flips to true on the
// accessHoldMaxScans-th consecutive incomplete scan and stays true for every
// later incomplete scan; the first complete scan resets it.
func (h *accessListHold) noteIncomplete(scan saasUserScan, now time.Time) bool {
	h.mu.Lock()
	h.consecutive++
	h.failures = scan.Failures
	h.dirError = scan.DirError
	justTripped := h.trippedAt.IsZero() && h.consecutive >= accessHoldMaxScans()
	if justTripped {
		h.trippedAt = now
	}
	scans, trippedAt := h.consecutive, h.trippedAt
	h.mu.Unlock()

	if justTripped {
		// The audit trail an operator can grep: what tripped, when, and the
		// files to repair. The admin-page alert carries the same facts.
		what := saasUsersDir + ": " + scan.DirError
		if scan.DirError == "" {
			var parts []string
			for _, f := range namedUnreadableRecords(scan.Failures, maxNamedUnreadableRecords) {
				parts = append(parts, f.File+" ("+strings.TrimSpace(f.Error)+")")
			}
			what = strings.Join(parts, ", ")
			if extra := len(scan.Failures) - maxNamedUnreadableRecords; extra > 0 {
				what += " (+" + itoa(extra) + " more)"
			}
		}
		slog.Warn("audit: access-list hold expired after consecutive incomplete user-store scans; lists are now sent from the readable records only",
			"consecutive_scans", scans, "unreadable", what,
			"tripped_at", trippedAt.UTC().Format(time.RFC3339))
	}
	return !trippedAt.IsZero()
}

// noteComplete records a complete scan: the hold re-arms and the admin alert
// clears. It returns true when an alert was live, so the caller can log the
// recovery. The consecutive counter always resets — a hold that had not yet
// tripped must not inherit earlier incomplete scans after a repair.
func (h *accessListHold) noteComplete() bool {
	h.mu.Lock()
	wasAlerting := !h.trippedAt.IsZero()
	h.consecutive = 0
	if wasAlerting {
		h.failures = nil
		h.dirError = ""
		h.trippedAt = time.Time{}
	}
	h.mu.Unlock()
	if wasAlerting {
		slog.Info("audit: user-store scan complete again; access-list hold cleared and lists are whole")
	}
	return wasAlerting
}

// accessHoldAlertView is the admin-page shape of the expired-hold alert: it
// rides the my-hives payload (admin-only) while live and is absent once a
// scan completes.
type accessHoldAlertView struct {
	// Reason is a human-readable sentence naming the unreadable files.
	Reason string `json:"reason"`
	// Since is when the hold expired (trippedAt).
	Since time.Time `json:"since"`
	// Scans is the consecutive-incomplete count at the last scan.
	Scans int `json:"scans"`
	// Records names the unreadable records of the most recent scan (bounded).
	Records []accessScanFailure `json:"records"`
}

// alertView returns the live admin alert, or nil when the hold has not
// tripped (or has cleared). The records list is bounded so a store-wide
// failure cannot balloon the payload.
func (h *accessListHold) alertView() *accessHoldAlertView {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.trippedAt.IsZero() {
		return nil
	}
	return &accessHoldAlertView{
		Reason:  accessHoldAlertReason(h.failures, h.dirError, h.consecutive),
		Since:   h.trippedAt,
		Scans:   h.consecutive,
		Records: namedUnreadableRecords(h.failures, maxNamedUnreadableRecords),
	}
}

// accessHoldAlertReason builds the alert's reason sentence. Deterministic
// (records sorted by file name, then key) so the alert does not appear to
// churn between polls.
func accessHoldAlertReason(failures []accessScanFailure, dirError string, scans int) string {
	if dirError != "" {
		return "The user store directory could not be read for " + itoa(scans) +
			" consecutive scans, so access lists are being sent from the records that could be read: " + dirError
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
	var parts []string
	for _, f := range namedUnreadableRecords(sorted, maxNamedUnreadableRecords) {
		parts = append(parts, f.File+" ("+strings.TrimSpace(f.Error)+")")
	}
	reason := itoa(len(sorted)) + " " + noun + " could not be read for " + itoa(scans) +
		" consecutive scans, so access lists are being sent without them. Repair or remove: " +
		strings.Join(parts, ", ")
	if extra := len(sorted) - maxNamedUnreadableRecords; extra > 0 {
		reason += " (+" + itoa(extra) + " more)"
	}
	return reason
}

// namedUnreadableRecords returns at most limit failures, order preserved.
func namedUnreadableRecords(failures []accessScanFailure, limit int) []accessScanFailure {
	if len(failures) <= limit {
		return failures
	}
	return failures[:limit]
}
