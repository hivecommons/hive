package betty

import (
	"context"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/meetings"
	"github.com/hivecommons/hive/pkg/meetings/improve"
)

// Queue thresholds.
const (
	// answeredOverlap is the share of a question's topic words a person's
	// reply must cover to count as answering it.
	answeredOverlap = 0.3
	// dedupeJaccard is the similarity at which two topics are the same.
	dedupeJaccard = 0.5
	// offerContainment also treats an offer as covered when most of the
	// smaller topic is in the larger one (an answer repeats the question's
	// words but adds its own).
	offerContainment = 0.6
)

// Fallback replies when addressed and no model answer is available.
const (
	fallbackUnsure  = "Sorry, I'm not sure about that one."
	fallbackNoModel = "Sorry, I can't answer questions on this hive yet: no meetings model is configured."
	fallbackHello   = "Hi, I'm here. What can I help with?"
)

// pending is one candidate waiting for retrieval, the answer wait or the
// model.
type pending struct {
	id        int
	line      Line
	trig      Trigger
	topic     []string
	addressed bool
	created   time.Time
	// waited: the answer wait is over; retrieved: retrieval returned.
	waited, retrieved bool
	// answered: someone else answered first.
	answered bool
	asking   bool
	snips    []Snippet
	// outcomes are each retriever's result, so a gap can tell a knowledge
	// miss from a service outage (gaps.go).
	outcomes []SourceOutcome
	// thoughts: a spoken request with no question.
	thoughts bool
	// overlapped: another request was in flight at the same time, so its
	// answer names who and what (attribution.go).
	overlapped bool
	// stages are the request's stage marks (timing.go).
	stages stageTimes
	// design marks a turn of the design conversation (design.go).
	design bool
	// direct is an answer the engine can give without the model
	// (direct_answer.go); cacheHit marks retrieval served from the cache.
	direct   *Answer
	cacheHit bool
	// promptBytes is the prompt size the model was asked with, and
	// promptSnippets the context snippets it carried.
	promptBytes    int
	promptSnippets int
	// answerToQuestion marks a design turn answering a question she asked
	// on the previous turn: a statement there is a decision she can be held
	// to (design.go).
	answerToQuestion bool
}

type retrieval struct {
	id       int
	snips    []Snippet
	outcomes []SourceOutcome
	// cache reports that the result came from the meeting's retrieval cache.
	cache bool
}

// rememberTopic records a topic as answered, for dedupe.
func (e *Engine) rememberTopic(t []string) {
	if len(t) == 0 {
		return
	}
	e.topics = append(e.topics, t)
	if len(e.topics) > maxAnsweredTopics {
		e.topics = e.topics[len(e.topics)-maxAnsweredTopics:]
	}
}

func (e *Engine) topicAnswered(t []string) bool {
	for _, a := range e.topics {
		if Jaccard(a, t) >= dedupeJaccard {
			return true
		}
	}
	return false
}

func (e *Engine) remember(l Line, now time.Time) {
	e.recent = append(e.recent, timedLine{recentLine{Who: l.Who, Text: l.Text}, now})
	// The design conversation keeps its own longer window: a design turn
	// can follow a discussion older than the recent-transcript one.
	e.design.observe(recentLine{Who: l.Who, Text: l.Text})
	cut := now.Add(-e.s.RecentWindow)
	i := 0
	for i < len(e.recent) && (e.recent[i].at.Before(cut) || len(e.recent)-i > maxRecentLines) {
		i++
	}
	e.recent = e.recent[i:]
}

// participants are the people heard in the recent transcript (never the
// bot): a misheard wake word that is one of their names is left to them.
func (e *Engine) participants() []string {
	return speakers(e.recentLines(), e.s.Persona.DisplayName)
}

// speakers are the distinct speakers of lines, in first-heard order,
// without the bot.
func speakers(lines []recentLine, bot string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range lines {
		who := strings.TrimSpace(l.Who)
		k := strings.ToLower(who)
		if who == "" || seen[k] || meetings.IsBotName(who, bot) {
			continue
		}
		seen[k] = true
		out = append(out, who)
	}
	return out
}

func (e *Engine) recentLines() []recentLine {
	out := make([]recentLine, len(e.recent))
	for i, l := range e.recent {
		out[i] = l.recentLine
	}
	return out
}

