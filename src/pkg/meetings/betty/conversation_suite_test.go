package betty

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/meetings/improve"
)

// Conversational behaviour: the rules the persona prompt states, the reply
// shapes the engine enforces, and the two failure directions that matter in
// a live call - filler in front of an answer, and a question asked of a room
// that never addressed her.

// suiteAnswerLLM answers with an exact JSON answer body.
func suiteAnswerLLM(body string) *fakeLLM {
	return &fakeLLM{reply: func(string, string) (string, error) { return body, nil }}
}

func suiteSentences(text string) int {
	n := 0
	for i, r := range text {
		if r == '.' || r == '!' || r == '?' {
			if i+1 == len(text) || text[i+1] == ' ' {
				n++
			}
		}
	}
	return n
}

func TestConversationPromptCarriesTheBehaviorRules(t *testing.T) {
	sys := SystemPrompt(config.MeetingsPersonaConfig{}.Resolve())
	rules := []struct {
		name string
		want string
	}{
		{"no praise or filler", "Never open with praise or filler"},
		{"names the banned openers", `"great question", "good point"`},
		{"one question at most", "At most one question per reply"},
		{"only when the reading matters", "only when the answer changes with the reading"},
		{"state the assumption", "say in a few words that you are assuming it"},
		{"answer, do not recite", "answer what was asked and stop there"},
		{"pushback first", "say so plainly and first"},
		{"no cushioning", "Do not cushion it with praise or agreement"},
		{"accept a correction briefly", "accept it in a few words"},
		{"no long apology", "do not apologise at length"},
		{"chat limit", "at most 3 sentences and 300 characters"},
		{"voice limit", "at most 2 sentences and 200 characters"},
		{"no name in front", "never open a reply with their name"},
		{"never claim an action", "Never claim you did something you did not do"},
		{"honest when unsure", "say you are not sure rather than guess"},
	}
	for _, r := range rules {
		t.Run(r.name, func(t *testing.T) {
			if !strings.Contains(sys, r.want) {
				t.Fatalf("system prompt missing %q", r.want)
			}
		})
	}
}

func TestConversationAnswerPromptAsksOnlyWhenAddressed(t *testing.T) {
	addressed := answerPrompt(modeAddressed, "Bo", "Betty, when does the upgrade finish?", nil, nil, false)
	room := answerPrompt(modeQuestion, "Bo", "when does the upgrade finish?", nil, nil, false)
	for _, want := range []string{"asking beats guessing", "never also put the question in answer", "Set needs_research to false when you set clarify"} {
		if !strings.Contains(addressed, want) {
			t.Errorf("addressed prompt missing %q", want)
		}
	}
	for _, want := range []string{"never ask a question back", "leave clarify empty"} {
		if !strings.Contains(room, want) {
			t.Errorf("room prompt missing %q", want)
		}
	}
	if strings.Contains(room, "asking beats guessing") {
		t.Fatal("a room prompt must not invite a question back")
	}
}

