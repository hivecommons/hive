package improve

import (
	"strings"
	"unicode"
)

// Turn intent and small-talk classification, shared by the improvement loop
// and the gap detector so the two loops agree on what a turn was. It is
// deliberately conservative: a line is small talk only when every token is
// consumed by a greeting, apology, farewell, acknowledgement or filler, plus
// at most a couple of proper-noun vocatives (the name in "hey James, ...").
// Anything it does not recognize is chat unless it carries a question or an
// action cue.

// maxSmallTalkVocatives is how many unrecognized capitalized tokens (the
// names in "hey James" or "how are you, James") a small-talk line may carry
// before it stops being small talk. Names are open-ended, so a small bound
// is the only lexical check available; a capitalized word is a name, a
// lowercase one is content and ends the small-talk reading.
const maxSmallTalkVocatives = 2

// smallTalkWords are single tokens that may appear in a small-talk line:
// greetings, apologies, farewells, acknowledgements, backchannels, fillers
// and the function words the multi-word phrases are built from. Content
// words are deliberately absent so any real ask falls out of the set.
var smallTalkWords = map[string]bool{
	// greetings
	"hi": true, "hello": true, "hey": true, "howdy": true, "yo": true, "greetings": true,
	"morning": true, "afternoon": true, "evening": true, "night": true, "good": true,
	// apologies
	"sorry": true, "apologies": true, "apology": true, "apologize": true, "apologise": true,
	"pardon": true, "excuse": true,
	// farewells
	"bye": true, "goodbye": true, "farewell": true, "later": true, "cheers": true,
	"see": true, "ya": true, "soon": true, "talk": true, "catch": true, "take": true, "care": true,
	// acknowledgements and backchannels
	"ok": true, "okay": true, "alright": true, "right": true, "sure": true, "yes": true, "yeah": true,
	"yep": true, "yup": true, "no": true, "nope": true, "cool": true, "great": true, "nice": true,
	"fine": true, "thanks": true, "thank": true, "welcome": true, "please": true, "hmm": true,
	"hm": true, "um": true, "uh": true, "ah": true, "oh": true, "wow": true, "interesting": true,
	"exactly": true, "agreed": true, "correct": true, "indeed": true, "anyway": true, "anyways": true,
	// function words used by the phrases and by a dangling fragment ("I'm just-")
	"i": true, "i'm": true, "am": true, "me": true, "my": true, "you": true, "your": true, "you're": true,
	"we": true, "we're": true, "us": true, "it": true, "it's": true, "that": true, "that's": true, "this": true,
	"is": true, "are": true, "was": true, "be": true, "been": true, "do": true, "does": true, "did": true,
	"have": true, "has": true, "had": true, "how": true, "how's": true, "what": true, "what's": true,
	"whats": true, "up": true, "going": true, "things": true, "everything": true, "today": true,
	"again": true, "very": true, "really": true, "just": true, "lot": true, "much": true, "too": true,
	"for": true, "there": true, "here": true, "all": true, "so": true, "now": true, "then": true,
	"well": true, "dude": true, "man": true, "folks": true, "everyone": true, "both": true,
	// conjunctions and prepositions, so a line such as "and what's the
	// weather in" reaches its content word instead of failing at "and"
	"and": true, "but": true, "or": true, "a": true, "an": true, "the": true, "to": true,
	"of": true, "in": true, "on": true, "at": true, "with": true, "from": true, "by": true,
	"as": true, "if": true, "than": true, "because": true,
	"let's": true, "lets": true, "let": true, "go": true,
}

// smallTalkCores are the tokens that on their own make a line small talk: a
// greeting, an apology, a farewell, an acknowledgement or thanks. Function
// words and fillers are smallTalkWords but not cores, so a line built only
// from them is not mistaken for small talk.
var smallTalkCores = map[string]bool{
	"hi": true, "hello": true, "hey": true, "howdy": true, "yo": true, "greetings": true,
	"morning": true, "afternoon": true, "evening": true, "night": true,
	"sorry": true, "apologies": true, "apology": true, "apologize": true, "apologise": true,
	"bye": true, "goodbye": true, "farewell": true, "later": true, "cheers": true,
	"ok": true, "okay": true, "alright": true, "right": true, "sure": true, "yes": true, "yeah": true,
	"yep": true, "yup": true, "no": true, "nope": true, "cool": true, "great": true, "fine": true,
	"thanks": true, "thank": true, "welcome": true, "hmm": true, "hm": true, "um": true, "uh": true,
	"ah": true, "oh": true, "wow": true, "interesting": true, "exactly": true, "agreed": true,
	"correct": true, "indeed": true, "anyway": true, "anyways": true,
}