func (e *Engine) onLine(l Line) {
	if strings.TrimSpace(l.Text) == "" || meetings.IsBotName(l.Who, e.s.Persona.DisplayName) || e.leave.Match(l.Text) {
		return
	}
	now := e.d.Now()
	// An explicit mode command is read first, before any question or
	// automatic mode handling, and is consumed by its confirmation (mode.go).
	if e.modeGate(l, now) {
		return
	}
	// The 1:1 mode is re-read when the participant list changes and once
	// per line, so "always" and companion meetings enter it without a list
	// (oneonone.go).
	e.updateMode(now)
	// Pause and resume are engine-parsed, before any other reading of the
	// line (pause.go).
	if e.pauseGate(l, now) {
		return
	}
	// Known mishearings are corrected only in a line addressed to her:
	// the trigger is matched on the corrected text, and anyone else's line
	// stays as heard in the recent transcript the model sees. (This is the
	// engine's own copy; the stored transcript and what Spek gets are the
	// line as Quorum sent it.)
	corrected := NormalizeDomain(l.Text)
	trig := e.match.MatchWith(corrected, l.Spoken, e.participants())
	if !trig.Addressed && !trig.Intro && e.oneOnOne {
		// Just the two of them: the line needs no name to be for her
		// (oneonone.go).
		trig = e.match.MatchDirect(corrected, l.Spoken)
	}
	if !trig.Addressed && !trig.Intro {
		// The spoken no-comma form "betty design a feature for X" reads its
		// request through actionAddress (actions.go). When that request is
		// a design conversation rather than an explicit draft, it is
		// addressed to her after all: answer it (design.go).
		if rest, ok := e.actionAddress(corrected); ok && designConversationRequest(rest) {
			// The name opened the line, so it is hers by name (forHer).
			trig.Addressed, trig.ByName, trig.Rest = true, true, rest
		}
	}
	if !trig.Addressed && !trig.Intro && l.Spoken && !e.oneOnOne {
		// A spoken question that continues her answer, or a place named
		// inside the active weather exchange, is hers even in a group
		// without her name (followup.go, direct_weather.go). It is not a
		// room question: the room-question path is quiet and would drop
		// it with no ack when no non-public source answers.
		if e.weatherPlaceContinuation(corrected, now) || e.followsHerAnswer(corrected, now) {
			if !e.followUpAllowed(l.Who, corrected, now) {
				// Continuation-shaped, but the other half of a human-to-human
				// exchange: it belongs to the room, not to her. Falling
				// through to the room-question path would answer it from the
				// hive's sources, so it is dropped (followup.go, #21619).
				e.remember(l, now)
				e.drop("human_aside")
				return
			}
			t := e.match.MatchDirect(corrected, true)
			t.FollowUp = true
			trig = t
		}
	}
	if trig.Addressed || trig.Intro {
		l.Text = corrected
	}
	if trig.Addressed && !trig.Intro && !trig.ByName && e.addressesOther(corrected) {
		// The 1:1 reading made this line hers, but it greets or names
		// someone else in the meeting ("Hey James, how are you?"): it is
		// for them, so she neither acknowledges nor answers it (chitchat.go).
		e.remember(l, now)
		e.drop("addressed_elsewhere")
		return
	}
	if !trig.Intro {
		// A line that is only a farewell, apology, greeting or small
		// acknowledgement is social, not a request: no ack, no research
		// (chitchat.go). A farewell gets one light goodbye.
		subject := l.Text
		if trig.Addressed {
			subject = trig.Rest
		}
		if kind := e.chitChatKindOf(subject); kind != chitNone {
			e.remember(l, now)
			if kind == chitFarewell && trig.Addressed {
				// A farewell gets the one fixed goodbye, in a 1:1 and in a
				// group alike: never a research ack first (testing-betty
				// conference battery: "Okay Betty, we're good, bye." opened
				// with "Let me see.").
				e.emit(Reply{Kind: replyKind(trig), Text: phrasesFor(e.s.Persona.Language).goodbyeLine(),
					Trigger: TriggerAddressed, Question: l.Text, VoiceWanted: trig.VoiceWanted})
				return
			}
			e.drop("chit_chat")
			return
		}
	}
	if trig.Addressed && !trig.Intro {
		if parts := splitQuestions(l.Text); len(parts) > 1 {
			// Two questions in one line ("Betty, how many open issues are
			// there? How many pull requests are open?", one segment when
			// asked a second apart): each gets its own attributed answer.
			for i, part := range parts {
				if i > 0 {
					part = e.s.Persona.Name + ", " + part
				}
				e.onLine(Line{Who: l.Who, Text: part, Spoken: l.Spoken})
			}
			return
		}
	}
	if trig.Misheard {
		e.log.Info("[meetings] addressed through a misheard name", "who", l.Who)
	}
	reqKey := requestKey(trig)
	restated := l.Spoken && (trig.Addressed || trig.Intro) && e.correctedPending(l.Who, reqKey, now)
	if l.Spoken && (trig.Addressed || trig.Intro) && e.repeatedRequest(l.Who, reqKey, now) {
		// Said again because the first answer was slow (Meet test: a
		// second intro and a research ack talked over the first intro).
		e.recordRepeat(trig, l.Text, now)
		e.drop("repeated_request")
		return
	}
	if restated {
		e.recordCorrected(l.Text, now)
	}
	if !trig.Addressed {
		// Their final line did not address her after all: the next one
		// that does gets its own ack.
		delete(e.earlyAck, l.Who)
	}
	topic := TopicKey(l.Text)
	question := IsQuestion(l.Text)
	if !trig.Addressed && !question {
		e.markAnswered(l, topic)
	}
	e.remember(l, now)
	if e.onActionLine(l, trig, now) {
		e.recordAction(l.Text, now)
		return
	}
	if trig.Addressed && !trig.Intro {
		switch {
		case e.travelFollow(&trig, now):
			// "Yeah, and how long by car." after a distance answer reuses
			// the two places and asks the direct source for a bounded
			// driving estimate (direct_distance.go).
			l.Text = trig.Rest
		case e.weatherFill(l, &trig, now):
			// This line filled the city slot of the weather question she
			// just asked; answer it as that question (direct_weather.go).
			l.Text = trig.Rest
		case e.weatherFollow(l, &trig, now):
			// A weather follow-up ("what about the weekend") or a place
			// correction ("actually make that Carmel, New York") reuses the
			// weather thread's place and answers from the direct weather
			// source (direct_weather.go).
			l.Text = trig.Rest
		case e.weatherPlaceFollow(l.Who, &trig, now):
			// A place named inside the active weather exchange, or a
			// misheard spelling of the place already in it ("Caramel, New
			// York." for "Carmel"), becomes the weather question's place.
			l.Text = trig.Rest
		case weatherNeedsPlace(trig.Rest):
			e.rememberWeatherSlot(l.Who, now)
		}
		if from, to, ok := travelPlaces(cleanQuery(trig.Rest).Query); ok {
			e.rememberTravelThread(from, to, now)
		}
		if place, ok := weatherPlace(cleanQuery(trig.Rest).Query); ok && place != "" {
			e.rememberWeatherThread(l.Who, place, now)
		}
	}
	switch {
	case trig.Intro:
		// A stock line, timed like any other: heard now, ready now. Asked
		// by voice she says the short intro and the full one goes to chat
		// once (the session posts Text after saying Spoken); asked in chat
		// the full intro is posted only.
		rep := Reply{Kind: replyKind(trig), Text: e.s.Persona.Intro(), Trigger: TriggerIntro, Question: l.Text, VoiceWanted: trig.VoiceWanted,
			Timing: fixedTiming(now)}
		if rep.Kind == KindVoice {
			rep.Spoken = e.s.Persona.SpokenIntro()
		}
		e.emit(rep)
	case trig.Addressed:
		// Remember who asked: a later un-named line from the same speaker is
		// the continuation of the exchange with her, not a human-to-human
		// aside (followup.go).
		e.lastAskedWho = l.Who
		e.addressed(l, trig, now)
	case question:
		e.question(l, topic, now)
	}
}

