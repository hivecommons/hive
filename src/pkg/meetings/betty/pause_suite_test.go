package betty

import (
	"strings"
	"testing"
)

// Pause and resume, exhaustively: every command phrasing, every reply the
// pause holds, and the exact line or name that ends it.

// The pause must take effect before the acknowledgement is observable,
// including when a full outbox drops the acknowledgement.
func TestPauseSuiteActiveBeforeAcknowledgement(t *testing.T) {
	r := newRig(t, testSettings(), nil)
	for range cap(r.e.out) {
		r.e.out <- Reply{}
	}
	var pausedAtDrop bool
	r.e.d.OnDrop = func(reason string) {
		if reason == "reply_backlog" {
			pausedAtDrop = r.e.paused.Load()
		}
	}
	r.e.pauseGate(Line{Who: "Ana", Text: "pause"}, r.clk.Now())
	if !pausedAtDrop {
		t.Fatal("pause was not active when the acknowledgement was dropped")
	}
}

func TestPauseSuiteCommandPhrasings(t *testing.T) {
	r := newRig(t, testSettings(), nil)
	cases := []struct {
		text        string
		pause, back bool
	}{
		// Pause commands.
		{"pause", true, false},
		{"Pause.", true, false},
		{"Pause now", true, false},
		{"Betty, pause", true, false},
		{"betty pause", true, false},
		{"pause betty", true, false},
		{"okay betty pause please", true, false},
		{"okay betty, pause for a bit", true, false},
		{"hey hive, just listen", true, false},
		{"hive, pause", true, false},
		{"okay hive, stop responding", true, false},
		{"just listen", true, false},
		{"just listen for a bit", true, false},
		{"just listen for a while", true, false},
		{"just listen now", true, false},
		{"just listen, betty", true, false},
		{"be quiet", true, false},
		{"be quiet for a bit", true, false},
		{"be quiet for a while", true, false},
		{"Betty be quiet for a bit thanks", true, false},
		{"Betty, be quiet for a bit thank you", true, false},
		{"stop responding", true, false},
		{"stop responding now", true, false},
		{"betty, stop responding for a while", true, false},
		// Resume commands.
		{"resume", false, true},
		{"Resume!", false, true},
		{"resume please", false, true},
		{"okay, resume", false, true},
		{"betty resume", false, true},
		{"hey betty, resume", false, true},
		{"I'm back", false, true},
		{"im back", false, true},
		{"I'm back now", false, true},
		{"okay, I'm back", false, true},
		{"betty, I'm back", false, true},
		// Not commands: the words appear inside a different sentence.
		{"just listen to the roll call", false, false},
		{"let's pause the rollout for a week", false, false},
		{"can you pause the recording", false, false},
		{"what does pause mean", false, false},
		{"pause the music", false, false},
		{"be quiet in the library", false, false},
		{"i'll be quiet", false, false},
		{"stop responding to the incident", false, false},
		{"stop", false, false},
		{"hold on", false, false},
		{"wait", false, false},
		{"hive is slow today", false, false},
		{"resume the build", false, false},
		{"let's resume later", false, false},
		{"we should resume", false, false},
		{"he's back", false, false},
		{"i'm back at my desk", false, false},
		{"back to the topic", false, false},
		{"", false, false},
	}
	for _, c := range cases {
		t.Run(c.text, func(t *testing.T) {
			if got := r.e.parsePause(c.text); got != c.pause {
				t.Errorf("parsePause(%q) = %v, want %v", c.text, got, c.pause)
			}
			if got := r.e.parseResume(c.text); got != c.back {
				t.Errorf("parseResume(%q) = %v, want %v", c.text, got, c.back)
			}
		})
	}
}

// Every pause command is for her, never an answer someone gave: the
// session's answer matcher must not settle a question on it.
func TestPauseSuiteCommandsSkip(t *testing.T) {
	r := newRig(t, testSettings(), nil)
	for _, text := range []string{
		"pause", "Pause now", "Betty, just listen", "be quiet for a bit",
		"stop responding", "resume", "I'm back", "okay, resume",
	} {
		if !r.e.Skip(text) {
			t.Errorf("Skip(%q) must hold", text)
		}
	}
	for _, text := range []string{"the pause button is red", "we resumed the rollout", "pause the music"} {
		if r.e.Skip(text) {
			t.Errorf("Skip(%q) must not hold", text)
		}
	}
}

