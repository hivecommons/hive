package betty

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The deterministic latency harness: a fake model with a fixed delay and a
// fake retriever with a fixed delay, timed on the wall clock. A regression
// that puts the model back in front of a direct answer, or that lets the
// prompt grow without bound, shows up here as a failed latency assertion
// rather than in production.

func newRealRig(t *testing.T, s Settings, llm *fakeLLM, rs ...Retriever) *rig {
	t.Helper()
	r := &rig{t: t, llm: llm, drops: &drops{m: map[string]int{}}}
	d := Deps{Retrievers: rs, Now: time.Now, OnDrop: r.drops.add, Logger: slog.New(slog.DiscardHandler)}
	if llm != nil {
		d.LLM = llm
	}
	r.e = New(s, d)
	r.e.Start(context.Background())
	t.Cleanup(r.e.Close)
	return r
}

// A question the direct source answers is answered without the model, well
// inside the first-audio target; the model path pays its delay.
func TestDirectFirstBeatsModel(t *testing.T) {
	slow := &fakeLLM{reply: func(string, string) (string, error) {
		<-time.After(600 * time.Millisecond)
		return `{"answer":"It is cold.","confidence":0.9}`, nil
	}}
	s := testSettings()
	s.AckDelay = DefaultAckDelay
	direct := newRealRig(t, s, slow, fakeRetriever{hits: []Snippet{{Source: "knowledge", Title: "Release", Text: "The release ships Friday."}}})
	start := time.Now()
	direct.e.Observe(Line{Who: "Bo", Text: "Betty, what's 12 times 7?", Spoken: true})
	rep := direct.reply()
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("direct answer took %v, want under 500ms", d)
	}
	if slow.n() != 0 {
		t.Fatalf("the model was called %d times for a direct answer", slow.n())
	}
	if rep.Timing == nil || rep.Timing.Source != SourceDirect || rep.Timing.BudgetMS != DirectBudget.Milliseconds() {
		t.Fatalf("timing %+v", rep.Timing)
	}
	if rep.Text != "12 times 7 is 84." {
		t.Fatalf("answer %q", rep.Text)
	}

	model := newRealRig(t, s, slow, fakeRetriever{hits: []Snippet{{Source: "knowledge", Title: "Release", Text: "The release ships Friday."}}})
	start = time.Now()
	model.e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?", Spoken: true})
	model.reply()
	if d := time.Since(start); d < 600*time.Millisecond {
		t.Fatalf("model answer took %v, the fake model's delay is 600ms", d)
	}
	if slow.n() != 1 {
		t.Fatalf("model calls %d", slow.n())
	}
}

// A direct answer is not preceded by an acknowledgement even on a meeting
// with immediate acks: the answer itself is the first audio.
func TestDirectAnswerHasNoAck(t *testing.T) {
	s := testSettings()
	s.AckDelay = 0
	llm := &fakeLLM{}
	r := newRealRig(t, s, llm, fakeRetriever{hits: []Snippet{{Source: "knowledge", Title: "Release", Text: "The release ships Friday."}}})
	r.e.Observe(Line{Who: "Bo", Text: "Betty, what's 12 times 7?", Spoken: true})
	rep := r.reply()
	if rep.Trigger == TriggerAck {
		t.Fatalf("answer was preceded by an ack: %+v", rep)
	}
	if rep.Trigger != TriggerAddressed || rep.Timing == nil || rep.Timing.Source != SourceDirect {
		t.Fatalf("reply %+v timing %+v", rep, rep.Timing)
	}
}

// countingRetriever counts its calls, so the cache's effect is visible.
type countingRetriever struct {
	n    atomic.Int32
	hits []Snippet
}

func (*countingRetriever) Name() string { return "counting" }

func (c *countingRetriever) Retrieve(context.Context, string, []string, int) []Snippet {
	c.n.Add(1)
	return c.hits
}

// The same question asked twice in a meeting retrieves once.
func TestRetrievalCacheServed(t *testing.T) {
	cr := &countingRetriever{hits: []Snippet{{Source: "knowledge", Title: "Release", Text: "The release ships Friday."}}}
	r := newRealRig(t, testSettings(), &fakeLLM{}, cr)
	r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?"})
	first := r.reply()
	r.e.Observe(Line{Who: "Ada", Text: "Betty, when does the release ship?"})
	second := r.reply()
	if cr.n.Load() != 1 {
		t.Fatalf("retrieved %d times, want once", cr.n.Load())
	}
	if first.Timing.CacheHit {
		t.Fatal("the first retrieval was a cache hit")
	}
	if !second.Timing.CacheHit {
		t.Fatalf("the second retrieval was not a cache hit: %+v", second.Timing)
	}
}

// The prompt has a bounded size no matter how much context retrieval returns.
func TestPromptIsBounded(t *testing.T) {
	long := strings.Repeat("a useful fact. ", 120) // 1800 runes per snippet
	var hits []Snippet
	for i := 0; i < 12; i++ {
		hits = append(hits, Snippet{Source: "knowledge", Title: "fact", Text: long})
	}
	llm := &fakeLLM{}
	r := newRealRig(t, testSettings(), llm, fakeRetriever{hits: hits})
	r.e.Observe(Line{Who: "Bo", Text: "Betty, what do we know about the release?"})
	rep := r.reply()
	prompt := llm.last().prompt
	if n := len(prompt); n > 6000 {
		t.Fatalf("prompt is %d bytes", n)
	}
	if rep.Timing.PromptBytes != len(prompt) {
		t.Fatalf("timing prompt bytes %d, prompt %d", rep.Timing.PromptBytes, len(prompt))
	}
	if rep.Timing.SnippetCount > maxPromptSnippets {
		t.Fatalf("%d snippets in timing", rep.Timing.SnippetCount)
	}
}

// The fast model is used for spoken answers when one is configured, and the
// normal model keeps chat answers.
type fastLLM struct {
	fakeLLM
	fastCalls atomic.Int32
}

func (f *fastLLM) CompleteFast(ctx context.Context, system, prompt string) (string, error) {
	f.fastCalls.Add(1)
	return f.Complete(ctx, system, prompt)
}

func TestFastModelOnlyForVoice(t *testing.T) {
	f := &fastLLM{}
	s := testSettings()
	s.AckDelay = DefaultAckDelay
	d := Deps{LLM: f, Retrievers: []Retriever{fakeRetriever{hits: []Snippet{{Source: "knowledge", Title: "Release", Text: "The release ships Friday."}}}},
		Now: time.Now, Logger: slog.New(slog.DiscardHandler)}
	e := New(s, d)
	e.Start(context.Background())
	t.Cleanup(e.Close)
	e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?", Spoken: true})
	select {
	case <-e.Replies():
	case <-time.After(5 * time.Second):
		t.Fatal("no reply")
	}
	if f.fastCalls.Load() != 1 {
		t.Fatalf("fast calls %d, want 1", f.fastCalls.Load())
	}
	e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?"})
	select {
	case <-e.Replies():
	case <-time.After(5 * time.Second):
		t.Fatal("no reply")
	}
	if f.fastCalls.Load() != 1 {
		t.Fatalf("fast calls %d after a chat answer, want 1", f.fastCalls.Load())
	}
	if f.n() != 2 {
		t.Fatalf("normal calls %d, want 2", f.n())
	}
}