func TestConversationComposeAnswer(t *testing.T) {
	cases := []struct {
		name        string
		answer      Answer
		voice, degr bool
		checks      []func(string) string
	}{
		{
			name:   "answer plus one question",
			answer: Answer{Answer: "Assuming the OKE control plane, it finishes Thursday.", Clarify: "Control plane or nodes?"},
			checks: []func(string) string{
				contains("Assuming the OKE control plane"),
				endsWith("Control plane or nodes?"),
				exactlyOneQuestion,
			},
		},
		{
			name:   "two questions in clarify: only the first is asked",
			answer: Answer{Answer: "It ships Friday.", Clarify: "Staging or production? And when?"},
			checks: []func(string) string{
				endsWith("Staging or production?"),
				notContains("And when?"),
				exactlyOneQuestion,
			},
		},
		{
			name:   "long answer gives up a sentence for the question",
			answer: Answer{Answer: "Assuming staging. The release ships Friday. It was delayed by the cert.", Clarify: "Staging or production?"},
			checks: []func(string) string{
				endsWith("Staging or production?"),
				notContains("delayed by the cert"),
			},
		},
		{
			name:   "question alone is the whole reply",
			answer: Answer{Clarify: "What about the deploy?"},
			checks: []func(string) string{equals("What about the deploy?")},
		},
		{
			name:   "answer alone",
			answer: Answer{Answer: "It ships Friday."},
			checks: []func(string) string{equals("It ships Friday.")},
		},
		{
			name:   "nothing at all",
			answer: Answer{},
			checks: []func(string) string{equals("")},
		},
		{
			name:   "degraded keeps the assumption and drops the question",
			answer: Answer{Answer: "Assuming OKE, it finishes Thursday.", Clarify: "Control plane or nodes?"},
			degr:   true,
			checks: []func(string) string{contains("Assuming OKE"), notContains("Control plane or nodes"), atMostSentences(1)},
		},
		{
			name:   "voice question is speakable",
			answer: Answer{Answer: "It ships Friday.", Clarify: "See [the plan](https://example.com/plan)?"},
			voice:  true,
			checks: []func(string) string{notContains("https://"), notContains("["), atMostRunes(VoiceMaxChars)},
		},
		{
			name:   "voice answer is speakable",
			answer: Answer{Answer: "**It ships Friday** per [the plan](https://example.com/plan)."},
			voice:  true,
			checks: []func(string) string{notContains("**"), notContains("https://"), contains("the plan")},
		},
		{
			name:   "chat answer is clipped to three sentences",
			answer: Answer{Answer: "One. Two. Three. Four. Five."},
			checks: []func(string) string{equals("One. Two. Three."), atMostSentences(3)},
		},
		{
			name:   "chat answer is clipped to 300 characters",
			answer: Answer{Answer: strings.Repeat("word ", 100)},
			checks: []func(string) string{atMostRunes(ChatMaxChars)},
		},
		{
			name:   "voice answer is clipped to two sentences and 200 characters",
			answer: Answer{Answer: strings.Repeat("long sentence here. ", 10)},
			voice:  true,
			checks: []func(string) string{atMostSentences(2), atMostRunes(VoiceMaxChars)},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := composeAnswer(c.answer, c.voice, c.degr)
			for _, check := range c.checks {
				if msg := check(got); msg != "" {
					t.Fatalf("%s: %q", msg, got)
				}
			}
		})
	}
}

func contains(s string) func(string) string {
	return func(got string) string {
		if !strings.Contains(got, s) {
			return "missing " + s
		}
		return ""
	}
}

func notContains(s string) func(string) string {
	return func(got string) string {
		if strings.Contains(got, s) {
			return "must not contain " + s
		}
		return ""
	}
}

func endsWith(s string) func(string) string {
	return func(got string) string {
		if !strings.HasSuffix(got, s) {
			return "must end with " + s
		}
		return ""
	}
}

func equals(s string) func(string) string {
	return func(got string) string {
		if got != s {
			return fmt.Sprintf("want %q, got %q", s, got)
		}
		return ""
	}
}

func exactlyOneQuestion(got string) string {
	if n := strings.Count(got, "?"); n != 1 {
		return fmt.Sprintf("want exactly one question, got %d", n)
	}
	return ""
}

func atMostSentences(n int) func(string) string {
	return func(got string) string {
		if got := suiteSentences(got); got > n {
			return fmt.Sprintf("want at most %d sentences, got %d", n, got)
		}
		return ""
	}
}

func atMostRunes(n int) func(string) string {
	return func(got string) string {
		if l := len([]rune(got)); l > n {
			return fmt.Sprintf("want at most %d runes, got %d", n, l)
		}
		return ""
	}
}

// A room question the model wanted to ask back about is answered plainly:
// the clarify is dropped, never spoken to a room that did not address her.
func TestConversationRoomQuestionNeverAsksBack(t *testing.T) {
	llm := suiteAnswerLLM(`{"answer":"It ships Friday.","confidence":0.9,"clarify":"Staging or production?"}`)
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Ana", Text: "When does the release ship?"})
	rep := r.reply()
	if rep.Trigger != TriggerQuestion || rep.Text != "It ships Friday." || strings.Contains(rep.Text, "?") {
		t.Fatalf("a room answer never asks back: %+v", rep)
	}
	if !strings.Contains(llm.last().prompt, "never ask a question back") {
		t.Fatal("the room prompt says so too")
	}
}

// An addressed vague request is answered on its best reading with the
// assumption named and one question back; the reply claims no research.
func TestConversationAddressedVagueRequestClarifies(t *testing.T) {
	llm := suiteAnswerLLM(`{"answer":"Assuming you mean the staging cluster, it finishes Thursday.","confidence":0.4,"needs_research":true,"clarify":"Did you mean staging or production?"}`)
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the upgrade finish?"})
	rep := r.reply()
	if rep.Trigger != TriggerAddressed || rep.NeedsResearch || rep.Research != "" {
		t.Fatalf("a clarified request starts no research: %+v", rep)
	}
	if !strings.HasPrefix(rep.Text, "Assuming you mean the staging cluster") || !strings.HasSuffix(rep.Text, "Did you mean staging or production?") {
		t.Fatalf("assumption and question: %q", rep.Text)
	}
	if strings.Count(rep.Text, "?") != 1 {
		t.Fatalf("one question at most: %q", rep.Text)
	}
	if p := llm.last().prompt; !strings.Contains(p, "asking beats guessing") {
		t.Fatal("the addressed prompt invites the one question")
	}
}

