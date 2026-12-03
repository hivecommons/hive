package betty

import (
	"strings"
	"testing"
)

// An addressed request that could mean more than one thing is asked back
// about; a room question nobody addressed to her never is.
func TestAnswerPromptAsksBack(t *testing.T) {
	addr := answerPrompt(modeAddressed, "Bo", "Betty, when does the upgrade finish?", nil, nil, false)
	for _, want := range []string{"asking beats guessing", `"clarify"`, "Set needs_research to false when you set clarify",
		"never also put the question in answer"} {
		if !strings.Contains(addr, want) {
			t.Errorf("addressed prompt missing %q:\n%s", want, addr)
		}
	}
	room := answerPrompt(modeQuestion, "Bo", "when does the upgrade finish?", nil, nil, false)
	if !strings.Contains(room, "never ask a question back") || !strings.Contains(room, "leave clarify empty") {
		t.Fatalf("a room question must not ask back:\n%s", room)
	}
}

func TestComposeAnswer(t *testing.T) {
	ans := Answer{Answer: "Assuming you mean the OKE control plane, it finishes Thursday.",
		Clarify: "Did you mean the control plane or the nodes?"}
	chat := composeAnswer(ans, false, false)
	if !strings.Contains(chat, "Assuming you mean the OKE control plane") || !strings.HasSuffix(chat, "Did you mean the control plane or the nodes?") {
		t.Fatalf("chat: %q", chat)
	}
	voice := composeAnswer(ans, true, false)
	if !strings.Contains(voice, "it finishes Thursday") || !strings.HasSuffix(voice, "nodes?") || len([]rune(voice)) > VoiceMaxChars {
		t.Fatalf("voice: %q", voice)
	}
	// A long answer gives up sentences so the question still fits.
	long := Answer{Answer: "Assuming staging. The release ships Friday. It was delayed by the cert.",
		Clarify: "Staging or production?"}
	if got := composeAnswer(long, false, false); strings.Contains(got, "delayed") || !strings.HasSuffix(got, "Staging or production?") {
		t.Fatalf("chat with a long answer: %q", got)
	}
	// The question alone is a whole reply (the thoughts path).
	if got := composeAnswer(Answer{Clarify: "What about the deploy?"}, true, false); got != "What about the deploy?" {
		t.Fatalf("question alone: %q", got)
	}
	// Only the first question is asked back.
	two := composeAnswer(Answer{Answer: "It ships Friday.", Clarify: "Staging or production? And when?"}, false, false)
	if !strings.HasSuffix(two, "Staging or production?") || strings.Contains(two, "And when?") {
		t.Fatalf("one question only: %q", two)
	}
	// A degraded reply has one sentence: the answer, which names the
	// assumption, keeps it.
	deg := composeAnswer(ans, false, true)
	if !strings.Contains(deg, "Assuming you mean the OKE control plane") || strings.Contains(deg, "Did you mean") {
		t.Fatalf("degraded: %q", deg)
	}
	// Without a question it is the clipped answer alone.
	if got := composeAnswer(Answer{Answer: "It ships Friday."}, false, false); got != "It ships Friday." {
		t.Fatalf("answer alone: %q", got)
	}
}

// An underspecified addressed request is answered on its best reading with
// the assumption named and the one question asked back, and never starts a
// deep dive on a guess.
func TestAddressedClarifyInsteadOfDeepDive(t *testing.T) {
	llm := &fakeLLM{reply: func(string, string) (string, error) {
		return `{"answer":"Assuming you mean the OKE control plane, it finishes Thursday.","confidence":0.4,"needs_research":true,"clarify":"Did you mean the control plane or the nodes?"}`, nil
	}}
	r := newRigWith(t, testSettings(), llm, func(d *Deps) { d.CanResearch = true })
	r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the upgrade finish?"})
	a := r.reply()
	if a.Research != "" || a.NeedsResearch {
		t.Fatalf("a request asked back about must not start a deep dive: %+v", a)
	}
	if !strings.Contains(a.Text, "Assuming you mean the OKE control plane") || !strings.HasSuffix(a.Text, "Did you mean the control plane or the nodes?") {
		t.Fatalf("answer plus question: %q", a.Text)
	}
	if a.Trigger != TriggerAddressed || a.Kind != KindChat {
		t.Fatalf("%+v", a)
	}
}

// A spoken request asked back about still fits the spoken caps: one
// sentence of answer, one question.
func TestAddressedSpokenClarify(t *testing.T) {
	llm := &fakeLLM{reply: func(string, string) (string, error) {
		return `{"answer":"Assuming you mean staging, it ships Friday.","confidence":0.9,"clarify":"Staging or production?"}`, nil
	}}
	r := newRigWith(t, testSettings(), llm, func(d *Deps) { d.CanResearch = true })
	r.e.Observe(Line{Who: "Ana", Text: "Betty, when does it ship?", Spoken: true})
	if a := r.reply(); a.Trigger != TriggerAck {
		t.Fatalf("ack first: %+v", a)
	}
	a := r.reply()
	if a.Kind != KindVoice {
		t.Fatalf("%+v", a)
	}
	if !strings.Contains(a.Text, "it ships Friday") || !strings.HasSuffix(a.Text, "Staging or production?") {
		t.Fatalf("spoken answer plus question: %q", a.Text)
	}
	if clipSentences(a.Text, VoiceMaxSentences, VoiceMaxChars) != a.Text {
		t.Fatalf("must be at most two sentences: %q", a.Text)
	}
}

// The thoughts path may come back as only a question.
func TestSpokenThoughtsClarifyOnly(t *testing.T) {
	llm := &fakeLLM{reply: func(string, string) (string, error) {
		return `{"answer":"","confidence":1,"clarify":"What about the deploy?"}`, nil
	}}
	r := newRigWith(t, testSettings(), llm, func(d *Deps) { d.CanResearch = true })
	r.e.Observe(Line{Who: "Ana", Text: "the deploy is still blocked"})
	r.e.Observe(Line{Who: "Bo", Text: "Betty?", Spoken: true})
	if a := r.reply(); a.Trigger != TriggerAck {
		t.Fatalf("ack first: %+v", a)
	}
	a := r.reply()
	if a.Kind != KindVoice || !strings.Contains(a.Text, "What about the deploy?") || a.Research != "" {
		t.Fatalf("question alone: %+v", a)
	}
}
