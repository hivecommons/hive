package betty

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Chit-chat (hivecommons/hive live Discord test, 2026-12-04): a farewell, an
// apology, a greeting or a small acknowledgement is not a request. Treating
// one as a question put a research acknowledgement in front of it and spent a
// model call on "On farewell: Bye for now!", which read as aggressive to the
// room ("She's still aggressive."). Such a line is now neither acknowledged
// nor researched; only a farewell in a 1:1 meeting gets the one light goodbye,
// and only a line that asks something else as well is answered.

// chitChat is the social kind of a line that carries no request.
type chitChat int

const (
	chitNone chitChat = iota
	chitGreeting
	chitFarewell
	chitApology
	chitThanks
)

// chitPhrases are the lines that are only social, keyed by their normalised
// words. A line with any word outside them is a request and is answered.
var chitPhrases = map[string]chitChat{
	// Greetings.
	"hi": chitGreeting, "hello": chitGreeting, "hey": chitGreeting, "yo": chitGreeting,
	"hey there": chitGreeting, "hi there": chitGreeting, "hello there": chitGreeting,
	"hey all": chitGreeting, "hi all": chitGreeting, "morning": chitGreeting, "greetings": chitGreeting,
	"good morning": chitGreeting, "good afternoon": chitGreeting, "good evening": chitGreeting,
	"how are you": chitGreeting, "how's it going": chitGreeting, "hows it going": chitGreeting,
	"how is it going": chitGreeting, "how are things": chitGreeting, "how do you do": chitGreeting,
	"how are you doing": chitGreeting, "how's everything": chitGreeting, "hows everything": chitGreeting,
	"what's up": chitGreeting, "whats up": chitGreeting, "sup": chitGreeting,
	"nice to meet you": chitGreeting, "pleased to meet you": chitGreeting, "long time no see": chitGreeting,
	// Farewells.
	"bye": chitFarewell, "bye bye": chitFarewell, "goodbye": chitFarewell, "good bye": chitFarewell,
	"see you": chitFarewell, "see ya": chitFarewell, "see you later": chitFarewell, "see you soon": chitFarewell,
	"later": chitFarewell, "talk later": chitFarewell, "talk to you later": chitFarewell,
	"catch you later": chitFarewell, "take care": chitFarewell, "cheers": chitFarewell,
	"good night": chitFarewell, "goodnight": chitFarewell, "have a good one": chitFarewell,
	"have a nice day": chitFarewell, "have a good day": chitFarewell, "signing off": chitFarewell,
	// Apologies.
	"sorry": chitApology, "sorry about that": chitApology, "my bad": chitApology,
	"my apologies": chitApology, "apologies": chitApology, "pardon me": chitApology,
	"excuse me": chitApology, "oops": chitApology,
	// Small acknowledgements.
	"thanks": chitThanks, "thank you": chitThanks, "thanks a lot": chitThanks,
	"thank you very much": chitThanks, "many thanks": chitThanks, "thanks so much": chitThanks,
	"much appreciated": chitThanks, "appreciate it": chitThanks,
	"got it": chitThanks, "got it thanks": chitThanks, "understood": chitThanks, "noted": chitThanks,
	"that helps": chitThanks, "thanks that helps": chitThanks, "no worries": chitThanks,
	"you're welcome": chitThanks, "youre welcome": chitThanks, "no problem": chitThanks,
	"cool": chitThanks, "nice": chitThanks, "great": chitThanks, "awesome": chitThanks,
	"sounds good": chitThanks, "perfect": chitThanks, "okay": chitThanks, "ok": chitThanks,
	"alright": chitThanks, "all right": chitThanks, "interesting": chitThanks,
	"let's go": chitThanks, "lets go": chitThanks,
	// Closing acknowledgements that end a turn ("That's all I needed.").
	"that's all i needed": chitThanks, "that's all": chitThanks, "that's it": chitThanks,
	"that will be all": chitThanks, "i'm done": chitThanks, "we're done": chitThanks,
	"nothing else": chitThanks,
	// "Okay Betty, we're good, bye." mixes a closing remark, her name and
	// a farewell; without these it read as a request and got an ack before
	// the goodbye (testing-betty conference battery, 2026-12-05).
	"we're good": chitThanks, "we are good": chitThanks, "we're all good": chitThanks,
	"we are all good": chitThanks, "all good": chitThanks, "we're okay": chitThanks,
	"we are okay": chitThanks, "we're done here": chitThanks, "we are done here": chitThanks,
	"that's all we needed": chitThanks,
	// "Thanks Betty, that's enough for today. Goodbye." (live 1:1 design
	// battery, 2026-12-04) mixed a closing remark the single-phrase
	// classifier did not know with thanks and a farewell, so it was acked
	// and answered; it is social and takes the fixed goodbye path.
	"that's enough": chitThanks, "that's enough for today": chitThanks, "that's enough for now": chitThanks,
	"enough for today": chitThanks, "enough for now": chitThanks, "that's all for today": chitThanks,
}

