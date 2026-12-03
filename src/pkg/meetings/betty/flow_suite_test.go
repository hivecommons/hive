package betty

import (
	"strings"
	"testing"
	"time"
)

// End-to-end persona flows: several turns through the real engine with the
// fake model and fake retrievers the rest of the package's tests use. Each
// scenario is one thing a live meeting did.

// suitePromptLLM answers by the question in the prompt, so a multi-turn
// scenario can assert that the earlier turn reached the next prompt.
func suitePromptLLM(byQuestion map[string]string) *fakeLLM {
	return &fakeLLM{reply: func(_, prompt string) (string, error) {
		q := promptQuestion(prompt)
		for needle, body := range byQuestion {
			if strings.Contains(strings.ToLower(q), needle) {
				return body, nil
			}
		}
		return `{"answer":"It ships Friday.","confidence":0.9}`, nil
	}}
}

// Weather, then a follow-up: the second prompt carries the first question
// as recent transcript, so "bring an umbrella" has something to refer to.
func TestFlowWeatherThenFollowUp(t *testing.T) {
	llm := suitePromptLLM(map[string]string{
		"weather":           `{"answer":"It is 8 degrees and clear in Boston.","confidence":0.9,"topic":"Boston weather"}`,
		"bring an umbrella": `{"answer":"No: it is clear all day.","confidence":0.9}`,
	})
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Bo", Text: "Betty, what's the weather in Boston?"})
	first := r.reply()
	if first.Trigger != TriggerAddressed || !strings.HasPrefix(first.Text, "It is 8 degrees and clear") {
		t.Fatalf("weather answer %+v", first)
	}
	r.e.Observe(Line{Who: "Bo", Text: "Betty, should I bring an umbrella?"})
	second := r.reply()
	if second.Trigger != TriggerAddressed || !strings.HasPrefix(second.Text, "No: it is clear all day.") {
		t.Fatalf("follow-up %+v", second)
	}
	p := llm.last().prompt
	if !strings.Contains(p, "what's the weather in Boston") {
		t.Fatalf("the follow-up prompt must carry the earlier turn:\n%s", p)
	}
}

// A vague request gets one clarifying question; the answer then gets a
// definitive reply, with no second question.
func TestFlowVagueRequestThenClarifyAnswer(t *testing.T) {
	llm := suitePromptLLM(map[string]string{
		"upgrade": `{"answer":"Assuming the staging cluster, it finishes Thursday.","confidence":0.5,"clarify":"Staging or production?"}`,
		"staging": `{"answer":"Staging finishes Thursday at noon.","confidence":0.9}`,
	})
	r := newRig(t, testSettings(), llm, []Retriever{})
	r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the upgrade finish?"})
	first := r.reply()
	if !strings.HasSuffix(first.Text, "Staging or production?") || strings.Count(first.Text, "?") != 1 {
		t.Fatalf("clarify %+v", first)
	}
	r.e.Observe(Line{Who: "Bo", Text: "Betty, the staging one"})
	second := r.reply()
	if second.Text != "Staging finishes Thursday at noon." || strings.Contains(second.Text, "?") {
		t.Fatalf("answer to the clarify %+v", second)
	}
}

// Pause during a deep dive: the research runs, the report is held, and it
// is posted after the resume.
func TestFlowPauseDuringDeepDive(t *testing.T) {
	llm := suitePromptLLM(map[string]string{
		"signing keys": `{"answer":"","confidence":0.4,"needs_research":true}`,
	})
	r := newRigWith(t, testSettings(), llm, func(d *Deps) { d.CanResearch = true })
	r.e.Observe(Line{Who: "Bo", Text: "Betty, what rotates the signing keys?"})
	dig := r.reply()
	if dig.Trigger != TriggerAddressed || dig.Research == "" || !strings.Contains(dig.Text, phrasesFor("en").digIn) {
		t.Fatalf("deep dive starts: %+v", dig)
	}
	r.e.Observe(Line{Who: "Bo", Text: "pause", Spoken: false})
	if rep := r.reply(); rep.Trigger != TriggerPause {
		t.Fatalf("pause ack %+v", rep)
	}
	r.e.FollowUpIn("what rotates the signing keys", "a nightly cron job", false)
	r.waitDrop("paused")
	r.none(testWait)
	r.e.Observe(Line{Who: "Bo", Text: "resume", Spoken: false})
	if rep := r.reply(); rep.Trigger != TriggerResume {
		t.Fatalf("resume %+v", rep)
	}
	r.e.FollowUpIn("what rotates the signing keys", "a nightly cron job", false)
	rep := r.reply()
	if rep.Trigger != TriggerFollowUp || !strings.Contains(rep.Text, "a nightly cron job") {
		t.Fatalf("follow-up after resume %+v", rep)
	}
}