// markAnswered drops waiting room questions another person just answered:
// a non-question line from someone else covering enough of the topic.
func (e *Engine) markAnswered(l Line, topic []string) {
	for _, p := range e.pending {
		if p.addressed || p.answered || strings.EqualFold(p.line.Who, l.Who) {
			continue
		}
		if Overlap(p.topic, topic) >= answeredOverlap {
			p.answered = true
			e.rememberTopic(p.topic)
		}
	}
}

func (e *Engine) addressed(l Line, trig Trigger, now time.Time) {
	thoughts := false
	if strings.TrimSpace(trig.Rest) == "" {
		// A spoken request with no question gets one clarifying question
		// or a thought on the recent discussion; anything else, a hello.
		if !l.Spoken || e.d.LLM == nil || e.exhausted.Load() || len(e.recent) < minThoughtLines {
			e.listening(l, trig, now)
			e.emit(Reply{Kind: replyKind(trig), Text: fallbackHello, Trigger: TriggerAddressed, Question: l.Text, VoiceWanted: trig.VoiceWanted,
				Timing: fixedTiming(now)})
			return
		}
		thoughts = true
	}
	if e.exhausted.Load() {
		e.budgetSkip(l, true)
		return
	}
	e.listening(l, trig, now)
	if designRecall(trig.Rest) && e.design.hasNotes() {
		// "Summarize the design we agreed on" is answered from the running
		// design notes, never from a lookup that has nothing to find. Asked
		// by voice, the spoken form is a brief and the full summary (every
		// decision) goes to chat: one clipped line must never be the whole
		// record the room gets (hivecommons/hive#21470).
		rep := Reply{Kind: replyKind(trig), Text: e.designSummaryText(), Trigger: TriggerAddressed,
			Question: l.Text, VoiceWanted: trig.VoiceWanted, Timing: fixedTiming(now)}
		if trig.VoiceWanted {
			rep.Spoken = e.designSummaryVoice()
		}
		e.emit(rep)
		return
	}
	if q := trig.Clarify; q != "" {
		// An unsure correction of what was heard: she asks which was meant
		// instead of spending a model call on a guess.
		e.emit(Reply{Kind: replyKind(trig), Text: q, Trigger: TriggerAddressed, Question: l.Text, VoiceWanted: trig.VoiceWanted,
			Timing: fixedTiming(now)})
		return
	}
	if rep, ok := e.confirmationReply(l, trig, now); ok {
		// A request to confirm details that names no subject is answered
		// from the conversation, never from the hive's knowledge: she reads
		// back what she heard, or asks which details (#21914).
		e.emit(rep)
		return
	}
	early := e.hadEarlyAck(l.Who, now)
	immediate := e.s.AckDelay <= 0
	acked := false
	// A question the hive answers itself gets its answer, not a filler line
	// in front of it (direct_answer.go).
	_, local := DirectLocal(l.Text, now)
	local = local && e.directAnswers()
	if trig.VoiceWanted && e.d.LLM != nil && !local && !e.takeEarlyAck(l.Who, now) && immediate {
		// Speak at once so the room knows she heard; the answer follows.
		e.emit(Reply{Kind: KindVoice, Text: e.ackFor(l.Who), Trigger: TriggerAck, Question: l.Text, VoiceWanted: true})
		acked = true
	}
	p := e.add(l, trig, TopicKey(trig.Rest), true, now)
	p.waited, p.thoughts = true, thoughts
	e.noteQueue(now)
	if trig.VoiceWanted && e.d.LLM != nil {
		switch {
		case early:
			// Acknowledged from the partial transcript, before the line.
			p.stages.ackAt, p.stages.earlyAck = now, true
		case acked:
			p.stages.ackAt = now
		case !immediate:
			// With immediate acks a local answer goes out with none: its
			// answer is the first audio, so no watchdog is armed either.
			e.armAckWatchdog(p)
		}
	}
	e.retrieve(p, trig.Rest, true)
}

// armAckWatchdog acks p after AckDelay unless its answer is out by then
// (answered requests leave e.pending, so the timer finds nothing).
func (e *Engine) armAckWatchdog(p *pending) {
	id := p.id
	time.AfterFunc(e.ackDelay(p), func() {
		select {
		case e.ackTimers <- id:
		case <-e.ctx.Done():
		}
	})
}

