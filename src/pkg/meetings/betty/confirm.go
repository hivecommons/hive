package betty

import (
	"fmt"
	"strings"
	"time"
)

// Confirmation requests (live Discord test, 2026-12-06): a person dictated
// meeting details to Betty ("Betty, Jonas, 9:30, Albany, California, quorum
// repo") and then asked "can you confirm the final details" (#21914). Both
// turns went to the knowledge pipeline; with no source for either, both were
// filed as public betty-gap issues. A bare confirmation request names no
// fact to look up: she answers it conversationally by reading back the
// details she just heard, or by asking which details she should confirm,
// and nothing is filed. A confirmation that names its subject ("can you
// confirm the release date") is still a real question and takes the normal
// path.

// Confirmation bounds.
const (
	// confirmReadBackWindow is how far back the details a confirmation
	// request refers to may be.
	confirmReadBackWindow = 2 * time.Minute
	// maxConfirmReadBackRunes bounds the details read back.
	maxConfirmReadBackRunes = 200
	// minConfirmDetailWords is the least a line must say to be read back.
	minConfirmDetailWords = 2
	// maxVocativeStripRunes bounds the "Betty, " prefix stripped from a
	// read-back.
	maxVocativeStripRunes = 40
)

// confirmLeadFillers may sit in front of the request without changing it
// ("okay, so can you just confirm ...").
var confirmLeadFillers = map[string]bool{
	"ok": true, "okay": true, "so": true, "and": true, "um": true, "uh": true,
	"just": true, "please": true, "kindly": true, "quickly": true,
}

// confirmGenericWords are the objects that name no subject: a request to
// confirm "the final details" or "that" cannot be answered from a source.
var confirmGenericWords = map[string]bool{
	"the": true, "a": true, "an": true, "that": true, "this": true, "it": true,
	"these": true, "those": true, "all": true, "final": true, "again": true,
	"for": true, "me": true, "us": true, "please": true, "everything": true,
	"detail": true, "details": true, "info": true, "information": true,
	"summary": true, "thing": true, "things": true, "note": true, "notes": true,
	"minutes": true, "stuff": true, "point": true, "points": true, "item": true,
	"items": true, "last": true, "one": true, "there": true,
}

// confirmationRequest reports whether text asks her to confirm something and
// returns the object of the request ("the final details", "the release
// date").
func confirmationRequest(text string) (string, bool) {
	w := words(text)
	i := 0
	skip := func() {
		for i < len(w) && confirmLeadFillers[w[i]] {
			i++
		}
	}
	skip()
	if i < len(w) {
		switch w[i] {
		case "can", "could", "would", "will", "do", "did":
			if i+2 > len(w) || w[i+1] != "you" {
				return "", false
			}
			i += 2
		}
	}
	skip()
	if i >= len(w) {
		return "", false
	}
	switch w[i] {
	case "confirm", "verify", "repeat":
		i++
	case "double":
		if i+1 >= len(w) || w[i+1] != "check" {
			return "", false
		}
		i += 2
	case "read":
		if i+2 >= len(w) || (w[i+1] != "it" && w[i+1] != "that") || w[i+2] != "back" {
			return "", false
		}
		i += 3
	case "get":
		// "did you get that" / "did you get all that".
		i++
	default:
		return "", false
	}
	return strings.Join(w[i:], " "), true
}

// bareConfirmationRequest reports whether text asks to confirm something
// with no subject she could look up: "can you confirm the final details".
func bareConfirmationRequest(text string) bool {
	obj, ok := confirmationRequest(text)
	if !ok {
		return false
	}
	for _, w := range words(obj) {
		if !confirmGenericWords[w] {
			return false
		}
	}
	return true
}

// confirmationReply answers a bare confirmation request from the
// conversation, not from the hive's knowledge: the details she just heard
// from the same speaker when there are any, otherwise a request for the
// subject. It reports false when the line is not a bare confirmation
// request.
func (e *Engine) confirmationReply(l Line, trig Trigger, now time.Time) (Reply, bool) {
	if !bareConfirmationRequest(trig.Rest) && !bareConfirmationRequest(l.Text) {
		return Reply{}, false
	}
	ph := phrasesFor(e.s.Persona.Language)
	text := ph.confirmAskLine()
	if heard := e.confirmDetailsHeard(l.Who, now); heard != "" {
		text = fmt.Sprintf(ph.confirmHeardLine(), heard)
	}
	return Reply{
		Kind: replyKind(trig), Text: text, Trigger: TriggerAddressed, Question: l.Text,
		VoiceWanted: trig.VoiceWanted, Timing: fixedTiming(now),
	}, true
}

// confirmDetailsHeard is the most recent line the same speaker said before
// the confirmation request that states details: it is not a question, not a
// request and not small talk. The line as heard is read back, with a leading
// vocative ("Betty, ") removed.
func (e *Engine) confirmDetailsHeard(who string, now time.Time) string {
	for i := len(e.recent) - 1; i >= 0; i-- {
		if i == len(e.recent)-1 {
			// The confirmation request itself.
			continue
		}
		rl := e.recent[i]
		if now.Sub(rl.at) > confirmReadBackWindow {
			break
		}
		if !strings.EqualFold(strings.TrimSpace(rl.Who), strings.TrimSpace(who)) {
			continue
		}
		text := strings.TrimSpace(rl.Text)
		if len(words(text)) < minConfirmDetailWords {
			continue
		}
		if IsQuestion(text) || carriesAsk(text) || isSmallTalk(text) || bareConfirmationRequest(text) {
			continue
		}
		heard := strings.TrimRight(e.stripVocative(text), " \t.,;:!?")
		return clip(heard, maxConfirmReadBackRunes)
	}
	return ""
}

// stripVocative removes a leading "Betty, " (or "Hey Betty, ") from a line
// read back to the room. A name without the comma is part of the sentence
// ("Betty said nine thirty") and is left alone.
func (e *Engine) stripVocative(text string) string {
	t := strings.TrimSpace(text)
	w := words(t)
	if len(w) == 0 {
		return t
	}
	named := e.match.isName(w[0])
	if greetings[w[0]] && len(w) > 1 && e.match.isName(w[1]) {
		named = true
	}
	if !named {
		return t
	}
	i := strings.Index(t, ",")
	if i < 0 || i > maxVocativeStripRunes {
		return t
	}
	return strings.TrimSpace(t[i+1:])
}
