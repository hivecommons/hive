package betty

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func oneOnOneSettings() Settings {
	s := testSettings()
	s.ListeningTone = false
	return s
}

// One non-bot human in the meeting is a 1:1; the bot herself does not
// count, an empty meeting and a group are not, and each switch is announced
// once and debounced.
func TestOneOnOneModeDetectionAndDebounce(t *testing.T) {
	r := newRig(t, oneOnOneSettings(), answerLLM())
	ph := phrasesFor(r.e.s.Persona.Language)
	r.e.ObserveParticipants([]string{"Ana", r.e.s.Persona.DisplayName})
	if rep := r.reply(); rep.Trigger != TriggerMode || rep.Text != ph.oneOnOneEnter || rep.Kind != KindVoice || !rep.VoiceWanted {
		t.Fatalf("entering 1:1 is announced: %+v", rep)
	}
	// Within the debounce a group does not switch the mode back.
	r.e.ObserveParticipants([]string{"Ana", "Bo"})
	r.none(testWait)
	// After it, it does.
	r.clk.add(oneOnOneDebounce + time.Second)
	r.e.ObserveParticipants([]string{"Ana", "Bo"})
	if rep := r.reply(); rep.Trigger != TriggerMode || rep.Text != ph.oneOnOneLeave {
		t.Fatalf("leaving 1:1 is announced: %+v", rep)
	}
	// Back to one person, then none: each switch announced once.
	r.clk.add(oneOnOneDebounce + time.Second)
	r.e.ObserveParticipants([]string{"Ana"})
	if rep := r.reply(); rep.Trigger != TriggerMode || rep.Text != ph.oneOnOneEnter {
		t.Fatalf("re-entering 1:1 is announced: %+v", rep)
	}
	r.clk.add(oneOnOneDebounce + time.Second)
	r.e.ObserveParticipants(nil)
	if rep := r.reply(); rep.Trigger != TriggerMode || rep.Text != ph.oneOnOneLeave {
		t.Fatalf("an empty meeting leaves 1:1: %+v", rep)
	}
}

// In a 1:1 every utterance is addressed to her, spoken or typed, with no
// name in it.
func TestOneOnOneEveryLineAddressed(t *testing.T) {
	r := newRig(t, oneOnOneSettings(), answerLLM())
	r.e.ObserveParticipants([]string{"Ana"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("1:1 note: %+v", rep)
	}
	r.e.Observe(Line{Who: "Ana", Text: "when does the release ship?", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck || !rep.VoiceWanted {
		t.Fatalf("a spoken 1:1 line is acked by voice: %+v", rep)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed || rep.Text != "It ships Friday." {
		t.Fatalf("a spoken 1:1 line is answered: %+v", rep)
	}
	r.e.Observe(Line{Who: "Ana", Text: "what about the deploy window?"})
	if rep := r.reply(); rep.Trigger != TriggerAddressed || rep.Kind != KindChat {
		t.Fatalf("a typed 1:1 line is answered in chat: %+v", rep)
	}
	// A question about who she is still gets the intro.
	r.e.Observe(Line{Who: "Ana", Text: "who are you?"})
	if rep := r.reply(); rep.Trigger != TriggerIntro {
		t.Fatalf("an intro question is answered with the intro: %+v", rep)
	}
}

// The persona's system prompt carries the 1:1 signal only in a 1:1.
func TestOneOnOnePromptNote(t *testing.T) {
	r := newRig(t, oneOnOneSettings(), answerLLM())
	r.e.ObserveParticipants([]string{"Ana"})
	r.reply() // the mode note
	r.e.Observe(Line{Who: "Ana", Text: "when does the release ship?", Spoken: true})
	r.reply() // ack
	r.reply() // answer
	if sys := r.llm.last().system; !strings.Contains(sys, "thinking partner") {
		t.Fatalf("the 1:1 system prompt carries the mode signal:\n%s", sys)
	}
	plain := newRig(t, oneOnOneSettings(), answerLLM())
	plain.e.Observe(Line{Who: "Ana", Text: "Betty, when does the release ship?", Spoken: true})
	plain.reply() // ack
	plain.reply() // answer
	if sys := plain.llm.last().system; strings.Contains(sys, "thinking partner") {
		t.Fatalf("a group meeting's system prompt carries no 1:1 signal:\n%s", sys)
	}
}

// "never" keeps the name-required mode with one participant; "always" is a
// 1:1 without any participant list.
func TestOneOnOneConfigModes(t *testing.T) {
	never := oneOnOneSettings()
	never.OneOnOne = config.MeetingsPersonaOneOnOneNever
	r := newRig(t, never, answerLLM())
	r.e.ObserveParticipants([]string{"Ana"})
	r.none(testWait)
	r.e.Observe(Line{Who: "Ana", Text: "when does the release ship?", Spoken: true})
	// Not addressed: a room question, answered on its own timing.
	if rep := r.reply(); rep.Trigger != TriggerQuestion {
		t.Fatalf("never keeps lines unaddressed: %+v", rep)
	}

	always := oneOnOneSettings()
	always.OneOnOne = config.MeetingsPersonaOneOnOneAlways
	a := newRig(t, always, answerLLM())
	a.e.Observe(Line{Who: "Ana", Text: "when does the release ship?", Spoken: true})
	if rep := a.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("always enters 1:1 without a participant list: %+v", rep)
	}
	if rep := a.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("always acks the unnamed line: %+v", rep)
	}
}

// A companion meeting is the host's own mic: always a 1:1, whatever a
// relayed participant list would say.
func TestCompanionAlwaysOneOnOne(t *testing.T) {
	s := oneOnOneSettings()
	s.Companion = true
	r := newRig(t, s, answerLLM())
	r.e.ObserveParticipants([]string{"Ana", "Bo", "Cyr"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("a companion meeting enters 1:1: %+v", rep)
	}
	r.e.Observe(Line{Who: "Host", Text: "when does the release ship?", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("the host's line is acked without a name: %+v", rep)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed {
		t.Fatalf("the host's line is answered without a name: %+v", rep)
	}
}

// The transition notes and the pause acknowledgement are among the persona's
// prewarmed spoken lines.
func TestOneOnOneAndPauseLinesPrewarmed(t *testing.T) {
	ph := phrasesFor("en")
	lines := FixedSpokenLines(config.MeetingsPersonaConfig{}.Resolve())
	for _, want := range []string{ph.oneOnOneEnter, ph.oneOnOneLeave, ph.pausedAck} {
		found := false
		for _, l := range lines {
			found = found || l == want
		}
		if !found {
			t.Errorf("FixedSpokenLines is missing %q", want)
		}
	}
}
