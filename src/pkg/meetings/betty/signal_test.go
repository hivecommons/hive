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
