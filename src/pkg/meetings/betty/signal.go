package betty

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/meetings/improve"
)

// Runtime turn signals for Betty's continual-improvement loop. Each answered
// (or failed) turn produces one structured, privacy-conscious signal: intent
// class, what answered it, latency to first token and first audio, the
// answer's shape, whether the user repeated or corrected the question, and
// the outcome. No participant identity or raw meeting text is kept beyond
// the normalized question the gap store retains anyway.

// sourceClass names what answered a turn: the direct sources and docs are
// called out so the improvement pass can recommend the right fix.
func sourceClass(snips []Snippet, t *Timing) string {
	for _, s := range snips {
		switch {
		case s.Source == SourceDocsKapa || s.Source == SourceDocsKapaPage:
			return improve.SourceDocs
		case s.Source == SourceWikipedia:
			return improve.SourceWikipedia
		case s.Source == SourceOpenMeteo || s.Source == SourceNWS:
			return improve.SourceWeather
		}
	}
	for _, s := range snips {
		if s.Source == webSource || strings.HasPrefix(s.Source, webSource+" ") {
			return improve.SourceWeb
		}
	}
	if t == nil {
		return ""
	}
	switch t.Source {
	case SourceHiveStatus:
		return improve.SourceHiveStatus
	case SourceRetrieval:
		return improve.SourceRetriever
	case SourceWeb:
		return improve.SourceWeb
	case SourceResearch:
		return improve.SourceResearch
	case SourceModel:
		return improve.SourceModel
	case SourceFallback:
		return improve.SourceFallback
	case SourceFixed:
		return improve.SourceFixed
	}
	return t.Source
}

// sentenceCount is how many sentences a delivered answer has, at least one
// when it has any text.
func sentenceCount(text string) int {
	n := 0
	for _, r := range text {
		if r == '.' || r == '!' || r == '?' {
			n++
		}
	}
	if n == 0 && strings.TrimSpace(text) != "" {
		n = 1
	}
	return n
}

// classifyIntent labels one turn question, action or chat. Small talk is chat
// first, so "how are you?" is not mistaken for a question.
func classifyIntent(text string) string {
	if isSmallTalk(text) {
		return improve.IntentChat
	}
	return improve.ClassifyRequest(text)
}

// turnIntent classifies one addressed turn: the betty classifier,
// with one contextual promotion. A short, non-small-talk reply right after
// she asked a question is the answer that completes it ("Carmel, New York"
// after "Which city or town do you mean?"), so it belongs to the question
// turn rather than to chat. The marker is consumed so one question back
// earns at most one follow-up.
func (e *Engine) turnIntent(p *pending, now time.Time) string {
	intent := classifyIntent(p.line.Text)
	if p.addressed && intent == improve.IntentChat && !isSmallTalk(p.line.Text) &&
		clarifyPending(e.askedBackAt, now) && plausibleClarifyAnswer(p.line.Text, nil) {
		intent = improve.IntentQuestion
	}
	e.askedBackAt = time.Time{}
	return intent
}

// recordTurn records one answered (or gap/transport) turn.
func (e *Engine) recordTurn(intent, question string, rep Reply, p *pending, a *answered, outcome string, now time.Time) {
	if e.d.Turns == nil {
		return
	}
	sig := improve.Signal{
		At: now, Intent: intent, Question: improve.NormalizeQuestion(question), Outcome: outcome,
	}
	if rep.Timing != nil {
		sig.Source = sourceClass(p.snips, rep.Timing)
		sig.AnswerMS = rep.Timing.AnswerMS
	}
	sig.AnswerChars = utf8.RuneCountInString(strings.TrimSpace(rep.Text))
	sig.AnswerSentences = sentenceCount(rep.Text)
	if a != nil {
		sig.FirstTokenMS = since(p.created, a.firstToken)
		if !a.firstAudio.IsZero() {
			sig.FirstAudioMS = since(p.created, a.firstAudio)
		}
	}
	if sig.FirstAudioMS == 0 && rep.Kind == KindVoice && sig.AnswerMS > 0 {
		// A non-streamed spoken answer is queued at answer-ready: that is
		// when its first audio starts.
		sig.FirstAudioMS = sig.AnswerMS
	}
	sig.Unsourced = rep.Kind == KindChat && len(rep.Sources) == 0 && rep.Research == "" && !rep.NeedsResearch &&
		rep.Timing != nil && rep.Timing.Source != SourceHiveStatus && rep.Timing.Source != SourceFixed
	if rep.Kind == KindVoice {
		sig.Mode = improve.ModeVoice
	} else {
		sig.Mode = improve.ModeChat
	}
	// A hedge is only noise when a source already covered the answer; a
	// model-only hedge is the honest form. The gap classifier's
	// hasUnsurePhrase is the single detector (gaps.go), so the two loops
	// agree on what counts.
	sig.Hedge = outcome == improve.OutcomeAnswered && sig.Source != improve.SourceModel && hasUnsurePhrase(rep.Text)
	// A direct source that resolved the wrong place of the same name is
	// the gap classifier's weatherLocationMismatch (gaps.go); the qualifier
	// words are kept as evidence.
	if sig.Source == improve.SourceWeather || sig.Source == improve.SourceWikipedia {
		if weatherLocationMismatch(question, p.snips) {
			sig.DirectAmbiguous = true
			sig.Qualifiers = directQualifiers(question)
		}
	}
	e.d.Turns.RecordTurn(sig)
}