// chitFillers may sit at either end of a pleasantry without making it a
// request ("oh, hello everyone", "how are you today").
var chitFillers = map[string]bool{
	"oh": true, "and": true, "so": true, "well": true, "just": true, "again": true,
	"then": true, "there": true, "everyone": true, "everybody": true, "all": true,
	"guys": true, "folks": true, "today": true, "tonight": true, "now": true,
	"really": true, "very": true, "much": true, "a": true, "the": true,
	// A greeting in front of another pleasantry ("hey thanks").
	"hey": true, "hi": true, "hello": true, "yo": true,
	"okay": true, "ok": true, "alright": true, "right": true,
}

// maxChitFillers is how many soft words are peeled off each end.
const maxChitFillers = 2

// chitChatKind classifies a line that is only social: none of its words falls
// outside a pleasantry. A line that carries any request word is chitNone, so
// a greeting plus a question is answered as the question it is.
func chitChatKind(text string) chitChat {
	w := words(text)
	// A repeated pleasantry ("bye bye bye", "hi hi") is one pleasantry.
	var collapsed []string
	for _, x := range w {
		if len(collapsed) == 0 || collapsed[len(collapsed)-1] != x {
			collapsed = append(collapsed, x)
		}
	}
	w = collapsed
	for lead, trail := 0, 0; ; {
		if k, ok := chitPhrases[strings.Join(w, " ")]; ok {
			return k
		}
		if lead < maxChitFillers && len(w) > 1 && chitFillers[w[0]] {
			w, lead = w[1:], lead+1
			continue
		}
		if trail < maxChitFillers && len(w) > 1 && chitFillers[w[len(w)-1]] {
			w, trail = w[:len(w)-1], trail+1
			continue
		}
		return chitNone
	}
}

// Whole-line social classification (hivecommons/hive live Discord test,
// 2026-12-04): "That's all I needed. Thanks Betty, goodbye!" mixes a closing
// acknowledgement, thanks and a farewell, which the single-phrase classifier
// saw as content and answered with an ack and a model call. A line is social
// when every word belongs to a pleasantry, the persona's name, a filler or a
// light closing remark; a request word ends that reading.

const (
	// maxChitPhraseWords is the longest chitPhrases entry.
	maxChitPhraseWords = 5
	// maxChitRemarkWords is the longest chitRemarks entry.
	maxChitRemarkWords = 4
	// maxChitRemarkClauses bounds how many light remarks may accompany a
	// pleasantry before the line reads as content ("Thanks, that was funny.").
	maxChitRemarkClauses = 2
)

// chitRemarks are light evaluative closing remarks that may accompany a
// pleasantry without turning the line into a request. They are never a
// request on their own.
var chitRemarks = map[string]bool{
	"that was funny": true, "that's funny": true, "that is funny": true,
	"that was great": true, "that's great": true, "that is great": true,
	"that was good": true, "that's good": true, "that was nice": true, "that's nice": true,
	"that was helpful": true, "that's helpful": true, "that was cool": true, "that's cool": true,
	"that was fun": true, "that's fun": true, "good one": true, "nice one": true, "well done": true,
}