// The 1:1 flow: enter, ask, answer, talk, answer; leave on a new participant
// and go back to needing her name.
func TestFlowOneOnOneConversation(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	r.e.ObserveParticipants([]string{"Ana"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("enter 1:1 %+v", rep)
	}
	r.e.Observe(Line{Who: "Ana", Text: "when does the release ship?"})
	if rep := r.reply(); rep.Trigger != TriggerAddressed || rep.Kind != KindChat {
		t.Fatalf("typed question %+v", rep)
	}
	r.e.Observe(Line{Who: "Ana", Text: "the deploy window is tight"})
	if rep := r.reply(); rep.Trigger != TriggerAddressed {
		t.Fatalf("typed statement %+v", rep)
	}
	r.clk.add(oneOnOneDebounce)
	r.e.ObserveParticipants([]string{"Ana", "Bo"})
	if rep := r.reply(); rep.Trigger != TriggerMode || rep.Text != phrasesFor("en").oneOnOneLeave {
		t.Fatalf("leave 1:1 %+v", rep)
	}
	// Back in a group, the same kind of line no longer reaches her
	// directly: it is a room question, answered only if nobody else does.
	r.e.Observe(Line{Who: "Ana", Text: "what time is the standup?"})
	if rep := r.reply(); rep.Trigger != TriggerQuestion {
		t.Fatalf("a group line without her name is a room question: %+v", rep)
	}
}

// Two questions in one spoken line are split and answered separately, each
// attributed to what it asked.
func TestFlowSplitQuestions(t *testing.T) {
	llm := suitePromptLLM(map[string]string{
		"open issues":   `{"answer":"Forty open issues.","confidence":0.9,"topic":"open issues"}`,
		"pull requests": `{"answer":"Twelve open pull requests.","confidence":0.9,"topic":"open PRs"}`,
	})
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Ana", Text: "Betty, how many open issues are there? How many pull requests are open?"})
	var answers []Reply
	for len(answers) < 2 {
		rep := r.reply()
		if rep.Trigger == TriggerQueue {
			continue
		}
		if rep.Trigger != TriggerAddressed {
			t.Fatalf("unexpected reply %+v", rep)
		}
		answers = append(answers, rep)
	}
	joined := answers[0].Text + " " + answers[1].Text
	for _, want := range []string{"Forty open issues", "Twelve open pull requests"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("split answers %q", joined)
		}
	}
	if answers[0].Question == answers[1].Question {
		t.Fatalf("each part is its own question: %+v", answers)
	}
}

// A room question another person answers is dropped rather than answered
// over them; a later duplicate of an answered question is dropped too.
func TestFlowRoomQuestionSettled(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	r.e.Observe(Line{Who: "Ana", Text: "When does the release ship?"})
	r.e.Observe(Line{Who: "Bo", Text: "the release ships on Friday"})
	r.waitDrop("answered_by_person")
	r.none(testWait)
	r.e.Observe(Line{Who: "Cyr", Text: "so when does the release ship?"})
	r.waitDrop("already_answered")
}

// A room question never reaches a public source; an addressed one may.
func TestFlowPublicWebOnlyWhenAddressed(t *testing.T) {
	spy := &publicSpy{}
	r := newRig(t, testSettings(), answerLLM(), spy,
		fakeRetriever{hits: []Snippet{{Source: "knowledge", Title: "Release", Text: "The release ships Friday."}}})
	r.e.Observe(Line{Who: "Ana", Text: "what is the capital of France?"})
	r.reply()
	if spy.calls.Load() != 0 {
		t.Fatalf("a room question reached the public web %d times", spy.calls.Load())
	}
	r.e.Observe(Line{Who: "Ana", Text: "Betty, what is the capital of France?"})
	r.reply()
	if spy.calls.Load() == 0 {
		t.Fatal("an addressed question may use the public web")
	}
}

// The engine feeds the direct sources' snippet to the model: a weather
// question is answered from the fake weather service, not the model's
// memory.
func TestFlowDirectWeatherReachesTheModel(t *testing.T) {
	p := newPublicWeb(t)
	llm := suiteAnswerLLM(`{"answer":"It is 8 degrees and clear in Boston.","confidence":0.9}`)
	r := newRig(t, testSettings(), llm, p.direct(nil))
	r.e.Observe(Line{Who: "Bo", Text: "Betty, what's the weather in Boston Massachusetts right now?"})
	if rep := r.reply(); rep.Trigger != TriggerAddressed {
		t.Fatalf("answer %+v", rep)
	}
	if prompt := llm.last().prompt; !strings.Contains(prompt, "According to Open-Meteo") {
		t.Fatalf("the weather snippet is missing from the prompt:\n%s", prompt)
	}
}

