package betty

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/meetings/actions"
)

// Failure modes: the model, the retrieval sources, the docs service and
// the public web all fail in production. None of them may turn into
// silence, a crash, or a guess stated as fact.

func TestFallbackSuiteModelFailures(t *testing.T) {
	ph := phrasesFor("en")
	cases := []struct {
		name string
		llm  *fakeLLM
		want string
	}{
		{"model error", &fakeLLM{reply: func(string, string) (string, error) { return "", errors.New("timeout") }}, ph.modelTimeout},
		{"model timeout", &fakeLLM{reply: func(string, string) (string, error) { return "", context.DeadlineExceeded }}, ph.modelTimeout},
		{"model not JSON", suiteAnswerLLM("I think it ships Friday"), ph.modelDown},
		{"model empty JSON", suiteAnswerLLM(`{}`), ph.truncated},
		{"model empty answer", suiteAnswerLLM(`{"answer":"   ","confidence":0.9}`), ph.truncated},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, testSettings(), c.llm)
			r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?"})
			rep := r.reply()
			// A failed model call is never "I'm not sure": she says what
			// happened, truthfully and briefly, and never stays silent.
			if rep.Trigger != TriggerAddressed || rep.Text != c.want {
				t.Fatalf("a failed answer says what happened, not unsure: %+v (want %q)", rep, c.want)
			}
			if rep.Text == fallbackUnsure || hasUnsurePhrase(rep.Text) {
				t.Fatalf("a model failure must not blame her knowledge: %q", rep.Text)
			}
		})
	}
}

func TestFallbackSuiteNoModel(t *testing.T) {
	r := newRig(t, testSettings(), nil)
	r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?"})
	if rep := r.reply(); rep.Trigger != TriggerAddressed || rep.Text != fallbackNoModel {
		t.Fatalf("no model: %+v", rep)
	}
	// A room question is dropped, never answered with the addressed line.
	r.e.Observe(Line{Who: "Bo", Text: "When does the release ship?"})
	r.waitDrop("no_model")
	r.none(testWait)
}

func TestFallbackSuiteRetrievalFailures(t *testing.T) {
	// Every source returned nothing for an addressed request: the model
	// still answers from what it has.
	answered := suiteAnswerLLM(`{"answer":"I don't have the release date in front of me.","confidence":0.9}`)
	r := newRig(t, testSettings(), answered, fakeRetriever{})
	r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?"})
	if rep := r.reply(); rep.Trigger != TriggerAddressed || !strings.HasPrefix(rep.Text, "I don't have the release date") {
		t.Fatalf("answered without sources: %+v", rep)
	}
	// A room question with no source is dropped, not guessed at.
	r2 := newRig(t, testSettings(), answerLLM(), fakeRetriever{})
	r2.e.Observe(Line{Who: "Bo", Text: "When does the release ship?"})
	r2.waitDrop("no_hits")
	r2.none(testWait)
}

// The docs source is optional: absent, it returns nothing and the persona's
// ordinary path answers.
func TestFallbackSuiteDocsSourceAbsent(t *testing.T) {
	d := DocsRetriever{Match: NewMatcher("Betty", []string{"betty"})}
	if got := d.Retrieve(context.Background(), "what is a spoke", nil, retrieveLimit); got != nil {
		t.Fatalf("an unconfigured docs source answers nothing: %+v", got)
	}
	r := newRig(t, testSettings(), suiteAnswerLLM(`{"answer":"A spoke is one running hive.","confidence":0.9}`), d)
	r.e.Observe(Line{Who: "Bo", Text: "Betty, what is a spoke?"})
	if rep := r.reply(); rep.Trigger != TriggerAddressed || !strings.HasPrefix(rep.Text, "A spoke is one running hive.") {
		t.Fatalf("persona path after docs is off: %+v", rep)
	}
}

// A failing docs service falls through to the persona path.
func TestFallbackSuiteDocsServiceFails(t *testing.T) {
	k := newDocsKapa(t, `{"error":"boom"}`)
	k.set(`{"error":"boom"}`, http.StatusInternalServerError)
	d := k.retriever()
	if got := d.Retrieve(context.Background(), "what is a spoke", nil, retrieveLimit); got != nil {
		t.Fatalf("a 500 from docs is no answer: %+v", got)
	}
	// An uncertain answer is no answer either.
	k.set(`{"answer":"Maybe a spoke is a hive.","is_uncertain":true}`, http.StatusOK)
	if got := d.Retrieve(context.Background(), "how do spokes work", nil, retrieveLimit); got != nil {
		t.Fatalf("an uncertain docs answer falls through: %+v", got)
	}
}

// A dead SearXNG is reported to the model as unavailable, never as facts.
func TestFallbackSuiteWebSearchDown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	w := WebRetriever{BaseURL: srv.URL, Timeout: 100 * time.Millisecond}
	got := w.Retrieve(context.Background(), "what is the population of France", nil, 3)
	if len(got) != 1 || got[0].Source != WebUnavailableSource || !strings.Contains(got[0].Text, "unavailable") {
		t.Fatalf("web down: %+v", got)
	}
}

// A dead weather source says it could not read live conditions; it never
// falls back to cached forecast pages.
func TestFallbackSuiteWeatherUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	direct := &DirectRetriever{Client: srv.Client(), GeocodeURL: srv.URL, ForecastURL: srv.URL, NWSURL: srv.URL,
		Timeout: 200 * time.Millisecond, Guard: suiteGuard()}
	w := WebRetriever{BaseURL: srv.URL, Timeout: 200 * time.Millisecond, Direct: direct}
	got := w.Retrieve(context.Background(), "what is the weather in Boston", nil, 3)
	if len(got) != 1 || got[0].Source != WeatherUnavailableSource || !strings.Contains(got[0].Text, "could not be read") {
		t.Fatalf("weather unavailable: %+v", got)
	}
}

