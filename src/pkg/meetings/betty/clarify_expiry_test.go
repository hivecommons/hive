package betty

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// Seeded from meeting mtg-adeb7fb30d7b (2026-12-05 05:30 UTC, build 68fcfb7a5,
// hivecommons/hive#21591): after "Save that as a knowledge note." she asked
// which topic, and the next, unrelated question was taken as the answer and
// turned into a draft.

const (
	transcriptClarify = "Which of these should I save as a knowledge note - the open PRs, agent count, Joe Rund, or the capital question?"
	transcriptRecall  = "What did we just talk about?"
)

// An unrelated question while an action clarify is pending expires the
// question, is answered normally and makes no draft.
func TestActionClarifyDoesNotSwallowNextQuestion(t *testing.T) {
	llm := &fakeLLM{reply: func(_, prompt string) (string, error) {
		if strings.Contains(prompt, "set clear to false") {
			return `{"clear":false,"question":"` + transcriptClarify + `"}`, nil
		}
		if strings.Contains(prompt, "Set clear to true") {
			t.Errorf("no draft may be made from the unrelated question: %s", prompt)
			return `{"title":"Wrong draft","body":"x","clear":true}`, nil
		}
		return `{"answer":"We talked about New York's capital, the open PRs, the agent count and Joe Rund.","confidence":0.9,"needs_research":false}`, nil
	}}
	a := newActionRig(t, llm, nil)
	a.e.Observe(Line{Who: "Dana", Text: "New York's capital is Albany, not the national capital."})
	a.e.Observe(Line{Who: "Dana", Text: "Betty, save that as a knowledge note."})
	if rep := a.reply(); rep.Trigger != TriggerActionClarify || rep.Text != transcriptClarify {
		t.Fatalf("clarify %+v", rep)
	}
	a.e.Observe(Line{Who: "Dana", Text: "Betty, " + transcriptRecall})
	rep := a.reply()
	if rep.Trigger != TriggerAddressed {
		t.Fatalf("the recall question must be answered, got %+v", rep)
	}
	if !strings.Contains(rep.Text, "New York's capital") {
		t.Fatalf("answer %q", rep.Text)
	}
	if n := len(a.svc.List()); n != 0 {
		t.Fatalf("the unrelated question made %d draft(s)", n)
	}
	a.e.act.mu.Lock()
	stale := a.e.act.ask
	a.e.act.mu.Unlock()
	if stale != nil {
		t.Fatalf("the clarify must expire, still pending: %+v", stale)
	}
}

// Only a short, topical, non-question line completes a clarify with options.
func TestPlausibleClarifyAnswer(t *testing.T) {
	terms := clarifyTerms(transcriptClarify)
	cases := []struct {
		line string
		want bool
	}{
		{"the open PRs", true},
		{"agent count", true},
		{"Joe Rund", true},
		{"the capital question", true},
		{"the first one", true},
		{"both", true},
		{"New York's capital, since we spent the most time on it, is Albany and the state capital question is the one worth keeping", false},
		{transcriptRecall, false},
		{"Did you mean the capital of New York State?", false},
		{"Which one should it be?", false},
		{"I need coffee", false},
		{"", false},
	}
	for _, c := range cases {
		if got := plausibleClarifyAnswer(c.line, terms); got != c.want {
			t.Errorf("plausibleClarifyAnswer(%q) = %v, want %v", c.line, got, c.want)
		}
	}
	// A fixed question names no options: any short statement answers it.
	for _, line := range []string{"the lobby timeout on Teams", "calendar sync", "I need coffee"} {
		if !plausibleClarifyAnswer(line, nil) {
			t.Errorf("fixed clarify: %q should be a plausible answer", line)
		}
	}
}

