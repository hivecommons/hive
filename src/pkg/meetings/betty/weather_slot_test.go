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

// Weather follow-ups, seeded from the live weather battery
// (hivecommons/hive#21475, testing-betty 2026-12-04): a day or a place said
// after a weather answer continues that weather question, and anything else
// is left alone.
func TestWeatherFollowRewrites(t *testing.T) {
	now := time.Date(2026, 12, 4, 23, 43, 0, 0, time.UTC)
	cases := []struct {
		who, rest, want string
		at              time.Time
		ok              bool
	}{
		{"andy", "what about the weekend", "weather in carmel new york the weekend", now, true},
		{"andy", "and what about saturday", "weather in carmel new york saturday", now, true},
		{"andy", "what's the weather on sunday", "weather in carmel new york sunday", now, true},
		{"andy", "actually make that raleigh north carolina", "weather in raleigh north carolina", now, true},
		{"andy", "what about boston", "weather in boston", now, true},
		{"andy", "what about the risks", "", now, false},
		{"andy", "how about we ship it friday", "", now, false},
		{"andy", "who should approve a claim", "", now, false},
		{"bo", "what about the weekend", "", now, false},
		{"andy", "what about the weekend", "", now.Add(weatherThreadWindow + time.Second), false},
	}
	for _, c := range cases {
		e := &Engine{weatherLast: weatherThread{who: "andy", place: "carmel new york", at: now}}
		trig := Trigger{Rest: c.rest}
		ok := e.weatherFollow(Line{Who: c.who}, &trig, c.at)
		if ok != c.ok || (ok && trig.Rest != c.want) {
			t.Errorf("weatherFollow(%s, %q) = %v, %q; want %v, %q", c.who, c.rest, ok, trig.Rest, c.ok, c.want)
		}
	}
	if weatherDays("weather in carmel new york the weekend") != maxWeatherForecastDays || weatherDays("weather in carmel new york tomorrow") != weatherForecastDays {
		t.Fatal("a weekend question needs the multi-day forecast, a tomorrow question does not")
	}
	if place, ok := weatherPlace("weather in carmel new york the weekend"); !ok || place != "carmel new york" {
		t.Fatalf("the day is not part of the place: %q", place)
	}
}

// After an 11-turn design conversation, "What is the weather in Carmel, New
// York tomorrow?" then "What about the weekend?" (hivecommons/hive#21474,
// #21475): the follow-up is the weather question for the same place, answered
// from the multi-day forecast, with no design context or notes attached.
func TestWeatherWeekendFollowUpAfterDesign(t *testing.T) {
	obs := time.Date(2026, 12, 4, 23, 43, 0, 0, time.UTC)
	srv := nwsWeb(t, "2026-12-04T23:20:00+00:00", "2.1")
	direct := DirectRetriever{Client: srv.Client(), GeocodeURL: srv.URL, ForecastURL: srv.URL, NWSURL: srv.URL,
		Now: func() time.Time { return obs }}
	rec := &queryRecorder{inner: direct}
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		switch {
		case strings.Contains(prompt, "Saturday 2026-12-05"):
			return `{"answer":"This weekend in Carmel, New York: Saturday high 12 celsius, Sunday high 4.5 celsius.","confidence":0.9}`, nil
		case strings.Contains(prompt, "measured at station KPOU"):
			return `{"answer":"Tomorrow in Carmel, New York: high 12 celsius, low 5 celsius.","confidence":0.9}`, nil
		}
		return `{"answer":"I'd let contributors claim with a slash command first.","confidence":0.8,"design_notes":"Decision: claims start with the slash command."}`, nil
	}}
	r := newRig(t, testSettings(), llm, rec)
	r.e.Observe(Line{Who: "andy", Text: "Betty, let's design a feature: contributors claim issues directly from Discord."})
	if rep := r.reply(); !strings.Contains(rep.Text, "slash command") {
		t.Fatalf("design turn %+v", rep)
	}
	r.e.Observe(Line{Who: "andy", Text: "Betty, what is the weather in Carmel, New York tomorrow?"})
	if rep := r.reply(); !strings.Contains(rep.Text, "Tomorrow in Carmel") {
		t.Fatalf("tomorrow %+v", rep)
	}
	r.e.Observe(Line{Who: "andy", Text: "Betty, what about the weekend?"})
	rep := r.reply()
	if !strings.Contains(rep.Text, "Saturday") || !strings.Contains(rep.Text, "Sunday") {
		t.Fatalf("the weekend follow-up must answer from the multi-day forecast: %+v", rep)
	}
	low := strings.ToLower(rep.Text)
	for _, bad := range []string{"design", "claim", "unrelated to", "no weather data"} {
		if strings.Contains(low, bad) {
			t.Fatalf("the weekend answer mentions %q: %q", bad, rep.Text)
		}
	}
	p := llm.last().prompt
	if strings.Contains(p, "Design notes so far") || strings.Contains(p, "Act as a design collaborator") {
		t.Fatalf("design context leaked into the weather follow-up:\n%s", p)
	}
	qs := rec.queries()
	if len(qs) < 1 || qs[len(qs)-1] != "weather in carmel new york the weekend" {
		t.Fatalf("the follow-up must keep the place: %v", qs)
	}
}

// "Actually make that Carmel, New York." right after a Raleigh answer
// (hivecommons/hive#21475): no place question was pending, but the
// correction continues the weather thread and is answered from the direct
// weather source.
func TestWeatherMakeThatCorrection(t *testing.T) {
	now := time.Date(2026, 11, 18, 12, 16, 0, 0, time.UTC)
	srv := nwsWeb(t, "2026-11-18T11:51:00+00:00", "9.4")
	direct := DirectRetriever{Client: srv.Client(), GeocodeURL: srv.URL, ForecastURL: srv.URL, NWSURL: srv.URL,
		Now: func() time.Time { return now }}
	rec := &queryRecorder{inner: direct}
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		if strings.Contains(prompt, "measured at station KPOU") {
			return `{"answer":"In Carmel, New York it is 9.4 celsius and mostly cloudy.","confidence":0.9}`, nil
		}
		return `{"answer":"In Raleigh it is mild.","confidence":0.9}`, nil
	}}
	r := newRig(t, testSettings(), llm, rec)
	r.e.Observe(Line{Who: "andy", Text: "Betty, what is the weather in Raleigh, North Carolina?"})
	r.reply()
	r.e.Observe(Line{Who: "andy", Text: "Betty, actually make that Carmel, New York."})
	if rep := r.reply(); !strings.Contains(rep.Text, "9.4 celsius") {
		t.Fatalf("the correction must answer from the direct weather source: %+v", rep)
	}
	qs := rec.queries()
	if len(qs) != 2 || qs[1] != "weather in carmel new york" {
		t.Fatalf("the correction query, got %v", qs)
	}
}
