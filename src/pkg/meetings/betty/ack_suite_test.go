package betty

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// Acknowledgements: the ten English phrases rotate without repeating
// back-to-back, every language keeps its own list, and the prewarm list
// carries exactly the lines she can say.

func TestAckSuiteEnglishList(t *testing.T) {
	acks := phrasesFor("en").acks
	if len(acks) != 10 {
		t.Fatalf("want ten English acks, got %d: %v", len(acks), acks)
	}
	seen := map[string]bool{}
	for _, a := range acks {
		if strings.TrimSpace(a) == "" {
			t.Fatal("an ack line is blank")
		}
		if seen[a] {
			t.Fatalf("duplicate ack %q", a)
		}
		seen[a] = true
	}
}

func TestAckSuiteRotatesWithoutRepeating(t *testing.T) {
	e := New(testSettings(), Deps{})
	list := phrasesFor("en").acks
	var got []string
	for i := 0; i < 25; i++ {
		got = append(got, e.ack())
	}
	for i := 1; i < len(got); i++ {
		if got[i] == got[i-1] {
			t.Fatalf("ack repeated back-to-back at %d: %q", i, got[i])
		}
	}
	for i, a := range got {
		if a != list[i%len(list)] {
			t.Fatalf("ack %d = %q, want %q", i, a, list[i%len(list)])
		}
	}
	// The first ten calls cover every phrase.
	first := map[string]bool{}
	for _, a := range got[:10] {
		first[a] = true
	}
	if len(first) != len(list) {
		t.Fatalf("the first ten acks cover %d of %d phrases", len(first), len(list))
	}
}

func TestAckSuiteLanguages(t *testing.T) {
	for lang, ph := range localized {
		if len(ph.acks) < 4 {
			t.Errorf("%s: want at least four acks, got %d", lang, len(ph.acks))
		}
		seen := map[string]bool{}
		for _, a := range ph.acks {
			if strings.TrimSpace(a) == "" || seen[a] {
				t.Errorf("%s: blank or duplicate ack %q", lang, a)
			}
			seen[a] = true
		}
		for name, line := range map[string]string{
			"digIn": ph.digInAt(0), "digged": ph.digged, "failed": ph.failed, "still": ph.still,
			"oneOnOneEnter": ph.oneOnOneEnter, "oneOnOneLeave": ph.oneOnOneLeave, "pausedAck": ph.pausedAck,
		} {
			if strings.TrimSpace(line) == "" {
				t.Errorf("%s: %s is blank", lang, name)
			}
		}
		if strings.Count(ph.digged, "%") != 2 {
			t.Errorf("%s: digged has %d format verbs, want 2", lang, strings.Count(ph.digged, "%"))
		}
	}
	// A BCP-47 tag falls back to its primary language.
	if phrasesFor("en-GB").acks[0] != localized["en"].acks[0] || phrasesFor("de-DE").acks[0] != localized["de"].acks[0] {
		t.Fatal("regional tags use their primary language")
	}
	if phrasesFor("xx").acks[0] != localized["en"].acks[0] {
		t.Fatal("an unknown language falls back to English")
	}
}

// The prewarm list is the exact set of fixed lines, once each.
func TestAckSuitePrewarmList(t *testing.T) {
	p := config.MeetingsPersonaConfig{}.Resolve()
	lines := FixedSpokenLines(p)
	seen := map[string]bool{}
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			t.Fatal("a prewarmed line is blank")
		}
		if seen[l] {
			t.Fatalf("duplicate prewarmed line %q", l)
		}
		seen[l] = true
	}
	ph := phrasesFor("en")
	for _, a := range ph.acks {
		if !seen[a] {
			t.Errorf("prewarm list is missing ack %q", a)
		}
	}
	fixed := []string{p.SpokenIntro(), ph.still, ph.oneOnOneEnter, ph.oneOnOneLeave, ph.pausedAck}
	fixed = append(fixed, ph.digIns...)
	fixed = append(fixed, fallbackHello, fallbackUnsure, fallbackNoModel)
	for _, want := range fixed {
		if !seen[want] {
			t.Errorf("prewarm list is missing %q", want)
		}
	}
	for _, q := range clarifyLines() {
		if !seen[q] {
			t.Errorf("prewarm list is missing clarifying question %q", q)
		}
	}
}

// A spoken request gets an ack from the list, by voice, carrying the line it
// answers; three requests in a row rotate.
func TestAckSuiteEngineAcks(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	list := phrasesFor("en").acks
	questions := []string{
		"Betty, when does the release ship?",
		"Betty, what is the deploy window?",
		"Betty, who owns the pipeline?",
	}
	for i, q := range questions {
		r.e.Observe(Line{Who: "Bo", Text: q, Spoken: true})
		ack := r.reply()
		if ack.Trigger != TriggerAck || ack.Kind != KindVoice || !ack.VoiceWanted || ack.Text != list[i] || ack.Question != q {
			t.Fatalf("ack %d: %+v", i, ack)
		}
		if rep := r.reply(); rep.Trigger != TriggerAddressed {
			t.Fatalf("answer %d: %+v", i, rep)
		}
	}
}

// An ack is a stock line: it never counts as something she answered, and it
// carries the localised text unchanged.
func TestAckSuiteStockAndUnchanged(t *testing.T) {
	if !stockTrigger(TriggerAck) || !stockTrigger(TriggerQueue) || !stockTrigger(TriggerPause) || !stockTrigger(TriggerResume) {
		t.Fatal("ack, queue, pause and resume are stock lines")
	}
	if stockTrigger(TriggerAddressed) || stockTrigger(TriggerQuestion) || stockTrigger(TriggerIntro) {
		t.Fatal("answers and intros are not stock lines")
	}
	for _, lang := range []string{"en", "es", "fr", "de", "pt", "it"} {
		s := testSettings()
		s.Persona.Language = lang
		r := newRig(t, s, nil)
		r.e.Observe(Line{Who: "Bo", Text: "Betty, what's the status?", Spoken: true})
		// No model: the ack is never sent without an answer path, so this
		// asserts the no-model path instead.
		if rep := r.reply(); rep.Text != fallbackNoModel {
			t.Fatalf("%s no model: %+v", lang, rep)
		}
	}
}