// A new action request from the person the question was asked of supersedes
// the pending clarify instead of being read as its answer.
func TestActionClarifySupersededByNewAction(t *testing.T) {
	a := newActionRig(t, nil, nil)
	a.e.Observe(Line{Who: "Bo", Text: "Betty, open an issue"})
	if rep := a.reply(); rep.Trigger != TriggerActionClarify {
		t.Fatalf("clarify %+v", rep)
	}
	a.e.Observe(Line{Who: "Bo", Text: "Betty, open an issue for the lobby timeout"})
	if rep := a.reply(); rep.Text != "Drafted an issue: 'The lobby timeout'. It's waiting for approval in the hive." {
		t.Fatalf("new action %+v", rep)
	}
	if d := a.only(); d.Title != "The lobby timeout" {
		t.Fatalf("draft %+v", d)
	}
}

// The reply must not repeat the clarifying question the answer already asked
// (the duplicated Albany sentence in the transcript).
func TestComposeAnswerDoesNotRepeatClarify(t *testing.T) {
	ans := Answer{
		Answer:  "New York doesn't have a capital in the national sense - did you mean the capital of New York State, which is Albany?",
		Clarify: "Did you mean the capital of New York State?",
	}
	got := composeAnswer(ans, false, false)
	if n := strings.Count(strings.ToLower(got), "did you mean"); n != 1 {
		t.Fatalf("the question is repeated %d times: %q", n, got)
	}
	if !strings.Contains(got, "which is Albany") {
		t.Fatalf("answer %q", got)
	}
	// A distinct question back is still asked.
	distinct := composeAnswer(Answer{Answer: "Assuming the OKE control plane, it finishes Thursday.",
		Clarify: "Did you mean the control plane or the nodes?"}, false, false)
	if !strings.HasSuffix(distinct, "Did you mean the control plane or the nodes?") {
		t.Fatalf("distinct question dropped: %q", distinct)
	}
}

// A streamed spoken answer must not speak the question twice either.
func TestStreamedSpeechDoesNotRepeatClarify(t *testing.T) {
	const answer = "New York doesn't have a capital in the national sense - did you mean the capital of New York State, which is Albany?"
	reply := `{"answer":"` + answer + `","clarify":"Did you mean the capital of New York State?","confidence":0.9,"needs_research":false,"sources":[1]}`
	llm := &streamLLM{pieces: []string{reply[:40], reply[40:]}, reply: reply}
	s := testSettings()
	s.StreamReplies = true
	var mu sync.Mutex
	var spoken []string
	e := New(s, Deps{LLM: llm,
		Retrievers: []Retriever{fakeRetriever{hits: []Snippet{{Source: "knowledge", Title: "Capitals"}}}},
		Now:        time.Now})
	e.SetStreamSpeak(func(_ context.Context, text string) bool {
		mu.Lock()
		spoken = append(spoken, text)
		mu.Unlock()
		return true
	})
	e.Start(context.Background())
	t.Cleanup(e.Close)

	e.Observe(Line{Who: "Dana", Text: "Betty, does New York have a capital?", Spoken: true})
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
	// The answer itself may already ask the question once; the clarify must
	// not speak it a second time. Count occurrences across every spoken line.
	spokenQuestions := 0
	for _, line := range got {
		spokenQuestions += strings.Count(strings.ToLower(line), "did you mean")
	}
	if spokenQuestions != 1 {
		t.Fatalf("the question was spoken %d times: %q", spokenQuestions, got)
	}
	if !reflect.DeepEqual(got, []string{"New York doesn't have a capital in the national sense - did you mean the capital of New York State, which is Albany?"}) {
		t.Fatalf("spoken %q", got)
	}
	if strings.Count(strings.ToLower(rep.Text), "did you mean") != 1 {
		t.Fatalf("record %q", rep.Text)
	}
}

// The clarify window is shared by the action and design/answer questions.
func TestClarifyPendingWindow(t *testing.T) {
	now := time.Now()
	if !clarifyPending(now.Add(-time.Second), now) || clarifyExpired(now.Add(-time.Second), now) {
		t.Fatal("a fresh question is pending")
	}
	if clarifyPending(now.Add(-clarifyWindow-time.Second), now) || !clarifyExpired(now.Add(-clarifyWindow-time.Second), now) {
		t.Fatal("an old question has expired")
	}
	if clarifyPending(time.Time{}, now) || clarifyExpired(time.Time{}, now) {
		t.Fatal("no question is pending and none expired")
	}
}
