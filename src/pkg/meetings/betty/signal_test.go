package betty

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/meetings/improve"
)

func TestSourceClassBranches(t *testing.T) {
	cases := []struct {
		name   string
		snips  []Snippet
		timing *Timing
		want   string
	}{
		{"docs", []Snippet{{Source: SourceDocsKapa}}, nil, improve.SourceDocs},
		{"docs page", []Snippet{{Source: SourceDocsKapaPage}}, nil, improve.SourceDocs},
		{"wikipedia", []Snippet{{Source: SourceWikipedia}}, nil, improve.SourceWikipedia},
		{"weather", []Snippet{{Source: SourceOpenMeteo}}, nil, improve.SourceWeather},
		{"nws", []Snippet{{Source: SourceNWS}}, nil, improve.SourceWeather},
		{"web host", []Snippet{{Source: "web example.org"}}, nil, improve.SourceWeb},
		{"hive status", nil, &Timing{Source: SourceHiveStatus}, improve.SourceHiveStatus},
		{"retrieval", nil, &Timing{Source: SourceRetrieval}, improve.SourceRetriever},
		{"research", nil, &Timing{Source: SourceResearch}, improve.SourceResearch},
		{"model", nil, &Timing{Source: SourceModel}, improve.SourceModel},
		{"fallback", nil, &Timing{Source: SourceFallback}, improve.SourceFallback},
		{"fixed", nil, &Timing{Source: SourceFixed}, improve.SourceFixed},
		{"none", nil, nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sourceClass(tc.snips, tc.timing); got != tc.want {
				t.Fatalf("sourceClass = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSentenceCount(t *testing.T) {
	cases := map[string]int{"": 0, "one": 1, "One. Two! Three?": 3, "Ship it": 1}
	for in, want := range cases {
		if got := sentenceCount(in); got != want {
			t.Fatalf("sentenceCount(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestDirectQualifiers(t *testing.T) {
	if got := directQualifiers("what is the weather in Carmel NY?"); len(got) != 2 || got[0] != "carmel" || got[1] != "ny" {
		t.Fatalf("qualifiers = %v", got)
	}
	if got := directQualifiers("what is hive commons"); got != nil {
		t.Fatalf("no qualifier expected: %v", got)
	}
	if got := directQualifiers("latest release of kubernetes"); len(got) == 0 {
		t.Fatalf("qualifier expected: %v", got)
	}
}

func TestSignalRecordersWithATurnSink(t *testing.T) {
	rec := &capturedTurns{}
	r := newRigWith(t, testSettings(), answerLLM(), func(d *Deps) { d.Turns = rec })
	now := r.clk.Now()
	r.e.recordRepeat(Trigger{Rest: "what is the release schedule", VoiceWanted: true}, "Betty, what is the release schedule", now)
	r.e.recordCorrected("Betty, how do we deploy the operator", now)
	r.e.recordAction("Betty, open an issue about the lobby timeout", now)
	r.e.RecordChannelMismatch()
	sigs := rec.all()
	if len(sigs) != 4 {
		t.Fatalf("signals = %+v", sigs)
	}
	var repeated, corrected, action, mismatch bool
	for _, s := range sigs {
		switch {
		case s.Repeated:
			repeated = s.Mode == improve.ModeVoice
		case s.Corrected:
			corrected = s.Mode == improve.ModeVoice
		case s.Intent == improve.IntentAction:
			action = true
		case s.ChannelMismatch:
			mismatch = true
		}
	}
	if !repeated || !corrected || !action || !mismatch {
		t.Fatalf("signal shapes: %+v", sigs)
	}
}

func TestRecordTurnVoiceKeepsModeAndFirstAudio(t *testing.T) {
	rec := &capturedTurns{}
	r := newRigWith(t, testSettings(), answerLLM(), func(d *Deps) { d.Turns = rec })
	r.e.Observe(Line{Who: "Bo", Text: "Betty, how do I deploy the operator?", Spoken: true})
loop:
	for {
		select {
		case rep := <-r.e.Replies():
			if rep.Trigger == TriggerAddressed {
				break loop
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no answer")
		}
	}
	sig := rec.waitFor(t, func(s improve.Signal) bool {
		return s.Outcome == improve.OutcomeAnswered && s.Intent == improve.IntentQuestion
	})
	if sig.Mode != improve.ModeVoice {
		t.Fatalf("voice turn mode = %q", sig.Mode)
	}
	if sig.AnswerSentences == 0 || sig.AnswerChars == 0 {
		t.Fatalf("answer shape not recorded: %+v", sig)
	}
}

// The shared classifier drives the recorded intent: "tell me about ..." is a
// question even without a "?", and a farewell is chat (meeting
// mtg-4ce67ce96257 recorded every turn as chat).
func TestAnsweredTurnIntentUsesClassifier(t *testing.T) {
	rec := &capturedTurns{}
	r := newRigWith(t, testSettings(), answerLLM(), func(d *Deps) { d.Turns = rec })
	r.e.Observe(Line{Who: "Bo", Text: "Betty, tell me about the Plaud integration with hive."})
	q := rec.waitFor(t, func(s improve.Signal) bool {
		return s.Outcome == improve.OutcomeAnswered && s.Intent == improve.IntentQuestion
	})
	if q.Intent != improve.IntentQuestion {
		t.Fatalf("intent = %q, want question", q.Intent)
	}
	// A chat statement stays chat ("She's lost." from the same meeting).
	r.e.Observe(Line{Who: "Bo", Text: "Betty, she's lost."})
	c := rec.waitFor(t, func(s improve.Signal) bool {
		return s.Outcome == improve.OutcomeAnswered && s.Intent == improve.IntentChat
	})
	if c.Intent != improve.IntentChat {
		t.Fatalf("intent = %q, want chat", c.Intent)
	}
}

// A place fragment answering her clarifying question ("Carmel, New York"
// after "Which city or town do you mean?") belongs to the question turn; once
// answered, and for small talk, it is chat again.
func TestTurnIntentPromotesClarifyAnswer(t *testing.T) {
	e := New(testSettings(), Deps{})
	now := time.Date(2026, 12, 4, 18, 45, 2, 0, time.UTC)
	place := &pending{line: Line{Text: "Carmel, New York."}, trig: Trigger{Rest: "carmel, new york"}, addressed: true}

	if got := e.turnIntent(place, now); got != improve.IntentChat {
		t.Fatalf("unprompted place fragment intent = %q, want chat", got)
	}
	e.askedBackAt = now.Add(-5 * time.Second)
	if got := e.turnIntent(place, now); got != improve.IntentQuestion {
		t.Fatalf("clarify answer intent = %q, want question", got)
	}
	// Consumed: one question back earns one follow-up.
	if got := e.turnIntent(place, now); got != improve.IntentChat {
		t.Fatalf("second line intent = %q, want chat", got)
	}
	// Small talk stays chat even right after her question.
	e.askedBackAt = now.Add(-5 * time.Second)
	bye := &pending{line: Line{Text: "Bye-bye."}, addressed: true}
	if got := e.turnIntent(bye, now); got != improve.IntentChat {
		t.Fatalf("farewell intent = %q, want chat", got)
	}
	// The window closes.
	e.askedBackAt = now.Add(-clarifyWindow - time.Second)
	if got := e.turnIntent(place, now); got != improve.IntentChat {
		t.Fatalf("stale clarify answer intent = %q, want chat", got)
	}
}

// A non-stock reply that asks the person a question is remembered for the
// next turn's intent.
func TestEmitRemembersQuestionBack(t *testing.T) {
	e := New(testSettings(), Deps{})
	if !e.askedBackAt.IsZero() {
		t.Fatal("a fresh engine remembers no question back")
	}
	e.emit(Reply{Text: "Which city or town do you mean?", Trigger: TriggerAddressed})
	if e.askedBackAt.IsZero() {
		t.Fatal("a reply that asks a question was not remembered")
	}
}
