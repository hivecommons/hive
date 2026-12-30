package github

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The one sentence that says why an issue is blocked, for a person who has
// never seen it: the board's row, its hover and the hive's answer to "Let hive
// decide" all show this text.

// BlockedReasonUnknown is the sentence of a block nobody explained.
const BlockedReasonUnknown = "Blocked, and nobody recorded why."

// blockedOwnerUnknown is the same when only the "who" is known.
const blockedOwnerUnknown = "Waiting for you, and nobody recorded for what."

// BlockedReasonMissing reports a sentence that names nothing to wait for.
func BlockedReasonMissing(sentence string) bool {
	return sentence == BlockedReasonUnknown || sentence == blockedOwnerUnknown
}

const (
	blockedSentenceMaxWords = 12
	blockedSentenceMaxRefs  = 3
	// blockedSentenceDate is a date the way a person writes it.
	blockedSentenceDate = "2 Jan 2006"
	blockedWaitingFor   = "Waiting for "
	blockedWaitingYou   = "Waiting for you: "
)

var (
	blockedISODateRE = regexp.MustCompile(`\b(\d{4}-\d{2}-\d{2})\b`)
	// blockedOwnerVerbRE is a step written about its owner: what follows is
	// what they do.
	blockedOwnerVerbRE = regexp.MustCompile(`(?i)^(?:(?:the|an?)\s+)?(?:owner|maintainer|person|human|someone|somebody|admin|operator)\s+(?:must|has to|needs to|should)\s+`)
	// blockedUntilRE and blockedForRE find what is waited for behind the
	// waiting words, wherever they stand in the reason.
	blockedUntilRE = regexp.MustCompile(`(?i)^.*?\b(?:blocked|waits?|waiting|dormant|parked)\s+until\s+(.+)$`)
	blockedForRE   = regexp.MustCompile(`(?i)^.*?\b(?:blocked (?:on|by)|gated on|waits? (?:on|for)|waiting (?:on|for)|dormant tracker for)\s+(?:(?:an outside event|one event)\s*:\s*)?(?:upstream\s+)?(.+)$`)
	// blockedNothingRE is a reason that only repeats that the issue waits.
	blockedNothingRE = regexp.MustCompile(`(?i)\b(?:dormant|gated upstream|an outside event|needs an owner action)\b`)
	// blockedRecheckRE is the reader's note on when the hive looks again: not
	// the date the issue waits for.
	blockedRecheckRE = regexp.MustCompile(` \(the hive checks again on [^)]*\)`)
	// blockedNounRE opens a thing that has to arrive, not a step to take.
	blockedNounRE = regexp.MustCompile(`(?i)^(?:the|an?|its|their|one|another|more|some|any|first|next)\s`)
	// blockedTokenRE is the hive's own vocabulary, which says nothing here.
	blockedTokenRE = regexp.MustCompile(`(?i)\b(?:stage/[\w-]+|(?:hive|triage)/[\w-]+|hive:[\w-]+|blocked-on:?|platform-verification)\s*`)
	// blockedDoneRE is an event written as if it had happened.
	blockedDoneRE = regexp.MustCompile(`(?i)^(.*\S) is (attached|merged|released|published|closed)$`)
)

// blockedClauseCuts end the part of a reason a newcomer needs, strongest first.
var blockedClauseCuts = []string{" (", "; ", ". ", ": no ", " - "}

// blockedLongCuts shorten a sentence that is still too long.
var blockedLongCuts = []string{", ", " so ", " because ", " which ", " and ", " that ", " with ", " via ", " through ", " to "}

