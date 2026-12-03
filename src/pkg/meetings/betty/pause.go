package betty

import (
	"strings"
	"time"
)

// Pause and resume: "pause", "just listen", "be quiet for a bit" or "stop
// responding" silences the persona for the rest of the meeting - no spoken
// or chat replies, no listening chime - while the transcript keeps recording
// and background work (prewarming, research) continues. "Betty", "resume" or
// "I'm back" ends the pause. The commands are parsed by the engine, before
// the normal line processing and without a model call, the way the leave
// matcher works: a whole line that is the command, an optional address
// ("Betty, pause", "okay hive, just listen") and politeness around it. In a
// 1:1 the pause still needs its command or her name to end: her partner's
// next utterance alone does not resume her.

// Pause reply triggers.
const (
	// TriggerPause is the one acknowledgement of a pause command.
	TriggerPause = "pause"
	// TriggerResume is the hello that ends a pause started by a bare resume
	// phrase ("resume", "I'm back") rather than her name.
	TriggerResume = "resume"
)

// pauseLines are the pause commands as whole lines.
var pauseLines = map[string]bool{
	"pause": true, "just listen": true, "just listen for a bit": true,
	"be quiet": true, "be quiet for a bit": true, "stop responding": true,
}

// resumeLines are the resume commands as whole lines, besides addressing her
// by name ("Betty", "okay Betty", "Betty, what's the status?").
var resumeLines = map[string]bool{"resume": true, "i'm back": true, "im back": true}

// commandTails are politeness and softeners stripped from the end of a
// command line before it is read, longest first.
var commandTails = []string{
	"for a bit", "for a while", "thank you", "a bit", "a while", "please", "thanks", "now",
}

// parseCommand reads a line as a whole-line command for the persona: an
// optional greeting and one of her names in front ("hey betty, ...") or at
// the end ("..., betty"), politeness dropped, and returns the command words.
func (e *Engine) parseCommand(text string) string {
	w := normalize(words(text))
	if len(w) > 0 && greetings[w[0]] {
		w = w[1:]
	}
	for _, name := range e.match.names {
		if hasPrefix(w, name) {
			w = w[len(name):]
			break
		}
	}
	for _, name := range e.match.names {
		if len(w) > len(name) && hasSuffix(w, name) {
			w = w[:len(w)-len(name)]
			break
		}
	}
	for {
		joined := strings.Join(w, " ")
		cut := false
		for _, t := range commandTails {
			if strings.HasSuffix(joined, " "+t) {
				w = w[:len(w)-len(strings.Fields(t))]
				cut = true
				break
			}
		}
		if !cut {
			break
		}
	}
	return strings.Join(w, " ")
}

// parsePause reports whether a whole line asks the persona to pause.
func (e *Engine) parsePause(text string) bool { return pauseLines[e.parseCommand(text)] }

// parseResume reports whether a whole line asks her to resume (besides
// addressing her by name).
func (e *Engine) parseResume(text string) bool { return resumeLines[e.parseCommand(text)] }

// pauseGate applies pause and resume to a line. It reports whether the line
// stops here: a pause command (consumed by its acknowledgement), or any line
// said while the pause holds. A line that ends the pause by addressing her
// goes on to the normal path, answered like any addressed line.
func (e *Engine) pauseGate(l Line, now time.Time) bool {
	if !e.paused.Load() {
		if !e.parsePause(l.Text) {
			return false
		}
		e.remember(l, now)
		kind, timing := KindChat, fixedTiming(now)
		if l.Spoken {
			kind = KindVoice
		}
		e.emit(Reply{Kind: kind, Text: phrasesFor(e.s.Persona.Language).pausedAck, Trigger: TriggerPause,
			Question: l.Text, VoiceWanted: l.Spoken, Timing: timing})
		e.paused.Store(true)
		return true
	}
	trig := e.match.MatchWith(NormalizeDomain(l.Text), l.Spoken, e.participants())
	bare := e.parseResume(l.Text)
	if !bare && !trig.Addressed && !trig.Intro {
		// Still paused: the line is recorded (the transcript and the notes
		// stay complete) and never answered.
		e.remember(l, now)
		return true
	}
	e.paused.Store(false)
	if bare && !trig.Addressed && !trig.Intro {
		// "resume", "I'm back": she says she is here again.
		e.remember(l, now)
		kind := KindChat
		if l.Spoken {
			kind = KindVoice
		}
		e.emit(Reply{Kind: kind, Text: fallbackHello, Trigger: TriggerResume,
			Question: l.Text, VoiceWanted: l.Spoken, Timing: fixedTiming(now)})
		return true
	}
	// Her name ended the pause: the line is answered through the normal path.
	return false
}
