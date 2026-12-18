package betty

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func feedAll(x *answerExtractor, pieces ...string) []string {
	var out []string
	for _, p := range pieces {
		out = append(out, x.Feed(p)...)
	}
	return out
}

func TestAnswerExtractorSentences(t *testing.T) {
	raw := `{"answer":"It ships Friday. The release is green! Is that all?","confidence":0.9}` + "\n"
	cases := map[string][]string{
		"one piece": {raw},
		"per byte": func() []string {
			parts := make([]string, 0, len(raw))
			for _, r := range raw {
				parts = append(parts, string(r))
			}
			return parts
		}(),
		"sentence chunks": {`{"answer":"It ships Friday. `, `The release is green! `, `Is that all?"`, `,"confidence":0.9}`},
	}
	want := []string{"It ships Friday.", "The release is green!", "Is that all?"}
	for name, pieces := range cases {
		x := &answerExtractor{}
		if got := feedAll(x, pieces...); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: sentences %q, want %q", name, got, want)
		}
	}
}

func TestAnswerExtractorEscapes(t *testing.T) {
	raw := `{"answer":"He said \"go\". Back\\slash. Line\nbreak. Done,"confidence":1}`
	x := &answerExtractor{}
	got := feedAll(x, raw)
	// The answer's closing quote ends the last fragment: "Done," is a
	// sentence boundary even without a terminator.
	want := []string{`He said "go".`, `Back\slash.`, "Line break.", "Done,"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sentences %q, want %q", got, want)
	}
}

func TestAnswerExtractorUnicodeAcrossDeltas(t *testing.T) {
	// The é of "café" (its two UTF-8 bytes) arrives split across deltas.
	parts := []string{`{"answer":"Le caf` + "\xc3", "\xa9 ouvre. Bien.\"}"}
	x := &answerExtractor{}
	if got := feedAll(x, parts...); !reflect.DeepEqual(got, []string{"Le café ouvre.", "Bien."}) {
		t.Fatalf("sentences %q", got)
	}
}

func TestAnswerExtractorTolerance(t *testing.T) {
	cases := map[string]string{
		"no json":          "I think it ships Friday.",
		"answer not a key": `{"clarify":"which answer?","confidence":1}`,
		"answer not text":  `{"answer": 42, "confidence": 1}`,
		"bad escape":       `{"answer":"bad \q thing.","confidence":1}`,
	}
	for name, raw := range cases {
		x := &answerExtractor{}
		if got := feedAll(x, raw); len(got) != 0 {
			t.Errorf("%s: sentences %q, want none", name, got)
		}
	}
}

func TestAnswerExtractorAbbreviation(t *testing.T) {
	x := &answerExtractor{}
	got := feedAll(x, `{"answer":"Version 3.14 ships Friday. Yes."}`)
	if !reflect.DeepEqual(got, []string{"Version 3.14 ships Friday.", "Yes."}) {
		t.Fatalf("sentences %q", got)
	}
}

// streamLLM reports its reply in pieces through CompleteStream.
type streamLLM struct {
	pieces []string
	reply  string
	mu     sync.Mutex
	calls  int
}

func (l *streamLLM) Complete(context.Context, string, string) (string, error) {
	l.mu.Lock()
	l.calls++
	l.mu.Unlock()
	return l.reply, nil
}

func (l *streamLLM) CompleteStream(_ context.Context, _, _ string, onText func(string)) (string, error) {
	l.mu.Lock()
	l.calls++
	l.mu.Unlock()
	for _, p := range l.pieces {
		onText(p)
	}
	return l.reply, nil
}

func TestStreamingSpokenAnswer(t *testing.T) {
	const reply = `{"answer":"It ships Friday. The build is green.","confidence":0.9,"needs_research":false,"sources":[1]}`
	llm := &streamLLM{
		pieces: []string{`{"answer":"It ships `, `Friday. The build `, `is green.","confidence":0.9,"needs_research":false,"sources":[1]}`},
		reply:  reply,
	}
	s := testSettings()
	s.StreamReplies = true
	var mu sync.Mutex
	var spoken []string
	e := New(s, Deps{LLM: llm, Retrievers: []Retriever{fakeRetriever{hits: []Snippet{{Source: "knowledge", Title: "Release", Text: "The release ships Friday."}}}},
		Logger: nil, Now: time.Now})
	e.SetStreamSpeak(func(_ context.Context, text string) bool {
		mu.Lock()
		spoken = append(spoken, text)
		mu.Unlock()
		return true
	})
	e.Start(context.Background())
	t.Cleanup(e.Close)

	e.Observe(Line{Who: "Ana", Text: "Betty, tell us out loud when the release ships?", Spoken: true})
	var rep Reply
	deadline := time.After(5 * time.Second)
	for rep.Trigger != TriggerAddressed {
		select {
		case rep = <-e.Replies():
		case <-deadline:
			t.Fatal("no addressed reply")
		}
	}
	mu.Lock()
	got := append([]string(nil), spoken...)
	mu.Unlock()
	if !reflect.DeepEqual(got, []string{"It ships Friday.", "The build is green."}) {
		t.Fatalf("spoken %q", got)
	}
	if !rep.Streamed || rep.Spoken != "It ships Friday. The build is green." {
		t.Fatalf("reply %+v", rep)
	}
	if rep.Text != "It ships Friday. The build is green." {
		t.Fatalf("record %q", rep.Text)
	}
}

