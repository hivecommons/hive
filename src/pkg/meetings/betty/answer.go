package betty

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/meetings/meetllm"
)

// Answer limits and timeouts.
const (
	// DefaultUnpromptedTimeout bounds the model call for a room question.
	DefaultUnpromptedTimeout = 2500 * time.Millisecond
	// DefaultAddressedTimeout bounds the model call when addressed.
	DefaultAddressedTimeout = 4 * time.Second
	// DefaultRestyleTimeout bounds restyling one of Spek's questions.
	DefaultRestyleTimeout = 800 * time.Millisecond
	// ChatMaxSentences and ChatMaxChars bound a chat answer.
	ChatMaxSentences = 3
	ChatMaxChars     = 300
	// restyleMaxChars bounds a restyled question.
	restyleMaxChars = 200
)

// LLM is one model call with a system prompt.
type LLM interface {
	Complete(ctx context.Context, system, prompt string) (string, error)
}

// FastLLM is an LLM that can answer a short spoken reply with a faster
// model (meetings.llm.fast_model). The engine asks it only for a voice
// answer, whose length is capped at two sentences, when the deployment
// configured one.
type FastLLM interface {
	CompleteFast(ctx context.Context, system, prompt string) (string, error)
}

// FastStreamingLLM is a StreamingLLM that can also stream a short spoken
// reply on the fast model.
type FastStreamingLLM interface {
	CompleteFastStream(ctx context.Context, system, prompt string, onText func(string)) (string, error)
}

// StreamingLLM is an LLM that can report the reply's text while the model is
// still generating it. CompleteStream returns the whole reply (the same text
// Complete would) and calls onText with each piece as it arrives; onText
// must not block for long. The engine uses it to speak sentences of a
// spoken answer as they become available, and falls back to Complete when a
// model does not implement it.
type StreamingLLM interface {
	CompleteStream(ctx context.Context, system, prompt string, onText func(string)) (string, error)
}

// MeetLLM calls the meetings model through meetllm, charging the meeting's
// usage file and honouring its token budget.
type MeetLLM struct {
	Config meetllm.Config
	// Fast answers short spoken replies with a faster model; nil keeps
	// every answer on Config.
	Fast   *meetllm.Config
	Client *http.Client
}

// Complete implements LLM.
func (m MeetLLM) Complete(ctx context.Context, system, prompt string) (string, error) {
	c := m.Config
	c.System = system
	if c.Timeout <= 0 {
		c.Timeout = DefaultAddressedTimeout
	}
	if c.MaxInFlight <= 0 {
		c.MaxInFlight = 1
	}
	hc := m.Client
	if hc == nil {
		hc = http.DefaultClient
	}
	return meetllm.Complete(ctx, c, hc, prompt)
}

// CompleteStream implements StreamingLLM: a warm agent-backend CLI reports
// its partial text; every other backend and provider reports the finished
// reply once.
func (m MeetLLM) CompleteStream(ctx context.Context, system, prompt string, onText func(string)) (string, error) {
	c := m.Config
	c.System = system
	if c.Timeout <= 0 {
		c.Timeout = DefaultAddressedTimeout
	}
	if c.MaxInFlight <= 0 {
		c.MaxInFlight = 1
	}
	hc := m.Client
	if hc == nil {
		hc = http.DefaultClient
	}
	return meetllm.CompleteStream(ctx, c, hc, prompt, onText)
}

// CompleteFast implements FastLLM: the same call on the fast model, capped
// to a short spoken reply. It falls back to the normal model when no fast
// one is configured.
func (m MeetLLM) CompleteFast(ctx context.Context, system, prompt string) (string, error) {
	hc := m.Client
	if hc == nil {
		hc = http.DefaultClient
	}
	c := m.Config
	if m.Fast != nil {
		c = *m.Fast
	}
	return meetllm.Complete(ctx, voiceConfig(c, system), hc, prompt)
}

// CompleteFastStream implements FastStreamingLLM: the fast model, streaming
// when the backend supports it.
func (m MeetLLM) CompleteFastStream(ctx context.Context, system, prompt string, onText func(string)) (string, error) {
	hc := m.Client
	if hc == nil {
		hc = http.DefaultClient
	}
	c := m.Config
	if m.Fast != nil {
		c = *m.Fast
	}
	return meetllm.CompleteStream(ctx, voiceConfig(c, system), hc, prompt, onText)
}

