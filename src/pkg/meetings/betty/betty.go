// Package betty is the meeting attendee persona (hivecommons/hive#18391,
// phase A #18392): "Betty Bee from the hive" by default. She introduces
// herself on request, answers when addressed, and answers room questions
// nobody else answered, briefly and from fast in-memory sources (knowledge
// vaults, beads, code maps), within strict caps so she never spams a call.
//
// The engine sits beside a live session (src/pkg/meetings/live): the
// session feeds it final transcript lines and chat without blocking, and
// every reply comes back on a channel so the session's own rate limit,
// budget and say fallback still apply.
package betty

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/meetings"
	"github.com/hivecommons/hive/pkg/meetings/improve"
)

// Reply kinds. A voice reply is spoken through the session's say path,
// which falls back to chat when the meeting cannot hear her.
const (
	KindChat  = "chat"
	KindVoice = "voice"
)

// Reply triggers.
const (
	TriggerIntro     = "intro"
	TriggerAddressed = "addressed"
	TriggerQuestion  = "question"
	TriggerOffer     = "spek_offer"
	// TriggerTone is not a line: it asks the session to play the listening
	// tone (tone.go). It carries no text and is never recorded or charged.
	TriggerTone = "tone"
)

// Reply is one thing the persona wants to say.
type Reply struct {
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	Trigger string `json:"trigger"`
	// Spoken, when set on a voice reply, is the short form to say out
	// loud; Text is then posted in chat once (the intro: a short spoken
	// greeting with the full introduction in chat), never both in full.
	Spoken string `json:"spoken,omitempty"`
	// Streamed marks a voice reply whose sentences were already spoken
	// through the streaming path: the session records Text as delivered
	// without speaking it again. StreamRest posts Text in chat as well
	// (the answer went on past the spoken caps).
	Streamed   bool `json:"streamed,omitempty"`
	StreamRest bool `json:"stream_rest,omitempty"`
	// Question is the line the reply answers, when there is one.
	Question string `json:"question,omitempty"`
	// Mode is set on an explicit mode command's confirmation (mode.go): the
	// sticky manual mode to persist (ModeOneOnOne, ModeGroup, ModeAuto). Auto
	// transitions leave it empty.
	Mode string `json:"mode,omitempty"`
	// VoiceWanted records that the request was spoken or asked for a
	// spoken answer (phase B).
	VoiceWanted   bool     `json:"voice_wanted,omitempty"`
	NeedsResearch bool     `json:"needs_research,omitempty"`
	Sources       []string `json:"sources,omitempty"`
	// Links are the pages behind a spoken answer, posted in chat after it
	// is said and never spoken (links.go).
	Links []Link `json:"links,omitempty"`
	// Research, when set, asks the session to start a deep dive on this
	// query through the meeting's research path and to report back with
	// FollowUp when it completes.
	Research string `json:"research,omitempty"`
	// AckOnly marks a deep-dive reply that is only the short "Looking."
	// acknowledgement: the session lets the live chat progress line stand
	// in for it, so the room sees one line that becomes the answer.
	AckOnly bool `json:"ack_only,omitempty"`
	// RID names the research item a follow-up reports, so the session can
	// replace that dive's progress line with the answer.
	RID string `json:"rid,omitempty"`
	// Timing is the reply's stage timings (timing.go). Every reply has
	// one: a model answer carries its stages, any other line when the
	// request was heard (or the line produced) and its source.
	Timing *Timing `json:"timing,omitempty"`
	// Asker and Topic are who asked and what about, on answers to a
	// request; Attributed is set when Text already opens with them. The
	// session uses them to attribute an answer it delivers late or in a
	// batch (a spoken answer moved to chat with others), so the room can
	// tell which question it answers (live Discord test).
	Asker      string `json:"asker,omitempty"`
	Topic      string `json:"topic,omitempty"`
	Attributed bool   `json:"attributed,omitempty"`
}

