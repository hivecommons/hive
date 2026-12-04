package main

import (
	"fmt"
	"strings"
)

// sandboxTimeoutBeadTitle is the stable title of the inbox item a timeout
// series files. Upsert dedupes on the normalized title, so every timeout of
// the same agent+repo+phase refreshes one bead; the latest detail lives in
// the bead's metadata, not its title. Once the bead is closed, the next
// timeout opens a fresh one (the Upsert closed-bead rule), which is the
// "recurrence is new work" behavior an operator wants.
func sandboxTimeoutBeadTitle(agentName, detail string) string {
	repo := sandboxAuditField(detail, "repo")
	phase := sandboxAuditField(detail, "phase")
	title := fmt.Sprintf("Agent %s times out running %s", agentName, repo)
	if phase != "" {
		title += " in phase " + phase
	}
	return title
}

// sandboxAuditField reads one "key=value" field from an audit detail string.
// Values may contain spaces (phase, hint), so a field ends at the next
// " key=" pair or the end of the string.
func sandboxAuditField(detail, key string) string {
	marker := key + "="
	i := strings.Index(detail, marker)
	if i < 0 {
		return ""
	}
	rest := detail[i+len(marker):]
	for _, next := range []string{" repo=", " phase=", " elapsed=", " last_action=", " log=", " hint="} {
		if j := strings.Index(rest, next); j >= 0 {
			rest = rest[:j]
		}
	}
	return strings.TrimSpace(rest)
}
