package betty

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// 1:1 mode: who counts as a participant, when the mode switches and how
// often it may say so, what every utterance means in it, and what still
// needs her name when someone else is in the room.

// The participant list decides the mode: exactly one non-bot human enters
// it, an empty meeting or a group does not, and the bot never counts.
func TestOneOnOneParticipantTransitions(t *testing.T) {
	display := config.MeetingsPersonaConfig{}.Resolve().DisplayName
	cases := []struct {
		name string
		list []string
		note bool
	}{
		{"one human", []string{"Ana"}, true},
		{"one human and the bot", []string{"Ana", display}, true},
		{"the bot alone", []string{display}, false},
		{"empty meeting", []string{}, false},
		{"nil list", nil, false},
		{"blank name", []string{"   "}, false},
		{"two humans", []string{"Ana", "Bo"}, false},
		{"three humans", []string{"Ana", "Bo", "Cyr"}, false},
		{"spaces around one name", []string{"  Ana  "}, true},
		{"bot name in another case", []string{"Ana", strings.ToLower(display)}, true},
		{"human labelled guest", []string{"Ana (guest)", "Bo"}, false},
		{"bot with its own label", []string{display + " (" + display + ")"}, false},
		{"two humans and the bot", []string{"Ana", "Cyr", display}, false},
		{"duplicate human names", []string{"Ana", "Ana"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, oneOnOneSettings(), answerLLM())
			r.e.ObserveParticipants(c.list)
			if c.note {
				rep := r.reply()
				if rep.Trigger != TriggerMode || rep.Text != phrasesFor("en").oneOnOneEnter || rep.Kind != KindVoice || !rep.VoiceWanted {
					t.Fatalf("entering 1:1 is announced: %+v", rep)
				}
				return
			}
			r.none(testWait)
		})
	}
}

// The mode is debounced: flapping participants and repeated lists do not
// make her announce a switch twice.
func TestOneOnOneDebounceSequences(t *testing.T) {
	display := config.MeetingsPersonaConfig{}.Resolve().DisplayName
	r := newRig(t, oneOnOneSettings(), answerLLM())
	r.e.ObserveParticipants([]string{"Ana"})
	if rep := r.reply(); rep.Trigger != TriggerMode || rep.Text != phrasesFor("en").oneOnOneEnter {
		t.Fatalf("enter %+v", rep)
	}
	// The same list again: no second note.
	r.e.ObserveParticipants([]string{"Ana", display})
	r.none(testWait)
	// A group inside the window does not switch the mode back.
	r.e.ObserveParticipants([]string{"Ana", "Bo"})
	r.none(testWait)
	// One second short of the debounce is still held.
	r.clk.add(oneOnOneDebounce - time.Second)
	r.e.ObserveParticipants([]string{"Ana", "Bo"})
	r.none(testWait)
	// At the boundary it may switch.
	r.clk.add(time.Second)
	r.e.ObserveParticipants([]string{"Ana", "Bo"})
	if rep := r.reply(); rep.Trigger != TriggerMode || rep.Text != phrasesFor("en").oneOnOneLeave {
		t.Fatalf("leave %+v", rep)
	}
	// A flap back inside the window is held, then applied.
	r.clk.add(10 * time.Second)
	r.e.ObserveParticipants([]string{"Ana"})
	r.e.ObserveParticipants([]string{"Ana", "Bo"})
	r.e.ObserveParticipants([]string{"Ana"})
	r.none(testWait)
	r.clk.add(oneOnOneDebounce)
	r.e.ObserveParticipants([]string{"Ana"})
	if rep := r.reply(); rep.Trigger != TriggerMode || rep.Text != phrasesFor("en").oneOnOneEnter {
		t.Fatalf("re-enter %+v", rep)
	}
	// An empty meeting leaves the mode.
	r.clk.add(oneOnOneDebounce)
	r.e.ObserveParticipants(nil)
	if rep := r.reply(); rep.Trigger != TriggerMode || rep.Text != phrasesFor("en").oneOnOneLeave {
		t.Fatalf("empty leaves %+v", rep)
	}
}