// Attribute opens text with the topic it answers, in the persona's
// language ("On open PRs: ..."), and names who asked only when two people
// asked about the same topic (attribution.go).
func (e *Engine) Attribute(voice bool, who, topic, text string) string {
	return attribute(e.s.Persona.Language, voice, who, topic, text)
}

// Line is one final transcript segment or chat line.
type Line struct {
	Who    string
	Text   string
	Spoken bool
}

// Settings are the engine's knobs, from the resolved persona.
type Settings struct {
	Persona config.ResolvedMeetingsPersona

	AnswerWait    time.Duration
	MinGap        time.Duration
	Stale         time.Duration
	CapWindow     time.Duration
	Per10m        int
	PerMeeting    int
	QueueDepth    int
	MinConfidence float64

	RetrieveTimeout   time.Duration
	UnpromptedTimeout time.Duration
	AddressedTimeout  time.Duration
	RestyleTimeout    time.Duration
	// RecentWindow is how much transcript an addressed request sees.
	RecentWindow time.Duration
	// AckDelay is the ack watchdog: a spoken request is acknowledged only
	// when its answer is not ready this long after the line ended, so a
	// fast answer comes with no filler and no request is acked twice. Zero
	// acks at once (and allows early acks from partial lines).
	AckDelay time.Duration
	// ListeningTone asks the session for the soft chime when she was
	// addressed by voice and will answer (meetings.listening_tone). Off in
	// the zero value; the live wiring sets it from the config, default on.
	ListeningTone bool
	// StreamReplies speaks a spoken answer sentence by sentence while the
	// model is still generating it (meetings.stream_replies). Off in the
	// zero value; the live wiring sets it from the config, default on.
	// A model or session that cannot stream falls back to the ordinary
	// reply path.
	StreamReplies bool
	// OneOnOne is the 1:1 mode (oneonone.go): auto, always or never. Empty
	// is auto.
	OneOnOne string
	// WeatherSlot is how long a weather question that named no place waits
	// for the speaker's next line to fill in the city
	// (meetings.persona.weather_slot_s).
	WeatherSlot time.Duration
	// Companion marks a desktop companion meeting (the host's own mic): in
	// auto mode it is always a 1:1.
	Companion bool
	// RetrievalCacheTTL and RetrievalCacheSize bound the meeting's retrieval
	// cache (cache.go); zero means the defaults.
	RetrievalCacheTTL  time.Duration
	RetrievalCacheSize int
	// DesignTurns is how many recent substantive turns a design request
	// sees (meetings.persona.design_context_turns).
	DesignTurns int
	// DesignThreadIdle is how long after a design turn the conversation
	// still counts as the active design thread
	// (meetings.persona.design_thread_idle_s). Past it, a later question is
	// a new request and stale design notes are never cited.
	DesignThreadIdle time.Duration
}

// Engine timing defaults beyond the persona config.
const (
	// DefaultCapWindow is the window of the per-10-minutes cap.
	DefaultCapWindow = 10 * time.Minute
	// DefaultRecentWindow is the transcript an addressed request sees.
	DefaultRecentWindow = 3 * time.Minute
	// maxRecentLines bounds the kept transcript.
	maxRecentLines = 30
	// inboxDepth is the engine's input queue; lines beyond it are dropped
	// rather than blocking the session.
	inboxDepth = 256
	// outboxDepth is the reply queue.
	outboxDepth = 16
	// maxAnsweredTopics bounds the dedupe memory.
	maxAnsweredTopics = 64
)

