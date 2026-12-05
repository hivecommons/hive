package betty

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Regression tests seeded from the live 1:1 battery (testing-betty,
// 2026-12-04 ~18:35-18:43 EST): the design thread leaked into a weather
// follow-up (#21474), weather follow-ups (a weekend forecast, a "make that"
// place correction) failed (#21475), and the design summary was incomplete
// and cut mid-sentence (#21470).

// qaWeatherWeb fakes Open-Meteo and the National Weather Service for
// Raleigh, North Carolina (KRDU) and Carmel, New York (KPOU), with a
// seven-day forecast whose weekend is 2026-11-21/22.
func qaWeatherWeb(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	var srv *httptest.Server
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	mux.HandleFunc("/v1/search", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("name") {
		case "raleigh":
			write(w, `{"results":[{"name":"Raleigh","admin1":"North Carolina","country":"United States","country_code":"US","latitude":35.7796,"longitude":-78.6382}]}`)
		case "carmel":
			write(w, `{"results":[
				{"name":"Carmel","admin1":"Indiana","country":"United States","country_code":"US","latitude":39.978,"longitude":-86.118},
				{"name":"Carmel","admin1":"New York","country":"United States","country_code":"US","latitude":41.4301,"longitude":-73.6801}]}`)
		case "albany":
			write(w, `{"results":[{"name":"Albany","admin1":"New York","country":"United States","country_code":"US","latitude":42.6526,"longitude":-73.7562}]}`)
		default:
			write(w, `{"generationtime_ms":0.1}`)
		}
	})
	mux.HandleFunc("/v1/forecast", func(w http.ResponseWriter, r *http.Request) {
		lat := r.URL.Query().Get("latitude")
		if lat != "41.4301" && lat != "35.7796" {
			http.Error(w, "wrong place", http.StatusBadRequest)
			return
		}
		write(w, `{"current":{"time":"2026-11-18T07:15","temperature_2m":3.9,"apparent_temperature":1,"weather_code":0,"wind_speed_10m":5,"relative_humidity_2m":70},
			"daily":{"time":["2026-11-18","2026-11-19","2026-11-20","2026-11-21","2026-11-22","2026-11-23","2026-11-24"],
			"temperature_2m_max":[17,12,13,14,15,16,17],"temperature_2m_min":[3.9,5,6,7,8,9,10],
			"weather_code":[0,1,2,3,61,63,3]}}`)
	})
	mux.HandleFunc("/points/", func(w http.ResponseWriter, r *http.Request) {
		station := "KPOU"
		if strings.Contains(r.URL.Path, "35.77") {
			station = "KRDU"
		}
		write(w, `{"properties":{"observationStations":"`+srv.URL+`/stations/`+station+`"}}`)
	})
	mux.HandleFunc("/stations/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/observations/latest") {
			temp, desc := "9.4", "Mostly Cloudy"
			if strings.Contains(r.URL.Path, "KRDU") {
				temp, desc = "18.2", "Clear"
			}
			write(w, `{"properties":{"timestamp":"2026-11-18T11:51:00+00:00","textDescription":"`+desc+`","temperature":{"value":`+temp+`}}}`)
			return
		}
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		write(w, `{"features":[{"id":"`+srv.URL+r.URL.Path+`","properties":{"stationIdentifier":"`+id+`"}}]}`)
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func qaDirect(t *testing.T) (DirectRetriever, *queryRecorder) {
	t.Helper()
	srv := qaWeatherWeb(t)
	now := time.Date(2026, 11, 18, 12, 16, 0, 0, time.UTC)
	d := DirectRetriever{Client: srv.Client(), GeocodeURL: srv.URL, ForecastURL: srv.URL, NWSURL: srv.URL,
		Now: func() time.Time { return now }}
	return d, &queryRecorder{inner: d}
}

// oneOnOneRig enters 1:1 mode and consumes its announcement, so every later
// line is addressed to her like the battery.
func oneOnOneRig(t *testing.T, s Settings, llm *fakeLLM, rs ...Retriever) *rig {
	t.Helper()
	r := newRig(t, s, llm, rs...)
	r.e.ObserveParticipants([]string{"andy"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("mode note %+v", rep)
	}
	return r
}

// TestDesignThreadIdleKnob: the idle window is a resolved persona value with
// a default, so a closed design thread is not kept alive for half an hour.
func TestDesignThreadIdleKnob(t *testing.T) {
	def := SettingsFrom(config.MeetingsPersonaConfig{}.Resolve())
	if def.DesignThreadIdle != DefaultDesignThreadIdle {
		t.Fatalf("default design thread idle %v, want %v", def.DesignThreadIdle, DefaultDesignThreadIdle)
	}
	// The battery's weather turn came ~8 minutes after the design turn.
	if DefaultDesignThreadIdle >= 8*time.Minute {
		t.Fatalf("the idle window must close before the battery's 8-minute gap: %v", DefaultDesignThreadIdle)
	}
	cfg := config.MeetingsPersonaConfig{DesignThreadIdleS: 45}.Resolve()
	if got := SettingsFrom(cfg).DesignThreadIdle; got != 45*time.Second {
		t.Fatalf("design_thread_idle_s 45 -> %v", got)
	}
}

// TestDesignContextDoesNotLeakIntoWeatherFollowUp (#21474): after the design
// battery, a weather follow-up is answered with the weather slot only. The
// transcript answered "What about the weekend?" with "it's unrelated to the
// claim-feature design we just closed out".
func TestDesignContextDoesNotLeakIntoWeatherFollowUp(t *testing.T) {
	_, rec := qaDirect(t)
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		switch {
		case strings.Contains(prompt, "This weekend"):
			return `{"answer":"This weekend in Carmel, New York: Saturday and Sunday, 14 to 15 celsius (57 to 59 fahrenheit) by day.","confidence":0.9}`, nil
		case strings.Contains(prompt, "Tomorrow (forecast)"):
			return `{"answer":"In Carmel, New York tomorrow the high is 12 celsius (53.6 fahrenheit).","confidence":0.9}`, nil
		}
		return `{"answer":"Two options: one shared claim handler, or two paths. I'd recommend one handler.","confidence":0.8,"design_notes":"Use one shared claim handler for the claim-feature design."}`, nil
	}}
	r := oneOnOneRig(t, oneOnOneSettings(), llm, rec)

	r.e.Observe(Line{Who: "andy", Text: "Betty, I want to design a feature. Let contributors claim issues directly from Discord."})
	if rep := r.reply(); rep.Trigger != TriggerAddressed {
		t.Fatalf("design turn %+v", rep)
	}
	r.e.Observe(Line{Who: "andy", Text: "Betty, what did we decide about the handler?"})
	r.reply()

	// The weather battery starts minutes later: the design thread is stale.
	r.clk.add(DefaultDesignThreadIdle + time.Minute)
	r.e.Observe(Line{Who: "andy", Text: "Betty, what is the weather in Carmel, New York tomorrow?"})
	if rep := r.reply(); rep.Trigger != TriggerAddressed {
		t.Fatalf("weather turn %+v", rep)
	}
	r.e.Observe(Line{Who: "andy", Text: "What about the weekend?"})
	rep := r.reply()
	if rep.Trigger != TriggerAddressed {
		t.Fatalf("weekend follow-up %+v", rep)
	}
	if strings.Contains(rep.Text, "design") || strings.Contains(rep.Text, "claim") || strings.Contains(rep.Text, "unrelated to") {
		t.Fatalf("the weekend answer cited the stale design thread: %q", rep.Text)
	}
	p := llm.last().prompt
	for _, leaked := range []string{"Act as a design collaborator", "Design notes so far", "claim-feature", "claim handler"} {
		if strings.Contains(p, leaked) {
			t.Fatalf("the weekend prompt carries stale design context %q:\n%s", leaked, p)
		}
	}
	if !strings.Contains(p, "This weekend") || !strings.Contains(p, "Saturday") {
		t.Fatalf("the weekend prompt lacks the multi-day forecast:\n%s", p)
	}
	qs := rec.queries()
	last := qs[len(qs)-1]
	if last != "weather in carmel new york this weekend" {
		t.Fatalf("the weekend follow-up must keep the place, got %q (all %v)", last, qs)
	}
}

