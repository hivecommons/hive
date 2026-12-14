package betty

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
)

// Regression tests seeded from the testing-betty conference-cadence battery
// (2026-12-05 02:58-03:00 UTC, mtg-3afdf3ce9976): in a room of several
// people an un-named follow-up to Betty's answer ("And what is the weather
// in Albany tomorrow?", "Yeah, and how long by car.") was routed to the
// room-question path, which strips public sources and drops with no notice
// when none answers, so it got no ack and no answer. The same transcript
// showed a distance question answered "I'm not sure - no distance data",
// "Caramel, New York." ignored in an active weather exchange, and a group
// farewell acked before the goodbye.

// topicRetriever answers only the hive-commons question and misses
// everything else, like the hive's own (non-public) knowledge sources.
type topicRetriever struct{}

func (topicRetriever) Name() string { return "knowledge" }

func (topicRetriever) Retrieve(_ context.Context, query string, _ []string, _ int) []Snippet {
	if strings.Contains(strings.ToLower(query), "hive commons") {
		return []Snippet{{Source: "knowledge", Title: "Hive Commons", Text: "Hive Commons is a CNCF sandbox project."}}
	}
	return nil
}

// publicWeatherRetriever stands in for the production public direct sources
// (weather and distance), which implement PublicRetriever and are therefore
// stripped from room questions nobody addressed to her.
type publicWeatherRetriever struct{}

func (publicWeatherRetriever) Name() string { return "public" }

func (publicWeatherRetriever) Public() bool { return true }

func (publicWeatherRetriever) Retrieve(_ context.Context, query string, _ []string, _ int) []Snippet {
	low := strings.ToLower(query)
	switch {
	case strings.Contains(low, "albany"), strings.Contains(low, "weather"):
		return []Snippet{{Source: SourceOpenMeteo, Title: "Weather in Albany", Text: "Current conditions in Albany: 5 degrees Celsius."}}
	case strings.Contains(low, "how far"), strings.Contains(low, "driving time"):
		return []Snippet{{Source: SourceDistance, Title: "Distance", Text: "About 84 miles (135 km) as the crow flies; a drive is roughly 1 hour 30 minutes to 2 hours."}}
	}
	return nil
}

// TestFollowUpAdjacencyMatrix is the #21619 unit rule: in a group an
// un-addressed line that looks like a follow-up is hers only when it is from
// the speaker who asked the previous question, continues her own last reply,
// or no other person has spoken since that reply. A human-to-human adjacency
// (Dana spoke after her answer, Alex replies) must suppress it.
func TestFollowUpAdjacencyMatrix(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 7, 34, 0, 0, time.UTC)
	const answer = "The deploy window is Thursday."
	cases := []struct {
		name             string
		askedWho, answer string
		who, text        string
		prevWho          string
		prevAt           time.Time
		after            time.Duration
		want             bool
	}{
		{"adjacency suppresses an unrelated reply", "Dana", answer, "Alex",
			"And which repo are we talking about?", "Dana", t0.Add(time.Second), 5 * time.Second, false},
		{"same asker continues even with adjacency", "Alex", answer, "Alex",
			"And which repo are we talking about?", "Dana", t0.Add(time.Second), 5 * time.Second, true},
		{"topic match continues her reply", "Dana", answer, "Alex",
			"And what about the deploy window?", "Dana", t0.Add(time.Second), 5 * time.Second, true},
		{"no adjacency is a follow-up", "Dana", answer, "Alex",
			"And which repo are we talking about?", "Dana", t0.Add(-time.Second), 5 * time.Second, true},
		{"same speaker continuing", "Dana", answer, "Alex",
			"And which repo are we talking about?", "Alex", t0.Add(time.Second), 5 * time.Second, true},
		{"past the window the guard does not apply", "Dana", answer, "Alex",
			"And which repo are we talking about?", "Dana", t0.Add(time.Second), followUpWindow + time.Second, true},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			e := &Engine{lastAnswerAt: t0, lastAskedWho: c.askedWho, lastAnswerText: c.answer}
			if c.prevWho != "" {
				e.recent = []timedLine{{recentLine: recentLine{Who: c.prevWho, Text: "previous line"}, at: c.prevAt}}
			}
			if got := e.followUpAllowed(c.who, c.text, t0.Add(c.after)); got != c.want {
				t.Fatalf("followUpAllowed(%q, %q) = %v, want %v", c.who, c.text, got, c.want)
			}
		})
	}
}