// SettingsFrom builds settings from a resolved persona.
func SettingsFrom(p config.ResolvedMeetingsPersona) Settings {
	u := p.Unprompted
	return Settings{
		Persona:           p,
		AnswerWait:        time.Duration(u.AnswerWaitS) * time.Second,
		MinGap:            time.Duration(u.MinGapS) * time.Second,
		Stale:             time.Duration(u.StaleS) * time.Second,
		CapWindow:         DefaultCapWindow,
		Per10m:            u.Per10m,
		PerMeeting:        u.PerMeeting,
		QueueDepth:        u.QueueDepth,
		MinConfidence:     u.MinConfidence,
		RetrieveTimeout:   DefaultRetrieveTimeout,
		UnpromptedTimeout: DefaultUnpromptedTimeout,
		AddressedTimeout:  DefaultAddressedTimeout,
		RestyleTimeout:    DefaultRestyleTimeout,
		RecentWindow:      DefaultRecentWindow,
		AckDelay:          DefaultAckDelay,
		OneOnOne:          p.OneOnOne,
		WeatherSlot:       time.Duration(p.WeatherSlotS) * time.Second,
		DesignTurns:       p.DesignContextTurns,
		DesignThreadIdle:  time.Duration(p.DesignThreadIdleS) * time.Second,
	}
}

// DefaultAckDelay is the ack watchdog: a spoken request is acknowledged
// only when its answer is still not ready this long after the line ended.
// It was 0.7 s; a live Meet test showed what that costs: an answer ready
// 2.6 s after the request waited behind "let me check on that" until 6 s,
// because on the bot platforms a spoken line takes its own length plus
// about 2.7 s of overhead and lines play one after another. An ack only
// helps when the answer takes longer than about 3 s, so a normal 1 to
// 2.6 s answer now gets none. (The engine also widens the delay for
// questions expected to be fast: fastAckDelayFactor in queue.go.)
const DefaultAckDelay = 3 * time.Second

func (s Settings) withDefaults() Settings {
	d := SettingsFrom(s.Persona)
	if s.CapWindow <= 0 {
		s.CapWindow = d.CapWindow
	}
	if s.RetrieveTimeout <= 0 {
		s.RetrieveTimeout = d.RetrieveTimeout
	}
	if s.UnpromptedTimeout <= 0 {
		s.UnpromptedTimeout = d.UnpromptedTimeout
	}
	if s.AddressedTimeout <= 0 {
		s.AddressedTimeout = d.AddressedTimeout
	}
	if s.RestyleTimeout <= 0 {
		s.RestyleTimeout = d.RestyleTimeout
	}
	if s.RecentWindow <= 0 {
		s.RecentWindow = d.RecentWindow
	}
	if s.WeatherSlot <= 0 {
		s.WeatherSlot = d.WeatherSlot
	}
	if s.DesignTurns <= 0 {
		s.DesignTurns = d.DesignTurns
	}
	if s.DesignTurns <= 0 {
		s.DesignTurns = DefaultDesignContextTurns
	}
	if s.DesignThreadIdle <= 0 {
		s.DesignThreadIdle = d.DesignThreadIdle
	}
	if s.DesignThreadIdle <= 0 {
		s.DesignThreadIdle = DefaultDesignThreadIdle
	}
	return s
}

// Deps are the engine's collaborators.
type Deps struct {
	// LLM answers; nil means no model (only intros and plain fallbacks).
	LLM        LLM
	Retrievers []Retriever
	Now        func() time.Time
	Logger     *slog.Logger
	// OnDrop observes a candidate the engine decided not to answer, with
	// the reason; it must not block.
	OnDrop func(reason string)
	// CanResearch reports that the meeting has a research path, so an
	// addressed question the model cannot answer well becomes a deep dive.
	CanResearch bool
	// Turns records one structured signal per turn for the continual-
	// improvement loop (signal.go); nil records nothing. It composes with
	// the gap store: the gap outcome is also on the turn signal.
	Turns improve.TurnRecorder
	// Gaps records questions she could not answer as knowledge gaps, and
	// files the work that fills them (meetings.persona.gaps). Nil keeps the
	// feedback loop off.
	Gaps GapSink
	// GapFiler opens the GitHub issue that closes a gap. Nil falls back to
	// the meeting's action queue (the Inbox/dashboard mirror).
	GapFiler GapFiler
	// MeetingID is the meeting the engine answers in; a gap record carries
	// it in the per-hive store, never on a public issue.
	MeetingID string
	// Platform is the meeting platform name ("discord"), safe to file.
	Platform string
	// HiveID identifies the hive on a filed issue; it is not sensitive.
	HiveID string
}

