package betty

import (
	"strings"
	"testing"
	"time"
)

// Pause and resume commands are whole lines: the command alone, an optional
// address and politeness around it, and nothing else.
func TestPauseResumeParsing(t *testing.T) {
	r := newRig(t, testSettings(), nil)
	cases := []struct {
		text        string
		pause, back bool
	}{
		{"pause", true, false},
		{"Pause.", true, false},
		{"Betty, pause", true, false},
		{"okay betty pause please", true, false},
		{"hey hive, just listen", true, false},
		{"just listen for a bit", true, false},
		{"be quiet for a bit", true, false},
		{"be quiet", true, false},
		{"Betty be quiet for a bit thanks", true, false},
		{"stop responding", true, false},
		{"stop responding now", true, false},
		{"just listen, betty", true, false},
		{"pause betty", true, false},
		{"resume", false, true},
		{"Resume!", false, true},
		{"I'm back", false, true},
		{"okay, resume", false, true},
		{"betty resume", false, true},
		{"just listen to the roll call", false, false},
		{"let's pause the rollout for a week", false, false},
		{"can you pause the recording", false, false},
		{"what does pause mean", false, false},
		{"hive is slow today", false, false},
		{"resume the build", false, false},
		{"he's back", false, false},
		{"", false, false},
	}
	for _, c := range cases {
		if got := r.e.parsePause(c.text); got != c.pause {
			t.Errorf("parsePause(%q) = %v, want %v", c.text, got, c.pause)
		}
		if got := r.e.parseResume(c.text); got != c.back {
			t.Errorf("parseResume(%q) = %v, want %v", c.text, got, c.back)
		}
	}
}

// A pause command is for her, like a leave command: the session's answer
// matcher must not read it as someone answering a question.
func TestPauseCommandsSkip(t *testing.T) {
	r := newRig(t, testSettings(), nil)
	for _, text := range []string{"pause", "Betty, just listen", "resume", "I'm back"} {
		if !r.e.Skip(text) {
			t.Errorf("Skip(%q) must hold", text)
		}
	}
}

// A pause silences her - no acknowledgement, no answer, no listening tone -
// while the transcript keeps recording; her name or a resume phrase ends it.
func TestPauseSilencesUntilResumed(t *testing.T) {
	r := newRig(t, toneSettings(true), answerLLM())
	r.e.Observe(Line{Who: "Ana", Text: "Betty, when does the release ship?", Spoken: true})
	if _, others := r.tones(time.Second); len(others) < 2 {
		t.Fatalf("the tone, ack and answer come first: %+v", others)
	}
	calls := r.llm.n()

	// The pause: one brief spoken line, then silence.
	r.e.Observe(Line{Who: "Ana", Text: "Betty, just listen for a bit", Spoken: true})
	rep := r.reply()
	if rep.Trigger != TriggerPause || rep.Text != phrasesFor(r.e.s.Persona.Language).pausedAck || rep.Kind != KindVoice {
		t.Fatalf("pause acknowledgement: %+v", rep)
	}
	// A partial transcript said while paused acks nothing.
	r.e.ObservePartial(Line{Who: "Ana", Text: "Betty, when does the deploy", Spoken: true})
	// Nor does a whole line.
	r.e.Observe(Line{Who: "Ana", Text: "what about the deploy window?", Spoken: true})
	r.e.Observe(Line{Who: "Ana", Text: "any blockers on the deploy?", Spoken: true})
	r.none(testWait)
	if n := r.llm.n(); n != calls {
		t.Fatalf("the model was called %d times while paused, want %d", n, calls)
	}

	// A bare resume phrase ends the pause with the hello line.
	r.e.Observe(Line{Who: "Ana", Text: "I'm back", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerResume || rep.Text != fallbackHello {
		t.Fatalf("resume hello: %+v", rep)
	}
	// The lines said while paused are in the transcript the model sees.
	r.e.Observe(Line{Who: "Ana", Text: "Betty, what did I say about the deploy window?", Spoken: true})
	_, others := r.tones(2 * time.Second)
	var answered bool
	for _, o := range others {
		answered = answered || o.Trigger == TriggerAddressed
	}
	if !answered {
		t.Fatalf("the line that ended the pause is answered: %+v", others)
	}
	if p := r.llm.last().prompt; !strings.Contains(p, "what about the deploy window?") {
		t.Fatalf("the paused line is missing from the transcript:\n%s", p)
	}
}

// Her name ends the pause and the line that carried it is answered.
func TestPauseEndsOnNameAndAnswers(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	r.e.Observe(Line{Who: "Ana", Text: "pause", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerPause {
		t.Fatalf("pause acknowledgement: %+v", rep)
	}
	r.e.Observe(Line{Who: "Ana", Text: "Betty, when does the release ship?", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("the ack comes first: %+v", rep)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed || rep.Text != "It ships Friday." {
		t.Fatalf("the line that ended the pause is answered: %+v", rep)
	}
}

// A pause survives being asked for twice, and in a 1:1 the partner's next
// utterance alone does not end it: only the command or her name does.
func TestPauseHoldsInOneOnOne(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	r.e.ObserveParticipants([]string{"Ana"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("1:1 note: %+v", rep)
	}
	r.e.Observe(Line{Who: "Ana", Text: "be quiet for a bit", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerPause {
		t.Fatalf("pause acknowledgement: %+v", rep)
	}
	r.e.Observe(Line{Who: "Ana", Text: "so anyway, the deploy window is tight", Spoken: true})
	r.none(testWait)
	// A 1:1 mode switch while paused still happens, but its note is held
	// with every other reply.
	r.clk.add(oneOnOneDebounce + time.Second)
	r.e.ObserveParticipants([]string{"Ana", "Bo"})
	r.waitDrop("paused")
	r.e.Observe(Line{Who: "Ana", Text: "resume", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerResume {
		t.Fatalf("resume hello: %+v", rep)
	}
}

// A deep dive's follow-up is held by a pause too: the research ran, the
// report waits.
func TestPauseHoldsFollowUp(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	r.e.Observe(Line{Who: "Ana", Text: "pause", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerPause {
		t.Fatalf("pause acknowledgement: %+v", rep)
	}
	r.e.FollowUpIn("when does the release ship", "It ships Friday.", true)
	r.waitDrop("paused")
	r.none(testWait)
}