// voiceConfig is a spoken answer's call settings: the configured fast model
// when there is one, the voice reply cap either way, and the same timeout and
// in-flight floor as the normal call.
func voiceConfig(c meetllm.Config, system string) meetllm.Config {
	c.System = system
	if c.Timeout <= 0 {
		c.Timeout = DefaultAddressedTimeout
	}
	if c.MaxInFlight <= 0 {
		c.MaxInFlight = 1
	}
	if c.MaxReplyTokens <= 0 {
		c.MaxReplyTokens = meetllm.DefaultVoiceReplyTokens
	}
	return c
}

// Close stops the meeting's warm CLIs, if it has any.
func (m MeetLLM) Close() error {
	if m.Config.Pool != nil {
		_ = m.Config.Pool.Close()
	}
	if m.Config.Session != nil {
		return m.Config.Session.Close()
	}
	return nil
}

// Answer is the model's structured reply.
type Answer struct {
	Answer        string   `json:"answer"`
	Confidence    float64  `json:"confidence"`
	NeedsResearch bool     `json:"needs_research"`
	Sources       []string `json:"sources"`
	// Topic is a short label for what was asked ("open PRs"), quoted when
	// the answer is attributed.
	Topic string `json:"topic,omitempty"`
	// Clarify is the one question the model asks back when a request could
	// mean more than one thing, instead of silently guessing a reading.
	Clarify string `json:"clarify,omitempty"`
	// DesignNotes is a design turn's update to the running design notes:
	// the decisions, options and open questions this turn added or changed
	// (design.go).
	DesignNotes string `json:"design_notes,omitempty"`
}

// errNoJSON is returned when the reply holds no JSON object.
var errNoJSON = errors.New("betty: model reply is not a JSON answer")

// ParseAnswer reads the model's JSON answer, tolerating code fences and
// text around the object. Sources may be numbers or strings.
func ParseAnswer(raw string) (Answer, error) {
	i, j := strings.Index(raw, "{"), strings.LastIndex(raw, "}")
	if i < 0 || j <= i {
		return Answer{}, errNoJSON
	}
	var loose struct {
		Answer        string            `json:"answer"`
		Clarify       string            `json:"clarify"`
		Confidence    float64           `json:"confidence"`
		NeedsResearch bool              `json:"needs_research"`
		Sources       []json.RawMessage `json:"sources"`
		Topic         string            `json:"topic"`
		DesignNotes   string            `json:"design_notes"`
	}
	if err := json.Unmarshal([]byte(raw[i:j+1]), &loose); err != nil {
		return Answer{}, errNoJSON
	}
	a := Answer{Answer: strings.TrimSpace(loose.Answer), Confidence: loose.Confidence, NeedsResearch: loose.NeedsResearch,
		Topic: cleanTopic(loose.Topic), Clarify: strings.TrimSpace(loose.Clarify),
		DesignNotes: strings.TrimSpace(loose.DesignNotes)}
	for _, s := range loose.Sources {
		var str string
		if json.Unmarshal(s, &str) == nil {
			a.Sources = append(a.Sources, str)
		} else {
			a.Sources = append(a.Sources, string(s))
		}
	}
	a.Confidence = max(0, min(1, a.Confidence))
	return a, nil
}

// ClipChat bounds a chat answer to three sentences and 300 characters.
func ClipChat(text string) string {
	return clipSentences(text, ChatMaxSentences, ChatMaxChars)
}

// clarifyMaxChars bounds the one question asked back.
const clarifyMaxChars = 120

// Clarify pending rules shared by the action question (actions.go) and the
// design/answer question (design.go, signal.go): a question is pending for
// clarifyWindow, and only a plausible answer completes it.

// clarifyPending reports whether a question asked at at is still waiting for
// its answer.
func clarifyPending(at, now time.Time) bool {
	return !at.IsZero() && now.Sub(at) <= clarifyWindow
}

// clarifyExpired reports whether a question asked at at has waited past its
// window.
func clarifyExpired(at, now time.Time) bool {
	return !at.IsZero() && now.Sub(at) > clarifyWindow
}

// clarifyScaffold is dropped from a question's terms: the words that ask,
// not the options it asks about.
var clarifyScaffold = map[string]bool{
	"question": true, "save": true, "draft": true, "knowledge": true, "note": true,
	"item": true, "create": true, "make": true, "issue": true, "rfc": true,
	"spek": true, "session": true, "these": true, "those": true, "want": true,
}