// input is one queued engine input.
type input struct {
	line         *Line
	partial      *Line
	offer        string
	participants []string
}

// Engine is one meeting's persona. Observe, Offer, Restyle and Skip are
// safe for concurrent use; replies arrive on Replies.
type Engine struct {
	s     Settings
	d     Deps
	match *Matcher
	leave *meetings.LeaveMatcher
	log   *slog.Logger
	// act is the action-request state (actions.go, #18406).
	act actionState

	in        chan input
	out       chan Reply
	timers    chan int
	ackTimers chan int
	retrieved chan retrieval
	answers   chan answered
	exhausted atomic.Bool
	// degraded is set at BudgetDegradePercent of the meeting budget:
	// shorter answers, no deep dives (budget.go).
	degraded atomic.Bool
	// paused is set by a pause command and cleared by her name or a resume
	// phrase (pause.go): no replies of any kind until then.
	paused atomic.Bool
	// onSkip observes a question dropped for budget; set before Start.
	onSkip func(BudgetSkip)
	// onSpeakStream speaks one sentence of a reply mid-generation through
	// the session's queued say; set before Start by the live session. Nil
	// disables streaming.
	onSpeakStream func(context.Context, string) bool
	// health is the model path's health for the live panel (health.go): the
	// last failure's kind and when, updated from answer workers.
	health healthState

	startOnce sync.Once
	closeOnce sync.Once
	cancel    context.CancelFunc
	done      chan struct{}

	// loop-owned state
	ctx      context.Context
	pending  map[int]*pending
	nextID   int
	topics   [][]string
	recent   []timedLine
	posts    []time.Time
	lastPost time.Time
	total    int
	acks     int
	// digs rotates the short deep-dive acknowledgements ("Looking."),
	// like acks.
	digs int
	// earlyAck is when each speaker was acknowledged from a partial
	// transcript; their final line then gets no second ack.
	earlyAck map[string]time.Time
	// lastSpoken is each speaker's last spoken request to her (repeat.go):
	// the same request said again while the first is answered is dropped.
	lastSpoken map[string]spokenRequest
	// queueNoteAt is when the last "I have N questions" note went out;
	// lastAnswerAt is when she last answered anything (attribution.go).
	queueNoteAt  time.Time
	lastAnswerAt time.Time
	// lastAnswerText is her last non-stock reply and lastAskedWho the
	// speaker whose request produced it: a follow-up in a group must continue
	// that reply or come from that speaker when a human-to-human exchange
	// has happened since (followup.go).
	lastAnswerText string
	lastAskedWho   string
	// askedBackAt is when her last non-stock reply ended with a question, so
	// the next short, non-small-talk line is read as its answer for intent
	// classification (signal.go turnIntent).
	askedBackAt time.Time
	// lastToneAt is when the last listening tone was asked for (tone.go).
	lastToneAt time.Time
	// rcache reuses a retrieval for the same normalized question within its
	// TTL (cache.go).
	rcache *retrievalCache
	// roster is the meeting's current non-bot participants by name
	// (oneonone.go); oneOnOne is whether every line is addressed to her, and
	// modeSwitchAt when the mode last switched (debounced).
	roster       map[string]bool
	oneOnOne     bool
	modeSwitchAt time.Time
	// manualMode is a sticky explicit mode command (mode.go): ModeOneOnOne or
	// ModeGroup while the user keeps it, empty in automatic mode. It outranks
	// the participant count and is persisted by the live session.
	manualMode string
	// weather is the pending weather question waiting for its place
	// (direct_weather.go).
	weather weatherSlot
	// weatherThread is the place of the weather exchange in progress, so a
	// follow-up ("what about the weekend") or a correction ("actually make
	// that Carmel, New York") is answered for the same place
	// (direct_weather.go).
	weatherThread weatherThread
	// travel is the pair of places of the distance exchange in progress,
	// so "yeah, and how long by car" is answered for the same pair
	// (direct_distance.go).
	travel travelThread
	// design is the meeting's design conversation: its recent turns and
	// running notes (design.go).
	design designState
}