// fastAckDelayFactor widens the ack watchdog for a request expected to be
// answered fast: a question about the hive's own state needs no search
// (in-memory status and one model call, HiveStatusBudget), so "let me
// check on that" is held until the answer is clearly late. With the
// default delay that is 6 s, past the 4 s budget; before it an ack only
// delays the answer by its own length.
const fastAckDelayFactor = 2

// ackDelay is how long p may go unanswered before its acknowledgement.
func (e *Engine) ackDelay(p *pending) time.Duration {
	if IsHiveStatusQuestion(p.trig.Rest) {
		return e.s.AckDelay * fastAckDelayFactor
	}
	return e.s.AckDelay
}

// watchdogAck says the one ack for a request still being answered.
func (e *Engine) watchdogAck(p *pending) {
	if !p.stages.ackAt.IsZero() || e.exhausted.Load() || !e.forHer(p) {
		return
	}
	if e.emit(Reply{Kind: KindVoice, Text: e.ackFor(p.line.Who), Trigger: TriggerAck, Question: p.line.Text, VoiceWanted: true}) {
		p.stages.ackAt = e.d.Now()
	}
}

// Early acknowledgement from partial transcripts (hivecommons/hive#18590):
// the ack is spoken as soon as a partial line names her with a request,
// seconds before the final line arrives.
const (
	// earlyAckMinWords is how much of a request a partial must carry
	// after her name before she acknowledges it: "Betty" alone may still
	// become a hello, which gets no ack.
	earlyAckMinWords = 2
	// earlyAckWindow is how long an early ack stands in for the ack of
	// the same speaker's next final line.
	earlyAckWindow = 30 * time.Second
)

// onPartial speaks the acknowledgement for a partial spoken line that
// already addresses her with a request, once per speaker until their
// final line arrives.
func (e *Engine) onPartial(l Line) {
	if meetings.IsBotName(l.Who, e.s.Persona.DisplayName) || e.leave.Match(l.Text) || e.paused.Load() {
		return
	}
	if e.d.LLM == nil || e.exhausted.Load() || e.s.AckDelay > 0 {
		// With the ack watchdog on, a partial line never acks: the ack
		// waits to see whether the answer is quick.
		return
	}
	l.Text = NormalizeDomain(l.Text)
	trig := e.match.MatchWith(l.Text, true, e.participants())
	if !trig.Addressed || trig.Intro || !trig.VoiceWanted || len(strings.Fields(trig.Rest)) < earlyAckMinWords {
		return
	}
	if mayBecomeIntro(trig.Rest) || e.repeatPending(l.Who, trig.Rest, e.d.Now()) {
		// "Betty, please introduce" is an intro still being said: an
		// intro never gets a research ack ("Let me check on that."). A
		// request repeated while the first is answered gets none either.
		return
	}
	if e.chitChatKindOf(trig.Rest) != chitNone {
		// A partial that is only a greeting or farewell gets no ack
		// (chitchat.go).
		return
	}
	if _, ok := e.actionAddress(l.Text); ok {
		return
	}
	now := e.d.Now()
	if at, ok := e.earlyAck[l.Who]; ok && now.Sub(at) < earlyAckWindow {
		return
	}
	if e.emit(Reply{Kind: KindVoice, Text: e.ackFor(l.Who), Trigger: TriggerAck, Question: l.Text, VoiceWanted: true}) {
		e.earlyAck[l.Who] = now
	}
}

// hadEarlyAck reports whether this speaker has an early ack standing,
// without clearing it.
func (e *Engine) hadEarlyAck(who string, now time.Time) bool {
	at, ok := e.earlyAck[who]
	return ok && now.Sub(at) < earlyAckWindow
}

// takeEarlyAck reports whether this speaker was already acknowledged from
// a partial of the line now final, and clears the mark.
func (e *Engine) takeEarlyAck(who string, now time.Time) bool {
	at, ok := e.earlyAck[who]
	delete(e.earlyAck, who)
	return ok && now.Sub(at) < earlyAckWindow
}

// minThoughtLines is the transcript a spoken "Betty?" needs before she
// offers thoughts instead of a hello: the request itself plus one line.
const minThoughtLines = 2

// replyKind is a reply's kind: voice when it was asked for.
func replyKind(t Trigger) string {
	if t.VoiceWanted {
		return KindVoice
	}
	return KindChat
}

func (e *Engine) question(l Line, topic []string, now time.Time) {
	switch {
	case len(topic) == 0:
		e.drop("no_topic")
		return
	case e.exhausted.Load():
		e.budgetSkip(l, false)
		return
	case e.d.LLM == nil:
		e.drop("no_model")
		return
	case e.topicAnswered(topic):
		e.drop("already_answered")
		return
	}
	waiting := 0
	for _, p := range e.pending {
		if p.addressed {
			continue
		}
		if Jaccard(p.topic, topic) >= dedupeJaccard {
			e.drop("duplicate")
			return
		}
		waiting++
	}
	if e.s.QueueDepth > 0 && waiting >= e.s.QueueDepth {
		e.drop("queue_full")
		return
	}
	p := e.add(l, Trigger{}, topic, false, now)
	// A question nobody addressed to her is overheard, not asked of her:
	// it never leaves the hive for the public web unless the speaker asked
	// for a web search by name.
	e.retrieve(p, l.Text, cleanQuery(l.Text).Explicit)
	id := p.id
	time.AfterFunc(e.s.AnswerWait, func() {
		select {
		case e.timers <- id:
		case <-e.ctx.Done():
		}
	})
}

