package improve

import (
	"strings"
	"unicode"
)

// Turn intent classification for the improvement loop. Small talk is decided
// once, by the persona-side classifier in the betty package (chitchat.go),
// which calls ClassifyRequest only for a line that is not small talk. It is
// deliberately conservative: anything it does not recognize is chat unless it
// carries a question or an action cue.

// intentToken is one word of a line. upper is its raw capitalization.
type intentToken struct {
	lower string
	upper bool
}

// intentTokens splits text into words, keeping inner apostrophes, and marks
// a word capitalized when it starts with an upper-case letter.
func intentTokens(text string) []intentToken {
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\''
	})
	out := make([]intentToken, 0, len(fields))
	for _, f := range fields {
		trimmed := strings.Trim(f, "'")
		if trimmed == "" {
			continue
		}
		r := []rune(trimmed)[0]
		out = append(out, intentToken{lower: strings.ToLower(trimmed), upper: unicode.IsUpper(r)})
	}
	return out
}

// interrogatives open a question even without a "?" (speech-to-text often
// drops it).
var interrogatives = map[string]bool{
	"what": true, "what's": true, "whats": true, "why": true, "how": true, "how's": true, "hows": true,
	"when": true, "where": true, "wheres": true, "which": true, "who": true, "whos": true, "whom": true,
	"whose": true, "is": true, "are": true, "can": true, "could": true, "would": true, "should": true,
	"do": true, "does": true, "did": true, "will": true, "has": true, "have": true, "anyone": true,
}

// informationRequests open an ask without an interrogative ("tell me about
// the roadmap").
var informationRequests = map[string]bool{
	"tell": true, "show": true, "explain": true, "describe": true, "summarize": true, "summarise": true,
	"list": true, "give": true, "walk": true, "define": true, "compare": true, "find": true,
	"check": true, "look": true, "lookup": true, "clarify": true, "confirm": true, "recap": true,
	"status": true, "update": true, "any": true,
}

// actionVerbs open a request to do something ("draft an issue", "start a
// session"). A request the engine turns into work is recorded as an action
// by the action path; this classification keeps a turn signal's intent
// honest on the paths that do not go through it.
var actionVerbs = map[string]bool{
	"draft": true, "file": true, "open": true, "create": true, "make": true, "add": true,
	"schedule": true, "send": true, "post": true, "note": true, "remind": true, "cancel": true,
	"close": true, "assign": true, "start": true, "begin": true, "invoke": true, "run": true,
	"pause": true, "resume": true, "leave": true, "enable": true, "disable": true,
}

// letPrefixes introduce a suggestion ("let's start a session"); only an
// action verb after one is an action request ("let's see" is not).
var letPrefixes = map[string]bool{"let": true, "let's": true, "lets": true}

// courtesyPrefixes may precede an action request ("can you open an issue").
var courtesyPrefixes = [][]string{
	{"can", "you"}, {"could", "you"}, {"would", "you"}, {"will", "you"}, {"please"},
}

// ClassifyRequest labels one turn that is not small talk: an action request
// is action; an ask, with or without a "?", is question; anything else is
// chat. The caller owns the small-talk decision (betty classifyIntent).
func ClassifyRequest(text string) string {
	toks := intentTokens(stripLeadingVocative(text))
	toks = stripLeadingFillers(toks)
	if len(toks) == 0 {
		return IntentChat
	}
	if opensAction(toks) {
		return IntentAction
	}
	if strings.Contains(text, "?") || opensQuestion(toks) {
		return IntentQuestion
	}
	return IntentChat
}

// stripLeadingVocative drops a leading name before an ask ("Betty, tell
// me", "Betty, how ...", or the same without a comma). It only drops the
// word when the next token is a question or action cue, so a bare noun
// phrase ("Carmel, New York") keeps its first word.
func stripLeadingVocative(text string) string {
	toks := intentTokens(text)
	if len(toks) < 2 {
		return text
	}
	second := toks[1].lower
	if !interrogatives[second] && !informationRequests[second] && !actionVerbs[second] && !letPrefixes[second] {
		return text
	}
	if !toks[0].upper && !commaAfterFirst(text) {
		return text
	}
	return dropFirstWord(text)
}

// commaAfterFirst reports whether the first word in text is followed by a
// comma.
func commaAfterFirst(text string) bool {
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return false
	}
	return strings.HasSuffix(strings.TrimSpace(fields[0]), ",")
}

// dropFirstWord removes the first word (and its trailing comma) from text.
func dropFirstWord(text string) string {
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return text
	}
	return strings.Join(fields[1:], " ")
}

// stripLeadingFillers drops leading greetings and discourse fillers ("hey",
// "so", "and") from a line before its first content word.
func stripLeadingFillers(toks []intentToken) []intentToken {
	for len(toks) > 0 {
		switch toks[0].lower {
		case "hey", "hi", "hello", "ok", "okay", "so", "well", "and", "but", "then", "now":
			toks = toks[1:]
			continue
		}
		break
	}
	return toks
}

// skipCourtesy drops a leading courtesy phrase ("can you", "please") and a
// letting phrase ("let's") from toks, returning the first content position.
func skipCourtesy(toks []intentToken) int {
	i := 0
	for i < len(toks) {
		skipped := false
		for _, prefix := range courtesyPrefixes {
			if len(prefix) > len(toks)-i {
				continue
			}
			ok := true
			for j, w := range prefix {
				if toks[i+j].lower != w {
					ok = false
					break
				}
			}
			if ok {
				i += len(prefix)
				skipped = true
				break
			}
		}
		if !skipped {
			break
		}
	}
	if i < len(toks) && letPrefixes[toks[i].lower] {
		i++
		if i < len(toks) && toks[i].lower == "us" {
			i++
		}
	}
	return i
}

// opensAction reports whether the line opens an action request, skipping a
// courtesy prefix ("can you open an issue").
func opensAction(toks []intentToken) bool {
	i := skipCourtesy(toks)
	return i < len(toks) && actionVerbs[toks[i].lower]
}

// opensQuestion reports whether the line opens an ask, skipping a courtesy
// prefix ("can you tell me ...").
func opensQuestion(toks []intentToken) bool {
	i := skipCourtesy(toks)
	if i >= len(toks) {
		return false
	}
	return interrogatives[toks[i].lower] || informationRequests[toks[i].lower]
}