type timedLine struct {
	recentLine
	at time.Time
}

// New builds an engine; Start runs it.
func New(s Settings, d Deps) *Engine {
	s = s.withDefaults()
	// A persona whose sources include the project docs answers within a
	// wider retrieval window: the docs answer is generated on the service's
	// side, slower than a fact API (direct_docs.go). Only a question the
	// docs source asks about waits for it.
	for _, r := range d.Retrievers {
		if _, ok := r.(DocsRetriever); ok {
			if s.RetrieveTimeout < DefaultDocsRetrieveTimeout {
				s.RetrieveTimeout = DefaultDocsRetrieveTimeout
			}
			break
		}
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	log := d.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Engine{
		s: s, d: d, log: log,
		match:  NewMatcher(s.Persona.Name, s.Persona.Aliases),
		leave:  meetings.NewLeaveMatcher(s.Persona.LeavePhrases),
		in:     make(chan input, inboxDepth),
		out:    make(chan Reply, outboxDepth),
		timers: make(chan int, inboxDepth), ackTimers: make(chan int, inboxDepth),
		retrieved: make(chan retrieval, inboxDepth),
		answers:   make(chan answered, inboxDepth),
		pending:   map[int]*pending{},
		rcache:    newRetrievalCache(s.RetrievalCacheTTL, s.RetrievalCacheSize),
		roster:    map[string]bool{},
		earlyAck:  map[string]time.Time{}, lastSpoken: map[string]spokenRequest{},
		done: make(chan struct{}),
	}
}

// Name is the persona's name.
func (e *Engine) Name() string { return e.s.Persona.Name }

// Start runs the engine until ctx ends or Close.
func (e *Engine) Start(ctx context.Context) {
	e.startOnce.Do(func() {
		ctx, e.cancel = context.WithCancel(ctx)
		e.ctx = ctx
		go e.run()
	})
}

// Close stops the engine and waits for it.
func (e *Engine) Close() {
	e.closeOnce.Do(func() {
		if e.cancel == nil {
			close(e.done)
		} else {
			e.cancel()
			<-e.done
		}
		// A model holding a process (the warm CLI, #18517) stops with
		// the meeting.
		if c, ok := e.d.LLM.(io.Closer); ok {
			_ = c.Close()
		}
	})
}

// Replies is where the engine's replies arrive.
func (e *Engine) Replies() <-chan Reply { return e.out }

// SetStreamSpeak gives the engine the session's streaming speech path: a
// sentence of a spoken answer is passed to fn as soon as it is generated,
// and fn reports whether it could be spoken. nil turns streaming off. Set
// it before Start.
func (e *Engine) SetStreamSpeak(fn func(context.Context, string) bool) {
	e.onSpeakStream = fn
}

// Observe queues one transcript or chat line without blocking.
func (e *Engine) Observe(l Line) {
	select {
	case e.in <- input{line: &l}:
	default:
		e.log.Warn("[meetings] persona input queue full; line skipped")
	}
}

// ObservePartial offers one partial (not yet final) spoken line. When it
// already addresses the persona with a request and a spoken answer is
// wanted, the acknowledgement is spoken at once instead of after the
// final transcript; the answer still waits for the final line. Lines that
// do not address her are dropped here, so partials never crowd the queue.
func (e *Engine) ObservePartial(l Line) {
	if !l.Spoken || strings.TrimSpace(l.Text) == "" {
		return
	}
	if t := e.match.Match(l.Text, true); !t.Addressed || t.Intro {
		return
	}
	select {
	case e.in <- input{partial: &l}:
	default:
		// A partial is only an early hint; the final line follows.
	}
}

// Offer queues one of Spek's chat posts as an addressed-class candidate:
// it is posted unless the persona already covered the topic.
func (e *Engine) Offer(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	select {
	case e.in <- input{offer: text}:
	default:
		e.log.Warn("[meetings] persona input queue full; offer skipped")
	}
}

// SetExhausted stops further model calls once the meeting's budget is
// spent.
func (e *Engine) SetExhausted() { e.exhausted.Store(true) }

// SetDegraded shortens answers and stops asking for deep dives once the
// meeting's budget is nearly spent.
func (e *Engine) SetDegraded() { e.degraded.Store(true) }

// BudgetSkip is a question the engine did not answer because the meeting's
// budget is spent. The text is meeting speech: the session keeps it in the
// meeting's own records, never in logs.
type BudgetSkip struct {
	Who       string
	Text      string
	Addressed bool
}

// OnBudgetSkip sets the observer of questions dropped for budget. It must
// be set before Start and must not block.
func (e *Engine) OnBudgetSkip(fn func(BudgetSkip)) { e.onSkip = fn }

func (e *Engine) budgetSkip(l Line, addressed bool) {
	e.drop("budget")
	if e.onSkip != nil {
		e.onSkip(BudgetSkip{Who: l.Who, Text: l.Text, Addressed: addressed})
	}
}

// Skip reports whether a line is for the persona rather than an answer to
// someone's question: addressed to her, a leave command, or a pause or
// resume command (pause.go).
func (e *Engine) Skip(text string) bool {
	if _, ok := e.actionAddress(text); ok {
		return true
	}
	if e.parsePause(text) || e.parseResume(text) || parseModeCommand(text) != "" {
		return true
	}
	return e.leave.Match(text) || e.match.Match(text, false).Addressed
}

// Restyle rewrites one of Spek's clarifying questions in the persona's
// voice with one quick model call, falling back to the raw text.
func (e *Engine) Restyle(ctx context.Context, text string) string {
	if e.d.LLM == nil || e.exhausted.Load() || strings.TrimSpace(text) == "" {
		return text
	}
	ctx, cancel := context.WithTimeout(ctx, e.s.RestyleTimeout)
	defer cancel()
	out, err := e.d.LLM.Complete(ctx, SystemPrompt(e.s.Persona), restylePrompt(text))
	out = strings.Trim(strings.TrimSpace(out), "\"")
	if err != nil || out == "" || strings.Contains(out, "{") {
		return text
	}
	return clip(out, restyleMaxChars)
}

// FollowUp reports a finished deep dive: one model call restyles the
// research summary as a short chat answer in the persona's voice, posted
// once on Replies; on failure or timeout the summary is posted as is. It
// does not block.
func (e *Engine) FollowUp(query, summary string) { e.FollowUpIn(query, summary, false) }

// FollowUpIn is FollowUp in the channel the question was asked in: voice
// (two sentences, no links) when voice is true, else chat.
func (e *Engine) FollowUpIn(query, summary string, voice bool) {
	e.FollowUpInAt(query, summary, voice, 0)
}

// FollowUpInAt is FollowUpIn with the deep dive's latency (from the question
// being heard to the summary arriving), recorded on the improvement loop's
// follow-up signal.
func (e *Engine) FollowUpInAt(query, summary string, voice bool, latency time.Duration) {
	e.FollowUpResult(query, ResearchResult{Summary: summary}, voice, latency)
}

// ResearchResult is a finished deep dive as the research agent reported it.
type ResearchResult struct {
	Summary string
	// Truncated is the research agent's structured flag that Summary is
	// incomplete (hivecommons/hive#21358). Gap detection and the
	// improvement signal read it first; the summary's wording is only the
	// fallback for results that carry no flag.
	Truncated bool
	// TruncatedReason says why (research.Truncated*), and TruncatedLimit is
	// the length ceiling hit, in runes, when there was one.
	TruncatedReason string
	TruncatedLimit  int
}

// FollowUpResult is FollowUpInAt with the research agent's structured
// result, so a summary it flagged as truncated is classified as such without
// relying on the summary's text.
func (e *Engine) FollowUpResult(query string, res ResearchResult, voice bool, latency time.Duration) {
	e.followUpResult("", query, res, voice, latency)
}

// FollowUpResultFor is FollowUpResult for a named deep dive: the reply
// carries the RID, so the session can replace that dive's live progress
// line with the answer instead of posting a second line.
func (e *Engine) FollowUpResultFor(rid, query string, res ResearchResult, voice bool, latency time.Duration) {
	e.followUpResult(rid, query, res, voice, latency)
}

func (e *Engine) followUpResult(rid, query string, res ResearchResult, voice bool, latency time.Duration) {
	summary := res.Summary
	// A research follow-up that carried no usable answer is a gap of its
	// own: a truncated summary is a pipeline defect, a "found nothing"
	// summary is a knowledge gap (gaps.go).
	e.recordResearchGap(query, res, voice)
	e.recordFollowUpTurn(query, res, voice, latency)
	kind, clipFn := KindChat, ClipChat
	if voice {
		kind, clipFn = KindVoice, ClipVoice
	}
	p := phrasesFor(e.s.Persona.Language)
	raw := clipFn(fmt.Sprintf(p.digged, clip(query, maxFollowUpQuery), strings.TrimSpace(summary)))
	if hasUnsourcedFigure(summary) {
		// A figure with no source behind it is not stated (live test:
		// an attendance figure with nothing to check it against).
		raw = clipFn(p.unsourcedText())
	}
	ctx := e.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		text := raw
		if e.d.LLM != nil && !e.exhausted.Load() && strings.TrimSpace(summary) != "" && !hasUnsourcedFigure(summary) {
			cctx, cancel := context.WithTimeout(ctx, e.s.AddressedTimeout)
			out, err := e.d.LLM.Complete(cctx, SystemPrompt(e.s.Persona), followUpPrompt(query, summary))
			cancel()
			out = strings.Trim(strings.TrimSpace(out), "\"")
			if err == nil && out != "" && !strings.Contains(out, "{") {
				text = clipFn(out)
			}
		}
		if e.paused.Load() {
			// A pause holds the report too (pause.go); the research ran.
			e.drop("paused")
			return
		}
		select {
		case e.out <- Reply{Kind: kind, Text: text, Trigger: TriggerFollowUp, Question: query, VoiceWanted: voice, RID: rid,
			Timing: &Timing{HeardAt: e.d.Now(), Source: SourceResearch}}:
		case <-ctx.Done():
		}
	}()
}

