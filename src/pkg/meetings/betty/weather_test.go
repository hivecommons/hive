package betty

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Regression tests seeded from the live 8 dB-noise battery (2026-12-06):
// "Betty, what is the weather in Albany?" was answered "A web search just now
// didn't turn up current weather for Albany". The direct forecast HAD run (the
// retrieval log showed a National Weather Service answer), but the local
// knowledge and code-map hits ahead of it in the retrieval chain filled the
// prompt's snippet cap, so the forecast never reached the model. A bare
// single-word city also geocodes to several far-apart cities that share the
// name, which must be disambiguated rather than silently picking one.

// weatherWeb is a fake Open-Meteo geocoder/forecast for a weather test: the
// geocoder answers each name with the configured results and the forecast
// always answers for the first one. There is no station reading (NWS points
// is a 404), so the labelled forecast-model estimate is used.
type weatherWeb struct {
	srv     *httptest.Server
	geocode atomic.Int32
}

func newWeatherWeb(t *testing.T, results map[string]string) *weatherWeb {
	t.Helper()
	w := &weatherWeb{}
	mux := http.NewServeMux()
	write := func(rw http.ResponseWriter, body string) {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(body))
	}
	mux.HandleFunc("/v1/search", func(rw http.ResponseWriter, r *http.Request) {
		w.geocode.Add(1)
		body, ok := results[r.URL.Query().Get("name")]
		if !ok {
			body = `{"generationtime_ms":0.1}`
		}
		write(rw, body)
	})
	mux.HandleFunc("/v1/forecast", func(rw http.ResponseWriter, r *http.Request) {
		write(rw, `{"current":{"time":"2026-12-06T09:00","temperature_2m":1.0,"apparent_temperature":-2.0,"weather_code":0,"wind_speed_10m":5,"relative_humidity_2m":60},
			"daily":{"time":["2026-12-06","2026-12-07"],"temperature_2m_max":[3,4],"temperature_2m_min":[-2,-1],"weather_code":[0,1]}}`)
	})
	// No station: the forecast-model estimate is used.
	mux.HandleFunc("/points/", func(rw http.ResponseWriter, _ *http.Request) {
		http.Error(rw, "no station", http.StatusNotFound)
	})
	w.srv = httptest.NewServer(mux)
	t.Cleanup(w.srv.Close)
	return w
}

func (w *weatherWeb) direct() DirectRetriever {
	return DirectRetriever{Client: w.srv.Client(), GeocodeURL: w.srv.URL, ForecastURL: w.srv.URL, NWSURL: w.srv.URL}
}

// albanyNY is the capital of New York, the first "Albany" the real geocoder
// returns.
const albanyNY = `{"name":"Albany","admin1":"New York","country":"United States","country_code":"US","latitude":42.65258,"longitude":-73.75623}`

// weatherNoise is what a live meeting's local retrievers return for a weather
// question: code-map and knowledge lines that mention "weather" but carry no
// forecast. There are maxPromptSnippets of them, so before the fix they filled
// the whole prompt context.
func weatherNoise() []Snippet {
	return []Snippet{
		{Source: "code map", Title: "direct_weather.go", Text: "weather question geocode forecast"},
		{Source: "code map", Title: "direct.go", Text: "weather direct source"},
		{Source: "code map", Title: "web.go", Text: "weather place"},
		{Source: "code map", Title: "persona.go", Text: "weather note"},
		{Source: "code map", Title: "queue.go", Text: "weather slot"},
		{Source: "knowledge", Title: "Weather", Text: "a weather doc"},
	}
}

// answeredAddressed reads replies until the addressed answer (an immediate ack
// may come first on a spoken line).
func answeredAddressed(t *testing.T, r *rig) Reply {
	t.Helper()
	for i := 0; i < 3; i++ {
		rep := r.reply()
		if rep.Trigger == TriggerAddressed {
			return rep
		}
	}
	t.Fatal("no addressed answer")
	return Reply{}
}

