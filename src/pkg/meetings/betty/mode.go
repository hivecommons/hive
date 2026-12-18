package betty

import (
	"strings"
	"time"
)

// Explicit spoken/chat mode control. A person can tell the persona which
// addressing mode to use instead of leaving it to the participant count
// (oneonone.go): "go one-on-one", "solo mode please", "just you and me" force
// a 1:1; "back to group mode", "listen to the room", "listen to everyone"
// force group addressing; "go back to automatic mode" returns to the
// participant-count detection. The choice is a sticky manual override: it
// outranks auto-detection until the user resets it or the meeting ends, and
// it is persisted in the live session state so a reconnect in the same
// meeting keeps it. Both transcript (spoken) and chat lines are read the
// same way, before any question or automatic mode handling, so a mode
// command is never mistaken for a request or a room question.
//
// The override never weakens the addressing safety: a forced 1:1 treats
// every unnamed line as hers, exactly like an automatic 1:1; a forced group
// still requires her name, exactly like an automatic group (queue.go).

// Mode names for the persisted manual override (live State.PersonaMode).
const (
	// ModeAuto clears the override: the meeting returns to participant-count
	// detection.
	ModeAuto = "auto"
	// ModeOneOnOne forces a 1:1 for the rest of the meeting.
	ModeOneOnOne = "oneonone"
	// ModeGroup forces group addressing (her name is required) for the rest
	// of the meeting.
	ModeGroup = "group"
)

// The phrase lists are word sequences matched on the normalized line, so
// speech-to-text spellings ("one-on-one", "one on 1", "1 on 1") all match.
// A phrase's position in the line decides a mixed command ("from one on one
// back to group mode" takes the mode named last).

// oneOnOneModeStrongPhrases force a 1:1 on their own. The numeric spellings
// are speech-to-text renderings too specific to be a statement about a 1:1.
var oneOnOneModeStrongPhrases = []string{
	"solo mode", "just you and me", "just me and you",
	"just the two of us", "only the two of us", "private mode",
	"one person mode", "one on 1", "1 on 1", "1 to 1",
}

// oneOnOneModePlainPhrases name a 1:1 but could also be a statement about one
// ("the one-on-one calls are at 3"), so they force the mode only with a
// switching cue.
var oneOnOneModePlainPhrases = []string{
	"one on one", "one to one",
}

// oneOnOneModeCues are the words that turn a plain "one on one" into a
// request to switch mode.
var oneOnOneModeCues = map[string]bool{
	"go": true, "going": true, "switch": true, "switching": true,
	"change": true, "changing": true, "put": true, "set": true,
	"turn": true, "make": true, "let": true, "let's": true, "lets": true,
	"do": true, "move": true, "bring": true, "take": true, "into": true,
	"back": true, "mode": true, "please": true, "want": true, "need": true,
	"use": true,
}

// groupModePhrases force group addressing.
var groupModePhrases = []string{
	"group mode", "back to the group", "back to the room",
	"listen to the room", "listen to everyone", "listen to everybody",
	"listen to all", "back to everyone", "back to everybody",
	"all together", "multi person", "everyone mode",
}

// autoModePhrases clear the override.
var autoModePhrases = []string{
	"automatic mode", "auto mode", "reset mode", "default mode",
	"back to automatic", "back to auto", "back to normal", "normal mode",
	"switch to automatic",
}

// modeInterrogatives are first words that mark a line as asking about a mode
// ("what is group mode?", "how does solo mode work?") rather than asking for
// it. A request phrased as a question with another opener ("can you switch
// to solo mode?") is still a command.
var modeInterrogatives = map[string]bool{
	"what": true, "what's": true, "whats": true, "why": true,
	"how": true, "when": true, "where": true, "who": true, "which": true,
}

// parseModeCommand reads a line as an explicit mode command and returns the
// mode it asks for (ModeOneOnOne, ModeGroup or ModeAuto), or "" when the line
// is not a mode command. It has no side effects.
func parseModeCommand(text string) string {
	w := normalize(words(text))
	if len(w) == 0 || modeInterrogatives[w[0]] {
		return ""
	}
	joined := " " + strings.Join(w, " ") + " "
	best, bestAt := "", -1
	consider := func(mode string, phrases []string) {
		for _, p := range phrases {
			if i := strings.Index(joined, " "+p+" "); i >= 0 && i > bestAt {
				best, bestAt = mode, i
			}
		}
	}
	consider(ModeAuto, autoModePhrases)
	consider(ModeGroup, groupModePhrases)
	consider(ModeOneOnOne, oneOnOneModeStrongPhrases)
	cue := false
	for _, x := range w {
		if oneOnOneModeCues[x] {
			cue = true
			break
		}
	}
	if cue {
		consider(ModeOneOnOne, oneOnOneModePlainPhrases)
	}
	return best
}

// modeGate applies an explicit mode command. It reports whether the line
// stops here: it is consumed by the mode's confirmation and never read as a
// question. The override is set (or cleared) at once, bypassing the
// participant-count debounce, because the person asked for it directly.
// While paused the mode still changes and the confirmation is dropped by
// emit like every other reply (pause.go).
func (e *Engine) modeGate(l Line, now time.Time) bool {
	mode := parseModeCommand(l.Text)
	if mode == "" {
		return false
	}
	e.remember(l, now)
	ph := phrasesFor(e.s.Persona.Language)
	// The confirmation is spoken like the automatic mode notes; the session
	// falls back to chat when the meeting cannot hear her. A chat command
	// still changes the mode the same way.
	rep := Reply{
		Kind: KindVoice, Trigger: TriggerMode, Question: l.Text,
		VoiceWanted: true, Timing: fixedTiming(now),
	}
	switch mode {
	case ModeAuto:
		e.manualMode = ""
		e.oneOnOne = e.oneOnOneWanted()
		rep.Mode, rep.Text = ModeAuto, ph.modeAutoAck
	case ModeOneOnOne:
		e.manualMode, e.oneOnOne = ModeOneOnOne, true
		rep.Mode, rep.Text = ModeOneOnOne, ph.oneOnOneEnter
	case ModeGroup:
		e.manualMode, e.oneOnOne = ModeGroup, false
		rep.Mode, rep.Text = ModeGroup, ph.oneOnOneLeave
	}
	e.modeSwitchAt = now
	e.log.Info("[meetings] persona mode command", "mode", mode, "voice", l.Spoken)
	e.emit(rep)
	return true
}

// RestoreMode applies the manual mode persisted in the live session state
// (State.PersonaMode) when the engine is built for a reconnect in the same
// meeting. It announces nothing: the line was already said when the command
// was first given. Call it before Start; ModeAuto or an empty value leaves
// the engine in automatic mode.
func (e *Engine) RestoreMode(mode string) {
	switch mode {
	case ModeOneOnOne:
		e.manualMode, e.oneOnOne = ModeOneOnOne, true
	case ModeGroup:
		e.manualMode, e.oneOnOne = ModeGroup, false
	default:
		// ModeAuto, an empty value, or an unknown one: automatic detection.
		e.manualMode, e.oneOnOne = "", false
	}
}