func TestStreamingFallsBackWhenVoiceRefused(t *testing.T) {
	llm := &streamLLM{
		pieces: []string{`{"answer":"It ships Friday.","confidence":0.9,"needs_research":false,"sources":[1]}`},
		reply:  `{"answer":"It ships Friday.","confidence":0.9,"needs_research":false,"sources":[1]}`,
	}
	s := testSettings()
	s.StreamReplies = true
	e := New(s, Deps{LLM: llm, Retrievers: []Retriever{fakeRetriever{hits: []Snippet{{Source: "knowledge", Title: "Release"}}}}, Now: time.Now})
	// The session refuses every sentence (voice off): the ordinary reply
	// path must run and it must not claim to have been streamed.
	e.SetStreamSpeak(func(context.Context, string) bool { return false })
	e.Start(context.Background())
	t.Cleanup(e.Close)

	e.Observe(Line{Who: "Ana", Text: "Betty, tell us out loud when the release ships?", Spoken: true})
	var rep Reply
	deadline := time.After(5 * time.Second)
	for rep.Trigger != TriggerAddressed {
		select {
		case rep = <-e.Replies():
		case <-deadline:
			t.Fatal("no addressed reply")
		}
	}
	if rep.Streamed || rep.Spoken != "" || rep.Kind != KindVoice {
		t.Fatalf("reply %+v", rep)
	}
	if !strings.Contains(rep.Text, "It ships Friday.") {
		t.Fatalf("record %q", rep.Text)
	}
}

func TestStreamingToggleOffUsesComplete(t *testing.T) {
	llm := &streamLLM{reply: `{"answer":"It ships Friday.","confidence":0.9,"needs_research":false,"sources":[1]}`}
	s := testSettings() // StreamReplies off
	e := New(s, Deps{LLM: llm, Retrievers: []Retriever{fakeRetriever{hits: []Snippet{{Source: "knowledge", Title: "Release"}}}}, Now: time.Now})
	e.SetStreamSpeak(func(context.Context, string) bool { return true })
	e.Start(context.Background())
	t.Cleanup(e.Close)
	e.Observe(Line{Who: "Ana", Text: "Betty, tell us out loud when the release ships?", Spoken: true})
	var rep Reply
	deadline := time.After(5 * time.Second)
	for rep.Trigger != TriggerAddressed {
		select {
		case rep = <-e.Replies():
		case <-deadline:
			t.Fatal("no addressed reply")
		}
	}
	if rep.Streamed {
		t.Fatalf("toggled off, but reply streamed: %+v", rep)
	}
}

// The streaming path is not used for a chat answer.
func TestStreamingOnlyForVoice(t *testing.T) {
	llm := &streamLLM{reply: `{"answer":"It ships Friday.","confidence":0.9,"needs_research":false,"sources":[1]}`}
	s := testSettings()
	s.StreamReplies = true
	var spoken int
	e := New(s, Deps{LLM: llm, Retrievers: []Retriever{fakeRetriever{hits: []Snippet{{Source: "knowledge", Title: "Release"}}}}, Now: time.Now})
	e.SetStreamSpeak(func(context.Context, string) bool { spoken++; return true })
	e.Start(context.Background())
	t.Cleanup(e.Close)
	e.Observe(Line{Who: "Ana", Text: "Betty, when does the release ship?", Spoken: false})
	var rep Reply
	deadline := time.After(5 * time.Second)
	for rep.Trigger != TriggerAddressed {
		select {
		case rep = <-e.Replies():
		case <-deadline:
			t.Fatal("no addressed reply")
		}
	}
	if spoken != 0 || rep.Streamed {
		t.Fatalf("chat answer streamed: spoken %d, reply %+v", spoken, rep)
	}
}