// smallTalkPhrases are the multi-word small-talk forms, in lower-case
// tokens. The longest match at a position wins.
var smallTalkPhrases = [][]string{
	{"good", "morning"}, {"good", "afternoon"}, {"good", "evening"}, {"good", "night"},
	{"good", "to", "see", "you"}, {"have", "a", "good", "day"}, {"have", "a", "good", "night"},
	{"how", "are", "you"}, {"how", "are", "you", "doing"}, {"how", "is", "it", "going"},
	{"how's", "it", "going"}, {"how", "are", "things"}, {"how", "is", "everything"},
	{"how", "have", "you", "been"}, {"how", "do", "you", "do"}, {"what's", "up"}, {"whats", "up"},
	{"what", "is", "up"}, {"nice", "to", "meet", "you"}, {"nice", "to", "see", "you"},
	{"long", "time", "no", "see"}, {"thank", "you"}, {"thanks", "for", "that"},
	{"thanks", "for", "asking"}, {"no", "worries"}, {"never", "mind"}, {"all", "right"},
	{"that's", "fine"}, {"that", "is", "fine"}, {"see", "you"}, {"see", "ya"},
	{"see", "you", "later"}, {"see", "you", "soon"}, {"talk", "to", "you", "later"},
	{"talk", "later"}, {"catch", "you", "later"}, {"take", "care"}, {"i'm", "sorry"},
	{"i", "am", "sorry"}, {"so", "sorry"}, {"my", "apologies"}, {"excuse", "me"}, {"pardon", "me"},
	{"you're", "welcome"},
}

// intentToken is one word of a line. Upper is its raw capitalization; Capital
// is capitalization away from the start of the line, which is the
// proper-noun signal (a sentence-initial word is capitalized by grammar).
type intentToken struct {
	lower   string
	upper   bool
	capital bool
}

// intentTokens splits text into words, keeping inner apostrophes, and marks
// a word capitalized when it starts with an upper-case letter and is not the
// first word.
func intentTokens(text string) []intentToken {
	fields := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\''
	})
	out := make([]intentToken, 0, len(fields))
	for i, f := range fields {
		trimmed := strings.Trim(f, "'")
		if trimmed == "" {
			continue
		}
		r := []rune(trimmed)[0]
		upper := unicode.IsUpper(r)
		out = append(out, intentToken{lower: strings.ToLower(trimmed), upper: upper, capital: i > 0 && upper})
	}
	return out
}

// IsSmallTalk reports whether the whole line is greeting, apology, farewell,
// acknowledgement, thanks or a how-are-you, with at most a couple of
// capitalized names. A line with any content word, or any lowercase token
// outside the small-talk set, is not small talk.
func IsSmallTalk(text string) bool {
	toks := intentTokens(text)
	if len(toks) == 0 {
		return false
	}
	if commaAfterFirst(text) && IsSmallTalk(dropFirstWord(text)) {
		// "Betty, bye-bye": the leading word is a vocative.
		return true
	}
	matched := false
	vocatives := 0
	for i := 0; i < len(toks); {
		if n := matchSmallTalkPhrase(toks[i:]); n > 0 {
			i += n
			matched = true
			continue
		}
		if smallTalkWords[toks[i].lower] {
			// Only a greeting, apology, farewell, acknowledgement or thanks
			// makes the line small talk; a line of function words alone
			// ("is it good") is left to the question check.
			matched = matched || smallTalkCores[toks[i].lower]
			i++
			continue
		}
		if toks[i].capital && vocatives < maxSmallTalkVocatives {
			vocatives++
			i++
			continue
		}
		return false
	}
	return matched
}

// matchSmallTalkPhrase returns the token count of the longest small-talk
// phrase at the start of toks, or zero.
func matchSmallTalkPhrase(toks []intentToken) int {
	best := 0
	for _, phrase := range smallTalkPhrases {
		if len(phrase) <= best || len(phrase) > len(toks) {
			continue
		}
		ok := true
		for i, w := range phrase {
			if toks[i].lower != w {
				ok = false
				break
			}
		}
		if ok {
			best = len(phrase)
		}
	}
	return best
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

// ClassifyIntent labels one turn: question, action or chat. Small talk is
// chat first, so "how are you?" is not mistaken for a question; an action
// request is action; an ask, with or without a "?", is question; anything
// else is chat.
func ClassifyIntent(text string) string {
	if IsSmallTalk(text) {
		return IntentChat
	}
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