// TestWeatherWindowBounded: the forecast window is two days by default,
// grows for a weekend or a named day, and never exceeds the seven-day bound.
func TestWeatherWindowBounded(t *testing.T) {
	cases := []struct {
		query   string
		days    int
		weekend bool
	}{
		{"what's the weather in boston", weatherForecastDaysDefault, false},
		{"what's the weather in carmel new york tomorrow", 2, false},
		{"weather in carmel new york this weekend", weatherForecastDaysMax, true},
		{"weather in carmel new york saturday", 7, false},
		{"weather in boston next 5 days", 5, false},
		{"weather in boston next 30 days", weatherForecastDaysMax, false},
	}
	for _, c := range cases {
		got := weatherWindowFor(c.query)
		if got.days != c.days || got.weekend != c.weekend {
			t.Errorf("weatherWindowFor(%q) = %+v, want days=%d weekend=%v", c.query, got, c.days, c.weekend)
		}
	}
}

// TestWeatherWeekendForecast (#21475a): a weather follow-up asking about the
// weekend answers a multi-day forecast for the same place, with the units
// spoken.
func TestWeatherWeekendForecast(t *testing.T) {
	_, rec := qaDirect(t)
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		if strings.Contains(prompt, "This weekend") {
			return `{"answer":"This weekend in Carmel, New York, Saturday is 14.0 celsius (57.2 fahrenheit) and Sunday is 15.0 celsius (59.0 fahrenheit).","confidence":0.9}`, nil
		}
		return `{"answer":"In Carmel, New York tomorrow the high is 12 celsius (53.6 fahrenheit).","confidence":0.9}`, nil
	}}
	r := oneOnOneRig(t, oneOnOneSettings(), llm, rec)

	r.e.Observe(Line{Who: "andy", Text: "Betty, what is the weather in Carmel, New York tomorrow?"})
	r.reply()
	r.e.Observe(Line{Who: "andy", Text: "What about the weekend?"})
	rep := r.reply()

	if !strings.Contains(rep.Text, "This weekend") || !strings.Contains(rep.Text, "Saturday") || !strings.Contains(rep.Text, "Sunday") {
		t.Fatalf("the weekend answer %q", rep.Text)
	}
	p := llm.last().prompt
	for _, want := range []string{"This weekend", "Saturday (forecast)", "Sunday (forecast)", "celsius", "fahrenheit"} {
		if !strings.Contains(p, want) {
			t.Fatalf("the weekend forecast lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "Today (forecast): high 12.0 celsius") {
		t.Fatalf("the weekend window should not be today/tomorrow only:\n%s", p)
	}
	qs := rec.queries()
	if got := qs[len(qs)-1]; got != "weather in carmel new york this weekend" {
		t.Fatalf("query %q", got)
	}
}

// TestWeatherCorrectionReusesDirectSource (#21475b): "Actually make that
// Carmel, New York." after a Raleigh answer reuses the direct weather source
// for the corrected place instead of going to web search.
func TestWeatherCorrectionReusesDirectSource(t *testing.T) {
	_, rec := qaDirect(t)
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		if strings.Contains(prompt, "measured at station KPOU") {
			return `{"answer":"In Carmel, New York it is 9.4 celsius (48.9 fahrenheit), mostly cloudy.","confidence":0.9}`, nil
		}
		return `{"answer":"In Raleigh, North Carolina it is 18.2 celsius (64.8 fahrenheit), clear.","confidence":0.9}`, nil
	}}
	r := oneOnOneRig(t, oneOnOneSettings(), llm, rec)

	r.e.Observe(Line{Who: "andy", Text: "Betty, what is the weather in Raleigh, North Carolina?"})
	if rep := r.reply(); rep.Trigger != TriggerAddressed || !strings.Contains(rep.Text, "18.2 celsius") {
		t.Fatalf("the Raleigh answer %+v", rep)
	}
	r.e.Observe(Line{Who: "andy", Text: "Actually make that Carmel, New York."})
	rep := r.reply()
	if rep.Trigger != TriggerAddressed || !strings.Contains(rep.Text, "9.4 celsius") {
		t.Fatalf("the correction must answer from the direct weather source: %+v", rep)
	}
	if strings.Contains(strings.ToLower(rep.Text), "no live weather data") || strings.Contains(strings.ToLower(rep.Text), "web results") {
		t.Fatalf("the correction fell back to the web path: %q", rep.Text)
	}
	qs := rec.queries()
	if got := qs[len(qs)-1]; got != "weather in carmel new york" {
		t.Fatalf("the correction query %q (all %v)", got, qs)
	}
	if p := llm.last().prompt; !strings.Contains(p, "measured at station KPOU") {
		t.Fatalf("the corrected place's live reading is missing:\n%s", p)
	}
}