// A pushback answer passes through as said: the engine adds no cushion.
func TestConversationPushbackPassesThrough(t *testing.T) {
	llm := suiteAnswerLLM(`{"answer":"That breaks the deploy: the certificate expires before the rollout.","confidence":0.9}`)
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Bo", Text: "Betty, we'll rotate the cert during the deploy."})
	rep := r.reply()
	if rep.Text != "That breaks the deploy: the certificate expires before the rollout." {
		t.Fatalf("pushback %q", rep.Text)
	}
	for _, filler := range []string{"Great", "Good point", "Interesting", "Certainly", "Absolutely"} {
		if strings.HasPrefix(rep.Text, filler) {
			t.Fatalf("cushioned with %q: %q", filler, rep.Text)
		}
	}
}

// A spoken request with no words after her name asks for a thought on the
// discussion once there is a discussion; with nothing said yet it is a
// hello, never an invented answer.
func TestConversationThoughtsVersusHello(t *testing.T) {
	llm := suiteAnswerLLM(`{"answer":"","confidence":0.9,"clarify":"What would you like me to look at?"}`)
	r := newRig(t, testSettings(), llm)
	r.e.Observe(Line{Who: "Ana", Text: "the deploy window is tight", Spoken: true})
	r.none(testWait)
	r.e.Observe(Line{Who: "Bo", Text: "Betty?", Spoken: true})
	if rep := r.reply(); rep.Trigger != TriggerAck {
		t.Fatalf("ack %+v", rep)
	}
	if rep := r.reply(); rep.Trigger != TriggerAddressed || rep.Text != "What would you like me to look at?" {
		t.Fatalf("thoughts path %+v", rep)
	}
	if p := llm.last().prompt; !strings.Contains(p, "thoughts on the recent discussion") {
		t.Fatalf("the thoughts prompt:\n%s", p)
	}

	h := newRig(t, testSettings(), suiteAnswerLLM(`{"answer":"should not be used","confidence":0.9}`))
	h.e.Observe(Line{Who: "Bo", Text: "Betty?", Spoken: true})
	if rep := h.reply(); rep.Trigger != TriggerAddressed || rep.Text != fallbackHello {
		t.Fatalf("a bare name with no discussion is a hello: %+v", rep)
	}
}

// Stock lines and fallbacks carry no filler opener; the fixed ack lines are
// exactly the persona's list.
func TestConversationNoFillerInStockLines(t *testing.T) {
	ph := phrasesFor("en")
	p := config.MeetingsPersonaConfig{}.Resolve()
	lines := map[string]string{
		"hello":            fallbackHello,
		"unsure":           fallbackUnsure,
		"no model":         fallbackNoModel,
		"intro":            p.Intro(),
		"one-on-one enter": ph.oneOnOneEnter,
		"one-on-one leave": ph.oneOnOneLeave,
		"paused":           ph.pausedAck,
		"dig in":           ph.digInAt(0),
		"still":            ph.still,
	}
	banned := []string{"great question", "good question", "good point", "interesting", "certainly", "absolutely", "of course", "sure,"}
	for name, line := range lines {
		lower := strings.ToLower(line)
		for _, b := range banned {
			if strings.HasPrefix(lower, b) {
				t.Errorf("%s line opens with filler %q: %q", name, b, line)
			}
		}
		if strings.TrimSpace(line) == "" {
			t.Errorf("%s line is empty", name)
		}
	}
}

func TestConversationBriefVoice(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
		ok   bool
	}{
		{"short answer is said whole", "It ships Friday.", "It ships Friday.", false},
		{"long answer is said as its first sentence", "It ships Friday. " + strings.Repeat("more detail ", 12), "It ships Friday.", true},
		{"one very long sentence is not cut", strings.Repeat("a", VoiceBriefOverChars+10) + ".", strings.Repeat("a", VoiceBriefOverChars+10) + ".", false},
		{"first sentence too long is not cut", strings.Repeat("a", VoiceBriefMaxChars+1) + ". " + strings.Repeat("b", 40) + ".", strings.Repeat("a", VoiceBriefMaxChars+1) + ". " + strings.Repeat("b", 40) + ".", false},
		{"whitespace is collapsed", "  It   ships   Friday.  " + strings.Repeat("x ", 80), "It ships Friday.", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := BriefVoice(c.text)
			if ok != c.ok || got != c.want {
				t.Fatalf("BriefVoice = (%q, %v), want (%q, %v)", got, ok, c.want, c.ok)
			}
		})
	}
}

