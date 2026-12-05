package betty

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// Regression tests seeded from the live Discord meeting (hive's hive,
// 2026-12-04 18:44-18:52 UTC, meeting mtg-4ce67ce96257): the weather city
// follow-up, chit-chat run through the research pipeline, and requests
// addressed to another person.

// queryRecorder keeps every retrieval query a retriever was asked, then
// delegates.
type queryRecorder struct {
	mu    sync.Mutex
	qs    []string
	inner Retriever
}

func (q *queryRecorder) Name() string { return q.inner.Name() }

func (q *queryRecorder) Retrieve(ctx context.Context, query string, terms []string, limit int) []Snippet {
	q.mu.Lock()
	q.qs = append(q.qs, query)
	q.mu.Unlock()
	return q.inner.Retrieve(ctx, query, terms, limit)
}

func (q *queryRecorder) queries() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]string(nil), q.qs...)
}

// "And what's the weather in..." -> "Which city or town do you mean?" ->
// "Carmel, New York.": the follow-up names no weather, but it fills the city
// slot of the pending question, so the direct weather source answers it
// instead of a generic model reply claiming she has no weather data.
func TestWeatherCitySlotCarryover(t *testing.T) {
	now := time.Date(2026, 11, 18, 12, 16, 0, 0, time.UTC)
	srv := nwsWeb(t, "2026-11-18T11:51:00+00:00", "9.4")
	direct := DirectRetriever{Client: srv.Client(), GeocodeURL: srv.URL, ForecastURL: srv.URL, NWSURL: srv.URL,
		Now: func() time.Time { return now }}
	rec := &queryRecorder{inner: direct}
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		if strings.Contains(prompt, "measured at station KPOU") {
			return `{"answer":"In Carmel, New York it is 9.4 celsius and mostly cloudy.","confidence":0.9}`, nil
		}
		return `{"answer":"Which city or town do you mean?","confidence":0.9}`, nil
	}}
	r := newRig(t, oneOnOneSettings(), llm, rec)
	r.e.ObserveParticipants([]string{"andy"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("mode note %+v", rep)
	}

	r.e.Observe(Line{Who: "andy", Text: "And what's the weather in...", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("ack %+v", rep)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed || !strings.Contains(rep.Text, "Which city or town do you mean?") {
		t.Fatalf("the place question %+v", rep)
	}

	r.e.Observe(Line{Who: "andy", Text: "Carmel, New York.", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("ack %+v", rep)
	}
	rep := r.reply()
	if rep.Trigger != TriggerAddressed || !strings.Contains(rep.Text, "9.4 celsius") {
		t.Fatalf("the city answer must come from the direct weather source: %+v", rep)
	}
	if strings.Contains(strings.ToLower(rep.Text), "no weather data") || strings.Contains(strings.ToLower(rep.Text), "no web access") {
		t.Fatalf("the wrong reply came back: %q", rep.Text)
	}
	qs := rec.queries()
	if len(qs) != 2 || !strings.Contains(qs[0], "weather") {
		t.Fatalf("queries %v", qs)
	}
	// The trigger's Rest is normalised words, so the comma is gone; the
	// direct source's splitRegion still reads "carmel new york" as a place.
	if qs[1] != "weather in carmel new york" {
		t.Fatalf("the city slot must produce a weather query, got %q", qs[1])
	}
}

// "Bye-bye.", "Sorry.", "Hello." and "Thanks." are social, not requests: even
// named to her they get no acknowledgement, no research and no model call
// (and so no "I'm not sure, but ..." apology). A farewell gets the one fixed
// goodbye in a group too, never an ack. A real question still answers.
func TestChitChatGetsNoAckOrAnswer(t *testing.T) {
	llm := &fakeLLM{}
	r := newRig(t, testSettings(), llm)
	r.e.ObserveParticipants([]string{"andy", "james"})
	for _, text := range []string{"Betty, bye-bye.", "Betty, sorry.", "Betty, hello.", "Betty, thanks."} {
		r.e.Observe(Line{Who: "andy", Text: text, Spoken: true})
	}
	rep := r.reply()
	if rep.Trigger != TriggerAddressed || rep.Text != phrasesFor("en").goodbyeLine() {
		t.Fatalf("the group farewell must be the fixed goodbye, not an ack: %+v", rep)
	}
	r.none(3 * testWait)
	if llm.n() != 0 {
		t.Fatalf("chit-chat spent a model call: %d", llm.n())
	}
	// The room reaction to the old "On farewell: Bye for now!" answers.
	r.e.Observe(Line{Who: "andy", Text: "Betty, when does the release ship?", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("a real question still gets its ack: %+v", rep)
	}
	rep = r.reply()
	if rep.Trigger != TriggerAddressed || !strings.Contains(rep.Text, "ships Friday") {
		t.Fatalf("a real question still gets its answer: %+v", rep)
	}
	if strings.Contains(strings.ToLower(rep.Text), "not sure") {
		t.Fatal("a chit-chat hedge leaked")
	}
}

// In a 1:1 a farewell gets one short fixed line, not a research ack plus a
// model answer.
func TestOneOnOneFarewellIsALightGoodbye(t *testing.T) {
	llm := &fakeLLM{}
	r := newRig(t, oneOnOneSettings(), llm)
	r.e.ObserveParticipants([]string{"andy"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("mode note %+v", rep)
	}
	r.e.Observe(Line{Who: "andy", Text: "Bye-bye.", Spoken: true})
	rep := r.reply()
	if rep.Trigger != TriggerAddressed || rep.Kind != KindVoice || rep.Text != phrasesFor("en").goodbyeLine() {
		t.Fatalf("goodbye %+v", rep)
	}
	r.none(testWait)
	if llm.n() != 0 {
		t.Fatal("the goodbye must not call the model")
	}
}

// "Hey James, how are you? I'm just-" is for James: it gets neither the
// spoken ack ("Checking that now.") nor an answer that says "That was
// addressed to James, not me", even where the 1:1 reading made the line look
// like hers.
func TestLineAddressedToAnotherPersonIsIgnored(t *testing.T) {
	llm := &fakeLLM{}
	r := newRig(t, oneOnOneSettings(), llm)
	r.e.ObserveParticipants([]string{"andy"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("mode note %+v", rep)
	}
	// James joins and says hello (a greeting, also no reply); his name is now
	// in the meeting.
	r.e.Observe(Line{Who: "james", Text: "Hello.", Spoken: true})
	r.e.Observe(Line{Who: "andy", Text: "Hey James, how are you? I'm just-", Spoken: true})
	r.none(3 * testWait)
	if llm.n() != 0 {
		t.Fatalf("a line addressed to James spent a model call: %d", llm.n())
	}
	r.waitDrop("addressed_elsewhere")
}

// A request that only the 1:1 reading made hers is dropped, unacknowledged
// and unanswered, once others join while it is in flight.
func TestUnnamedRequestDroppedWhenOthersJoin(t *testing.T) {
	s := oneOnOneSettings()
	s.AckDelay = time.Hour // neither an immediate ack nor the watchdog
	llm := answerLLM()
	r := newRig(t, s, llm, fakeRetriever{hits: []Snippet{{Source: "knowledge", Title: "Release", Text: "It ships Friday."}}, delay: 150 * time.Millisecond})
	r.e.ObserveParticipants([]string{"andy"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("mode note %+v", rep)
	}
	r.e.Observe(Line{Who: "andy", Text: "when does the release ship?", Spoken: true})
	r.clk.add(oneOnOneDebounce + time.Second)
	r.e.ObserveParticipants([]string{"andy", "james"})
	rep := r.reply()
	if rep.Trigger != TriggerMode || rep.Text != phrasesFor("en").oneOnOneLeave {
		t.Fatalf("leave note %+v", rep)
	}
	r.waitDrop("not_addressed")
	r.none(2 * testWait)
	if llm.n() != 0 {
		t.Fatalf("an unnamed 1:1 request was answered after others joined: %d", llm.n())
	}
}
