package betty

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/meetings"
)

// 1:1 mode: when the meeting is just the persona and one other person, every
// utterance is addressed to her; nobody says a wake word to their own
// assistant for an hour. The mode comes from the meeting's participant list
// as Quorum reports it (ObserveParticipants, fed by the live loop's
// meeting.status poll): exactly one non-bot human is a 1:1, an empty meeting
// or a group keeps the name-required mode. A desktop companion meeting is
// inherently single-person (the host's own mic), so it is always a 1:1.
// Switches are debounced so a flapping participant list (a reconnect, a
// dropped call) cannot flip the mode back and forth, and each switch is
// announced once with a prewarmed stock line.

// TriggerMode is the 1:1 transition note ("It's just us now - I'll respond
// directly.").
const TriggerMode = "mode"

// oneOnOneDebounce is the least time between two 1:1 mode switches.
const oneOnOneDebounce = 30 * time.Second

// ObserveParticipants reports the meeting's current participants, as Quorum
// lists them (meeting.status). Bots (the persona's own display name) do not
// count. It never blocks; the last list stands while the engine is busy.
func (e *Engine) ObserveParticipants(names []string) {
	if names == nil {
		names = []string{}
	}
	select {
	case e.in <- input{participants: names}:
	default:
	}
}

// onParticipants applies the meeting's current participant list and
// re-evaluates the 1:1 mode.
func (e *Engine) onParticipants(names []string) {
	e.roster = map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" || meetings.IsBotName(n, e.s.Persona.DisplayName) {
			continue
		}
		e.roster[strings.ToLower(n)] = true
	}
	e.updateMode(e.d.Now())
}

// oneOnOneWanted reports whether the meeting calls for 1:1 mode now. A sticky
// explicit mode command (mode.go) outranks both the config and the
// participant count until the user resets it.
func (e *Engine) oneOnOneWanted() bool {
	switch e.manualMode {
	case ModeOneOnOne:
		return true
	case ModeGroup:
		return false
	}
	switch e.s.OneOnOne {
	case config.MeetingsPersonaOneOnOneNever:
		return false
	case config.MeetingsPersonaOneOnOneAlways:
		return true
	}
	// A companion meeting is one person's own mic: always just the two of
	// them, whatever the relayed meeting's participant list says.
	if e.s.Companion {
		return true
	}
	return len(e.roster) == 1
}

// updateMode switches the 1:1 mode when the meeting calls for the other one,
// at most once per oneOnOneDebounce, and announces the switch. While paused
// the switch still happens (the mode is state, not a reply); the announcement
// is dropped by emit like every other reply.
func (e *Engine) updateMode(now time.Time) {
	want := e.oneOnOneWanted()
	if want == e.oneOnOne {
		return
	}
	if !e.modeSwitchAt.IsZero() && now.Sub(e.modeSwitchAt) < oneOnOneDebounce {
		return
	}
	e.oneOnOne, e.modeSwitchAt = want, now
	e.log.Info("[meetings] persona 1:1 mode", "on", want)
	ph := phrasesFor(e.s.Persona.Language)
	text := ph.oneOnOneLeave
	if want {
		text = ph.oneOnOneEnter
	}
	e.emit(Reply{Kind: KindVoice, Text: text, Trigger: TriggerMode, VoiceWanted: true})
}

// forHer reports whether p is still a request for her. A line that named her
// always is, and so is a conversational follow-up to her own answer
// (followup.go); a line that was hers only because the meeting was a 1:1
// stops being one when others join, so its ack and its answer are both
// dropped (chitchat.go, queue.go).
func (e *Engine) forHer(p *pending) bool {
	return p.trig.ByName || p.trig.FollowUp || e.oneOnOne
}

// oneOnOnePromptNote is appended to the persona's system prompt while the
// meeting is a 1:1: the same persona, conversing rather than reporting.
const oneOnOnePromptNote = "\n\nThis meeting is just you and one person. You are their thinking partner: answer more directly, keep replies shorter than usual, and favour back-and-forth over complete reports."

// systemPrompt is the persona's system prompt, with the 1:1 note when the
// meeting is one.
func (e *Engine) systemPrompt() string {
	p := SystemPrompt(e.s.Persona)
	if e.oneOnOne {
		return p + oneOnOnePromptNote
	}
	return p
}

// MatchDirect reads a line as addressed with no name in it: 1:1 mode, where
// the one other person's every utterance is for the persona. Rest is the
// whole line as lowercase words.
func (m *Matcher) MatchDirect(raw string, spoken bool) Trigger {
	w := normalize(words(raw))
	var t Trigger
	if len(w) == 0 {
		return t
	}
	t.Addressed, t.Rest = true, strings.Join(w, " ")
	for _, p := range introPhrases {
		if strings.Contains(" "+t.Rest+" ", " "+p+" ") {
			t.Intro = true
		}
	}
	if len(m.who) > 0 && strings.Contains(t.Rest, "who is "+strings.Join(m.who, " ")) {
		t.Intro = true
	}
	if spoken {
		t.VoiceWanted = true
	}
	normaliseTrigger(&t, raw)
	return t
}
