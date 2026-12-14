package betty

import (
	"context"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/meetings/improve"
)

// Streaming spoken answers (hivecommons/hive#21111 follow-up). The persona's
// model streams its JSON reply, so a spoken answer can be said sentence by
// sentence while the rest is still being generated instead of waiting for
// the whole turn. queue.go asks the model through StreamingLLM and hands the
// sentences to streamSentences, which speaks them through the session's
// queued say (Manager.SayQueued).

// answered is one model call's result arriving on the engine loop.
type answered struct {
	id  int
	ans Answer
	err error
	// done is when the model call returned.
	done time.Time
	// speech is what the streaming path already said of this answer ("" when
	// nothing was spoken); truncated marks that the answer went on past the
	// spoken caps, so the rest must go to chat.
	speech    string
	truncated bool
	// firstToken is when the first model text arrived; firstAudio is when
	// the first spoken word was handed to the meeting. Both feed the
	// improvement loop's latency signals.
	firstToken time.Time
	firstAudio time.Time
}

// answerKey is the JSON key whose string value is the spoken answer.
const answerKey = `"answer"`

// answerExtractor reads the contents of the model reply's "answer" string
// from the raw JSON as it streams, and yields the answer's completed
// sentences. It is deliberately tolerant: anything that does not look like
// the JSON answer (a code fence, a different reading, malformed content)
// stops it without yielding text, and the caller keeps the existing
// full-result path.
type answerExtractor struct {
	raw   strings.Builder
	pos   int
	scan  int
	state int
	// sentence accumulates the current sentence; hold is a terminator that
	// may or may not end it ("3.14", "e.g."), decided by the next rune.
	sentence strings.Builder
	hold     rune
}

const (
	exKey = iota
	exColon
	exQuote
	exString
	exDone
	exInvalid
)

// Feed adds a piece of the model's raw reply and returns the sentences it
// completed.
func (x *answerExtractor) Feed(delta string) []string {
	if x.state == exDone || x.state == exInvalid || delta == "" {
		return nil
	}
	x.raw.WriteString(delta)
	return x.process()
}

// Close ends the extractor at the end of the stream: a sentence with no
// terminator is not yielded (the reply was cut or malformed), and the
// caller falls back to the full-result path.
func (x *answerExtractor) Close() []string { return nil }

