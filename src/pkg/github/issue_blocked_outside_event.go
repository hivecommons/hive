package github

// Waiting on an outside event (hivecommons/hive#26504).
//
// Some issues wait for something nobody in the project can bring about: a
// first outside usage report, an upstream change, a date. Every blocked-on
// marker named a pull request, an issue or an owner action, so an agent
// with no form that fitted picked owner action and the row read "blocked on
// an owner action" — the maintainer inbox's problem — while the issue was
// claimed and dropped again by contributors who found nothing to do
// (quorum-companion#270, four times in one day).
//
// The outside-event form of the blocked-on marker,
// `<!-- hive:blocked-on kind=outside-event reason="<one line>" recheck="<RFC3339>" -->`,
// names that wait. The issue is parked `blocked` (filtered, no stage, no
// claim, never offered to agents), the row reads "Waiting on an outside
// event" and is nobody's turn — not Needs human, so it stays out of the
// maintainer inbox too. The optional recheck date works like a
// recheck-after deadline: the blocked sweep lifts `blocked` once it passes
// so the next enumeration re-triages the issue (the event may have come to
// pass by then); until then, and when no date is given, only a human lifts
// the label.

import (
	"regexp"
	"strings"
	"time"
)

// BlockedKindOutsideEvent is the kind of a blocked-on marker whose blocker
// is an event outside the project: a first usage report, an upstream
// change, a date. No PR or issue closing and no owner action lifts it; a
// recheck date re-triages it, and otherwise a human does.
const BlockedKindOutsideEvent = "outside-event"

// blockedOutsideMarkerRE matches `<!-- hive:blocked-on kind=outside-event
// reason="..." recheck="..." -->`; both attributes are optional and may
// appear in either order (unknown attributes are ignored).
var blockedOutsideMarkerRE = regexp.MustCompile(`<!--\s*hive:blocked-on\s+kind=` + BlockedKindOutsideEvent + `((?:\s+[a-z]+="[^"]*")*)\s*-->`)

// blockedOutsideAttrRE reads one `name="value"` attribute pair.
var blockedOutsideAttrRE = regexp.MustCompile(`([a-z]+)="([^"]*)"`)

// blockedOutsideReasonPrefix opens the enumeration's filtered reason for a
// block that waits on an outside event: "blocked outside-event: <reason>".
// It starts with the blocked prefix (IsBlockedIssueReason) but never with
// "blocked on ", "blocked owner-action" or "blocked waiting-on ", so the
// PR/issue, owner-action and artifact readers do not take it.
const blockedOutsideReasonPrefix = blockedFilterReasonPrefix + " " + BlockedKindOutsideEvent + ": "

// blockedOutsideRecheckFormats parse the marker's recheck attribute: full
// RFC 3339, or the minute form the recheck-after marker also accepts
// (gfi.ParseRecheckAfter).
var blockedOutsideRecheckFormats = []string{time.RFC3339, "2006-01-02T15:04Z07:00"}

// parseBlockedOutsideRecheck reads the marker's recheck attribute value.
func parseBlockedOutsideRecheck(value string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	for _, layout := range blockedOutsideRecheckFormats {
		if at, err := time.Parse(layout, value); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

// BlockedOutsideEventMarker renders the marker that says a `blocked` issue
// waits on an outside event, with the reason in one line and, when recheck
// is not zero, the date the hive re-triages it on.
func BlockedOutsideEventMarker(reason string, recheck time.Time) string {
	m := "<!-- hive:blocked-on kind=" + BlockedKindOutsideEvent
	if r := cleanBlockedOwnerReason(reason); r != "" {
		m += ` reason="` + r + `"`
	}
	if !recheck.IsZero() {
		m += ` recheck="` + recheck.UTC().Format(time.RFC3339) + `"`
	}
	return m + " -->"
}

// ParseBlockedOutsideEventMarker returns the first outside-event marker in
// text: its reason (empty when the marker carries none) and its recheck
// date (zero when the marker carries none).
func ParseBlockedOutsideEventMarker(text string) (reason string, recheck time.Time, ok bool) {
	m := blockedOutsideMarkerRE.FindStringSubmatch(text)
	if m == nil {
		return "", time.Time{}, false
	}
	for _, attr := range blockedOutsideAttrRE.FindAllStringSubmatch(m[1], -1) {
		switch attr[1] {
		case "reason":
			reason = cleanBlockedOwnerReason(attr[2])
		case "recheck":
			if at, valid := parseBlockedOutsideRecheck(attr[2]); valid {
				recheck = at
			}
		}
	}
	return reason, recheck, true
}

// ParseBlockedOutsideEventReason reads a filtered reason written for an
// outside-event block ("blocked outside-event: <reason>") back into the
// reason. A bare "blocked outside-event" has an empty reason.
func ParseBlockedOutsideEventReason(reason string) (string, bool) {
	r := strings.TrimSpace(reason)
	if r == strings.TrimSpace(blockedOutsideReasonPrefix[:len(blockedOutsideReasonPrefix)-1]) {
		return "", true
	}
	rest, ok := strings.CutPrefix(r, blockedOutsideReasonPrefix)
	return strings.TrimSpace(rest), ok
}

// blockedOutsideFilterReason is the filtered reason for an outside-event
// block.
func blockedOutsideFilterReason(reason string) string {
	return strings.TrimSpace(blockedOutsideReasonPrefix + cleanBlockedOwnerReason(reason))
}

// blockedOutsideDated puts the marker's recheck date behind its reason, in the
// words blockedWaitMarker uses (blockedRecheckRE takes them off again). The
// reason is all that the enumeration, the stage record and a restart keep, so
// a date left out of it is gone.
func blockedOutsideDated(reason string, recheck time.Time) string {
	if reason = cleanBlockedOwnerReason(reason); recheck.IsZero() || reason == "" {
		return reason
	}
	return reason + " (the hive checks again on " + recheck.UTC().Format(time.DateOnly) + ")"
}

// rememberBlockedOutside records, for the next enumeration, the
// outside-event reason the sweep read from a comment marker: the
// enumeration reads only issue bodies, and the relay's marker is a comment.
// It drops any remembered owner-action reason: blockedReasonFor reads that
// one first, so an issue whose newest marker moved from owner-action to
// outside-event (hivecommons/hive#26504) would otherwise keep reading as
// waiting on its owner.
func (c *Client) rememberBlockedOutside(repo string, number int, reason string) {
	c.blockedOwnerReasons.Delete(blockedOwnerKey(repo, number))
	c.blockedOutsideReasons.Store(blockedOwnerKey(repo, number), cleanBlockedOwnerReason(reason))
}

// forgetBlockedOutside drops a remembered reason once the sweep no longer
// finds an outside-event marker.
func (c *Client) forgetBlockedOutside(repo string, number int) {
	c.blockedOutsideReasons.Delete(blockedOwnerKey(repo, number))
}
