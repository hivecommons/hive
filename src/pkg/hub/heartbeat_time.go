package hub

import (
	"strings"
	"time"
)

// parseHeartbeatTime converts an RFC3339 timestamp from a heartbeat into a
// time.Time, yielding the zero time for both an empty string (a spoke too old
// to report it) and an unparseable one. Callers treat the zero time as "not
// reported"; this mirrors how FleetStatsCollectedAt is handled at the upsert.
func parseHeartbeatTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.IsZero() {
		return time.Time{}
	}
	return t
}

func sanitizeHeartbeatTime(s string) string {
	t := parseHeartbeatTime(strings.TrimSpace(s))
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
