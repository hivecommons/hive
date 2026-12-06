package betty

import (
	"strings"
	"time"
)

// Conversational follow-ups in a group (testing-betty conference-cadence
// battery, 2026-12-05): in a room of three or more people only a line that
// names her is addressed, so a rapid follow-up to her own answer ("And what
// is the weather in Albany tomorrow?", "Yeah, and how long by car.") fell to
// the room-question path. That path is deliberately quiet: it draws only on
// the hive's own (non-public) sources and drops with no notice when none
// answers, so a follow-up that plainly continued her answer vanished - no
// ack, no answer. The weather and distance direct sources are public, so
// they were stripped from the room path and the drop was guaranteed.
//
// A spoken question that follows her answer within followUpWindow and opens
// with a continuation cue is now read as addressed to her (FollowUp). It
// keeps the privacy rule (only a request she is part of reaches the public
// sources), it gets the usual acknowledgement when its answer is slow, and
// it can never be dropped silently: the addressed path always says
// something.

const (
	// followUpWindow is how long after her answer a spoken question still
	// reads as a follow-up. Conference handoffs are one to a few seconds;
	// the window is generous enough for a slow speaker, short enough that
	// an unrelated room question later in the call is not hijacked.
	followUpWindow = 45 * time.Second
	// followUpMaxLeadWords bounds the fillers peeled before the first
	// question word ("yeah, and, so ...").
	followUpMaxLeadWords = 4
	// followUpTopicMatch is the Jaccard similarity between a follow-up's
	// content words and her last reply at which the line counts as
	// continuing that reply rather than a human-to-human aside.
	followUpTopicMatch = 0.34
)

// followUpCues open a line that continues the previous exchange. They are
// what people say when they pick the conversation back up, and on their own
// they are not a request.
var followUpCues = map[string]bool{
	"and": true, "also": true, "so": true, "then": true, "but": true,
	"yeah": true, "yes": true, "yep": true, "right": true, "oh": true,
	"actually": true, "well": true, "ok": true, "okay": true, "alright": true,
}

// followUpClosers are multi-word openings that continue an exchange
// ("what about the weekend", "how about tomorrow").
var followUpClosers = []string{"what about", "how about"}

// followUpQuestionWords open the question part of a follow-up. Speech-to-
// text often drops the "?" ("Yeah, and how long by car."), so the word is
// what decides, not the punctuation.
var followUpQuestionWords = map[string]bool{
	"what": true, "whats": true, "what's": true, "how": true, "hows": true, "how's": true,
	"when": true, "where": true, "which": true, "who": true, "whom": true, "whose": true,
	"why": true, "is": true, "are": true, "was": true, "were": true, "can": true,
	"could": true, "would": true, "will": true, "do": true, "does": true, "did": true,
}

// followsHerAnswer reports whether text is a spoken question that continues
// the answer she just gave: it lands inside followUpWindow, opens with a
// continuation cue (or a bare question word), asks something, and has a
// real topic. A question that opens by greeting someone else is not hers.
func (e *Engine) followsHerAnswer(text string, now time.Time) bool {
	if e.lastAnswerAt.IsZero() || now.Sub(e.lastAnswerAt) > followUpWindow {
		return false
	}
	w := words(text)
	if len(w) < minQuestionWords || len(TopicKey(text)) == 0 {
		return false
	}
	if e.chitChatKindOf(text) != chitNone {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(text))
	cued := false
	for _, c := range followUpClosers {
		if strings.HasPrefix(low, c+" ") {
			cued = true
			break
		}
	}
	// Peel the continuation fillers ("yeah, and ...") to the first word
	// that asks.
	i := 0
	for i < len(w) && i < followUpMaxLeadWords {
		if followUpCues[w[i]] {
			cued, i = true, i+1
			continue
		}
		break
	}
	if !cued || i >= len(w) {
		return false
	}
	// A cue only counts when a question part follows it: "and the deploy
	// window is Thursday" is a statement, not a follow-up.
	if !followUpQuestionWords[strings.Trim(w[i], "'")] && !IsQuestion(text) {
		return false
	}
	if e.addressesOther(text) {
		return false
	}
	return true
}

// followUpAllowed guards the un-named capture in a group (hivecommons/hive
// #21619). A human-to-human exchange can look exactly like a rapid follow-up:
// after Dana corrects Alex, Alex's "And which repo are we talking about?"
// lands inside the window with a continuation cue, but it answers Dana, not
// her. An un-addressed line is hers only when at least one holds:
//
//	(a) it comes from the speaker who asked her the previous question;
//	(b) its content continues her own last reply (a bounded topic match);
//	(c) no human-to-human adjacency has happened since her last answer.
//
// Adjacency is any other person having spoken since her last answer: the
// conversation has then moved to a human-to-human exchange, and this speaker
// may be replying to them rather than to her.
// Past the follow-up window the other threads (the weather place thread) keep
// their own, longer windows, so the guard does not apply there.
func (e *Engine) followUpAllowed(who, text string, now time.Time) bool {
	if e.lastAnswerAt.IsZero() || now.Sub(e.lastAnswerAt) > followUpWindow {
		return true
	}
	// A line that mentions her name anywhere (not only as a wake word) is
	// addressed to her and can never be a human-to-human aside, however many
	// people have spoken since her last answer ("Right, Betty, it's Albany,
	// California. Not New York.").
	if e.match != nil && e.match.mentionsName(text) {
		return true
	}
	if e.lastAskedWho != "" && sameSpeaker(e.lastAskedWho, who) {
		return true
	}
	if e.continuesHerLastReply(text) {
		return true
	}
	return !e.humanTurnSinceAnswer(who)
}

// continuesHerLastReply reports whether text shares enough of its content
// with her own last utterance to read as a continuation of it.
func (e *Engine) continuesHerLastReply(text string) bool {
	if strings.TrimSpace(e.lastAnswerText) == "" {
		return false
	}
	return Jaccard(TopicKey(text), TopicKey(e.lastAnswerText)) >= followUpTopicMatch
}

// humanTurnSinceAnswer reports whether anyone other than this speaker has
// spoken since her last answer. When they have, the conversation has moved
// to a human-to-human exchange: this speaker may be replying to them, not to
// her. It is not enough to look only at the immediately previous line, since
// the same speaker can say two lines in a row ("Albany, New York?" then "And
// which repo are we talking about?") with the other person's turn before
// both.
func (e *Engine) humanTurnSinceAnswer(who string) bool {
	for i := len(e.recent) - 1; i >= 0; i-- {
		l := e.recent[i]
		if !l.at.After(e.lastAnswerAt) {
			break
		}
		if !sameSpeaker(l.Who, who) {
			return true
		}
	}
	return false
}