// TestDesignSummaryFromBatteryTranscript (#21470): the 11-turn design battery
// records the person's confirmations of her questions as decisions, and
// "summarize the design we just agreed on" names every agreed item and ends
// on a whole sentence.
func TestDesignSummaryFromBatteryTranscript(t *testing.T) {
	notes := map[string]string{
		"slash command or a chat message": "Support claim from both a slash command and a chat message.",
		"assignee":                        "Check the issue assignee before claiming.",
		"sensitive claim":                 "A maintainer must approve a sensitive claim.",
		"how would we test":               "Test with a staging Discord server and a real issue.",
		"smallest useful version":         "MVP: slash-command claim with the assignee check.",
	}
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		for needle, note := range notes {
			if strings.Contains(strings.ToLower(prompt), needle) {
				return `{"answer":"Here is my recommendation.","confidence":0.85,"design_notes":"` + note + `"}`, nil
			}
		}
		return `{"answer":"Let's start with the slash command.","confidence":0.85,"design_notes":"Claims go through one shared handler."}`, nil
	}}
	r := oneOnOneRig(t, oneOnOneSettings(), llm)
	// The battery's opening turn, without the org name: "hive ... issues"
	// also reads as a question about the hive's own state (IsHiveStatusQuestion),
	// which is a separate classification path.
	turns := []string{
		"Betty, I want to design a feature. Let contributors claim issues directly from Discord.",
		"Betty, should they claim from a slash command or a chat message?",
		"Yes, they should be able to claim from a slash command and from a chat message.",
		"Betty, should we check who the issue is assigned to before claiming it?",
		"Yes, add an assignee check before claiming.",
		"Betty, who should approve a sensitive claim?",
		"Agreed, a maintainer should approve a sensitive claim.",
		"Betty, how would we test this before shipping?",
		"Betty, what is the smallest useful version we can build first?",
	}
	for _, text := range turns {
		r.e.Observe(Line{Who: "Ana", Text: text})
		if rep := r.reply(); rep.Trigger != TriggerAddressed {
			t.Fatalf("turn %q -> %+v", text, rep)
		}
	}
	calls := llm.n()
	r.e.Observe(Line{Who: "Ana", Text: "Betty, summarize the design we just agreed on."})
	rep := r.reply()
	if rep.Trigger != TriggerAddressed {
		t.Fatalf("summary %+v", rep)
	}
	if llm.n() != calls {
		t.Fatalf("the summary is from the notes, no model call: %d -> %d", calls, llm.n())
	}
	low := strings.ToLower(rep.Text)
	for _, want := range []string{"slash", "assignee", "approve"} {
		if !strings.Contains(low, want) {
			t.Fatalf("the summary must name %q: %q", want, rep.Text)
		}
	}
	// The person's confirmations of her questions are in the notes (in
	// their words), which the model's own notes never said.
	for _, want := range []string{
		"they should be able to claim from a slash command",
		"add an assignee check",
		"a maintainer should approve a sensitive claim",
	} {
		if !strings.Contains(low, want) {
			t.Fatalf("the summary must carry the confirmed decision %q: %q", want, rep.Text)
		}
	}
	if !strings.HasPrefix(rep.Text, "Here's the design so far:") {
		t.Fatalf("summary opening %q", rep.Text)
	}
	// Never mid-word or mid-sentence: the last rune closes a sentence.
	r1 := []rune(strings.TrimSpace(rep.Text))
	if !strings.ContainsRune(".!?…", r1[len(r1)-1]) {
		t.Fatalf("the summary ends mid-sentence: %q", rep.Text)
	}
	if strings.HasSuffix(low, " need.") || strings.HasSuffix(low, " the.") {
		t.Fatalf("the summary ends on a cut fragment: %q", rep.Text)
	}
	// The confirmation notes are decisions, so the summary says so.
	if !strings.Contains(low, "decision:") {
		t.Fatalf("a confirmed design decision must be recorded as a decision: %q", rep.Text)
	}
}