// ResearchFailedText is what she says when a deep dive could not start or
// finish, in the persona's language: "I couldn't look that up: <reason>."
// It is one short sentence: a research agent's reason can be a paragraph
// with links, which took 25 s to speak (live Meet test), so only the first
// sentence is kept, links removed, clipped to maxFailReason.
func (e *Engine) ResearchFailedText(reason string) string {
	reason = shortReason(reason)
	if reason == "" {
		reason = "something went wrong"
	}
	return fmt.Sprintf(phrasesFor(e.s.Persona.Language).failed, reason)
}

// shortReason is the first sentence of a failure reason, without links or
// Markdown, no longer than maxFailReason, and without its closing period.
func shortReason(reason string) string {
	reason = strings.Join(strings.Fields(speakable(reason)), " ")
	if i := strings.IndexAny(reason, ".!?\n"); i > 0 && (i+1 >= len(reason) || reason[i+1] == ' ') {
		reason = reason[:i]
	}
	return strings.TrimRight(clip(strings.TrimSpace(reason), maxFailReason), ". …")
}

// ResearchProgressText is the short spoken progress note for a deep dive
// that runs long.
func (e *Engine) ResearchProgressText() string {
	return phrasesFor(e.s.Persona.Language).still
}

// ProgressText is the live chat indicator's line with dots (1 to 3): the
// session edits one "Looking." line while the research runs, then the
// answer replaces it.
func (e *Engine) ProgressText(dots int) string {
	return phrasesFor(e.s.Persona.Language).progressText(dots)
}