// The listening tone is not an answer: it carries no text and never counts
// as something she said.
func TestConversationToneIsNotAnAnswer(t *testing.T) {
	r := newRig(t, toneSettings(true), answerLLM())
	r.e.Observe(Line{Who: "Bo", Text: "Betty, when does the release ship?", Spoken: true})
	first := r.reply()
	if first.Trigger != TriggerTone || first.Text != "" || first.Kind != KindVoice || !first.VoiceWanted {
		t.Fatalf("tone %+v", first)
	}
	if !stockTrigger(TriggerTone) || stockTrigger(TriggerAddressed) {
		t.Fatal("a tone is stock; an answer is not")
	}
}

// Every utterance in a 1:1 is answered or acknowledged, never treated as a
// soliloquy: the companion note is chat, and a statement gets a reply.
func TestConversationOneOnOneStatementIsAnswered(t *testing.T) {
	r := newRig(t, testSettings(), answerLLM())
	r.e.ObserveParticipants([]string{"Ana"})
	if rep := r.reply(); rep.Trigger != TriggerMode {
		t.Fatalf("mode note %+v", rep)
	}
	r.e.Observe(Line{Who: "Ana", Text: "the deploy window is tight"})
	if rep := r.reply(); rep.Trigger != TriggerAddressed || rep.Kind != KindChat {
		t.Fatalf("a typed 1:1 statement is answered: %+v", rep)
	}
}

// A late reply says what it answers without naming the speaker; two people
// on one topic are told apart by name.
func TestConversationAttributionRules(t *testing.T) {
	if got := stripAskerName("Andy, it ships Friday.", "Andy"); got != "It ships Friday." {
		t.Fatalf("name stripped: %q", got)
	}
	if got := stripAskerName("Yes, Andy, I can hear you.", "Andy"); got != "Yes, I can hear you." {
		t.Fatalf("name after an opener: %q", got)
	}
	if got := attribute("en", true, "Bo", "open PRs", "Twelve are open."); !strings.Contains(got, "open PRs") {
		t.Fatalf("spoken attribution names the topic: %q", got)
	}
}

// The engine does not add a second acknowledgement when the answer is ready
// within the ack watchdog, so no filler precedes a fast answer in a 1:1.
func TestConversationNoFillerBeforeAFastAnswer(t *testing.T) {
	s := testSettings()
	s.AckDelay = DefaultAckDelay
	r := newRig(t, s, answerLLM())
	r.e.Observe(Line{Who: "Ana", Text: "Betty, when does the release ship?", Spoken: true})
	select {
	case rep := <-r.e.Replies():
		if rep.Trigger == TriggerAck {
			t.Fatalf("a fast answer must not be preceded by an ack: %+v", rep)
		}
		if rep.Trigger != TriggerAddressed {
			t.Fatalf("fast answer %+v", rep)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no answer")
	}
}

// ── Seeded from real live meetings (hive's hive, 2026-12-03) ──
//
// These turns are copied from the transcripts on the spoke
// (mtg-bb5063c66020 chat, mtg-725e5f6ab789 voice, mtg-ec17e317f0bf
// provider failure). They pin the runtime signal shape the continual-
// improvement loop depends on: chat vs voice mode, hedge misuse, a direct
// source resolving the wrong place, and a truncated research follow-up.

type capturedTurns struct {
	mu   sync.Mutex
	sigs []improve.Signal
}

func (c *capturedTurns) RecordTurn(s improve.Signal) {
	c.mu.Lock()
	c.sigs = append(c.sigs, s)
	c.mu.Unlock()
}

func (c *capturedTurns) all() []improve.Signal {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]improve.Signal, len(c.sigs))
	copy(out, c.sigs)
	return out
}

// waitFor waits until a captured signal matches, and returns it.
func (c *capturedTurns) waitFor(t *testing.T, match func(improve.Signal) bool) improve.Signal {
	t.Helper()
	var found improve.Signal
	testutil.Eventually(t, 5*time.Second, func() bool {
		for _, s := range c.all() {
			if match(s) {
				found = s
				return true
			}
		}
		return false
	}, "turn signal")
	return found
}

