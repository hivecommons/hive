package github

// The bodies of the notes the blocked sweep and the scanner post: mentions
// defanged, markers stripped. Split out of issue_blocked.go for its file-size
// ratchet (hivecommons/hive#29167).

import (
	"fmt"
	"regexp"
	"strings"
	"time"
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
	notice := fmt.Sprintf("Target PR %s#%d is already %s; not parking as blocked. Verify this finding on current base branch; close this issue without a PR if it is already fixed, otherwise work it.", repo, pr, state)
	b := strings.TrimSpace(defangMentions(stripBlockedOnMarkers(body)))
	if b != "" {
		return notice + "\n\n" + b
	}
	return notice
}

// blockedTargetNotFoundNote renders the note posted when the target PR was not found.
func blockedTargetNotFoundNote(repo string, pr int, body string) string {
	notice := fmt.Sprintf("Target PR %s#%d was not found; not parking as blocked.", repo, pr)
	b := strings.TrimSpace(defangMentions(stripBlockedOnMarkers(body)))
	if b != "" {
		return notice + "\n\n" + b
	}
	return notice
}

// blockedAllSettledNote is the note posted when every one of several
// blockers is settled. It names the first right after "Unblocked: " so
// unblockAlreadyNoted recognises a repeat. A blocker the issue's own parent
// settled by its next merged part is in parentAnswered, keyed by blockedOnRef
// key: the note says a part of it merged, because the parent is still open.
func blockedAllSettledNote(settled []blockedOnRef, parentAnswered map[string]time.Time, admission string) string {
	lead := blockedUnblockedMarker + "\nUnblocked: "
	if len(parentAnswered) == 0 {
		lead += blockedOnRefList(settled) + " are no longer open."
	} else {
		names := make([]string, 0, len(settled))
		for _, r := range settled {
			if _, part := parentAnswered[r.key()]; part {
				names = append(names, "a part of "+r.ref()+" has merged")
				continue
			}
			names = append(names, r.ref()+" is no longer open")
		}
		lead += blockedOnPhraseList(names) + "."
	}
	if admission != "" {
		return lead + " Waiting for a maintainer to admit it: " + admission
	}
	return lead + " This issue is actionable again."
}

// blockedOnRefList names refs as prose: "a", "a and b", "a, b and c".
func blockedOnRefList(refs []blockedOnRef) string {
	names := make([]string, 0, len(refs))
	for _, r := range refs {
		names = append(names, r.ref())
	}
	return blockedOnPhraseList(names)
}

// blockedOnPhraseList joins phrases as prose: "a", "a and b", "a, b and c".
func blockedOnPhraseList(phrases []string) string {
	switch len(phrases) {
	case 0:
		return ""
	case 1:
		return phrases[0]
	}
	return strings.Join(phrases[:len(phrases)-1], ", ") + " and " + phrases[len(phrases)-1]
}