// ProgressDoneText replaces the indicator when the answer is spoken or the
// dive fails.
func (e *Engine) ProgressDoneText() string {
	return phrasesFor(e.s.Persona.Language).doneText()
}

// digIn is the next short deep-dive acknowledgement, rotating through the
// persona language's list.
func (e *Engine) digIn() string {
	p := phrasesFor(e.s.Persona.Language)
	line := p.digInAt(e.digs)
	e.digs++
	return line
}

// maxFailReason bounds the reason quoted in a failure notice.
const maxFailReason = 90

// maxFollowUpQuery bounds the question quoted in a raw follow-up.
const maxFollowUpQuery = 80

// ack is the next spoken acknowledgement, rotating through the persona
// language's list.
func (e *Engine) ack() string {
	list := phrasesFor(e.s.Persona.Language).acks
	a := list[e.acks%len(list)]
	e.acks++
	return a
}

func (e *Engine) drop(reason string) {
	e.log.Debug("[meetings] persona skipped a candidate", "reason", reason)
	if e.d.OnDrop != nil {
		e.d.OnDrop(reason)
	}
}

func (e *Engine) emit(r Reply) bool {
	if e.paused.Load() && r.Trigger != TriggerPause {
		// A pause holds every reply, in flight included (pause.go).
		e.drop("paused")
		return false
	}
	if r.Kind == "" {
		r.Kind = KindChat
	}
	if r.Timing == nil {
		// A stock line (intro, hello, acknowledgement, queue note, an
		// action reply): heard and ready now, from no model or lookup.
		r.Timing = fixedTiming(e.d.Now())
	}
	// The answer state is recorded before the reply is sent: once the
	// receiver has the reply it may act on the follow-up guards at once
	// (followup.go), and they must already see this answer.
	prevAt, prevText, prevAsked := e.lastAnswerAt, e.lastAnswerText, e.askedBackAt
	if !stockTrigger(r.Trigger) {
		e.lastAnswerAt = e.d.Now()
		e.lastAnswerText = r.Text
		if strings.HasSuffix(strings.TrimSpace(r.Text), "?") {
			// She asked the person a question: the next short, non-small-talk
			// line is its answer, part of the same question turn
			// (signal.go turnIntent).
			e.askedBackAt = e.d.Now()
		}
	}
	select {
	case e.out <- r:
		return true
	default:
		e.lastAnswerAt, e.lastAnswerText, e.askedBackAt = prevAt, prevText, prevAsked
		e.drop("reply_backlog")
		return false
	}
}