// The config modes: "always" is a 1:1 with no list at all, "never" keeps
// the name-required mode even with one person.
func TestOneOnOneSuiteConfigModes(t *testing.T) {
	always := oneOnOneSettings()
	always.OneOnOne = config.MeetingsPersonaOneOnOneAlways
	a := newRig(t, always, answerLLM())
	a.e.Observe(Line{Who: "Ana", Text: "when does the release ship?", Spoken: true})
	if rep := a.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("always enters without a list: %+v", rep)
	}
	if rep := a.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("always acks an unnamed line: %+v", rep)
	}
	if rep := a.reply(); rep.Trigger != TriggerAddressed {
		t.Fatalf("always answers the unnamed line: %+v", rep)
	}
	// Three humans do not leave an "always" meeting.
	a.clk.add(oneOnOneDebounce)
	a.e.ObserveParticipants([]string{"Ana", "Bo", "Cyr"})
	a.none(testWait)

	never := oneOnOneSettings()
	never.OneOnOne = config.MeetingsPersonaOneOnOneNever
	n := newRig(t, never, answerLLM())
	n.e.ObserveParticipants([]string{"Ana"})
	n.none(testWait)
	n.e.Observe(Line{Who: "Ana", Text: "when does the release ship?", Spoken: true})
	if rep := n.reply(); rep.Trigger != TriggerQuestion {
		t.Fatalf("never keeps lines unaddressed: %+v", rep)
	}
}

// A companion meeting is the host's own microphone: always a 1:1, whatever
// a relayed participant list says.
func TestOneOnOneCompanion(t *testing.T) {
	s := oneOnOneSettings()
	s.Companion = true
	r := newRig(t, s, answerLLM())
	r.e.ObserveParticipants([]string{"Ana", "Bo", "Cyr"})
	if rep := r.reply(); rep.Trigger != TriggerMode || rep.Text != phrasesFor("en").oneOnOneEnter {
		t.Fatalf("companion enters 1:1: %+v", rep)
	}
	r.e.Observe(Line{Who: "Host", Text: "when does the release ship?", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("the host's line is acked without a name: %+v", rep)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed {
		t.Fatalf("the host's line is answered without a name: %+v", rep)
	}
}

// In a 1:1 every substantive utterance is for her: questions, statements and
// opinion requests get an answer (or the intro). A line that is only social
// (a greeting, thanks, small talk) is neither acknowledged nor researched;
// only a farewell gets one light goodbye (chitchat.go).
func TestOneOnOneEveryUtteranceAddressed(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		spoken  bool
		want    string
		kind    string
		silent  bool
		goodbye bool
	}{
		{"typed question", "when does the release ship?", false, TriggerAddressed, KindChat, false, false},
		{"spoken question", "when does the release ship?", true, TriggerAddressed, KindVoice, false, false},
		{"typed statement", "the deploy window is tight", false, TriggerAddressed, KindChat, false, false},
		{"spoken statement", "the deploy window is tight", true, TriggerAddressed, KindVoice, false, false},
		{"greeting", "good morning", false, "", "", true, false},
		{"thanks", "thanks, that helps", false, "", "", true, false},
		{"opinion request", "what do you think", false, TriggerAddressed, KindChat, false, false},
		{"small talk", "how are you today", false, "", "", true, false},
		{"farewell", "bye-bye", false, TriggerAddressed, KindChat, false, true},
		{"spoken farewell", "bye-bye", true, TriggerAddressed, KindVoice, false, true},
		{"intro question", "who are you?", false, TriggerIntro, KindChat, false, false},
		{"bot question", "who's the bot?", false, TriggerIntro, KindChat, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, oneOnOneSettings(), answerLLM())
			r.e.ObserveParticipants([]string{"Ana"})
			if rep := r.reply(); rep.Trigger != TriggerMode {
				t.Fatalf("mode note %+v", rep)
			}
			r.e.Observe(Line{Who: "Ana", Text: c.text, Spoken: c.spoken})
			if c.silent {
				r.none(2 * testWait)
				if r.llm.n() != 0 {
					t.Fatalf("%q spent a model call", c.text)
				}
				return
			}
			if c.spoken && c.want == TriggerAddressed && !c.goodbye {
				if rep := r.reply(); rep.Trigger != TriggerAck {
					t.Fatalf("ack %+v", rep)
				}
			}
			rep := r.reply()
			if rep.Trigger != c.want || rep.Kind != c.kind {
				t.Fatalf("%q = %+v, want trigger %q kind %q", c.text, rep, c.want, c.kind)
			}
			if c.goodbye && (rep.Text != phrasesFor("en").goodbyeLine() || r.llm.n() != 0) {
				t.Fatalf("goodbye must be the fixed line, no model: %+v, calls %d", rep, r.llm.n())
			}
		})
	}
}