// recordRepeat records a repeated question as a strong negative signal. The
// previous answer is the one being complained about; this turn itself is
// dropped, so it carries no answer.
func (e *Engine) recordRepeat(trig Trigger, text string, now time.Time) {
	if e.d.Turns == nil {
		return
	}
	q := trig.Normalised
	if strings.TrimSpace(q) == "" {
		q = trig.Rest
	}
	if strings.TrimSpace(q) == "" {
		q = text
	}
	mode := improve.ModeChat
	if trig.VoiceWanted {
		mode = improve.ModeVoice
	}
	e.d.Turns.RecordTurn(improve.Signal{
		At: now, Intent: improve.IntentQuestion, Question: improve.NormalizeQuestion(q),
		Mode: mode, Repeated: true, Outcome: improve.OutcomeAnswered,
	})
}

// recordCorrected records a restated question as a negative signal.
func (e *Engine) recordCorrected(text string, now time.Time) {
	if e.d.Turns == nil {
		return
	}
	// Corrections are only detected on spoken lines (repeat.go).
	e.d.Turns.RecordTurn(improve.Signal{
		At: now, Intent: improve.IntentQuestion, Question: improve.NormalizeQuestion(text),
		Mode: improve.ModeVoice, Corrected: true, Outcome: improve.OutcomeAnswered,
	})
}

// recordAction records an action request (draft, RFC, Spek session, note) so
// the intent mix is complete.
func (e *Engine) recordAction(text string, now time.Time) {
	if e.d.Turns == nil {
		return
	}
	e.d.Turns.RecordTurn(improve.Signal{
		At: now, Intent: improve.IntentAction, Question: improve.NormalizeQuestion(text),
		Mode: improve.ModeChat, Source: improve.SourceFixed, Outcome: improve.OutcomeAnswered,
	})
}

// recordFollowUpTurn records a deep-dive follow-up: its real latency from
// the question being heard, and whether the research pipeline returned no
// usable answer (the gap classifier's researchResultGapReason: the research
// agent's truncation flag first, the summary's text as the fallback). A
// truncated or "found nothing" research summary is a pipeline outcome, not
// a knowledge gap, and clusters apart.
func (e *Engine) recordFollowUpTurn(query string, res ResearchResult, voice bool, latency time.Duration) {
	if e.d.Turns == nil {
		return
	}
	mode := improve.ModeChat
	if voice {
		mode = improve.ModeVoice
	}
	unusable := researchResultGapReason(res) != ""
	outcome := improve.OutcomeAnswered
	if unusable {
		outcome = improve.OutcomeResearchTruncated
	}
	e.d.Turns.RecordTurn(improve.Signal{
		At: e.d.Now(), Intent: improve.IntentQuestion, Question: improve.NormalizeQuestion(query),
		Source: improve.SourceResearch, Mode: mode, Outcome: outcome,
		FollowUpLatencyMS: latency.Milliseconds(), ResearchTruncated: unusable,
		ResearchTruncatedReason: res.TruncatedReason,
	})
}

// qualifierPrepositions introduce a place or entity a direct source may
// resolve wrongly ("weather in Carmel ny" -> Carmel, Indiana).
var qualifierPrepositions = []string{" in ", " of ", " near ", " at ", " for "}

// directQualifiers are the words after a place/entity preposition, bounded
// and normalized; nil when the question names no qualifier.
func directQualifiers(question string) []string {
	low := " " + strings.ToLower(strings.Join(strings.Fields(question), " ")) + " "
	for _, p := range qualifierPrepositions {
		i := strings.Index(low, p)
		if i < 0 {
			continue
		}
		rest := strings.Fields(low[i+len(p):])
		var out []string
		for _, w := range rest {
			w = strings.Trim(w, " ?!.,;:\"'()[]{}")
			if w == "" {
				continue
			}
			out = append(out, w)
			if len(out) == 4 {
				break
			}
		}
		return out
	}
	return nil
}

// RecordChannelMismatch records a spoken mode announcement in a meeting
// whose channel has voice off. It is a minor signal: the room cannot hear
// the note, so it should go to chat.
func (e *Engine) RecordChannelMismatch() {
	if e.d.Turns == nil {
		return
	}
	e.d.Turns.RecordTurn(improve.Signal{
		At: e.d.Now(), Intent: improve.IntentChat, Question: improve.QuestionChannelMismatch,
		Mode: improve.ModeVoice, Source: improve.SourceFixed, ChannelMismatch: true, Outcome: improve.OutcomeAnswered,
	})
}
