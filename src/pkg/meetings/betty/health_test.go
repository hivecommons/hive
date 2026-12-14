package betty

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/meetings/meetllm"
)

func TestEngineHealthStates(t *testing.T) {
	e := New(testSettings(), Deps{})
	if h := e.Health(); h.Model != HealthUnknown {
		t.Fatalf("a fresh engine has no signal: %+v", h)
	}
	now := time.Now()
	e.recordModelOK(now)
	if h := e.Health(); h.Model != HealthOK || h.LastOKAt == nil {
		t.Fatalf("after an answer: %+v", h)
	}
	e.recordModelFailure(Failure{Kind: FailureProvider}, now)
	h := e.Health()
	if h.Model != HealthDegraded || h.LastFailure != string(FailureProvider) {
		t.Fatalf("after a failure: %+v", h)
	}
	// A failure older than the window no longer marks the model degraded.
	old := now.Add(-2 * HealthWindow)
	e.recordModelFailure(Failure{Kind: FailureTimeout}, old)
	if h := e.Health(); h.Model != HealthOK {
		t.Fatalf("an old failure is not an outage: %+v", h)
	}
}

func TestEngineLanguage(t *testing.T) {
	if got := (&Engine{}).Language(); got != "" {
		t.Fatalf("zero language %q", got)
	}
}

func TestPhraseFallbacksAreEnglish(t *testing.T) {
	// A locale without a new line falls back to English, never empty.
	var p phrases
	en := localized["en"]
	if p.modelDownLine() != en.modelDown || p.modelTimeoutLine() != en.modelTimeout ||
		p.truncatedLine() != en.truncated || p.sttDownLine() != en.sttDown || p.ttsChatLine() != en.ttsChat {
		t.Fatal("empty phrases must fall back to English")
	}
	if ChatFallbackLine("xx") != en.ttsChat || TranscribeNoticeLine("xx") != en.sttDown {
		t.Fatal("an unknown locale falls back to English")
	}
	if got := (Failure{Kind: FailureKind("odd")}).line("en"); got != en.modelDownLine() {
		t.Fatalf("unknown kind line %q", got)
	}
}

// A room question the model cannot answer is answered in chat with the
// truthful reason, not dropped and not marked unsure.
func TestRoomQuestionModelFailureIsAnsweredTruthfully(t *testing.T) {
	llm := &fakeLLM{reply: func(string, string) (string, error) {
		return "", &meetllm.StatusError{Code: 503}
	}}
	r := newRig(t, testSettings(), llm, fakeRetriever{hits: []Snippet{{Title: "release"}}})
	r.e.Observe(Line{Who: "Bo", Text: "when does the release ship?"})
	rep := r.reply()
	if rep.Trigger != TriggerQuestion || rep.Kind != KindChat || rep.Text != localized["en"].modelDown {
		t.Fatalf("room failure reply %+v", rep)
	}
}

func TestFailureLineWithNilError(t *testing.T) {
	if got := failureLine("en", nil); got != localized["en"].truncated {
		t.Fatalf("nil error line %q", got)
	}
}