func (e *Engine) add(l Line, trig Trigger, topic []string, addressed bool, now time.Time) *pending {
	e.nextID++
	p := &pending{id: e.nextID, line: l, trig: trig, topic: topic, addressed: addressed, created: now}
	e.pending[p.id] = p
	if addressed {
		e.markOverlap(p)
	}
	return p
}

// retrieve starts retrieval at once, in parallel with the answer wait.
func (e *Engine) retrieve(p *pending, query string, allowPublic bool) {
	id, terms := p.id, p.topic
	rs := e.d.Retrievers
	if !allowPublic {
		rs = withoutPublic(rs)
	}
	// A question the hive can answer itself (the clock, arithmetic, a unit
	// conversion) needs no retrieval at all: skip it so the answer is not
	// held by sources that could not improve it.
	if e.directAnswers() {
		if a, ok := DirectLocal(p.line.Text, e.d.Now()); ok {
			p.direct = &a
			p.retrieved = true
			if p.waited {
				e.proceed(p)
			}
			return
		}
	}
	if len(rs) == 0 || len(terms) == 0 {
		p.retrieved = true
		if p.waited {
			e.proceed(p)
		}
		return
	}
	// A room question must never be served a public result (and an
	// addressed one must not be denied the web because the same words were
	// asked in the room): the cache keeps the two apart.
	key := "local|" + cacheKey(query)
	if allowPublic {
		key = "public|" + cacheKey(query)
	}
	now := e.d.Now()
	go func() {
		if snips, ok := e.rcache.get(key, now); ok {
			select {
			case e.retrieved <- retrieval{id: id, snips: snips, cache: true}:
			case <-e.ctx.Done():
			}
			return
		}
		snips, outcomes := GatherWithOutcomes(e.ctx, rs, query, terms, e.s.RetrieveTimeout)
		if len(snips) > 0 {
			e.rcache.put(key, snips, e.d.Now())
		}
		select {
		case e.retrieved <- retrieval{id: id, snips: snips, outcomes: outcomes}:
		case <-e.ctx.Done():
		}
	}()
}

func (e *Engine) finish(p *pending, reason string) {
	delete(e.pending, p.id)
	if reason != "" {
		e.drop(reason)
	}
}