// TestFollowUpNameMentionBeatsAdjacency is #21887: a line that mentions her
// name anywhere is addressed to her, so it is hers even after another person
// has spoken since her answer ("Right, Betty, it's Albany, California. Not
// New York."). A line without her name stays a human-to-human aside.
func TestFollowUpNameMentionBeatsAdjacency(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 7, 34, 0, 0, time.UTC)
	const answer = "The deploy window is Thursday."
	e := &Engine{
		lastAnswerAt:   t0,
		lastAskedWho:   "Dana",
		lastAnswerText: answer,
		match:          NewMatcher("Betty", []string{"betty", "betty bee", "hive"}),
	}
	e.recent = []timedLine{{recentLine: recentLine{Who: "Dana", Text: "previous line"}, at: t0.Add(time.Second)}}
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"a mid-sentence name is hers", "Right, Betty, it's Albany, California. Not New York.", true},
		{"a name-less aside stays an aside", "And which repo are we talking about?", false},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			if got := e.followUpAllowed("Alex", c.text, t0.Add(5*time.Second)); got != c.want {
				t.Fatalf("followUpAllowed(%q) = %v, want %v", c.text, got, c.want)
			}
		})
	}
}

// TestCorrectionChainQuickRepliesStaySilent replays #21619: after Betty
// answers Dana, Dana corrects Alex and Alex's short replies and
// continuation-shaped questions are for Dana, not Betty. They must get no
// ack, no answer and spend no model call.
func TestCorrectionChainQuickRepliesStaySilent(t *testing.T) {
	llm := &fakeLLM{}
	s := testSettings()
	// The room questions in the chain ("Albany, New York?") wait AnswerWait
	// on a real timer for someone else to answer them. With the short test
	// wait, a scheduling stall while the lines are still being fed let that
	// timer mature before the human reply that answers the question was
	// read, so the engine spent a model call. Keep the wait well above any
	// stall; the test below waits for the engine to read every line first.
	s.AnswerWait = time.Second
	r := newRig(t, s, llm)
	r.e.ObserveParticipants([]string{"Dana", "Alex", "Sam"})
	r.e.Observe(Line{Who: "Dana", Text: "Betty, when does the release ship?", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("first question ack %+v", rep)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed || !strings.Contains(rep.Text, "Friday") {
		t.Fatalf("first answer %+v", rep)
	}

	r.clk.add(2 * time.Second)
	r.e.Observe(Line{Who: "Dana", Text: "Alex, the sync is in Albany, New York.", Spoken: true})
	r.e.Observe(Line{Who: "Alex", Text: "Albany, New York?", Spoken: true})
	r.e.Observe(Line{Who: "Dana", Text: "Albany, California, the one near Berkeley.", Spoken: true})
	r.e.Observe(Line{Who: "Alex", Text: "And which repo are we talking about?", Spoken: true})
	r.e.Observe(Line{Who: "Dana", Text: "The quorum repo, the meeting notes live there.", Spoken: true})
	r.e.Observe(Line{Who: "Alex", Text: "The console repo?", Spoken: true})
	r.e.Observe(Line{Who: "Alex", Text: "And is it the console repo?", Spoken: true})
	// Lines are read in order, so the last aside drop means all were read.
	testutil.Eventually(t, 5*time.Second, func() bool { return r.drops.get("human_aside") >= 2 }, "human_aside drops")
	r.none(s.AnswerWait + 3*testWait)

	if n := llm.n(); n != 1 {
		t.Fatalf("the human-to-human replies spent model calls: %d calls, want only the first answer", n)
	}
	if n := r.drops.get("human_aside"); n < 2 {
		t.Fatalf("continuation-shaped human replies were not read as asides: %d", n)
	}
}

// TestRapidFollowUpIsAnsweredNotDropped is the transcript case: an
// addressed question answered, then five seconds later an un-named
// follow-up. It must be acknowledged and answered, not dropped silently.
func TestRapidFollowUpIsAnsweredNotDropped(t *testing.T) {
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		if strings.Contains(prompt, "Albany") {
			return `{"answer":"It is 5 degrees Celsius in Albany.","confidence":0.9}`, nil
		}
		return `{"answer":"Hive Commons is a CNCF sandbox project.","confidence":0.9}`, nil
	}}
	r := newRig(t, testSettings(), llm, topicRetriever{}, publicWeatherRetriever{})
	r.e.ObserveParticipants([]string{"Ana", "Bo", "Cyr"})

	r.e.Observe(Line{Who: "Ana", Text: "Betty, what is hive commons?", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("first question ack %+v", rep)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed || !strings.Contains(rep.Text, "Hive Commons") {
		t.Fatalf("first answer %+v", rep)
	}

	r.clk.add(5 * time.Second)
	r.e.Observe(Line{Who: "Ana", Text: "And what is the weather in Albany tomorrow?", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("the un-named follow-up must be acknowledged, not dropped: %+v; drops=%v", rep, r.drops)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed || !strings.Contains(rep.Text, "Albany") {
		t.Fatalf("the follow-up answer %+v", rep)
	}
	if n := r.drops.get("no_hits"); n != 0 {
		t.Fatalf("the follow-up was dropped with no source hit: %d", n)
	}
}

// TestGroupFarewellGetsGoodbyeWithoutAck is the transcript farewell: "Okay
// Betty, we're good, bye." got "Let me see." (an ack) before the goodbye.
func TestGroupFarewellGetsGoodbyeWithoutAck(t *testing.T) {
	llm := &fakeLLM{}
	r := newRig(t, testSettings(), llm)
	r.e.ObserveParticipants([]string{"Ana", "Bo", "Cyr"})
	r.e.Observe(Line{Who: "Ana", Text: "Okay Betty, we're good, bye.", Spoken: true})
	rep := r.reply()
	if rep.Trigger != TriggerAddressed || rep.Kind != KindVoice || rep.Text != phrasesFor("en").goodbyeLine() {
		t.Fatalf("a group farewell must be the fixed goodbye, with no ack first: %+v", rep)
	}
	r.none(testWait)
	if llm.n() != 0 {
		t.Fatal("the goodbye must not call the model")
	}
}

// TestDistanceQuestionComputesGreatCircle: "how far is Carmel from Albany?"
// is computed from the two geocoded coordinates, in miles and kilometres,
// with a bounded driving estimate; never "no distance data".
func TestDistanceQuestionComputesGreatCircle(t *testing.T) {
	_, rec := qaDirect(t)
	hits := rec.Retrieve(context.Background(), "how far is Carmel from Albany", nil, 5)
	if len(hits) == 0 {
		t.Fatal("no distance answer")
	}
	text := hits[0].Text
	for _, want := range []string{"miles", "km", "Carmel", "Albany", "hours"} {
		if !strings.Contains(text, want) {
			t.Fatalf("distance answer lacks %q: %q", want, text)
		}
	}
	if strings.Contains(strings.ToLower(text), "not sure") || strings.Contains(strings.ToLower(text), "no distance data") {
		t.Fatalf("a computable distance was refused: %q", text)
	}
	if hits[0].Source != SourceDistance {
		t.Fatalf("distance source %q", hits[0].Source)
	}
}

// TestMisheardPlaceRepairsInWeatherQuery: "Caramel, New York." (STT for
// "Carmel") must still find Carmel, New York through the one-letter repair,
// so an active weather exchange is not ignored.
func TestMisheardPlaceRepairsInWeatherQuery(t *testing.T) {
	_, rec := qaDirect(t)
	hits := rec.Retrieve(context.Background(), "weather in caramel new york", nil, 5)
	if len(hits) == 0 {
		t.Fatal("the misheard place found no weather")
	}
	joined := hits[0].Title + " " + hits[0].Text
	if !strings.Contains(joined, "Carmel") {
		t.Fatalf("the misheard place was not repaired to Carmel: %q", joined)
	}
}

// TestDrivingTimeFollowUpReusesDistancePlaces: "Yeah, and how long by car."
// after "how far is Carmel from Albany?" reuses the pair and asks the direct
// source for a bounded driving estimate.
func TestDrivingTimeFollowUpReusesDistancePlaces(t *testing.T) {
	_, rec := qaDirect(t)
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		if strings.Contains(prompt, "driving time") || strings.Contains(prompt, "how long by car") {
			return `{"answer":"Driving from Carmel to Albany is roughly 1 hour 30 minutes to 2 hours, an estimate with no live traffic.","confidence":0.9}`, nil
		}
		return `{"answer":"Carmel and Albany are about 84 miles (135 km) apart as the crow flies.","confidence":0.9}`, nil
	}}
	r := newRig(t, testSettings(), llm, rec)
	r.e.ObserveParticipants([]string{"Ana", "Bo"})

	r.e.Observe(Line{Who: "Ana", Text: "Betty, how far is Carmel from Albany?", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("distance ack %+v", rep)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed || !strings.Contains(rep.Text, "miles") {
		t.Fatalf("distance answer %+v", rep)
	}

	r.clk.add(10 * time.Second)
	r.e.Observe(Line{Who: "Bo", Text: "Yeah, and how long by car.", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("driving follow-up ack %+v", rep)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed || !strings.Contains(rep.Text, "hour") {
		t.Fatalf("driving-time answer %+v", rep)
	}
	qs := rec.queries()
	last := qs[len(qs)-1]
	if last != "driving time from carmel to albany" {
		t.Fatalf("the driving follow-up must reuse the pair, got %q (all %v)", last, qs)
	}
}