// Each pause phrasing silences her for the rest of the meeting; the ack is
// one line in the channel the command came in.
func TestPauseSuiteAllPhrasingsSilence(t *testing.T) {
	phrases := []string{"pause", "Betty, pause", "just listen", "be quiet for a bit", "stop responding", "okay betty, pause for a while", "hey hive, just listen"}
	for _, text := range phrases {
		for _, spoken := range []bool{false, true} {
			r := newRig(t, testSettings(), answerLLM())
			r.e.Observe(Line{Who: "Ana", Text: text, Spoken: spoken})
			rep := r.reply()
			wantKind := KindChat
			if spoken {
				wantKind = KindVoice
			}
			if rep.Trigger != TriggerPause || rep.Text != phrasesFor("en").pausedAck || rep.Kind != wantKind || rep.VoiceWanted != spoken {
				t.Fatalf("%q spoken=%v: %+v", text, spoken, rep)
			}
			r.e.Observe(Line{Who: "Ana", Text: "when does the release ship?", Spoken: false})
			r.e.Observe(Line{Who: "Bo", Text: "what's the deploy window?", Spoken: true})
			r.none(2 * testWait)
			if n := r.llm.n(); n != 0 {
				t.Fatalf("%q: the model was called %d times while paused", text, n)
			}
		}
	}
}

// A bare resume phrase ends the pause with the hello line, in the channel
// it came in; a resume phrase that names her is an ordinary addressed line
// and is answered.
func TestPauseSuiteAllResumePhrasings(t *testing.T) {
	bare := []string{"resume", "I'm back", "okay, resume", "resume please", "I'm back now", "betty resume"}
	for _, text := range bare {
		for _, spoken := range []bool{false, true} {
			r := newRig(t, testSettings(), answerLLM())
			r.e.Observe(Line{Who: "Ana", Text: "pause", Spoken: false})
			if rep := r.reply(); rep.Trigger != TriggerPause {
				t.Fatalf("pause ack %+v", rep)
			}
			r.e.Observe(Line{Who: "Ana", Text: text, Spoken: spoken})
			rep := r.reply()
			wantKind := KindChat
			if spoken {
				wantKind = KindVoice
			}
			if rep.Trigger != TriggerResume || rep.Text != fallbackHello || rep.Kind != wantKind {
				t.Fatalf("%q spoken=%v: %+v", text, spoken, rep)
			}
			if r.e.paused.Load() {
				t.Fatalf("%q did not end the pause", text)
			}
		}
	}
	named := []string{"hey betty, resume", "betty, I'm back"}
	for _, text := range named {
		r := newRig(t, testSettings(), answerLLM())
		r.e.Observe(Line{Who: "Ana", Text: "pause", Spoken: false})
		if rep := r.reply(); rep.Trigger != TriggerPause {
			t.Fatalf("pause ack %+v", rep)
		}
		r.e.Observe(Line{Who: "Ana", Text: text, Spoken: false})
		if rep := r.reply(); rep.Trigger != TriggerAddressed {
			t.Fatalf("%q: a resume that names her is answered, got %+v", text, rep)
		}
		if r.e.paused.Load() {
			t.Fatalf("%q did not end the pause", text)
		}
	}
}

// Her name ends the pause and the line that carried it is answered like any
// addressed line.
func TestPauseSuiteNameEndsAndAnswers(t *testing.T) {
	for _, text := range []string{
		"Betty, when does the release ship?",
		"okay Betty, what's the status now?",
		"Betty",
	} {
		r := newRig(t, testSettings(), answerLLM())
		r.e.Observe(Line{Who: "Ana", Text: "be quiet", Spoken: true})
		if rep := r.reply(); rep.Trigger != TriggerPause {
			t.Fatalf("pause ack %+v", rep)
		}
		r.e.Observe(Line{Who: "Ana", Text: text, Spoken: false})
		rep := r.reply()
		if rep.Trigger != TriggerAddressed {
			t.Fatalf("%q: the line that ended the pause must be answered, got %+v", text, rep)
		}
		if r.e.paused.Load() {
			t.Fatalf("%q did not end the pause", text)
		}
	}
}

// A paused line that does not name her and is not a resume command is
// recorded and never answered; the transcript the model sees after the
// resume contains it.
func TestPauseSuiteUnknownLineSilentButRecorded(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	r.e.Observe(Line{Who: "Ana", Text: "pause", Spoken: false})
	if rep := r.reply(); rep.Trigger != TriggerPause {
		t.Fatalf("pause ack %+v", rep)
	}
	for _, text := range []string{
		"the deploy window is tight",
		"any blockers on the deploy?",
		"we should ship Friday",
	} {
		r.e.Observe(Line{Who: "Ana", Text: text, Spoken: false})
	}
	r.none(testWait)
	r.e.Observe(Line{Who: "Bo", Text: "resume", Spoken: false})
	if rep := r.reply(); rep.Trigger != TriggerResume {
		t.Fatalf("resume %+v", rep)
	}
	r.e.Observe(Line{Who: "Bo", Text: "Betty, summarize what I missed", Spoken: false})
	if rep := r.reply(); rep.Trigger != TriggerAddressed {
		t.Fatalf("answer %+v", rep)
	}
	p := r.llm.last().prompt
	for _, text := range []string{"the deploy window is tight", "any blockers on the deploy?", "we should ship Friday"} {
		if !strings.Contains(p, text) {
			t.Fatalf("paused line %q missing from the transcript:\n%s", text, p)
		}
	}
}

