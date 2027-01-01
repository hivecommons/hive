package meetings

import (
	"regexp"
	"strings"
)

// DefaultLeavePhrases is the leave phrase without a persona.
var DefaultLeavePhrases = []string{"hive leave"}

// leaveSep is what may stand between the words of a leave phrase:
// punctuation and an optional "please" ("hive, leave", "Betty: please
// leave"). The words must otherwise be adjacent, which keeps "we should
// leave hive out of this" from matching.
const leaveSep = `[\s,.:;!-]*(?:please[\s,]+)?`

// LeavingText is posted when a leave command is heard, just before the
// bot leaves.
const LeavingText = "Leaving now."

// LeaveMatcher matches the configured leave phrases ("betty leave", "hive
// leave") and close variants anywhere in a line.
type LeaveMatcher struct {
	re *regexp.Regexp
	// names are the words before "leave" in the phrases ("betty",
	// "hive"): a line that is only one of them and a sound-alike of
	// "leave" ("Betty Lee.", "hive leaf") asks her to leave too (scored
	// live test: "Betty leave" was transcribed "Betty Lee." and she stayed).
	names map[string]bool
}

// leaveSounds are speech-to-text spellings of "leave" accepted when the
// line is only the name and that word.
var leaveSounds = map[string]bool{
	"leave": true, "lee": true, "leaf": true, "lead": true, "leaves": true, "leaving": true,
	"lief": true, "leeve": true, "leve": true, "leigh": true,
}

// leaveWords splits a line into lowercase words for the misheard check.
var leaveWords = regexp.MustCompile(`[a-z']+`)

// matchMisheard reports a whole line that is a name plus a sound-alike of
// "leave", optionally with "please" between them.
func (l *LeaveMatcher) matchMisheard(text string) bool {
	w := leaveWords.FindAllString(strings.ToLower(text), -1)
	switch {
	case len(w) == 2:
		return l.names[w[0]] && leaveSounds[w[1]]
	case len(w) == 3:
		return l.names[w[0]] && w[1] == "please" && leaveSounds[w[2]]
	}
	return false
}

// NewLeaveMatcher builds a matcher; no usable phrase means
// DefaultLeavePhrases.
func NewLeaveMatcher(phrases []string) *LeaveMatcher {
	var alts []string
	names := map[string]bool{}
	for _, p := range phrases {
		words := strings.Fields(strings.ToLower(p))
		if len(words) == 0 {
			continue
		}
		if len(words) == 2 && words[1] == "leave" {
			names[words[0]] = true
		}
		q := make([]string, len(words))
		for i, w := range words {
			q[i] = regexp.QuoteMeta(w)
		}
		alts = append(alts, strings.Join(q, leaveSep))
	}
	if len(alts) == 0 {
		return NewLeaveMatcher(DefaultLeavePhrases)
	}
	return &LeaveMatcher{re: regexp.MustCompile(`(?i)\b(?:` + strings.Join(alts, "|") + `)\b`), names: names}
}

// Match reports whether text asks the bot to leave.
func (l *LeaveMatcher) Match(text string) bool {
	return l.re.MatchString(text) || l.matchMisheard(text)
}

var defaultLeave = NewLeaveMatcher(DefaultLeavePhrases)

// IsLeaveCommand reports whether text asks hive to leave with the default
// phrase ("hive leave").
func IsLeaveCommand(text string) bool { return defaultLeave.Match(text) }