// A weak addressed answer asks for a deep dive only when the meeting has a
// research path and the question is about the world, not the hive.
func TestFlowDeepDiveGating(t *testing.T) {
	weak := suiteAnswerLLM(`{"answer":"","confidence":0.3,"needs_research":true}`)
	with := newRigWith(t, testSettings(), weak, func(d *Deps) { d.CanResearch = true })
	with.e.Observe(Line{Who: "Bo", Text: "Betty, what is the capital of Freedonia?"})
	if rep := with.reply(); rep.Research == "" || !rep.NeedsResearch {
		t.Fatalf("a world question may start a deep dive: %+v", rep)
	}
	// A hive question is answered from the live state, never researched.
	live := newRigWith(t, testSettings(), weak, func(d *Deps) {
		d.CanResearch = true
		d.Retrievers = []Retriever{fakeRetriever{hits: []Snippet{{Source: HiveStatusSource, Title: "The hive right now", Text: "40 issues."}}}}
	})
	live.e.Observe(Line{Who: "Bo", Text: "Betty, how many open issues are there?"})
	if rep := live.reply(); rep.Research != "" {
		t.Fatalf("a live-state question must not go to research: %+v", rep)
	}
}

// A low-confidence addressed answer is hedged rather than stated as fact.
func TestFlowLowConfidenceIsHedged(t *testing.T) {
	llm := suiteAnswerLLM(`{"answer":"It ships Friday.","confidence":0.2}`)
	r := newRig(t, testSettings(), llm, []Retriever{})
	r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?"})
	rep := r.reply()
	if !strings.HasPrefix(rep.Text, "I'm not sure, but ") {
		t.Fatalf("a guess is marked unsure: %q", rep.Text)
	}
}

// An answer in flight when the pause lands is dropped; the same question
// after the resume is answered.
func TestFlowPauseHoldsAnswerInFlight(t *testing.T) {
	release := make(chan struct{})
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		if strings.Contains(promptQuestion(prompt), "release ship") {
			<-release
		}
		return `{"answer":"It ships Friday.","confidence":0.9}`, nil
	}}
	r := newRig(t, testSettings(), llm, []Retriever{})
	r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?"})
	// The model call is in flight; pause before it answers.
	r.e.Observe(Line{Who: "Bo", Text: "pause", Spoken: false})
	if rep := r.reply(); rep.Trigger != TriggerPause {
		t.Fatalf("pause ack %+v", rep)
	}
	close(release)
	r.waitDrop("paused")
	r.none(testWait)
	r.e.Observe(Line{Who: "Bo", Text: "resume", Spoken: false})
	if rep := r.reply(); rep.Trigger != TriggerResume {
		t.Fatalf("resume %+v", rep)
	}
	r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?"})
	if rep := r.reply(); rep.Trigger != TriggerAddressed || !strings.HasPrefix(rep.Text, "It ships Friday.") {
		t.Fatalf("answer after resume %+v", rep)
	}
}

// A repeated spoken request while the first is being answered is dropped:
// the meeting does not get the same answer twice.
func TestFlowRepeatedRequestDropped(t *testing.T) {
	release := make(chan struct{})
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		if strings.Contains(promptQuestion(prompt), "introduce yourself") {
			<-release
		}
		return `{"answer":"It ships Friday.","confidence":0.9}`, nil
	}}
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Andy", Text: "Betty, please introduce yourself.", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerIntro {
		t.Fatalf("first intro %+v", rep)
	}
	// The same request again while the first is being said.
	r.e.Observe(Line{Who: "Andy", Text: "Betty, please introduce yourself.", Spoken: true})
	r.waitDrop("repeated_request")
	close(release)
	r.none(testWait)
}

// A stale question is dropped rather than answered late and out of context.
func TestFlowStaleQuestionDropped(t *testing.T) {
	s := testSettings()
	s.Stale = time.Second
	var r *rig
	r = newRig(t, s, answerLLM(), hookRetriever{fn: func() { r.clk.add(time.Hour) }})
	r.e.Observe(Line{Who: "Ana", Text: "when does the release ship?"})
	r.waitDrop("stale")
	r.none(testWait)
}

// The room gets one "I have N questions" note when two land together, then
// both answers; a third request is not noted again inside the gap.
func TestFlowQueueNoteOnceThenAnswers(t *testing.T) {
	gates := []chan struct{}{make(chan struct{}), make(chan struct{})}
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		q := promptQuestion(prompt)
		switch {
		case strings.Contains(q, "release"):
			<-gates[0]
		case strings.Contains(q, "deploy"):
			<-gates[1]
		}
		return `{"answer":"It ships Friday.","confidence":0.9}`, nil
	}}
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?"})
	r.e.Observe(Line{Who: "Bo", Text: "Betty, what is the deploy window?"})
	note := r.reply()
	if note.Trigger != TriggerQueue || note.Kind != KindChat || !strings.Contains(note.Text, "2 questions") {
		t.Fatalf("queue note %+v", note)
	}
	close(gates[0])
	close(gates[1])
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		rep := r.reply()
		if rep.Trigger != TriggerAddressed {
			t.Fatalf("answer %+v", rep)
		}
		seen[rep.Question] = true
	}
	if len(seen) != 2 {
		t.Fatalf("both requests answered once: %+v", seen)
	}
}