// While paused, a partial transcript acks nothing and starts no early ack.
func TestPauseSuitePartialAcksNothing(t *testing.T) {
	s := testSettings()
	s.AckDelay = 0
	r := newRig(t, s, answerLLM())
	r.e.Observe(Line{Who: "Ana", Text: "pause", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerPause {
		t.Fatalf("pause ack %+v", rep)
	}
	r.e.ObservePartial(Line{Who: "Ana", Text: "Betty, when does the deploy", Spoken: true})
	r.none(testWait)
	// A second pause command is not acknowledged again.
	r.e.Observe(Line{Who: "Ana", Text: "just listen", Spoken: false})
	r.none(testWait)
	if !r.e.paused.Load() {
		t.Fatal("a second pause command must not resume her")
	}
}

// A pause holds a chat offer and a deep dive's report; neither is posted.
func TestPauseSuiteHoldsOffersAndFollowUps(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	r.e.Observe(Line{Who: "Ana", Text: "pause", Spoken: false})
	if rep := r.reply(); rep.Trigger != TriggerPause {
		t.Fatalf("pause ack %+v", rep)
	}
	r.e.Offer("Action item: Bo writes the changelog.")
	r.waitDrop("paused")
	r.e.FollowUpIn("when does the release ship", "It ships Friday.", true)
	r.waitDrop("paused")
	r.none(testWait)
}

// A draft already being written when the pause lands is dropped: the work
// ran, the confirmation waits for the resume.
func TestPauseSuiteHoldsDrafts(t *testing.T) {
	release := make(chan struct{})
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		if strings.Contains(prompt, "Draft it from their request") {
			<-release
			return `{"title":"The lobby timeout","body":"Fix it.","clear":true}`, nil
		}
		return `{"answer":"It ships Friday.","confidence":0.9}`, nil
	}}
	r := newActionRig(t, llm, nil)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, open an issue for the lobby timeout"})
	// The draft is in flight; the pause acknowledgement is answered first.
	r.e.Observe(Line{Who: "Ana", Text: "pause", Spoken: false})
	if rep := r.reply(); rep.Trigger != TriggerPause {
		t.Fatalf("pause ack %+v", rep)
	}
	close(release)
	r.waitDrop("paused")
	r.none(testWait)
}

// A bot question is an intro, and an intro ends the pause: she answers who
// she is, then stays available.
func TestPauseSuiteBotQuestionEndsPause(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	r.e.Observe(Line{Who: "Ana", Text: "pause", Spoken: false})
	if rep := r.reply(); rep.Trigger != TriggerPause {
		t.Fatalf("pause ack %+v", rep)
	}
	r.e.Observe(Line{Who: "Bo", Text: "who's the bot?", Spoken: false})
	if rep := r.reply(); rep.Trigger != TriggerIntro {
		t.Fatalf("intro after the pause: %+v", rep)
	}
	if r.e.paused.Load() {
		t.Fatal("the intro question ended the pause")
	}
}

// In a 1:1 the partner's next utterance alone does not end the pause; the
// command or her name does, and a spoken "Betty" gets the hello.
func TestPauseSuiteOneOnOneNeedsTheCommand(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	r.e.ObserveParticipants([]string{"Ana"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("mode note %+v", rep)
	}
	r.e.Observe(Line{Who: "Ana", Text: "be quiet for a bit", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerPause {
		t.Fatalf("pause ack %+v", rep)
	}
	r.e.Observe(Line{Who: "Ana", Text: "so anyway, the deploy window is tight", Spoken: true})
	r.none(testWait)
	if !r.e.paused.Load() {
		t.Fatal("a 1:1 utterance alone must not resume her")
	}
	r.e.Observe(Line{Who: "Ana", Text: "resume", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerResume {
		t.Fatalf("resume %+v", rep)
	}
}

// The acknowledgement is in the persona's language.
func TestPauseSuiteLocalizedAcknowledgement(t *testing.T) {
	for _, lang := range []string{"en", "es", "fr", "de", "pt", "it"} {
		s := testSettings()
		s.Persona.Language = lang
		r := newRig(t, s, nil)
		r.e.Observe(Line{Who: "Ana", Text: "pause", Spoken: false})
		if rep := r.reply(); rep.Text != phrasesFor(lang).pausedAck || rep.Trigger != TriggerPause {
			t.Fatalf("%s pause ack %+v", lang, rep)
		}
	}
}