// clarifyChoiceWords answer a question with an option's place rather than
// its words ("the first one", "both").
var clarifyChoiceWords = map[string]bool{
	"first": true, "second": true, "third": true, "fourth": true, "last": true,
	"former": true, "latter": true, "both": true, "all": true, "none": true,
	"number": true, "option": true,
}

// clarifyTerms are the content words an answer to a clarifying question
// should name ("the open PRs, agent count, Joe Rund" -> open, pr, agent,
// count, joe, rund). A fixed question with no options has no terms.
func clarifyTerms(question string) []string {
	var out []string
	for _, w := range TopicKey(question) {
		if !clarifyScaffold[w] {
			out = append(out, w)
		}
	}
	return out
}

// plausibleClarifyAnswer reports whether text reads as the answer to a
// clarifying question rather than a new request: short, not shaped like a
// question, and (when the question named options) naming one of them or
// picking by place. Anything else expires the question and is handled as the
// line it is (hivecommons/hive#21591).
func plausibleClarifyAnswer(text string, terms []string) bool {
	w := words(text)
	if len(w) == 0 || len(w) > maxClarifyAnswerWords {
		return false
	}
	if strings.Contains(text, "?") || IsQuestion(text) || interrogatives[strings.Trim(w[0], "'")] {
		return false
	}
	if len(terms) == 0 {
		return true
	}
	if intersect(TopicKey(text), terms) > 0 {
		return true
	}
	for _, x := range w {
		if clarifyChoiceWords[strings.Trim(x, "'")] {
			return true
		}
	}
	return false
}

// clarifyRepeatContainment is how much of a clarifying question the answer
// must already ask for the question to count as repeated.
const clarifyRepeatContainment = 0.6

// clarifyRepeatsAnswer reports whether the clarifying question only repeats
// a question the answer already asked. The model is told never to put its
// question in the answer too, but when it does the reply must not say it
// twice (hivecommons/hive#21591: "Did you mean the capital of New York
// State, which is Albany? Did you mean the capital of New York State?").
func clarifyRepeatsAnswer(answer, clarify string) bool {
	q := TopicKey(clarify)
	if len(q) == 0 || strings.TrimSpace(answer) == "" {
		return false
	}
	for _, sentence := range splitSentences(answer) {
		sentence = strings.TrimSpace(sentence)
		if !strings.Contains(sentence, "?") && !IsQuestion(sentence) {
			// Only a question the answer already asks can be repeated; a
			// statement that happens to name the same things is not one.
			continue
		}
		if containment(TopicKey(sentence), q) >= clarifyRepeatContainment {
			return true
		}
	}
	return false
}

// composeAnswer is the reply for a model answer: its text plus, when the
// model asked one back, the clarifying question. The answer gives up a
// sentence and its character room so both fit the reply's caps; with only
// one sentence of room (a degraded reply) the answer, which names the
// assumption, wins and the question is dropped; with no question it is the
// clipped answer alone. The question is always speakable (a chat reply may
// be moved to voice); the answer keeps the chat or voice treatment it had.
func composeAnswer(ans Answer, voice, degraded bool) string {
	maxS, maxC := ChatMaxSentences, ChatMaxChars
	prep := func(s string) string { return s }
	if voice {
		maxS, maxC = VoiceMaxSentences, VoiceMaxChars
		prep = speakable
	}
	if degraded {
		maxS, maxC = DegradedMaxSentences, DegradedMaxChars
		prep = speakable
	}
	answer := clipSentences(prep(ans.Answer), maxS, maxC)
	q := clipSentences(speakable(ans.Clarify), 1, clarifyMaxChars)
	if q != "" && clarifyRepeatsAnswer(answer, q) {
		// The answer already asks the question: saying it again is a stutter,
		// not a question back (hivecommons/hive#21591).
		q = ""
	}
	if q == "" || maxS < 2 {
		if answer != "" {
			return answer
		}
		return q
	}
	budget := maxC - len([]rune(q)) - 1
	if budget < 1 {
		return q
	}
	a := clipSentences(prep(ans.Answer), maxS-1, budget)
	if a == "" {
		return q
	}
	return a + " " + q
}