// stockTrigger reports whether a trigger is one of the persona's stock
// lines: not an answer, so it never counts as the last thing she answered
// (attribution.go).
func stockTrigger(t string) bool {
	switch t {
	case TriggerAck, TriggerQueue, TriggerTone, TriggerMode, TriggerPause, TriggerResume:
		return true
	}
	return false
}

func (e *Engine) run() {
	defer close(e.done)
	for {
		select {
		case <-e.ctx.Done():
			return
		case in := <-e.in:
			switch {
			case in.line != nil:
				e.onLine(*in.line)
			case in.partial != nil:
				e.onPartial(*in.partial)
			case in.participants != nil:
				e.onParticipants(in.participants)
			default:
				e.onOffer(in.offer)
			}
		case id := <-e.timers:
			if p := e.pending[id]; p != nil {
				p.waited = true
				e.proceed(p)
			}
		case id := <-e.ackTimers:
			if p := e.pending[id]; p != nil {
				e.watchdogAck(p)
			}
		case r := <-e.retrieved:
			if p := e.pending[r.id]; p != nil {
				p.snips, p.outcomes, p.retrieved, p.cacheHit = r.snips, r.outcomes, true, r.cache
				p.stages.retrievedAt = e.d.Now()
				e.proceed(p)
			}
		case a := <-e.answers:
			if p := e.pending[a.id]; p != nil {
				p.stages.modelDone = a.done
				e.onAnswer(p, a)
			}
		}
	}
}