// MatchDirect is the 1:1 reading: the whole line, lowercase words, with no
// name needed; spoken lines want voice; intro questions still introduce.
func TestOneOnOneMatchDirect(t *testing.T) {
	m := NewMatcher("Betty", []string{"betty", "betty bee", "hive"})
	cases := []struct {
		text   string
		spoken bool
		rest   string
		intro  bool
		voice  bool
	}{
		{"When does the release ship?", false, "when does the release ship", false, false},
		{"The deploy window is tight", false, "the deploy window is tight", false, false},
		{"who are you", false, "who are you", true, false},
		{"what do you do", false, "what do you do", true, false},
		{"when does the release ship?", true, "when does the release ship", false, true},
		{"thanks", false, "thanks", false, false},
	}
	for _, c := range cases {
		trig := m.MatchDirect(c.text, c.spoken)
		if !trig.Addressed || trig.Rest != c.rest || trig.Intro != c.intro || (c.spoken && !trig.VoiceWanted) {
			t.Fatalf("MatchDirect(%q, %v) = %+v", c.text, c.spoken, trig)
		}
	}
}

// Outside a 1:1, a line that does not name her is not for her.
func TestMultiPartyNameStillRequired(t *testing.T) {
	m := NewMatcher("Betty", []string{"betty", "betty bee", "hive"})
	cases := []struct {
		text      string
		addressed bool
		intro     bool
		rest      string
	}{
		{"Betty, what is the status?", true, false, "what is the status"},
		{"Betty what is the status", true, false, "what is the status"},
		{"hey Betty, what's up", true, false, "what's up"},
		{"hi Betty", true, false, ""},
		{"what do you think, Betty?", true, false, "what do you think"},
		{"Betty, the build is green", true, false, "the build is green"},
		{"Betty the build is green", false, false, ""},
		{"Betty's notes are in the vault", false, false, ""},
		{"Bettie, what's up", true, false, "what's up"},
		{"Beddy, check the queue", true, false, "check the queue"},
		{"Betty Bee, summarize the call", true, false, "summarize the call"},
		{"Betty Bea can you check the beads", true, false, "can you check the beads"},
		{"who is betty", true, true, "who is"},
		{"who's the bot?", false, true, ""},
		{"the deploy window is tight", false, false, ""},
		{"we should ship it", false, false, ""},
		{"thanks everyone", false, false, ""},
		// A strict alias is an everyday word.
		{"hive is slow today", false, false, ""},
		{"push it to the hive", false, false, ""},
		{"is the hive up?", false, false, ""},
		{"we should ask hive", false, false, ""},
		{"hive, what's the status?", true, false, "what's the status"},
		{"hey hive what's the status", true, false, "what's the status"},
		{"what do you think, hive?", true, false, "what do you think"},
	}
	for _, c := range cases {
		trig := m.Match(c.text, false)
		if trig.Addressed != c.addressed || trig.Intro != c.intro || (c.addressed && !c.intro && trig.Rest != c.rest) {
			t.Fatalf("Match(%q) = %+v, want addressed=%v intro=%v rest=%q", c.text, trig, c.addressed, c.intro, c.rest)
		}
	}
}

// In multi-party, an unaddressed line does nothing: no reply, no ack, no
// drop of an answer she was never asked for.
func TestMultiPartyUnaddressedLineIsSilent(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	r.e.ObserveParticipants([]string{"Ana", "Bo"})
	r.none(testWait)
	for _, text := range []string{
		"the deploy window is tight",
		"we should ship it",
		"thanks everyone",
		"Betty's notes are in the vault",
	} {
		r.e.Observe(Line{Who: "Ana", Text: text, Spoken: true})
	}
	r.none(2 * testWait)
}

// The bot's own lines and the leave command are never inputs.
func TestOneOnOneBotAndLeaveIgnored(t *testing.T) {
	r := newRig(t, oneOnOneSettings(), answerLLM())
	r.e.ObserveParticipants([]string{"Ana"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("mode note %+v", rep)
	}
	r.e.Observe(Line{Who: r.e.s.Persona.DisplayName, Text: "when does the release ship?"})
	r.e.Observe(Line{Who: "Ana", Text: "betty leave"})
	r.none(testWait)
}

// The transition notes and the pause acknowledgement are prewarmed in
// every language the persona speaks.
func TestOneOnOneLinesPrewarmedEveryLanguage(t *testing.T) {
	for lang := range localized {
		p := config.MeetingsPersonaConfig{}.Resolve()
		p.Language = lang
		lines := FixedSpokenLines(p)
		ph := phrasesFor(lang)
		for _, want := range []string{ph.oneOnOneEnter, ph.oneOnOneLeave, ph.pausedAck} {
			found := false
			for _, l := range lines {
				found = found || l == want
			}
			if !found {
				t.Errorf("%s: FixedSpokenLines is missing %q", lang, want)
			}
		}
	}
}
