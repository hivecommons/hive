// Package improve is Betty's continual-improvement loop (hivecommons/hive).
//
// It records one structured, privacy-conscious signal per meeting turn the
// persona answers (or fails to answer), then periodically clusters the bad
// ones into ranked improvement candidates and files one deduplicated,
// evidence-bearing issue per candidate through the hive's existing issue
// path. It never edits Betty's persona prompts, configuration or knowledge:
// a human or a fix agent makes the change. When a previously filed item
// closes, a later pass measures the same signal on the same question cluster
// and annotates the item with the before/after change.
//
// The gap outcome composes with the sibling "unanswered question" gap store
// (pkg/meetings/betty gaps.go): this package only reads it through GapFeed
// and never reimplements gap detection or filing. The gap outcome is also
// recorded on the turn signal itself, so the loop works whether or not a gap
// store is wired.
package improve

import (
	"sort"
	"strings"
	"time"
	"unicode"
)

// Intent classes of a turn.
const (
	IntentQuestion = "question"
	IntentAction   = "action"
	IntentChat     = "chat"
)

// Turn outcomes.
const (
	// OutcomeAnswered: Betty answered.
	OutcomeAnswered = "answered"
	// OutcomeGap: she could not answer (unsure, no model, low confidence).
	OutcomeGap = "gap"
	// OutcomeTransportFailure: the model was unreachable or rate-limited.
	// These are never knowledge problems and are excluded from clustering.
	OutcomeTransportFailure = "transport_failure"
	// OutcomeResearchTruncated: a deep dive's follow-up came back cut off or
	// with no usable answer. This is a pipeline problem, clustered apart
	// from knowledge gaps.
	OutcomeResearchTruncated = "research_truncated"
)

// Turn modes, so chat and voice answers never average together.
const (
	ModeChat  = "chat"
	ModeVoice = "voice"
)

// Source classes: what answered the turn.
const (
	SourceModel      = "model"
	SourceRetriever  = "retriever"
	SourceHiveStatus = "hive_status"
	SourceDocs       = "docs"
	SourceWikipedia  = "wikipedia"
	SourceWeather    = "weather"
	SourceWeb        = "web"
	SourceResearch   = "research"
	SourceFixed      = "fixed"
	SourceFallback   = "fallback"
)

// Bounds on what a signal retains.
const (
	// MaxQuestionRunes bounds the normalized question kept per signal. The
	// signal never keeps raw meeting speech or participant identities.
	MaxQuestionRunes = 200
	// MaxSamples is the number of distinct normalized questions kept in a
	// candidate's evidence.
	MaxSamples = 3
)

// TurnRecorder receives one signal per persona turn. It must not block for
// long; the engine calls it on its own goroutine.
type TurnRecorder interface {
	RecordTurn(Signal)
}

// Gap is one question the sibling gap store detected she could not answer.
// It is only used to feed the pass additional gaps; this package never
// persists a gap store of its own.
type Gap struct {
	Question string
	Intent   string
	// Mode is chat or voice when the store knows; it keeps a gap in the
	// same cluster as the turn signals for that question.
	Mode   string
	Reason string
	At     time.Time
}

// GapFeed is the sibling gap store as the improvement pass sees it. The
// engine side of that store lives in pkg/meetings/betty (betty.GapSink);
// this package only reads its gaps as an extra failure feed.
type GapFeed interface {
	RecentGaps(since time.Time) []Gap
}

// Signal is one structured, privacy-conscious record of a persona turn.
//
// It deliberately carries no participant identity: the meeting, speaker and
// raw transcript stay in the meeting's own store. Question is the normalized
// question the gap store would retain anyway.
type Signal struct {
	At       time.Time `json:"at"`
	Intent   string    `json:"intent"`
	Source   string    `json:"source,omitempty"`
	Question string    `json:"question,omitempty"`
	// AnswerChars and AnswerSentences describe the answer's shape, not its
	// text.
	AnswerChars     int `json:"answer_chars,omitempty"`
	AnswerSentences int `json:"answer_sentences,omitempty"`
	// FirstTokenMS is heard-to-first-model-token; FirstAudioMS is
	// heard-to-first-spoken-word (when the turn was spoken).
	FirstTokenMS int64 `json:"first_token_ms,omitempty"`
	FirstAudioMS int64 `json:"first_audio_ms,omitempty"`
	AnswerMS     int64 `json:"answer_ms,omitempty"`
	// Repeated and Corrected are the strong negative signals: the same
	// question was asked again, or restated, within a short window.
	Repeated  bool `json:"repeated,omitempty"`
	Corrected bool `json:"corrected,omitempty"`
	// Unsourced marks a chat answer that named no source.
	Unsourced bool `json:"unsourced,omitempty"`
	// Mode is chat or voice. Chat and voice answers have very different
	// latencies and are clustered separately.
	Mode string `json:"mode,omitempty"`
	// FollowUpLatencyMS is a research follow-up's latency, when the turn is
	// one. Research follow-ups take far longer than direct answers.
	FollowUpLatencyMS int64 `json:"follow_up_latency_ms,omitempty"`
	// ResearchTruncated marks a follow-up whose summary was cut off or
	// unusable (the voice meeting spoke a mid-word answer at 26 s).
	ResearchTruncated bool `json:"research_truncated,omitempty"`
	// ResearchTruncatedReason is the research agent's structured truncation
	// reason ("no_summary", "length_ceiling") when it flagged the result;
	// empty when truncation was inferred from the summary's text.
	ResearchTruncatedReason string `json:"research_truncated_reason,omitempty"`
	// Qualifiers are the location/entity words in a direct-source question
	// ("carmel", "ny"), so a wrong resolution (Carmel, Indiana for Carmel,
	// NY) is visible as evidence.
	Qualifiers []string `json:"qualifiers,omitempty"`
	// DirectAmbiguous marks a direct-source answer to a qualified question
	// (a place or entity that could resolve to more than one match).
	DirectAmbiguous bool `json:"direct_ambiguous,omitempty"`
	// Hedge marks an answer prefixed "I'm not sure, but ..." (cite.go) even
	// though a source covered it.
	Hedge bool `json:"hedge,omitempty"`
	// ChannelMismatch marks a spoken mode announcement in a meeting whose
	// channel has voice off ("It's just us now" spoken in a chat-only
	// channel).
	ChannelMismatch bool   `json:"channel_mismatch,omitempty"`
	Outcome         string `json:"outcome"`
}