// chitChatKindOf is the whole-line social classifier: the single pleasantry
// forms plus a multi-clause sequence whose every part is social. Both the
// full line and a spoken partial use it, so the fixed goodbye path is taken
// with no ack and no model call.
func (e *Engine) chitChatKindOf(text string) chitChat {
	if kind := chitChatKind(text); kind != chitNone {
		return kind
	}
	return chitChatSequence(words(text), e.match.isName)
}

// chitChatSequence walks the words and consumes each as a pleasantry, the
// persona's name, a filler or a light remark. Any unconsumed word (a request
// or content) makes the whole line chitNone.
func chitChatSequence(w []string, isName func(string) bool) chitChat {
	kind, matched, remarks := chitNone, false, 0
	for i := 0; i < len(w); {
		if isName != nil && isName(w[i]) {
			i++
			continue
		}
		if k, n := chitPhraseAt(w[i:]); n > 0 {
			kind = mergeChitChat(kind, k)
			matched = true
			i += n
			continue
		}
		if n := chitRemarkAt(w[i:]); n > 0 {
			remarks++
			if remarks > maxChitRemarkClauses {
				return chitNone
			}
			kind = mergeChitChat(kind, chitThanks)
			matched = true
			i += n
			continue
		}
		if chitFillers[w[i]] {
			i++
			continue
		}
		return chitNone
	}
	if !matched {
		return chitNone
	}
	return kind
}

// chitPhraseAt returns the longest pleasantry at the front of w.
func chitPhraseAt(w []string) (chitChat, int) {
	n := len(w)
	if n > maxChitPhraseWords {
		n = maxChitPhraseWords
	}
	for ; n > 0; n-- {
		if k, ok := chitPhrases[strings.Join(w[:n], " ")]; ok {
			return k, n
		}
	}
	return chitNone, 0
}

// chitRemarkAt returns the length of the light remark at the front of w.
func chitRemarkAt(w []string) int {
	n := len(w)
	if n > maxChitRemarkWords {
		n = maxChitRemarkWords
	}
	for ; n > 0; n-- {
		if chitRemarks[strings.Join(w[:n], " ")] {
			return n
		}
	}
	return 0
}

// mergeChitChat folds two social kinds: a farewell dominates, so a combined
// "Thanks Betty, goodbye!" still takes the fixed goodbye path.
func mergeChitChat(a, b chitChat) chitChat {
	if a == chitFarewell || b == chitFarewell {
		return chitFarewell
	}
	if a != chitNone {
		return a
	}
	return b
}

// otherAddressFollow are the words that, right after another participant's
// name, show the line is spoken to them ("Hey James, how are you?").
var otherAddressFollow = map[string]bool{
	"how": true, "how's": true, "hows": true, "what": true, "what's": true, "whats": true,
	"you": true, "are": true, "is": true, "did": true, "do": true, "can": true, "could": true,
	"would": true, "thanks": true, "thank": true, "sorry": true, "good": true, "glad": true,
	"hope": true, "welcome": true, "about": true, "again": true, "let's": true, "lets": true,
}

// addressesOther reports whether a line that needed no name to be hers (1:1
// mode) opens by addressing someone else in the meeting instead: a greeting
// and/or another participant's name before any request ("Hey James, how are
// you? I'm just-" was answered with "That was addressed to James, not me"
// only after a spoken ack and a model call).
func (e *Engine) addressesOther(text string) bool {
	w := normalize(words(text))
	if len(w) < 2 {
		return false
	}
	greeted := 0
	if greetings[w[0]] {
		greeted = 1
	}
	if greeted >= len(w) {
		return false
	}
	for _, name := range e.otherNames() {
		nw := words(name)
		if len(nw) == 0 || !hasPrefix(w[greeted:], nw) {
			continue
		}
		end := greeted + len(nw)
		if end == len(w) {
			// "Hey James": a greeting to them, nothing more.
			return greeted == 1
		}
		if separatedAfter(text, end, looseMarks) {
			// "James, ..." / "Hey James, ..."
			return true
		}
		if greeted == 1 && otherAddressFollow[strings.Trim(w[end], "'")] {
			// "Hey James how are you"
			return true
		}
	}
	return false
}