// TestTrimDesignNoteAtSentenceBoundary: a long note is cut at the last whole
// sentence, never mid-sentence, and a note with no sentence end is cut at a
// word boundary with an ellipsis.
func TestTrimDesignNoteAtSentenceBoundary(t *testing.T) {
	long := strings.Repeat("Slash claims go through the shared handler. ", 10)
	got := trimDesignNote(long, maxDesignNoteRunes)
	if len([]rune(got)) > maxDesignNoteRunes {
		t.Fatalf("note %d runes over %d", len([]rune(got)), maxDesignNoteRunes)
	}
	if !strings.HasSuffix(got, ".") {
		t.Fatalf("the note must end on a whole sentence: %q", got)
	}
	if strings.HasSuffix(got, " the.") || strings.HasSuffix(got, " shared.") {
		t.Fatalf("mid-sentence cut: %q", got)
	}
	noEnd := strings.Repeat("claim ", 100)
	got = trimDesignNote(noEnd, maxDesignNoteRunes)
	if len([]rune(got)) > maxDesignNoteRunes || !strings.HasSuffix(got, "…") {
		t.Fatalf("word-boundary cut with ellipsis: %q", got)
	}
	if strings.HasSuffix(got, "clai…") {
		t.Fatalf("cut mid-word: %q", got)
	}
}