// QuestionChannelMismatch is the synthetic question a channel-mismatch
// signal clusters under (it is a meeting-mode problem, not a knowledge one).
const QuestionChannelMismatch = "meeting channel mode announcement"

// stopwords are dropped from a question's theme key.
var stopwords = map[string]bool{
	"the": true, "and": true, "for": true, "are": true, "but": true, "not": true, "you": true, "your": true,
	"all": true, "any": true, "can": true, "had": true, "her": true, "was": true, "one": true, "our": true,
	"out": true, "has": true, "have": true, "his": true, "how": true, "its": true, "may": true, "new": true,
	"now": true, "own": true, "see": true, "two": true, "who": true, "did": true, "get": true, "got": true,
	"let": true, "say": true, "she": true, "too": true, "use": true, "way": true, "what": true, "when": true,
	"where": true, "which": true, "why": true, "with": true, "this": true, "that": true, "there": true,
	"their": true, "they": true, "them": true, "then": true, "than": true, "these": true, "those": true,
	"from": true, "into": true, "about": true, "would": true, "could": true, "should": true, "will": true,
	"does": true, "doing": true, "done": true, "just": true, "like": true, "know": true, "think": true,
	"anyone": true, "someone": true, "here": true, "were": true, "been": true, "being": true, "some": true,
	"also": true, "only": true, "very": true, "really": true, "yeah": true, "okay": true, "sure": true,
	"right": true, "well": true, "thing": true, "things": true, "please": true, "thanks": true, "thank": true,
	"tell": true, "maybe": true, "still": true,
}

// NormalizeQuestion bounds and normalizes a question for storage and
// clustering: lowercased, whitespace-collapsed, surrounding punctuation
// stripped, and clipped to MaxQuestionRunes.
func NormalizeQuestion(text string) string {
	s := strings.ToLower(strings.TrimSpace(text))
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, " ?!.,;:\"'()[]{}")
	if r := []rune(s); len(r) > MaxQuestionRunes {
		s = strings.TrimSpace(string(r[:MaxQuestionRunes]))
	}
	return s
}

// wordSet splits text into lowercased content words.
func wordSet(text string) []string {
	fields := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\''
	})
	out := make([]string, 0, len(fields))
	for _, w := range fields {
		w = strings.Trim(w, "'")
		if len([]rune(w)) < 3 || stopwords[w] {
			continue
		}
		out = append(out, w)
	}
	return out
}

// ThemeKey is the clustering identity of a normalized question: its sorted,
// de-duplicated content words. Two phrasings of the same question share a
// theme.
func ThemeKey(question string) string {
	words := wordSet(question)
	if len(words) == 0 {
		return ""
	}
	sort.Strings(words)
	uniq := words[:0]
	for i, w := range words {
		if i == 0 || w != words[i-1] {
			uniq = append(uniq, w)
		}
	}
	return strings.Join(uniq, " ")
}

// signalTheme is a signal's cluster identity: its question theme plus its
// mode, so chat and voice answers never share a cluster (their latencies and
// failure shapes differ). Empty when the signal has no question.
func signalTheme(sig Signal) string {
	t := ThemeKey(sig.Question)
	if t == "" {
		return ""
	}
	if sig.Mode != "" {
		return t + "|" + sig.Mode
	}
	return t
}

// ThemeLabel is a short, human-readable label for a theme's representative
// question, used in issue titles.
func ThemeLabel(question string) string {
	q := NormalizeQuestion(question)
	r := []rune(q)
	if len(r) > 60 {
		q = strings.TrimSpace(string(r[:59])) + "…"
	}
	if q == "" {
		return "unlabelled turns"
	}
	return q
}