// BlockedSentence is the sentence for what w waits for. repo is the issue's
// own: its numbers need no repository name. now dates a wait that is over.
func BlockedSentence(repo string, w BlockedWait, now time.Time) string {
	if len(w.Refs) > 0 {
		return blockedRefsSentence(repo, w)
	}
	if !w.Until.IsZero() && w.Until.After(now) {
		return "Waiting until " + w.Until.UTC().Format(blockedSentenceDate) + "."
	}
	event := blockedRecheckRE.ReplaceAllString(PlainOneLine(w.Event, 0), "")
	if m := blockedISODateRE.FindString(event); m != "" {
		if at, err := time.Parse(time.DateOnly, m); err == nil && at.After(now) {
			return "Waiting until " + at.Format(blockedSentenceDate) + "."
		}
	}
	lead := blockedWaitingFor
	if m := blockedUntilRE.FindStringSubmatch(event); m != nil {
		lead, event = "Waiting until ", m[1]
	} else if m := blockedForRE.FindStringSubmatch(event); m != nil {
		event = m[1]
	} else if blockedNothingRE.MatchString(event) {
		event = ""
	}
	for _, cut := range blockedClauseCuts {
		event, _, _ = strings.Cut(event, cut)
	}
	event = strings.TrimSpace(blockedTokenRE.ReplaceAllString(event, ""))
	event = blockedDoneRE.ReplaceAllString(event, "$1 to be $2")
	switch {
	case blockedOwnerVerbRE.MatchString(event):
		lead, event = blockedWaitingYou, blockedOwnerVerbRE.ReplaceAllString(event, "")
	case w.Owner && lead == blockedWaitingFor && !blockedNounRE.MatchString(event):
		lead = blockedWaitingYou
	}
	event = strings.TrimRight(blockedShorten(event, blockedSentenceMaxWords-len(strings.Fields(lead))), " .,;:-")
	if event == "" {
		if w.Owner {
			return blockedOwnerUnknown
		}
		return BlockedReasonUnknown
	}
	return lead + event + "."
}

// BlockedEventDate is the date a wait names and that is still to come: the one
// in its own words, else the one the hive looks again on. The words come back
// without that note.
func BlockedEventDate(event string, now time.Time) (words string, date time.Time, ok bool) {
	event = PlainOneLine(event, 0)
	words = blockedRecheckRE.ReplaceAllString(event, "")
	for _, text := range []string{words, event} {
		if at, err := time.Parse(time.DateOnly, blockedISODateRE.FindString(text)); err == nil && at.After(now) {
			return words, at, true
		}
	}
	return words, time.Time{}, false
}

// BlockedDate writes such a date the way the row's other sentences do.
func BlockedDate(at time.Time) string { return at.UTC().Format(blockedSentenceDate) }

// blockedRefsSentence names the issues and pull requests, in order when each
// waits on the one before it.
func blockedRefsSentence(repo string, w BlockedWait) string {
	names := make([]string, 0, len(w.Refs))
	for _, r := range w.Refs {
		names = append(names, r.From(repo))
	}
	if w.Chain && len(names) > 1 {
		if len(names) > blockedSentenceMaxRefs {
			names = append(names[:1:1], names[len(names)-blockedSentenceMaxRefs+1:]...)
		}
		return blockedWaitingFor + strings.Join(names, ", then ") + "."
	}
	list := names[0]
	switch n := len(names); {
	case n > blockedSentenceMaxRefs:
		list = strings.Join(names[:blockedSentenceMaxRefs-1], ", ") + " and " + strconv.Itoa(n-blockedSentenceMaxRefs+1) + " more"
	case n > 1:
		list = strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
	return blockedWaitingFor + list + " to be done."
}

// blockedShorten cuts text at a clause until it has at most max words. A clause
// that is still longer stays whole: a sentence is never cut inside one.
func blockedShorten(text string, max int) string {
	for _, cut := range blockedLongCuts {
		if len(strings.Fields(text)) <= max {
			return text
		}
		if i := strings.LastIndex(text, cut); i > 0 && len(strings.Fields(text[:i])) > 1 {
			text = text[:i]
		}
	}
	return text
}

// BlockedWaitOf is what a blocked issue waits for, from what one enumeration
// has: the blocked reason (which carries the markers of its body and of its
// comments), else the sentences of its body.
func BlockedWaitOf(repo, body, reason string) BlockedWait {
	r := strings.TrimSpace(reason)
	if ref, number, ok := ParseBlockedOnReason(r); ok {
		return BlockedWait{Refs: []BlockedRef{{Repo: ref, Number: number}}}
	}
	if ref, number, ok := ParseBlockedOnIssueReason(r); ok {
		return BlockedWait{Refs: []BlockedRef{{Repo: ref, Number: number}}}
	}
	if event, ok := ParseBlockedOwnerReason(r); ok {
		return BlockedWait{Event: event, Owner: true}
	}
	if event, ok := ParseBlockedOutsideEventReason(r); ok {
		return BlockedWait{Event: event}
	}
	if name, ok := ParseBlockedArtifactReason(r); ok {
		return BlockedWait{Event: "the file " + name + " is attached"}
	}
	if at, ok := strings.CutPrefix(r, blockedFilterReasonPrefix+" until "); ok {
		if until, err := time.Parse(time.RFC3339, at); err == nil {
			return BlockedWait{Until: until}
		}
	}
	return ReadBlockedWait(repo, body, nil, "")
}