// otherNames is the first name of every other person heard in the meeting:
// recent speakers and the participant list. Her own names are never one.
func (e *Engine) otherNames() []string {
	seen := map[string]bool{}
	var out []string
	add := func(who string) {
		f := words(who)
		if len(f) == 0 {
			return
		}
		name := normalize(f[:1])[0]
		if len(name) < minPrivateNameLen || seen[name] || e.match.isName(name) {
			return
		}
		seen[name] = true
		out = append(out, name)
	}
	for _, l := range e.recentLines() {
		add(l.Who)
	}
	for who := range e.roster {
		add(who)
	}
	return out
}

// isName reports whether word (lower case) opens one of the persona's names.
func (m *Matcher) isName(word string) bool {
	for _, n := range m.names {
		if len(n) > 0 && n[0] == word {
			return true
		}
	}
	return false
}

// mentionsName reports whether text carries one of the persona's names
// anywhere, not only where a wake word would be ("Right, Betty, it's Albany,
// California."). A line that mentions her is addressed to her and is never a
// human-to-human aside.
func (m *Matcher) mentionsName(text string) bool {
	if m == nil {
		return false
	}
	w := normalize(words(text))
	for _, n := range m.names {
		if len(n) == 0 || len(n) > len(w) {
			continue
		}
		for i := 0; i+len(n) <= len(w); i++ {
			if hasPrefix(w[i:], n) {
				return true
			}
		}
	}
	return false
}

// maxVocatives is how many names a small-talk line may carry ("hey James",
// "how are you, James").
const maxVocatives = 2

// isSmallTalk is the one small-talk decision for a whole utterance: every
// clause is a pleasantry (chitChatKind), a vocative name, or a trailing cut-off
// fragment ("I'm just-"), and at least one clause is a pleasantry. Persona
// silence, gap filing and turn intent all use it so they cannot disagree.
func isSmallTalk(text string) bool {
	clauses := strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(".?!;,:", r) })
	matched, names := false, 0
	for i, clause := range clauses {
		clause = strings.TrimSpace(clause)
		fields := strings.Fields(clause)
		if len(fields) == 0 {
			continue
		}
		if chitChatKind(clause) != chitNone {
			matched = true
			continue
		}
		if allCapitalized(fields) && len(fields) <= maxVocatives {
			names += len(fields)
			continue
		}
		if i == len(clauses)-1 && danglingFragment(clause) {
			continue
		}
		// "Hey James": a pleasantry followed by a capitalized name.
		kept := fields
		for len(kept) > 1 && allCapitalized(kept[len(kept)-1:]) && names < maxVocatives {
			kept = kept[:len(kept)-1]
			names++
		}
		if len(kept) == len(fields) || chitChatKind(strings.Join(kept, " ")) == chitNone {
			return false
		}
		matched = true
	}
	return matched && names <= maxVocatives
}

// allCapitalized reports whether every field starts with an upper-case letter.
func allCapitalized(fields []string) bool {
	for _, f := range fields {
		if r, _ := utf8.DecodeRuneInString(f); !unicode.IsUpper(r) {
			return false
		}
	}
	return len(fields) > 0
}

// danglingFragment reports whether a clause is a cut-off start of a sentence
// ("I'm just-") that carries no request.
func danglingFragment(clause string) bool {
	if !strings.HasSuffix(clause, "-") {
		return false
	}
	for _, w := range words(clause) {
		if w != "i" && w != "i'm" && w != "just" && w != "and" && w != "so" {
			return false
		}
	}
	return true
}
