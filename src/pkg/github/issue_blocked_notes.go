package github

// The bodies of the notes the blocked sweep and the scanner post: mentions
// defanged, markers stripped. Split out of issue_blocked.go for its file-size
// ratchet (hivecommons/hive#29167).

import (
	"fmt"
	"regexp"
	"strings"
)

// mentionPattern matches a GitHub @login that is not part of a path, an
// email, or inline code.
var mentionPattern = regexp.MustCompile("(^|[^\\w`/.])@([A-Za-z0-9](?:[A-Za-z0-9-]{0,38}))")

// defangMentions turns @login into login so a relayed note reads the same
// without notifying anyone.
func defangMentions(text string) string {
	return mentionPattern.ReplaceAllString(text, "$1$2")
}

// blockedNoteBody is the scanner's blocked note as posted: the marker on
// top, the note with its mentions defanged.
func blockedNoteBody(repo string, pr int, body string) string {
	if _, _, ok := ParseBlockedOnMarker(body); ok {
		return defangMentions(body)
	}
	return BlockedOnMarker(repo, pr) + "\n" + defangMentions(body)
}

// stripBlockedOnMarkers removes any <!-- hive:blocked-on ... --> marker from text.
func stripBlockedOnMarkers(text string) string {
	return strings.TrimSpace(blockedOnMarkerRE.ReplaceAllString(text, ""))
}

// blockedTargetSettledNote renders the note posted when an issue is requested to
// be blocked on a PR that is already merged or closed. The relation is not written.
func blockedTargetSettledNote(repo string, pr int, merged bool, body string) string {
	state := "closed"
	if merged {
		state = "merged"
	}
	notice := fmt.Sprintf("Target PR %s#%d is already %s — not parking as blocked. Verify this finding on current base branch; close this issue without a PR if it is already fixed, otherwise work it.", repo, pr, state)
	b := strings.TrimSpace(defangMentions(stripBlockedOnMarkers(body)))
	if b != "" {
		return notice + "\n\n" + b
	}
	return notice
}

// blockedTargetNotFoundNote renders the note posted when the target PR was not found.
func blockedTargetNotFoundNote(repo string, pr int, body string) string {
	notice := fmt.Sprintf("Target PR %s#%d was not found — not parking as blocked.", repo, pr)
	b := strings.TrimSpace(defangMentions(stripBlockedOnMarkers(body)))
	if b != "" {
		return notice + "\n\n" + b
	}
	return notice
}