// A deep dive's report survives a model failure: the raw summary is posted.
func TestFallbackSuiteFollowUp(t *testing.T) {
	r := newRig(t, testSettings(), &fakeLLM{reply: func(string, string) (string, error) { return "", errors.New("down") }})
	r.e.FollowUpIn("what rotates keys?", "a cron job", false)
	if rep := r.reply(); rep.Trigger != TriggerFollowUp || rep.Text != `I dug into "what rotates keys?": a cron job` {
		t.Fatalf("raw follow-up: %+v", rep)
	}
	if !strings.Contains(r.e.ResearchProgressText(), "Still looking") {
		t.Fatalf("progress note %q", r.e.ResearchProgressText())
	}
}

func TestFallbackSuiteFollowUpWithoutModel(t *testing.T) {
	r := newRig(t, testSettings(), nil)
	r.e.FollowUpIn("what rotates keys?", "a cron job", true)
	rep := r.reply()
	if rep.Trigger != TriggerFollowUp || rep.Kind != KindVoice || rep.Text != `I dug into "what rotates keys?": a cron job` {
		t.Fatalf("follow-up without a model: %+v", rep)
	}
}

// A figure with no source is not repeated, however good the summary.
func TestFallbackSuiteFollowUpUnsourcedFigure(t *testing.T) {
	r := newRig(t, testSettings(), nil)
	r.e.FollowUp("how many people attended?", "About 1,200 people attended, according to the organiser.")
	rep := r.reply()
	if rep.Trigger != TriggerFollowUp || rep.Text != phrasesFor("en").unsourcedText() {
		t.Fatalf("unsourced figure %+v", rep)
	}
	// The same figure with a checkable source is posted.
	r.e.FollowUpIn("how many people attended?", "About 1,200 people attended (https://example.com/report).", false)
	if rep := r.reply(); !strings.Contains(rep.Text, "1,200") {
		t.Fatalf("a sourced figure is posted: %+v", rep)
	}
}

func TestFallbackSuiteResearchFailureText(t *testing.T) {
	r := newRig(t, testSettings(), nil)
	if got := r.e.ResearchFailedText(""); got != "I couldn't look that up: something went wrong." {
		t.Fatalf("empty reason %q", got)
	}
	got := r.e.ResearchFailedText("The agent crashed. Read https://example.com/a-long-page for details.")
	if got != "I couldn't look that up: The agent crashed." {
		t.Fatalf("long reason %q", got)
	}
	if strings.Contains(got, "http") || strings.Contains(got, "\n") {
		t.Fatalf("a spoken failure carries no links: %q", got)
	}
	long := r.e.ResearchFailedText(strings.Repeat("reason ", 40))
	if len([]rune(long)) > maxFailReason+len("I couldn't look that up: ….") {
		t.Fatalf("failure reason clipped: %q", long)
	}
}

func TestFallbackSuiteRestyleFailure(t *testing.T) {
	r := newRig(t, testSettings(), &fakeLLM{reply: func(string, string) (string, error) { return "", errors.New("down") }})
	if got := r.e.Restyle(context.Background(), "which friday?"); got != "which friday?" {
		t.Fatalf("restyle fallback %q", got)
	}
}

// A deep dive that cannot run still answers: the failure text is spoken,
// never silence.
func TestFallbackSuiteExhaustedAndBacklog(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	r.e.SetExhausted()
	r.e.Observe(Line{Who: "Ana", Text: "Betty, when does the release ship?"})
	r.waitDrop("budget")
	r.none(testWait)
	if stockTrigger(TriggerAddressed) {
		t.Fatal("an answer is not a stock line")
	}
}

// The model answer is clipped even when the meeting is degraded: one short
// sentence.
func TestFallbackSuiteDegradedAnswer(t *testing.T) {
	llm := suiteAnswerLLM(`{"answer":"One. Two. Three. Four.","confidence":0.9}`)
	r := newRig(t, testSettings(), llm)
	r.e.SetDegraded()
	r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?"})
	rep := r.reply()
	if suiteSentences(rep.Text) > DegradedMaxSentences || len([]rune(rep.Text)) > DegradedMaxChars {
		t.Fatalf("degraded answer %q", rep.Text)
	}
}

// rejectingSink is an approval queue that rejects every draft.
type rejectingSink struct{}

func (rejectingSink) Settings() actions.Settings {
	return actions.Settings{Enabled: true, Types: []actions.Type{actions.TypeIssue}}
}

func (rejectingSink) Submit(actions.Draft) (actions.Draft, error) {
	return actions.Draft{}, errors.New("approval queue full")
}

// A draft that cannot be queued says so; it never claims the item exists.
func TestFallbackSuiteActionSubmitFails(t *testing.T) {
	llm := &fakeLLM{}
	r := &rig{t: t, llm: llm, clk: &clock{now: time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)}, drops: &drops{m: map[string]int{}}}
	r.e = New(testSettings(), Deps{LLM: llm, Now: r.clk.Now, OnDrop: r.drops.add})
	r.e.SetActions(rejectingSink{})
	r.e.Start(context.Background())
	t.Cleanup(r.e.Close)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, open an issue for the lobby timeout"})
	rep := r.reply()
	if rep.Trigger != TriggerAction || rep.Text != actionFailed {
		t.Fatalf("failed draft %+v", rep)
	}
}