// TestBareCityWeatherReachesDirectSource: the live path, from an addressed
// line through the retrieval chain to the model, keeps the direct forecast
// even when local sources fill the prompt cap. A bare single-word city
// ("Albany") must reach the direct source, not a web-search miss.
func TestBareCityWeatherReachesDirectSource(t *testing.T) {
	web := newWeatherWeb(t, map[string]string{
		"albany": `{"results":[` + albanyNY + `]}`,
	})
	direct := web.direct()
	rtr := WebRetriever{BaseURL: web.srv.URL, Client: web.srv.Client(), Guard: NewWebGuard("Betty", []string{"betty"}, nil), Direct: &direct}
	var prompt string
	llm := &fakeLLM{reply: func(_, p string) (string, error) {
		prompt = p
		return `{"answer":"In Albany, New York it is 1 celsius (33.8 fahrenheit) with clear sky.","confidence":0.9}`, nil
	}}
	r := newRig(t, testSettings(), llm, fakeRetriever{hits: weatherNoise()}, rtr)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, what is the weather in Albany?", Spoken: true})
	rep := answeredAddressed(t, r)

	if web.geocode.Load() == 0 {
		t.Fatal("the direct weather source was never consulted for a bare city")
	}
	if !strings.Contains(prompt, "celsius") || !strings.Contains(prompt, "Weather in Albany, New York") {
		t.Fatalf("the forecast never reached the model prompt: %s", prompt)
	}
	if strings.Contains(strings.ToLower(rep.Text), "web search") {
		t.Fatalf("a computable weather question was answered as a web-search miss: %q", rep.Text)
	}
}

// TestBareCityWeatherAsksWhichWhenFarApart: the geocoder returns several
// cities with the same name far apart, so she asks which one instead of
// silently answering for the first.
func TestBareCityWeatherAsksWhichWhenFarApart(t *testing.T) {
	web := newWeatherWeb(t, map[string]string{
		"albany": `{"results":[` + albanyNY + `,
			{"name":"Albany","admin1":"Georgia","country":"United States","country_code":"US","latitude":31.57851,"longitude":-84.15574}]}`,
	})
	direct := web.direct()
	rtr := WebRetriever{BaseURL: web.srv.URL, Client: web.srv.Client(), Guard: NewWebGuard("Betty", []string{"betty"}, nil), Direct: &direct}
	var prompt string
	llm := &fakeLLM{reply: func(_, p string) (string, error) {
		prompt = p
		return `{"answer":"Albany, New York or Albany, Georgia?","confidence":1,"needs_research":false}`, nil
	}}
	r := newRig(t, testSettings(), llm, rtr)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, what is the weather in Albany?", Spoken: true})
	rep := answeredAddressed(t, r)

	if !strings.Contains(prompt, "Albany, New York") || !strings.Contains(prompt, "Albany, Georgia") || !strings.Contains(prompt, "asking which one") {
		t.Fatalf("the ambiguity note never reached the model: %s", prompt)
	}
	if rep.Research != "" {
		t.Fatalf("answering which city is meant needs no research: %+v", rep)
	}
}

// TestBareCityWeatherNamesClosePlace: when the same-name cities are close
// together the forecast is still answered, and it names the one used.
func TestBareCityWeatherNamesClosePlace(t *testing.T) {
	web := newWeatherWeb(t, map[string]string{
		"albany": `{"results":[` + albanyNY + `,
			{"name":"Albany","admin1":"Massachusetts","country":"United States","country_code":"US","latitude":42.7000,"longitude":-73.6000}]}`,
	})
	direct := web.direct()
	rtr := WebRetriever{BaseURL: web.srv.URL, Client: web.srv.Client(), Guard: NewWebGuard("Betty", []string{"betty"}, nil), Direct: &direct}
	var prompt string
	llm := &fakeLLM{reply: func(_, p string) (string, error) {
		prompt = p
		return `{"answer":"In Albany, New York it is 1 celsius (33.8 fahrenheit).","confidence":0.9}`, nil
	}}
	r := newRig(t, testSettings(), llm, rtr)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, what is the weather in Albany?", Spoken: true})
	_ = answeredAddressed(t, r)

	if !strings.Contains(prompt, "Weather for Albany, New York") || !strings.Contains(prompt, "celsius") {
		t.Fatalf("the forecast did not name the place it used: %s", prompt)
	}
}