func skipSpace(s string, i int) int {
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func (x *answerExtractor) process() []string {
	raw := x.raw.String()
	for {
		switch x.state {
		case exKey:
			i := strings.Index(raw[x.scan:], answerKey)
			if i < 0 {
				// Keep the last len(answerKey)-1 bytes: the key may be split
				// across two deltas.
				if n := len(raw) - len(answerKey) + 1; n > x.scan {
					x.scan = n
				}
				return nil
			}
			i += x.scan
			// A key is a member: the previous non-space byte is '{' or ','.
			// A quoted "answer" inside another value is not a key.
			before := strings.TrimRight(raw[:i], " \t\r\n")
			if before != "" && !strings.HasSuffix(before, "{") && !strings.HasSuffix(before, ",") {
				x.scan = i + 1
				continue
			}
			x.pos = i + len(answerKey)
			x.state = exColon
		case exColon:
			p := skipSpace(raw, x.pos)
			if p >= len(raw) {
				x.pos = p
				return nil
			}
			if raw[p] != ':' {
				x.state = exInvalid
				return nil
			}
			x.pos = p + 1
			x.state = exQuote
		case exQuote:
			p := skipSpace(raw, x.pos)
			if p >= len(raw) {
				x.pos = p
				return nil
			}
			if raw[p] != '"' {
				x.state = exInvalid
				return nil
			}
			x.pos = p + 1
			x.state = exString
		case exString:
			return x.processString(raw)
		default:
			return nil
		}
	}
}

func (x *answerExtractor) processString(raw string) []string {
	var out []string
	for x.pos < len(raw) {
		c := raw[x.pos]
		if c == '\\' {
			if x.pos+1 >= len(raw) {
				return out // an escape split across deltas
			}
			switch e := raw[x.pos+1]; e {
			case '"', '\\', '/':
				out = x.add(out, rune(e))
				x.pos += 2
			case 'b':
				out = x.add(out, '\b')
				x.pos += 2
			case 'f':
				out = x.add(out, '\f')
				x.pos += 2
			case 'n':
				out = x.add(out, '\n')
				x.pos += 2
			case 'r':
				out = x.add(out, '\r')
				x.pos += 2
			case 't':
				out = x.add(out, '\t')
				x.pos += 2
			case 'u':
				if x.pos+6 > len(raw) {
					return out // \uXXXX split across deltas
				}
				// A \u escape is exactly four hex digits (at most 0xFFFF).
				// The bound also makes the uint64 -> rune conversion safe.
				n, err := strconv.ParseUint(raw[x.pos+2:x.pos+6], 16, 16)
				if err != nil || n > utf8.MaxRune {
					x.state = exInvalid
					return out
				}
				out = x.add(out, rune(n))
				x.pos += 6
			default:
				x.state = exInvalid
				return out
			}
			continue
		}
		if c == '"' {
			out = x.flush(out)
			x.state = exDone
			x.pos++
			return out
		}
		r, size := utf8.DecodeRuneInString(raw[x.pos:])
		if r == utf8.RuneError && size == 1 {
			if !utf8.FullRuneInString(raw[x.pos:]) {
				return out // a UTF-8 sequence split across deltas
			}
		}
		out = x.add(out, r)
		x.pos += size
	}
	return out
}

// add appends one decoded rune to the current sentence and, when it closes
// the sentence, yields that sentence.
func (x *answerExtractor) add(out []string, r rune) []string {
	if x.hold != 0 {
		if unicode.IsSpace(r) {
			// The terminator ended the sentence; the whitespace separates it
			// from the next one.
			x.sentence.WriteRune(x.hold)
			x.hold = 0
			return x.emit(out)
		}
		// It did not ("3.14", "e.g."): keep it as part of the sentence.
		x.sentence.WriteRune(x.hold)
		x.hold = 0
	}
	if r == '.' || r == '!' || r == '?' {
		x.hold = r
		return out
	}
	x.sentence.WriteRune(r)
	return out
}

func (x *answerExtractor) emit(out []string) []string {
	// Collapse the whitespace an answer may carry (a line break inside a
	// sentence) the same way a spoken line does.
	s := strings.Join(strings.Fields(x.sentence.String()), " ")
	x.sentence.Reset()
	if s != "" {
		out = append(out, s)
	}
	return out
}

// flush yields the sentence left at the closing quote, including a held
// terminator.
func (x *answerExtractor) flush(out []string) []string {
	if x.hold != 0 {
		x.sentence.WriteRune(x.hold)
		x.hold = 0
	}
	return x.emit(out)
}

// completeStreaming runs the model call and reports the answer's sentences
// as they arrive. It returns the whole raw reply (as Complete would), the
// text that was actually spoken ("" when nothing could be spoken, so the
// caller uses the ordinary reply path) and whether the answer went on past
// the spoken caps (the rest goes to chat).
func (e *Engine) completeStreaming(ctx context.Context, system, prompt string) (raw string, err error, speech string, truncated bool, firstToken, firstAudio time.Time) {
	// A spoken answer that can use the meeting's fast model streams on it
	// (meetings.llm.fast_model); everything else streams on the normal one.
	var stream func(onText func(string)) (string, error)
	if fs, ok := e.d.LLM.(FastStreamingLLM); ok {
		stream = func(onText func(string)) (string, error) { return fs.CompleteFastStream(ctx, system, prompt, onText) }
	} else if slm, ok := e.d.LLM.(StreamingLLM); ok {
		stream = func(onText func(string)) (string, error) { return slm.CompleteStream(ctx, system, prompt, onText) }
	} else {
		raw, err = e.d.LLM.Complete(ctx, system, prompt)
		return raw, err, "", false, e.d.Now(), time.Time{}
	}
	ext := &answerExtractor{}
	sentences := make(chan string, 8)
	var spoken strings.Builder
	// The worker owns spoken and truncated; the wait on done publishes them.
	done := make(chan struct{})
	go func() {
		defer close(done)
		n, chars := 0, 0
		stopped := false
		for s := range sentences {
			if stopped {
				truncated = true
				continue
			}
			if n >= VoiceMaxSentences || chars >= VoiceMaxChars {
				truncated = true
				stopped = true
				continue
			}
			say := s
			if remain := VoiceMaxChars - chars; utf8.RuneCountInString(say) > remain {
				// Never cut a spoken sentence mid-word: clip at a word
				// boundary and close it with a period (design.go's live
				// test spoke "permissio…" and "react to po…").
				say = clipWords(say, remain)
				truncated, stopped = true, true
			}
			// Speak on the engine's context, not the model call's: the say
			// must outlive the generation timeout, which only bounds the turn.
			if e.paused.Load() || e.exhausted.Load() || !e.speakStream(e.ctx, say) {
				// Anything after an already spoken part has to reach the
				// room another way (chat); with nothing spoken the ordinary
				// reply path says it instead.
				if spoken.Len() > 0 {
					truncated = true
				}
				stopped = true
				continue
			}
			if firstAudio.IsZero() {
				firstAudio = e.d.Now()
			}
			if spoken.Len() > 0 {
				spoken.WriteString(" ")
			}
			spoken.WriteString(say)
			n++
			chars += utf8.RuneCountInString(say)
		}
		if truncated {
			// The rest is in chat: say so once, after the spoken part.
			if e.speakStream(e.ctx, e.RestInChatText()) {
				if firstAudio.IsZero() {
					firstAudio = e.d.Now()
				}
				if spoken.Len() > 0 {
					spoken.WriteString(" ")
				}
				spoken.WriteString(e.RestInChatText())
			}
		}
	}()
	raw, err = stream(func(delta string) {
		if firstToken.IsZero() && delta != "" {
			firstToken = e.d.Now()
		}
		for _, s := range ext.Feed(delta) {
			sentences <- s
		}
	})
	for _, s := range ext.Close() {
		sentences <- s
	}
	close(sentences)
	<-done
	if firstToken.IsZero() {
		firstToken = e.d.Now()
	}
	return raw, err, spoken.String(), truncated, firstToken, firstAudio
}

// speakStream speaks one sentence of a reply still being generated through
// the session's queued say; false means it could not be spoken (no voice
// path, voice off, or the meeting cannot hear her).
func (e *Engine) speakStream(ctx context.Context, text string) bool {
	if e.onSpeakStream == nil || strings.TrimSpace(text) == "" || e.paused.Load() || e.exhausted.Load() {
		return false
	}
	return e.onSpeakStream(ctx, text)
}

// canStreamReplies reports whether this request's spoken answer should be
// streamed sentence by sentence: the toggle is on, the session supplied a
// streaming speech path, the model can stream, the request was made by
// voice, and this is the only pending voice answer (a batch of answers is
// spoken together by the session, so streaming one would break its order
// and attribution). An answer the session already queued earlier keeps its
// place: Quorum plays speech in call order.
func (e *Engine) canStreamReplies(p *pending) bool {
	if !e.s.StreamReplies || e.onSpeakStream == nil || e.degraded.Load() || e.exhausted.Load() || e.paused.Load() {
		return false
	}
	if !p.addressed || !p.trig.VoiceWanted {
		return false
	}
	if _, ok := e.d.LLM.(StreamingLLM); !ok {
		return false
	}
	voice := 0
	for _, q := range e.pending {
		if q.addressed && q.trig.VoiceWanted && !q.answered {
			voice++
		}
	}
	return voice <= 1
}

// onStreamedAnswer records an addressed answer whose sentences the streaming
// path already spoke: the session delivers the record as a spoken reply
// without saying it again, posts the links, and posts the text in chat when
// the answer went on past the spoken caps.
func (e *Engine) onStreamedAnswer(p *pending, a answered, rep Reply, text string) {
	rep.Kind = replyKind(p.trig)
	rep.VoiceWanted = p.trig.VoiceWanted
	rep.Streamed = true
	rep.StreamRest = a.truncated
	rep.Spoken = a.speech
	rep.Research = ""
	if a.err == nil {
		rep.Links = buildLinks(a.ans.Answer, a.ans.Sources, p.snips)
	}
	e.attributeReply(p, &rep, a.ans.Topic, e.d.Now())
	rep.Timing = e.timing(p, false, e.d.Now())
	// The intent is read before emit: emit may remember this reply's own
	// question back for the next turn.
	intent := e.turnIntent(p, e.d.Now())
	e.recordDesignTurn(p, a, text, e.d.Now())
	e.emit(rep)
	e.recordTurn(intent, p.line.Text, rep, p, &a, improve.OutcomeAnswered, e.d.Now())
	e.rememberTopic(p.topic)
	e.rememberTopic(TopicKey(text))
	e.finish(p, "")
}
