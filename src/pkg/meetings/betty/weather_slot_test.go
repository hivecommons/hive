package betty

import (
	"strings"
	"testing"
	"time"
)

// The place answer to "Which city or town do you mean?" usually carries a
// lead-in ("I'm in ...", "Actually make that ..."), which the geocoder cannot
// find if it is kept in the rewritten query (hive meeting
// mtg-caf2e93745b8, 2026-12-04: "weather in i'm in raleigh north carolina"
// returned no results).
func TestPlaceFromSlot(t *testing.T) {
	cases := map[string]string{
		"I'm in Raleigh, North Carolina.":      "raleigh north carolina",
		"Actually make that Carmel, New York.": "carmel new york",
		"I live in Berlin.":                    "berlin",
		"New York.":                            "new york",
		"Carmel ny.":                           "carmel ny",
		"In Raleigh, North Carolina.":          "raleigh north carolina",
		"It's Carmel, New York.":               "carmel new york",
	}
	for in, want := range cases {
		if got := placeFromSlot(in); got != want {
			t.Errorf("placeFromSlot(%q) = %q, want %q", in, got, want)
		}
	}
}

// A correction ("Actually make that Carmel, New York.") fills the pending
// place slot with the place alone, so the direct weather source answers it.
func TestWeatherCitySlotStripsLeadIn(t *testing.T) {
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

	r.e.Observe(Line{Who: "andy", Text: "What is the weather going to be like tomorrow?", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("ack %+v", rep)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed || !strings.Contains(rep.Text, "Which city or town do you mean?") {
		t.Fatalf("the place question %+v", rep)
	}

	r.e.Observe(Line{Who: "andy", Text: "Actually make that Carmel, New York.", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("ack %+v", rep)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed || !strings.Contains(rep.Text, "9.4 celsius") {
		t.Fatalf("the city answer must come from the direct weather source: %+v", rep)
	}
	qs := rec.queries()
	if len(qs) != 2 {
		t.Fatalf("queries %v", qs)
	}
	if qs[1] != "weather in carmel new york" {
		t.Fatalf("the place slot must drop its lead-in, got %q", qs[1])
	}
}