func TestConversationSeededHedgeMisuseIsRecorded(t *testing.T) {
	// "Who are our competitors?" -> "I'm not sure, but the docs frame
	// these as comparisons..." (knowledge source, so the hedge is filler).
	rec := &capturedTurns{}
	llm := &fakeLLM{reply: func(string, string) (string, error) {
		return `{"answer":"I'm not sure, but the docs frame these as comparisons.","confidence":0.9,"needs_research":false,"sources":[1]}`, nil
	}}
	r := newRigWith(t, testSettings(), llm, func(d *Deps) { d.Turns = rec })
	r.e.Observe(Line{Who: "Andy", Text: "Betty, who are our competitors?"})
	r.reply()
	sig := rec.waitFor(t, func(s improve.Signal) bool { return s.Hedge })
	if sig.Mode != improve.ModeChat || sig.Source != improve.SourceRetriever {
		t.Fatalf("hedge signal shape %+v", sig)
	}
}

func TestConversationSeededDirectSourceQualifierIsRecorded(t *testing.T) {
	// "Betty, what is the weather in Carmel ny" was answered with Carmel,
	// Indiana. The signal keeps the qualifier words so the pass can see it.
	rec := &capturedTurns{}
	weather := fakeRetriever{hits: []Snippet{{Source: SourceOpenMeteo, Title: "Weather in Carmel, Indiana", Text: "54F and overcast."}}}
	r := newRigWith(t, testSettings(), answerLLM(), func(d *Deps) {
		d.Turns = rec
		d.Retrievers = []Retriever{weather}
	})
	r.e.Observe(Line{Who: "andy", Text: "Betty, what is the weather in Carmel ny"})
	r.reply()
	sig := rec.waitFor(t, func(s improve.Signal) bool { return s.DirectAmbiguous })
	if sig.Source != improve.SourceWeather {
		t.Fatalf("want a weather source, got %+v", sig)
	}
	joined := strings.Join(sig.Qualifiers, " ")
	if !strings.Contains(joined, "carmel") || !strings.Contains(joined, "ny") {
		t.Fatalf("qualifiers %v do not carry the place", sig.Qualifiers)
	}
}

func TestConversationSeededResearchTruncationIsItsOwnOutcome(t *testing.T) {
	// mtg-bb5063c66020: "The research summary came through cut off..." at
	// 24 s, and mtg-725e5f6ab789 spoke a mid-word answer at 26 s. Both are
	// research-pipeline failures, not knowledge gaps.
	rec := &capturedTurns{}
	r := newRigWith(t, testSettings(), answerLLM(), func(d *Deps) { d.Turns = rec })
	r.e.FollowUpInAt("What sources do you have access to?",
		"The research summary came through cut off, so I don't have a usable answer to share yet.", false, 24*time.Second)
	sig := rec.waitFor(t, func(s improve.Signal) bool { return s.ResearchTruncated })
	if sig.Outcome != improve.OutcomeResearchTruncated || sig.FollowUpLatencyMS != 24000 || sig.ResearchTruncatedReason != "" {
		t.Fatalf("truncated follow-up shape %+v", sig)
	}
	if sig.Mode != improve.ModeChat {
		t.Fatalf("mode %q", sig.Mode)
	}
}

func TestConversationFlaggedResearchTruncationNeedsNoText(t *testing.T) {
	// hivecommons/hive#21358: the research agent's structured flag decides,
	// not the summary's wording.
	rec := &capturedTurns{}
	r := newRigWith(t, testSettings(), answerLLM(), func(d *Deps) { d.Turns = rec })
	r.e.FollowUpResult("What sources do you have access to?", ResearchResult{
		Summary: "Betty can read the meeting notes and the docs.", Truncated: true, TruncatedReason: "length_ceiling", TruncatedLimit: 500,
	}, true, 26*time.Second)
	sig := rec.waitFor(t, func(s improve.Signal) bool { return s.ResearchTruncated })
	if sig.Outcome != improve.OutcomeResearchTruncated || sig.ResearchTruncatedReason != "length_ceiling" || sig.Mode != improve.ModeVoice {
		t.Fatalf("flagged follow-up shape %+v", sig)
	}
}

func TestConversationSeededChatOnlyModeAnnouncementIsRecorded(t *testing.T) {
	rec := &capturedTurns{}
	r := newRigWith(t, testSettings(), answerLLM(), func(d *Deps) { d.Turns = rec })
	r.e.RecordChannelMismatch()
	sig := rec.waitFor(t, func(s improve.Signal) bool { return s.ChannelMismatch })
	if sig.Question != improve.QuestionChannelMismatch || sig.Mode != improve.ModeVoice {
		t.Fatalf("channel mismatch shape %+v", sig)
	}
}