// capBlocked names the unprompted cap a post now would break, or "".
func (e *Engine) capBlocked(now time.Time) string {
	cut := now.Add(-e.s.CapWindow)
	kept := e.posts[:0]
	for _, t := range e.posts {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	e.posts = kept
	switch {
	case e.s.PerMeeting > 0 && e.total >= e.s.PerMeeting:
		return "cap_per_meeting"
	case e.s.Per10m > 0 && len(e.posts) >= e.s.Per10m:
		return "cap_per_10m"
	case e.s.MinGap > 0 && !e.lastPost.IsZero() && now.Sub(e.lastPost) < e.s.MinGap:
		return "cap_min_gap"
	}
	return ""
}

// unpromptedBlocked is every reason not to answer a room question now.
func (e *Engine) unpromptedBlocked(p *pending, now time.Time) string {
	switch {
	case p.answered:
		return "answered_by_person"
	case e.s.Stale > 0 && now.Sub(p.created) > e.s.Stale:
		return "stale"
	case e.topicAnswered(p.topic):
		return "already_answered"
	}
	return e.capBlocked(now)
}

// proceed moves a candidate on once the wait and retrieval are both done.
func (e *Engine) proceed(p *pending) {
	if !p.waited || !p.retrieved || p.asking {
		return
	}
	if p.addressed && !e.forHer(p) {
		// Others joined: a line that only the 1:1 reading made hers is no
		// longer for her (oneonone.go).
		e.finish(p, "not_addressed")
		return
	}
	now := e.d.Now()
	if !p.addressed {
		if reason := e.unpromptedBlocked(p, now); reason != "" {
			e.finish(p, reason)
			return
		}
	}
	if p.direct == nil && !p.addressed && len(p.snips) == 0 {
		// No source produced a usable answer: record the knowledge gap
		// (a failing source is an outage, not a gap).
		e.recordGapIfUnanswered(p, Turn{HasContext: false, Outcomes: p.outcomes})
		e.finish(p, "no_hits")
		return
	}
	if e.exhausted.Load() {
		delete(e.pending, p.id)
		e.budgetSkip(p.line, p.addressed)
		return
	}
	if p.direct != nil {
		p.asking = true
		e.onAnswer(p, answered{ans: *p.direct, done: now})
		return
	}
	if e.d.LLM == nil {
		rep := Reply{Kind: replyKind(p.trig), Text: fallbackNoModel, Trigger: TriggerAddressed, Question: p.line.Text, VoiceWanted: p.trig.VoiceWanted,
			Timing: e.timing(p, true, now)}
		e.attributeReply(p, &rep, "", now)
		e.emit(rep)
		e.recordTurn(classifyIntent(p.line.Text), p.line.Text, rep, p, nil, improve.OutcomeGap, now)
		e.finish(p, "")
		return
	}
	p.asking = true
	if !p.addressed {
		e.markOverlap(p)
	}
	mode, timeout := modeQuestion, e.s.UnpromptedTimeout
	var recent []recentLine
	if p.addressed {
		mode, timeout, recent = modeAddressed, e.s.AddressedTimeout, e.recentLines()
	}
	// A design turn reasons with the design conversation: it sees its own
	// bounded window of recent turns and the persona's design instructions
	// and running notes (design.go).
	p.design = p.addressed && e.designTurn(p, now)
	if p.design {
		recent = e.design.context(e.s.DesignTurns)
		// Her previous turn asked the person something (answered within the
		// clarify window): this turn's statement is its answer, a decision
		// (design.go). Read here, before turnIntent clears the mark.
		p.answerToQuestion = !e.askedBackAt.IsZero() && now.Sub(e.askedBackAt) <= clarifyWindow
	}
	system := e.systemPrompt()
	var extra []string
	if p.design {
		extra = append(extra, e.designPromptNote())
	}
	// Only the useful part of the context reaches the model: duplicates are
	// dropped and the prompt has a named cap (direct_answer.go), so a long
	// prefill is not paid on a voice answer.
	ctxSnips := compactSnippets(p.snips)
	if asksForPlace(ctxSnips) {
		// The answer is one question for the place, decided by the note
		// alone. The meeting's thread is not its context, so she never
		// credits the choice to an earlier exchange ("from our earlier
		// mix-up", #21889), and the speaker's next short line is read as
		// the place she asked for (direct_weather.go).
		recent = nil
		if p.addressed {
			e.rememberWeatherSlot(p.line.Who, now)
		}
	}
	prompt := answerPrompt(mode, p.line.Who, p.line.Text, ctxSnips, recent, p.addressed && p.trig.VoiceWanted, extra...) + e.degradedNote()
	p.promptBytes, p.promptSnippets = len(prompt), len(ctxSnips)
	id := p.id
	p.stages.modelStart = now
	stream := e.canStreamReplies(p)
	go func() {
		ctx, cancel := context.WithTimeout(e.ctx, timeout)
		defer cancel()
		var raw string
		var err error
		var speech string
		var truncated bool
		var firstToken, firstAudio time.Time
		switch {
		case stream:
			raw, err, speech, truncated, firstToken, firstAudio = e.completeStreaming(ctx, system, prompt)
		case p.trig.VoiceWanted:
			// A short spoken answer goes to the meeting's fast model when
			// one is configured (meetings.llm.fast_model).
			if fast, ok := e.d.LLM.(FastLLM); ok {
				raw, err = fast.CompleteFast(ctx, system, prompt)
			} else {
				raw, err = e.d.LLM.Complete(ctx, system, prompt)
			}
			firstToken = e.d.Now()
		default:
			raw, err = e.d.LLM.Complete(ctx, system, prompt)
			firstToken = e.d.Now()
		}
		var a Answer
		if err == nil {
			a, err = ParseAnswer(raw)
		}
		if speech != "" && err == nil {
			// The model asked a question back: say it after the answer it
			// already said (answer.go composes the same pair in text).
			if q := clipSentences(speakable(a.Clarify), 1, clarifyMaxChars); q != "" && !clarifyRepeatsAnswer(speech, q) && e.speakStream(e.ctx, q) {
				speech += " " + q
			}
		}
		select {
		case e.answers <- answered{id: id, ans: a, err: err, done: e.d.Now(), speech: speech, truncated: truncated,
			firstToken: firstToken, firstAudio: firstAudio}:
		case <-e.ctx.Done():
		}
	}()
}

func (e *Engine) onAnswer(p *pending, a answered) {
	now := e.d.Now()
	text := e.clipper(false)(a.ans.Answer)
	if p.addressed {
		e.onAddressedAnswer(p, a)
		return
	}
	switch {
	case a.err != nil:
		// A room question the model could not answer is answered with the
		// truthful reason, in chat: a model outage is never silence and
		// never "I'm not sure" (failure.go).
		f := ClassifyFailure(a.err)
		e.recordModelFailure(f, now)
		e.log.Warn("[meetings] room question: model failed; saying so", "kind", string(f.Kind), "error", a.err)
		rep := Reply{Kind: KindChat, Text: f.line(e.s.Persona.Language), Trigger: TriggerQuestion, Question: p.line.Text,
			Timing: e.timing(p, true, now)}
		e.attributeReply(p, &rep, "", now)
		if e.emit(rep) {
			e.posts = append(e.posts, now)
			e.lastPost = now
			e.total++
		}
		e.recordTurn(classifyIntent(p.line.Text), p.line.Text, rep, p, &a, improve.OutcomeTransportFailure, now)
		e.finish(p, "model_failed")
		return
	case text == "" || a.ans.Confidence < e.s.MinConfidence:
		e.recordTurn(classifyIntent(p.line.Text), p.line.Text, Reply{}, p, &a, improve.OutcomeGap, now)
		e.finish(p, "low_confidence")
		return
	}
	if reason := e.unpromptedBlocked(p, now); reason != "" {
		e.finish(p, reason)
		return
	}
	e.recordModelOK(now)
	rep := Reply{Text: citeSources(e.s.Persona.Language, text, a.ans.Sources, p.snips), Trigger: TriggerQuestion, Question: p.line.Text,
		NeedsResearch: a.ans.NeedsResearch, Sources: a.ans.Sources, Timing: e.timing(p, false, now)}
	e.recordGapIfUnanswered(p, Turn{
		HasContext:         len(p.snips) > 0,
		Outcomes:           p.outcomes,
		Answered:           text != "",
		UsedSources:        a.ans.Sources,
		LocalAnswer:        hasHiveStatus(p.snips) || AnsweredLocally(p.snips),
		Hedged:             hasUnsurePhrase(text),
		DirectSourceDefect: weatherLocationMismatch(gapQuestion(p), p.snips),
	})
	e.attributeReply(p, &rep, a.ans.Topic, now)
	if e.emit(rep) {
		e.posts = append(e.posts, now)
		e.lastPost = now
		e.total++
	}
	e.recordTurn(classifyIntent(p.line.Text), p.line.Text, rep, p, &a, improve.OutcomeAnswered, now)
	e.rememberTopic(p.topic)
	e.rememberTopic(TopicKey(text))
	e.finish(p, "")
}

// onOffer handles one of Spek's chat posts: posted unless the topic is
// covered, and it settles room questions on the same topic so the meeting
// never gets two answers.
func (e *Engine) onOffer(text string) {
	topic := TopicKey(text)
	for _, t := range e.topics {
		if len(topic) > 0 && (Jaccard(t, topic) >= dedupeJaccard || containment(t, topic) >= offerContainment) {
			e.drop("offer_duplicate")
			return
		}
	}
	for _, p := range e.pending {
		if !p.addressed && (Jaccard(p.topic, topic) >= dedupeJaccard || containment(p.topic, topic) >= offerContainment) {
			p.answered = true
			e.rememberTopic(p.topic)
		}
	}
	if e.emit(Reply{Text: text, Trigger: TriggerOffer}) {
		e.rememberTopic(topic)
	}
}

// onAddressedAnswer replies to an addressed request: spoken (two
// sentences, no links) when voice was wanted, else in chat. An addressed
// question the model could not answer well becomes a deep dive when the
// meeting has a research path: she says she will dig in, the session
// dispatches the research, and FollowUp reports back once.
func (e *Engine) onAddressedAnswer(p *pending, a answered) {
	if a.speech == "" && !e.forHer(p) {
		// Others joined while the model was working: the line was never
		// addressed to her by name (oneonone.go).
		e.finish(p, "not_addressed")
		return
	}
	clipFn := e.clipper(p.trig.VoiceWanted)
	// The reply is the answer plus, when the model asked one back, the
	// clarifying question (answer.go): a request that could mean more than
	// one thing is answered on its best reading with the assumption named,
	// then questioned, not guessed at silently.
	text := composeAnswer(a.ans, p.trig.VoiceWanted, e.degraded.Load())
	unsure := false
	outcome := improve.OutcomeAnswered
	if a.err == nil && strings.TrimSpace(a.ans.Answer) != "" {
		e.recordModelOK(e.d.Now())
	}
	if a.speech != "" {
		// Sentences went out while the model was still generating: the
		// record is the composed answer, or what was said when the JSON
		// could not be read at the end.
		if a.err != nil || text == "" {
			text = a.speech
		}
	} else if a.err != nil || text == "" {
		// The model produced no answer. Say why, truthfully and briefly:
		// a failed call is never "I'm not sure", which blames what she
		// knows (hivecommons/hive#21228, live meeting test).
		f := ClassifyFailure(a.err)
		if a.err == nil {
			f = ClassifyFailure(errEmptyAnswer)
		}
		e.recordModelFailure(f, e.d.Now())
		attrs := []any{"kind", string(f.Kind), "error", a.err}
		if !f.RetryAfter.IsZero() {
			attrs = append(attrs, "retry_after", f.RetryAfter.UTC().Format(time.RFC3339))
		}
		e.log.Warn("[meetings] persona answer unavailable; saying so truthfully", attrs...)
		switch {
		case p.design && a.err == nil:
			// A design turn is never answered "I'm not sure": she says
			// what she can reason from the discussion, or asks for the
			// constraint that unblocks her (design.go).
			text = e.designNoAnswer(e.d.Now())
		default:
			text = f.line(e.s.Persona.Language)
		}
		// A model failure is a transport problem, not ignorance: the
		// improvement loop excludes it from quality clustering.
		outcome = improve.OutcomeTransportFailure
	}
	rep := Reply{Kind: replyKind(p.trig), Text: text, Trigger: TriggerAddressed, Question: p.line.Text, VoiceWanted: p.trig.VoiceWanted,
		NeedsResearch: a.ans.NeedsResearch, Sources: a.ans.Sources}
	if a.ans.Clarify != "" {
		// She asked back instead: the reading the person picks decides what,
		// if anything, is worth researching, so the reply claims no research
		// need even when the model set one.
		rep.NeedsResearch = false
	}
	if p.design {
		// A design turn reasons with the discussion; it never starts a web
		// deep dive (design.go).
		rep.NeedsResearch = false
	}
	if a.speech != "" {
		// The answer is already being said aloud: record it as a spoken
		// reply the session must not say again. No deep dive follows (the
		// answer went out, not "I'll dig into that"), and no hedge can be
		// prefixed to speech already generated.
		e.onStreamedAnswer(p, a, rep, text)
		return
	}
	weak := a.ans.NeedsResearch || a.ans.Confidence < e.s.MinConfidence
	// The hive's own state was in the context: the answer is the hive's
	// live data, and the research agents (public web only) know less.
	live := hasHiveStatus(p.snips)
	// A question about the hive itself never goes to the research agents
	// (public web only, and slow): it is answered from the live state, or
	// she says she does not have the number. A request the model asked back
	// about (clarify) gets no deep dive either: the answer waits on the
	// reading the person picks, not on more research.
	if a.err == nil && weak && !live && e.d.CanResearch && !e.degraded.Load() && !p.thoughts && !p.design && e.isQuestion(p) && !IsHiveStatusQuestion(p.trig.Rest) &&
		!AnsweredLocally(p.snips) && a.ans.Clarify == "" {
		dig := e.digIn()
		rep.Text = dig
		if answer := clipFn(a.ans.Answer); answer != "" && a.ans.Confidence >= e.s.MinConfidence {
			rep.Text = answer + " " + dig
		}
		rep.NeedsResearch = true
		rep.Research = clip(researchQuery(p), maxResearchQuery)
		rep.AckOnly = rep.Text == dig
		if rep.AckOnly && !p.stages.ackAt.IsZero() {
			// She already said "one moment" out loud: a spoken "Looking."
			// right after is a second ack back to back (Meet test). It
			// goes to chat; the follow-up is still spoken.
			rep.Kind = KindChat
		}
	}
	// A truthful failure line carries no unsure hedge: it is not an answer
	// the model gave with low confidence, it is an explanation that the
	// model gave none (vouch would wrap it: "I'm not sure, but ...").
	if a.err == nil && a.ans.Answer != "" && rep.Research == "" && text != "" {
		rep.Text = e.vouch(p, a.ans, rep.Text, live)
		text = rep.Text
		if p.trig.VoiceWanted {
			rep.Links = buildLinks(a.ans.Answer, a.ans.Sources, p.snips)
		}
	}
	e.attributeReply(p, &rep, a.ans.Topic, e.d.Now())
	rep.Timing = e.timing(p, a.err != nil || a.ans.Answer == "", e.d.Now())
	// An empty reply from a call that did not error is still a failed
	// answer (truncated), not a gap in what she knows.
	modelErr := a.err
	if modelErr == nil && strings.TrimSpace(text) == "" {
		modelErr = errEmptyAnswer
	}
	e.recordGapIfUnanswered(p, Turn{
		HasContext:         len(p.snips) > 0,
		Outcomes:           p.outcomes,
		ModelErr:           modelErr,
		Answered:           text != "" && a.err == nil,
		UsedSources:        a.ans.Sources,
		LocalAnswer:        live || AnsweredLocally(p.snips),
		FellBackUnsure:     unsure,
		Hedged:             text != "" && hasUnsurePhrase(text),
		DirectSourceDefect: weatherLocationMismatch(gapQuestion(p), p.snips),
		Clarify:            a.ans.Clarify != "",
		Researching:        rep.Research != "",
	})
	// The intent is read before emit: emit may remember this reply's own
	// question back for the next turn.
	intent := e.turnIntent(p, e.d.Now())
	e.recordDesignTurn(p, a, text, e.d.Now())
	e.emit(rep)
	e.recordTurn(intent, p.line.Text, rep, p, &a, outcome, e.d.Now())
	e.rememberTopic(p.topic)
	e.rememberTopic(TopicKey(text))
	e.finish(p, "")
}

// vouch is an addressed model answer as said (#18590 accuracy): a
// low-confidence answer that is not from the hive's live state is marked
// unsure rather than stated as fact, and a chat answer names the sources
// it used. A reply that names its assumption and asks back needs no hedge:
// the question is the honest form, and prefixing it would be filler.
func (e *Engine) vouch(p *pending, ans Answer, text string, live bool) string {
	lang := e.s.Persona.Language
	if !live && !p.design && ans.Confidence < e.s.MinConfidence && ans.Clarify == "" {
		// A design recommendation is a judgement, not a fact looked up: it
		// carries no "I'm not sure" hedge (design.go).
		text = hedge(lang, text)
	}
	if !p.trig.VoiceWanted {
		text = citeSources(lang, text, ans.Sources, p.snips)
	}
	return text
}

// maxResearchQuery bounds a deep dive's query.
const maxResearchQuery = 300

// isQuestion reports whether an addressed request asks something.
func (e *Engine) isQuestion(p *pending) bool {
	return strings.Contains(p.line.Text, "?") || IsQuestion(p.trig.Rest) || IsQuestion(p.line.Text)
}

// researchQuery is the request as said, for the research agent.
func researchQuery(p *pending) string {
	if q := strings.TrimSpace(p.trig.Normalised); q != "" {
		return q
	}
	return strings.TrimSpace(p.line.Text)
}

// minSplitWords is the least a question must have to be answered on its
// own when a line holds several.
const minSplitWords = 3

// splitQuestions splits a line holding two or more questions into them;
// a line with one question (or fragments too short to stand alone) is
// returned whole.
func splitQuestions(text string) []string {
	var parts []string
	rest := text
	for {
		i := strings.Index(rest, "?")
		if i < 0 {
			break
		}
		if q := strings.TrimSpace(rest[:i+1]); q != "" {
			parts = append(parts, q)
		}
		rest = rest[i+1:]
	}
	if tail := strings.TrimSpace(rest); tail != "" {
		parts = append(parts, tail)
	}
	if len(parts) < 2 {
		return []string{text}
	}
	for _, p := range parts {
		if len(words(p)) < minSplitWords {
			return []string{text}
		}
	}
	return parts
}

// Degraded answers: one short sentence, and a prompt note saying so, once
// the meeting has used BudgetDegradePercent of its budget.
const (
	DegradedMaxSentences = 1
	DegradedMaxChars     = 160
	degradedPromptNote   = "\n\nThe meeting's budget is nearly used: answer in one short sentence."
)

// clipper is the answer clip: the normal chat or voice clip, tightened
// when the meeting's budget is nearly used.
func (e *Engine) clipper(voice bool) func(string) string {
	base := ClipChat
	if voice {
		base = ClipVoice
	}
	if !e.degraded.Load() {
		return base
	}
	return func(text string) string {
		return clipSentences(speakable(base(text)), DegradedMaxSentences, DegradedMaxChars)
	}
}

// degradedNote is added to the answer prompt in degraded mode.
func (e *Engine) degradedNote() string {
	if e.degraded.Load() {
		return degradedPromptNote
	}
	return ""
}
