package live

// scenarios_test.go is the deterministic multi-speaker conversation simulation
// suite for the live meeting loop: 1, 2 and 3-person meetings scripted as data
// (a table of scenario steps), run through the real live session, the real
// persona engine and the existing fakes, and asserted only on what the meeting
// could observe - the lines said and posted, the live-panel events, the queue
// note, the gap store and the improvement signals.
//
// Determinism: the clock is fixed (the harness's Meetings, the session and the
// persona all read it), the model and the retrievers are fakes with no network,
// and no scenario uses a fixed sleep. A negative assertion ("nothing was said
// to that line") is made after a later positive event has been observed: the
// engine handles its input queue in order on one goroutine, so once the later
// line has been answered every earlier line has been fully handled.
//
// Adding a case is a table entry: a simScenario is a list of steps (a line, a
// participant-list change, a clock advance, a gate release) each with the
// observable result it must produce, plus the lines that must stay silent.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/meetings"
	"github.com/hivecommons/hive/pkg/meetings/betty"
	"github.com/hivecommons/hive/pkg/meetings/improve"
)

// Persona lines asserted below, from betty's English phrases (voice.go). They
// are fixed strings the engine says without a model call.
const (
	simModeEnter  = "It's just us now - I'll respond directly."
	simModeLeave  = "Others have joined - say my name when you need me."
	simModeAuto   = "Back to automatic mode."
	simPausedAck  = "Got it, I'm listening."
	simGoodbye    = "Bye for now!"
	simQueueNote  = "I have 2 questions; answering each as it's ready."
	simUnsureText = "I'm not sure, but "
)

// simClock is a fixed, manually advanced clock shared by the live session and
// the persona, so mode debouncing and the weather slot window are deterministic.
type simClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *simClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *simClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// simLLM answers from the question line and can hold an answer on a gate, so a
// scenario can make Betty busy while another person interjects.
type simLLM struct {
	mu    sync.Mutex
	calls []string
	gates map[string]chan struct{}
}

func newSimLLM() *simLLM { return &simLLM{gates: map[string]chan struct{}{}} }

// gate registers a channel that holds any answer whose question contains key.
func (l *simLLM) gate(key string) {
	l.mu.Lock()
	l.gates[strings.ToLower(key)] = make(chan struct{})
	l.mu.Unlock()
}

// release lets through every answer waiting on key.
func (l *simLLM) release(key string) {
	l.mu.Lock()
	ch := l.gates[strings.ToLower(key)]
	delete(l.gates, strings.ToLower(key))
	l.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

func (l *simLLM) questions() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.calls...)
}

func (l *simLLM) Complete(ctx context.Context, _, prompt string) (string, error) {
	question := simPromptQuestion(prompt)
	low := strings.ToLower(question)
	l.mu.Lock()
	l.calls = append(l.calls, question)
	var ch chan struct{}
	longest := -1
	for key, gate := range l.gates {
		if strings.Contains(low, key) && len(key) > longest {
			ch, longest = gate, len(key)
		}
	}
	l.mu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return simAnswerBody(question), nil
}

// simAnswerBody is the fake model's exact JSON answer for a question.
func simAnswerBody(question string) string {
	q := strings.ToLower(question)
	switch {
	case strings.Contains(q, "carmel"):
		return simJSONAnswer("It is 12 degrees Celsius in Carmel, New York.")
	case strings.Contains(q, "albany"):
		return simJSONAnswer("It is 5 degrees Celsius in Albany.")
	case strings.Contains(q, "how far"), strings.Contains(q, "driving time"), strings.Contains(q, "distance"):
		return simJSONAnswer("It is about 68 miles (109 km) from Carmel to Albany; driving is roughly 1 hour 30 minutes to 2 hours.")
	case strings.Contains(q, "weather"):
		return simJSONAnswer("Which city or town do you mean?")
	case strings.Contains(q, "release ship"):
		return simJSONAnswer("The release ships Friday.")
	case strings.Contains(q, "deploy window"):
		return simJSONAnswer("The deploy window is Thursday.")
	case strings.Contains(q, "deploy pipeline"):
		return simJSONAnswer("The platform team owns the deploy pipeline.")
	case strings.Contains(q, "lobby timeout"):
		return simJSONAnswer("Noted: the lobby timeout.")
	case strings.Contains(q, "build is green"):
		return simJSONAnswer("Good to hear.")
	default:
		return simJSONAnswer("That is not something I track yet.")
	}
}

func simJSONAnswer(text string) string {
	b, _ := json.Marshal(map[string]any{"answer": text, "confidence": 0.9, "sources": []int{1}})
	return string(b)
}

// simPromptQuestion is the "Question from" line of an answer prompt.
func simPromptQuestion(prompt string) string {
	i := strings.Index(prompt, "Question from")
	if i < 0 {
		return ""
	}
	rest := prompt[i:]
	if j := strings.IndexByte(rest, '\n'); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// simRetriever answers from a fixed rule table and records every query, so a
// scenario can assert what the slot fill or the request searched for.
type simRetriever struct {
	mu      sync.Mutex
	queries []string
	rules   []simRetrieverRule
}

type simRetrieverRule struct {
	contains string
	snippets []betty.Snippet
}

func newSimRetriever() *simRetriever {
	knowledge := func(title, text string) betty.Snippet {
		return betty.Snippet{Source: "knowledge", Title: title, Text: text}
	}
	return &simRetriever{rules: []simRetrieverRule{
		{contains: "release", snippets: []betty.Snippet{knowledge("Release plan", "The release ships Friday.")}},
		{contains: "deploy window", snippets: []betty.Snippet{knowledge("Deploy window", "The deploy window is Thursday.")}},
		{contains: "deploy pipeline", snippets: []betty.Snippet{knowledge("Deploy ownership", "The platform team owns the deploy pipeline.")}},
		{contains: "lobby timeout", snippets: []betty.Snippet{knowledge("Lobby timeout", "The lobby timeout is 30 seconds.")}},
		{contains: "build is green", snippets: []betty.Snippet{knowledge("Build status", "The build is green.")}},
	}}
}

func (r *simRetriever) Name() string { return "knowledge" }

func (r *simRetriever) Retrieve(ctx context.Context, query string, terms []string, limit int) []betty.Snippet {
	hits, _ := r.retrieve(query)
	return hits
}

func (r *simRetriever) RetrieveOutcome(ctx context.Context, query string, terms []string, limit int) ([]betty.Snippet, betty.Outcome) {
	hits, outcome := r.retrieve(query)
	return hits, outcome
}

func (r *simRetriever) retrieve(query string) ([]betty.Snippet, betty.Outcome) {
	low := strings.ToLower(query)
	r.mu.Lock()
	r.queries = append(r.queries, low)
	rules := append([]simRetrieverRule(nil), r.rules...)
	r.mu.Unlock()
	for _, rule := range rules {
		if strings.Contains(low, rule.contains) {
			return rule.snippets, betty.OutcomeHit
		}
	}
	return nil, betty.OutcomeMiss
}

func (r *simRetriever) searched(sub string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, q := range r.queries {
		if strings.Contains(q, strings.ToLower(sub)) {
			return true
		}
	}
	return false
}

// simPublicRetriever stands in for the production public-web retrievers
// (the direct weather and distance sources, which implement PublicRetriever).
// The engine strips public retrievers from room questions nobody addressed
// to her, which is why an un-named follow-up used to reach no source at all
// and was dropped with no notice.
type simPublicRetriever struct {
	mu      sync.Mutex
	queries []string
}

func (*simPublicRetriever) Name() string { return "public" }

func (*simPublicRetriever) Public() bool { return true }

func (r *simPublicRetriever) Retrieve(ctx context.Context, query string, terms []string, limit int) []betty.Snippet {
	hits, _ := r.RetrieveOutcome(ctx, query, terms, limit)
	return hits
}

func (r *simPublicRetriever) RetrieveOutcome(_ context.Context, query string, _ []string, _ int) ([]betty.Snippet, betty.Outcome) {
	low := strings.ToLower(query)
	r.mu.Lock()
	r.queries = append(r.queries, low)
	r.mu.Unlock()
	switch {
	case strings.Contains(low, "carmel"), strings.Contains(low, "albany"):
		return []betty.Snippet{{
			Source: "weather", Title: "Weather",
			Text: "Current conditions: 12 degrees Celsius and clear.",
		}}, betty.OutcomeHit
	case strings.Contains(low, "weather"):
		return []betty.Snippet{{
			Source: betty.WeatherNeedsPlaceSource, Title: "No place was named",
			Text: "No forecast was fetched: ask which city or town they mean. Nothing here needs research.",
		}}, betty.OutcomeHit
	case strings.Contains(low, "how far"), strings.Contains(low, "driving time"), strings.Contains(low, "distance"):
		return []betty.Snippet{{
			Source: betty.SourceDistance, Title: "Distance",
			Text: "The straight-line distance is about 68 miles (109 km). A drive is roughly 1 hour 30 minutes to 2 hours, an estimate with no live traffic.",
		}}, betty.OutcomeHit
	}
	return nil, betty.OutcomeMiss
}

func (r *simPublicRetriever) searched(sub string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, q := range r.queries {
		if strings.Contains(q, strings.ToLower(sub)) {
			return true
		}
	}
	return false
}

// simGaps is the gap store: it records what the persona would file.
type simGaps struct {
	mu   sync.Mutex
	recs []betty.GapRecord
}

func (g *simGaps) Record(rec betty.GapRecord) (betty.Gap, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.recs = append(g.recs, rec)
	return betty.Gap{ID: fmt.Sprintf("gap-%d", len(g.recs)), Question: rec.Question}, false, nil
}

func (g *simGaps) MarkFiled(id, itemRef string) error { return nil }

func (g *simGaps) records() []betty.GapRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]betty.GapRecord(nil), g.recs...)
}

// simTurns records the improvement loop's per-turn signals.
type simTurns struct {
	mu   sync.Mutex
	sigs []improve.Signal
}

func (s *simTurns) RecordTurn(sig improve.Signal) {
	s.mu.Lock()
	s.sigs = append(s.sigs, sig)
	s.mu.Unlock()
}

func (s *simTurns) signals() []improve.Signal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]improve.Signal(nil), s.sigs...)
}

// simReply is one persona reply as the live panel saw it.
type simReply struct {
	trigger string
	rep     betty.Reply
}

// sim is one scenario run: the live harness, its fakes, and what was observed.
type sim struct {
	t     *testing.T
	h     *harness
	clk   *simClock
	llm   *simLLM
	ret   *simRetriever
	pub   *simPublicRetriever
	gaps  *simGaps
	turns *simTurns
	eng   *betty.Engine

	mu   sync.Mutex
	reps []simReply
}

// newSim builds a live meeting with Betty on, deterministic fakes, and a fixed
// clock, and starts the session.
func newSim(t *testing.T, mutate func(*betty.Settings)) *sim {
	t.Helper()
	s := &sim{
		t: t,
		// 2026-11-16 mirrors the persona rig's clock (betty_test.go).
		clk:   &simClock{now: time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)},
		llm:   newSimLLM(),
		ret:   newSimRetriever(),
		pub:   &simPublicRetriever{},
		gaps:  &simGaps{},
		turns: &simTurns{},
	}
	resolved := config.MeetingsPersonaConfig{}.Resolve()
	settings := betty.SettingsFrom(resolved)
	// Fast, deterministic conversational settings: one answer wait that is
	// short but real (the engine uses time.AfterFunc), no caps or gaps between
	// unprompted answers, no watchdog ack, no streaming or tone.
	settings.AnswerWait, settings.MinGap, settings.AckDelay = 60*time.Millisecond, 0, 0
	settings.Stale = 10 * time.Minute
	settings.Per10m, settings.PerMeeting, settings.QueueDepth = 50, 50, 5
	settings.WeatherSlot = 10 * time.Minute
	settings.StreamReplies, settings.ListeningTone = false, false
	if mutate != nil {
		mutate(&settings)
	}
	s.h = newHarness(t, Policy{ChatPostsPerMinute: 120, VoiceOnAddress: true}, func(o *Options) {
		o.Now = s.clk.Now
		o.Persona = func(meetings.Meeting) *betty.Engine {
			s.eng = betty.New(settings, betty.Deps{
				LLM:        s.llm,
				Retrievers: []betty.Retriever{s.ret, s.pub},
				Now:        s.clk.Now,
				Turns:      s.turns,
				Gaps:       s.gaps,
				MeetingID:  "mtg-1",
				Platform:   "discord",
			})
			return s.eng
		}
		o.IsLeave = meetings.NewLeaveMatcher(resolved.LeavePhrases).Match
	})
	// The meeting can hear her, so the mode notes, acks and spoken answers go
	// out through Say (the meeting's own voice), as in a real call.
	s.h.m.VoiceEnabled = true
	s.h.r.Observe(s.observe)
	s.h.live()
	return s
}

func (s *sim) observe(ev Event) {
	if ev.Kind != EventPersona {
		return
	}
	var rep betty.Reply
	if len(ev.Intent) > 0 {
		_ = json.Unmarshal(ev.Intent, &rep)
	}
	s.mu.Lock()
	s.reps = append(s.reps, simReply{trigger: ev.Reason, rep: rep})
	s.mu.Unlock()
}

func (s *sim) replies() []simReply {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]simReply(nil), s.reps...)
}

// simScenario is a scripted meeting: named steps plus what must stay silent.
type simScenario struct {
	name  string
	steps []simStep
	// gates are question fragments whose answers start held, so another
	// person can interject while Betty is answering.
	gates []string
	// mustNotReply are lines no persona reply (answer, ack or goodbye) may
	// answer; checked after the last step.
	mustNotReply []string
	// mustNotAck are lines no acknowledgement may be spoken for.
	mustNotAck []string
	// noModelFor are lines that must not have spent a model call.
	noModelFor []string
	// wantSearches are fragments the retriever must have searched for.
	wantSearches []string
	// wantSignals are the improvement signals the scenario must have recorded.
	wantSignals []simSignalWant
	// wantTiming are replies whose delivered line must carry timing.
	wantTiming []simTimingWant
	// forbidUnsureHedge fails the run if any reply or signal hedges.
	forbidUnsureHedge bool
}

type simSignalWant struct {
	intent   string
	question string
}

// simTimingWant ties a question to the trigger its reply carries, so the
// scenario asserts the timing of the answer it means.
type simTimingWant struct {
	trigger  string
	question string
}

// simStep is one action and the observable results it must produce.
type simStep struct {
	desc      string
	join      []string      // new participant list
	advance   time.Duration // advance the shared clock first
	say       *simSay
	release   string
	wantPosts []string
	wantSays  []string
	wantEvent []simEventWant
}

type simSay struct {
	who, text string
	// spoken sends a final transcript segment (the mic); otherwise a chat line.
	spoken bool
}

type simEventWant struct {
	trigger  string
	question string
}

// play runs one scenario.
func (s *sim) play(sc simScenario) {
	s.t.Helper()
	for _, gate := range sc.gates {
		s.llm.gate(gate)
	}
	for _, st := range sc.steps {
		if st.desc != "" {
			s.t.Logf("step: %s", st.desc)
		}
		if st.advance > 0 {
			s.clk.advance(st.advance)
		}
		if st.join != nil {
			s.eng.ObserveParticipants(st.join)
		}
		if st.say != nil {
			typ := meetings.EventChat
			if st.say.spoken {
				typ = meetings.EventSegment
			}
			s.h.line(typ, st.say.who, st.say.text, true)
		}
		if st.release != "" {
			s.llm.release(st.release)
		}
		for _, want := range st.wantPosts {
			s.waitPost(want)
		}
		for _, want := range st.wantSays {
			s.waitSay(want)
		}
		for _, want := range st.wantEvent {
			s.waitEvent(want)
		}
	}

	s.checkSilent(sc)
	s.checkNoAck(sc)
	s.checkSearches(sc)
	s.checkSignals(sc)
	s.checkTiming(sc)
	s.checkNoHedge(sc)
	if recs := s.gaps.records(); len(recs) != 0 {
		s.t.Fatalf("gaps were filed: %+v", recs)
	}
}

func (s *sim) waitPost(sub string) {
	s.t.Helper()
	s.h.eventually("post containing "+sub, func() bool {
		posts, _ := s.h.mt.got()
		for _, p := range posts {
			if strings.Contains(p, sub) {
				return true
			}
		}
		return false
	})
}

func (s *sim) waitSay(sub string) {
	s.t.Helper()
	s.h.eventually("say containing "+sub, func() bool {
		_, says := s.h.mt.got()
		for _, x := range says {
			if strings.Contains(x, sub) {
				return true
			}
		}
		return false
	})
}

func (s *sim) waitEvent(want simEventWant) {
	s.t.Helper()
	s.h.eventually(fmt.Sprintf("persona event %s containing %q", want.trigger, want.question), func() bool {
		for _, r := range s.replies() {
			if r.trigger == want.trigger && strings.Contains(r.rep.Question, want.question) {
				return true
			}
		}
		return false
	})
}

// checkSilent asserts no reply (of any kind) answered the listed lines, and
// that they spent no model call.
func (s *sim) checkSilent(sc simScenario) {
	s.t.Helper()
	for _, line := range sc.mustNotReply {
		for _, r := range s.replies() {
			if strings.Contains(r.rep.Question, line) {
				s.t.Fatalf("a %q reply (trigger %q) answered %q that should be ignored: %q",
					r.rep.Kind, r.trigger, line, r.rep.Text)
			}
		}
	}
	for _, line := range sc.noModelFor {
		low := strings.ToLower(line)
		for _, q := range s.llm.questions() {
			if strings.Contains(strings.ToLower(q), low) {
				s.t.Fatalf("a model call was spent on %q: prompt question %q", line, q)
			}
		}
	}
}

// checkNoAck asserts no acknowledgement was spoken for the listed lines.
func (s *sim) checkNoAck(sc simScenario) {
	s.t.Helper()
	for _, line := range sc.mustNotAck {
		for _, r := range s.replies() {
			if r.trigger == betty.TriggerAck && strings.Contains(r.rep.Question, line) {
				s.t.Fatalf("an acknowledgement was spoken for %q that must get none: %q", line, r.rep.Text)
			}
		}
	}
}

func (s *sim) checkSearches(sc simScenario) {
	s.t.Helper()
	for _, sub := range sc.wantSearches {
		if !s.ret.searched(sub) && !s.pub.searched(sub) {
			s.t.Fatalf("the retrievers never searched for %q; queries: %v %v", sub, s.ret.queries, s.pub.queries)
		}
	}
}

func (s *sim) checkSignals(sc simScenario) {
	s.t.Helper()
	for _, want := range sc.wantSignals {
		want := want
		testutil.Eventually(s.t, 5*time.Second, func() bool {
			for _, sig := range s.turns.signals() {
				if sig.Intent == want.intent && strings.Contains(sig.Question, strings.ToLower(want.question)) {
					return true
				}
			}
			return false
		}, "improve signal %s for %q; got %v", want.intent, want.question, s.turns.signals())
	}
}

func (s *sim) checkTiming(sc simScenario) {
	s.t.Helper()
	for _, want := range sc.wantTiming {
		want := want
		// The persona's own reply carries a stage timing with when it was
		// heard and the source class.
		s.h.eventually("timing on the reply to "+want.question, func() bool {
			for _, r := range s.replies() {
				if r.trigger != want.trigger || !strings.Contains(r.rep.Question, want.question) {
					continue
				}
				if r.rep.Timing != nil && !r.rep.Timing.HeardAt.IsZero() && r.rep.Timing.Source != "" {
					return true
				}
			}
			return false
		})
		// The live loop records its own copy with when the request was
		// received from the meeting, so the panel can show inbox time.
		s.h.eventually("live timing for "+want.question, func() bool {
			for _, pt := range s.h.state().PersonaTimings {
				if pt.Trigger == want.trigger && pt.ReceivedAt != nil && !pt.HeardAt.IsZero() {
					return true
				}
			}
			return false
		})
	}
}

func (s *sim) checkNoHedge(sc simScenario) {
	if !sc.forbidUnsureHedge {
		return
	}
	s.t.Helper()
	posts, says := s.h.mt.got()
	for _, line := range append(append([]string(nil), posts...), says...) {
		if strings.Contains(line, simUnsureText) {
			s.t.Fatalf("a casual reply was hedged: %q", line)
		}
	}
	for _, sig := range s.turns.signals() {
		if sig.Hedge {
			s.t.Fatalf("an improvement signal was marked hedged: %+v", sig)
		}
	}
}

// TestConversationScenarios runs every scripted multi-speaker scenario.
func TestConversationScenarios(t *testing.T) {
	for _, run := range simScenarios() {
		run := run
		t.Run(run.scenario.name, func(t *testing.T) {
			s := newSim(t, run.mutate)
			s.play(run.scenario)
		})
	}
}

// simRun pairs a scenario with optional settings overrides.
type simRun struct {
	mutate   func(*betty.Settings)
	scenario simScenario
}

// simScenarios is the registry: one entry per named case.
func simScenarios() []simRun {
	out := []simRun{
		{scenario: simScenario{
			name: "1 Person: greeting is silent, a named and an unnamed question are answered",
			steps: []simStep{
				{desc: "Ana alone becomes a 1:1", join: []string{"Ana"}, wantSays: []string{simModeEnter}},
				{desc: "a bare greeting", say: &simSay{who: "Ana", text: "hello"}},
				{desc: "a question addressed by name", say: &simSay{who: "Ana", text: "Betty, when does the release ship?"},
					wantPosts: []string{"The release ships Friday."},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "release ship"}}},
				{desc: "a question not addressed, answered directly in 1:1", say: &simSay{who: "Ana", text: "what is the deploy window?"},
					wantPosts: []string{"The deploy window is Thursday."},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "deploy window"}}},
			},
			mustNotReply: []string{"hello"},
			noModelFor:   []string{"hello"},
			wantTiming:   []simTimingWant{{trigger: betty.TriggerAddressed, question: "release ship"}},
		}},
		{scenario: simScenario{
			name: "1 Person: weather slot fill answers Carmel NY",
			steps: []simStep{
				{desc: "Ana alone", join: []string{"Ana"}, wantSays: []string{simModeEnter}},
				{desc: "weather question with no place", say: &simSay{who: "Ana", text: "Betty, what's the weather in..."},
					wantPosts: []string{"Which city or town do you mean?"}},
				{desc: "the place fills the slot", say: &simSay{who: "Ana", text: "Carmel, New York"},
					wantPosts: []string{"Carmel, New York"},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "weather in carmel new york"}}},
			},
			wantSearches: []string{"weather in carmel new york"},
		}},
		{scenario: simScenario{
			name: "1 Person: farewell gets one light goodbye and no model call",
			steps: []simStep{
				{desc: "Ana alone", join: []string{"Ana"}, wantSays: []string{simModeEnter}},
				{desc: "a spoken farewell", say: &simSay{who: "Ana", text: "bye-bye", spoken: true},
					wantSays:  []string{simGoodbye},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "bye-bye"}}},
				{desc: "a later question still works", say: &simSay{who: "Ana", text: "Betty, when does the release ship?"},
					wantPosts: []string{"The release ships Friday."}},
			},
			noModelFor: []string{"bye-bye"},
		}},
		{scenario: simScenario{
			name: "2 People: second joins, other-addressed lines are silent, her name still works",
			steps: []simStep{
				{desc: "Ana alone", join: []string{"Ana"}, wantSays: []string{simModeEnter}},
				{desc: "past the mode debounce, Bo joins", advance: 31 * time.Second, join: []string{"Ana", "Bo"},
					wantSays: []string{simModeLeave}},
				{desc: "unaddressed statement from Ana", say: &simSay{who: "Ana", text: "the deploy window is tight"}},
				{desc: "a statement addressed to Bo", say: &simSay{who: "Bo", text: "Ana, the release is Friday"}},
				{desc: "chit-chat between the two", say: &simSay{who: "Bo", text: "thanks"}},
				{desc: "a line addressed to Betty is answered", say: &simSay{who: "Ana", text: "Betty, when does the release ship?"},
					wantPosts: []string{"The release ships Friday."},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "release ship"}}},
			},
			mustNotReply: []string{"the deploy window is tight", "Ana, the release is Friday", "thanks"},
			noModelFor:   []string{"the deploy window is tight", "Ana, the release is Friday", "thanks"},
		}},
		{scenario: simScenario{
			name: "Mode command: forced one-on-one (voice) answers unnamed lines and ignores a count change",
			steps: []simStep{
				{desc: "three people, automatic group", join: []string{"Ana", "Bo", "Cyr"}},
				{desc: "Ana asks for one-on-one out loud", say: &simSay{who: "Ana", text: "Betty, go into one on one", spoken: true},
					wantSays: []string{simModeEnter}},
				{desc: "the roster changes but the manual mode holds", advance: 31 * time.Second, join: []string{"Ana", "Bo"}},
				{desc: "an unnamed question is still hers in the forced 1:1", say: &simSay{who: "Ana", text: "what is the deploy window?"},
					wantPosts: []string{"The deploy window is Thursday."},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "deploy window"}}},
			},
		}},
		{scenario: simScenario{
			name: "Mode command: forced group (chat) still requires her name",
			steps: []simStep{
				{desc: "Ana alone is an automatic 1:1", join: []string{"Ana"}, wantSays: []string{simModeEnter}},
				{desc: "Ana switches to group mode by chat", say: &simSay{who: "Ana", text: "back to group mode"},
					wantSays: []string{simModeLeave}},
				{desc: "an unnamed statement is not hers", say: &simSay{who: "Ana", text: "the deploy window is tight"}},
				{desc: "named, it is answered", say: &simSay{who: "Ana", text: "Betty, what is the deploy window?"},
					wantPosts: []string{"The deploy window is Thursday."},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "deploy window"}}},
			},
			mustNotReply: []string{"the deploy window is tight"},
			noModelFor:   []string{"the deploy window is tight"},
		}},
		{scenario: simScenario{
			name: "Mode command: reset returns to automatic participant detection",
			steps: []simStep{
				{desc: "Ana alone is an automatic 1:1", join: []string{"Ana"}, wantSays: []string{simModeEnter}},
				{desc: "force group by chat", say: &simSay{who: "Ana", text: "listen to the room"},
					wantSays: []string{simModeLeave}},
				{desc: "a count change alone does not switch back", advance: 31 * time.Second, join: []string{"Ana"}},
				{desc: "an unnamed statement is still not hers", say: &simSay{who: "Ana", text: "the deploy window is tight"}},
				{desc: "reset to automatic out loud", say: &simSay{who: "Ana", text: "go back to automatic mode", spoken: true},
					wantSays: []string{simModeAuto}},
				{desc: "automatic detection makes the single person a 1:1 again", say: &simSay{who: "Ana", text: "what is the deploy window?"},
					wantPosts: []string{"The deploy window is Thursday."},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "deploy window"}}},
			},
			mustNotReply: []string{"the deploy window is tight"},
			noModelFor:   []string{"the deploy window is tight"},
		}},
		{scenario: simScenario{
			name: "2 People: pause silences the room and her name resumes",
			steps: []simStep{
				{desc: "Ana alone", join: []string{"Ana"}, wantSays: []string{simModeEnter}},
				{desc: "Bo joins", advance: 31 * time.Second, join: []string{"Ana", "Bo"}, wantSays: []string{simModeLeave}},
				{desc: "pause command", say: &simSay{who: "Ana", text: "Betty, pause", spoken: true},
					wantSays: []string{simPausedAck}},
				{desc: "a question while paused is consumed", say: &simSay{who: "Bo", text: "is the deploy window Thursday?", spoken: true}},
				{desc: "her name resumes and the line is answered", say: &simSay{who: "Bo", text: "Betty, what is the deploy window?"},
					wantPosts: []string{"The deploy window is Thursday."},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "deploy window"}}},
			},
			mustNotReply: []string{"is the deploy window Thursday?"},
			noModelFor:   []string{"is the deploy window Thursday?"},
		}},
		{mutate: func(s *betty.Settings) { s.AnswerWait = 120 * time.Millisecond },
			scenario: simScenario{
				name: "3 People: interjection while answering queues and attributes both answers",
				// Both answers start held, so Bo's line lands while Betty is
				// still working on Ana's.
				gates: []string{"release ship", "deploy window"},
				steps: []simStep{
					{desc: "three people, no mode note", join: []string{"Ana", "Bo", "Cyr"}},
					{desc: "Ana asks and the model holds", say: &simSay{who: "Ana", text: "Betty, when does the release ship?"}},
					{desc: "Bo interjects", say: &simSay{who: "Bo", text: "Betty, what is the deploy window?"},
						wantPosts: []string{simQueueNote}},
					{desc: "release the held answers", release: "release ship"},
					{desc: "release the second answer", release: "deploy window",
						wantPosts: []string{"The release ships Friday.", "The deploy window is Thursday."},
						wantEvent: []simEventWant{
							{trigger: betty.TriggerAddressed, question: "release ship"},
							{trigger: betty.TriggerAddressed, question: "deploy window"},
						}},
				},
				// Neither line was addressed to anyone else; no small talk here.
			}},
		{scenario: simScenario{
			// testing-betty conference-cadence battery, 2026-12-05: Dana and
			// Bo ask a second apart, then Dana follows up without her name
			// ("And what is the weather in Albany tomorrow?"), which the
			// transcript shows was dropped with no ack and no answer.
			name: "3 People: rapid conference talk - two speakers and an un-named follow-up are all answered",
			steps: []simStep{
				{desc: "three people", join: []string{"Ana", "Bo", "Cyr"}},
				{desc: "Ana asks and is answered", say: &simSay{who: "Ana", text: "Betty, when does the release ship?", spoken: true},
					wantSays:  []string{"The release ships Friday."},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "release ship"}}},
				{desc: "Bo asks a second question a second later", advance: time.Second,
					say:       &simSay{who: "Bo", text: "Betty, what is the deploy window?", spoken: true},
					wantSays:  []string{"The deploy window is Thursday."},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "deploy window"}}},
				{desc: "Ana follows up without her name two seconds later", advance: 2 * time.Second,
					say:       &simSay{who: "Ana", text: "And what is the weather in Albany tomorrow?", spoken: true},
					wantSays:  []string{"Albany"},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "weather in Albany"}}},
			},
		}},
		{scenario: simScenario{
			// hivecommons/hive#21619, realistic correction battery (mtg-adeb7fb30d7b,
			// 2026-12-05 07:34-07:35 UTC): Alex's replies to Dana's corrections
			// ("Albany, New York?", "The console repo?", "And which repo are we
			// talking about?") are the other half of a human-to-human exchange.
			// The rapid-followup rule captured them as hers; they must be silent.
			name: "3 People: correction chain - human-to-human replies are silent",
			steps: []simStep{
				{desc: "three people", join: []string{"Dana", "Alex", "Sam"}},
				{desc: "Dana asks Betty and is answered", say: &simSay{who: "Dana", text: "Betty, when does the release ship?", spoken: true},
					wantSays:  []string{"The release ships Friday."},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "release ship"}}},
				{desc: "Dana corrects Alex about the place", advance: 2 * time.Second,
					say: &simSay{who: "Dana", text: "Alex, the sync is in Albany, New York.", spoken: true}},
				{desc: "Alex answers Dana with a short place", say: &simSay{who: "Alex", text: "Albany, New York?", spoken: true}},
				{desc: "Dana corrects the place", say: &simSay{who: "Dana", text: "Albany, California, the one near Berkeley.", spoken: true}},
				{desc: "Alex asks Dana a continuation-shaped question", say: &simSay{who: "Alex", text: "And which repo are we talking about?", spoken: true}},
				{desc: "Dana answers with the repo", say: &simSay{who: "Dana", text: "The quorum repo, the meeting notes live there.", spoken: true}},
				{desc: "Alex asks about the other repo", say: &simSay{who: "Alex", text: "The console repo?", spoken: true}},
				{desc: "Alex asks a continuation-shaped follow-up", say: &simSay{who: "Alex", text: "And is it the console repo?", spoken: true}},
				{desc: "a real request keeps the transcript moving", say: &simSay{who: "Dana", text: "Betty, what is the deploy window?"},
					wantPosts: []string{"The deploy window is Thursday."},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "deploy window"}}},
			},
			mustNotReply: []string{"Albany, New York?", "And which repo are we talking about?", "The console repo?", "And is it the console repo?"},
			noModelFor:   []string{"Albany, New York?", "And which repo are we talking about?", "The console repo?", "And is it the console repo?"},
		}},
		{scenario: simScenario{
			// hivecommons/hive#21561 legit follow-ups must survive #21619: the
			// same speaker may continue the exchange, even with a human aside
			// in between.
			name: "3 People: legitimate follow-ups from the asker are still answered",
			steps: []simStep{
				{desc: "three people", join: []string{"Dana", "Alex", "Sam"}},
				{desc: "Dana asks the weather", say: &simSay{who: "Dana", text: "Betty, what is the weather in Albany today?", spoken: true},
					wantSays: []string{"Albany"}},
				{desc: "the same speaker follows up about tomorrow", advance: 3 * time.Second,
					say:       &simSay{who: "Dana", text: "And what is the weather in Albany tomorrow?", spoken: true},
					wantSays:  []string{"Albany"},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "weather in Albany"}}},
				{desc: "a human aside happens", advance: 3 * time.Second,
					say: &simSay{who: "Sam", text: "the deploy window is tight", spoken: true}},
				{desc: "Dana asks the distance by name", say: &simSay{who: "Dana", text: "Betty, how far is Boston from Denver?", spoken: true},
					wantSays: []string{"miles"}},
				{desc: "the same speaker follows up with driving time", advance: 3 * time.Second,
					say:       &simSay{who: "Dana", text: "Yeah, and how long by car.", spoken: true},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "driving time"}}},
			},
			mustNotReply: []string{"the deploy window is tight"},
			noModelFor:   []string{"the deploy window is tight"},
			wantSearches: []string{"driving time"},
		}},
		{scenario: simScenario{
			// testing-betty conference battery: "Okay Betty, we're good,
			// bye." got a research ack ("Let me see.") and then the goodbye.
			name: "3 People: a group farewell gets the fixed goodbye with no ack",
			steps: []simStep{
				{desc: "three people", join: []string{"Ana", "Bo", "Cyr"}},
				{desc: "a mid-sentence vocative statement is answered, not dropped", say: &simSay{who: "Ana", text: "Right, Betty, it's Albany, California. Not New York.", spoken: true},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "Albany"}}},
				{desc: "a farewell in the group", say: &simSay{who: "Ana", text: "Okay Betty, we're good, bye.", spoken: true},
					wantSays:  []string{simGoodbye},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "we're good"}}},
			},
			mustNotAck: []string{"we're good"},
			noModelFor: []string{"we're good"},
		}},
		{scenario: simScenario{
			name: "3 People: a question to the room is answered by her, a question to her by name is answered as addressed",
			steps: []simStep{
				{desc: "three people", join: []string{"Ana", "Bo", "Cyr"}},
				{desc: "a question to Betty by name", say: &simSay{who: "Ana", text: "Betty, when does the release ship?"},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "release ship"}}},
				{desc: "a question to the room", say: &simSay{who: "Cyr", text: "who owns the deploy pipeline?"},
					wantPosts: []string{"The platform team owns the deploy pipeline."},
					wantEvent: []simEventWant{{trigger: betty.TriggerQuestion, question: "deploy pipeline"}}},
			},
			wantTiming: []simTimingWant{{trigger: betty.TriggerQuestion, question: "deploy pipeline"}},
		}},
		{scenario: simScenario{
			name: "3 People: a sound-alike participant name is not mistaken for Betty",
			steps: []simStep{
				{desc: "three people including Eddie Vance", join: []string{"Ana", "Bo", "Eddie Vance"}},
				{desc: "Eddie is heard, so he is a participant", say: &simSay{who: "Eddie Vance", text: "hi all"}},
				{desc: "a request to Eddie, not to Betty", say: &simSay{who: "Ana", text: "Eddie, please share your screen", spoken: true}},
				{desc: "a line for Betty is still answered", say: &simSay{who: "Ana", text: "Betty, when does the release ship?"},
					wantPosts: []string{"The release ships Friday."}},
			},
			mustNotReply: []string{"hi all", "Eddie, please share your screen"},
			noModelFor:   []string{"hi all", "Eddie, please share your screen"},
		}},
		{scenario: simScenario{
			name: "Regression: no gap is filed for small talk or an unaddressed line",
			steps: []simStep{
				{desc: "two people", join: []string{"Ana", "Bo"}},
				{desc: "an acknowledgement", say: &simSay{who: "Ana", text: "thanks", spoken: true}},
				{desc: "a greeting-question", say: &simSay{who: "Bo", text: "how are you?"}},
				{desc: "a statement addressed to Ana", say: &simSay{who: "Ana", text: "Ana, the build is green"}},
				{desc: "a real request keeps the transcript moving", say: &simSay{who: "Ana", text: "Betty, when does the release ship?"},
					wantPosts: []string{"The release ships Friday."}},
			},
			mustNotReply: []string{"thanks", "how are you?", "Ana, the build is green"},
			noModelFor:   []string{"thanks", "how are you?", "Ana, the build is green"},
		}},
		{scenario: simScenario{
			name: "Regression: improve signals label question, action and chat turns",
			steps: []simStep{
				{desc: "two people", join: []string{"Ana", "Bo"}},
				{desc: "a question", say: &simSay{who: "Ana", text: "Betty, when does the release ship?"},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "release ship"}}},
				{desc: "an action request", say: &simSay{who: "Ana", text: "Betty, open an issue about the lobby timeout"},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "lobby timeout"}}},
				{desc: "chat", say: &simSay{who: "Ana", text: "Betty, the build is green"},
					wantEvent: []simEventWant{{trigger: betty.TriggerAddressed, question: "build is green"}}},
			},
			wantSignals: []simSignalWant{
				{intent: improve.IntentQuestion, question: "release ship"},
				{intent: improve.IntentAction, question: "lobby timeout"},
				{intent: improve.IntentChat, question: "build is green"},
			},
			forbidUnsureHedge: true,
		}},
	}
	return append(out, simChitChatScenarios()...)
}

// simChitChatScenarios is the chit-chat matrix: the same pleasantries in a 1:1
// and in a group. In both they get no ack, no research answer and no gap. An
// addressed farewell gets the one fixed goodbye, never an ack; an un-addressed
// one in a group is silent (the named group farewell has its own scenario).
func simChitChatScenarios() []simRun {
	phrases := []struct {
		text    string
		goodbye bool
	}{
		{"thanks", false},
		{"sorry", false},
		{"bye-bye", true},
		{"hello", false},
		{"how are you?", false},
	}
	var out []simRun
	for _, ph := range phrases {
		ph := ph
		for _, people := range []int{1, 2} {
			people := people
			steps := []simStep{{desc: fmt.Sprintf("%d people", people), join: simRoster(people)}}
			if people == 1 {
				steps[0].wantSays = []string{simModeEnter}
			}
			steps = append(steps,
				simStep{desc: "the pleasantry", say: &simSay{who: "Ana", text: ph.text, spoken: true}},
				simStep{desc: "a real request keeps the transcript moving", say: &simSay{who: "Ana", text: "Betty, when does the release ship?"},
					wantPosts: []string{"The release ships Friday."}},
			)
			if ph.goodbye && people == 1 {
				// The farewell itself is the observable reply to assert.
				steps[1].wantSays = []string{simGoodbye}
				steps[1].wantEvent = []simEventWant{{trigger: betty.TriggerAddressed, question: ph.text}}
			}
			sc := simScenario{
				name:              fmt.Sprintf("%d Person chit-chat: %q is not a request", people, ph.text),
				steps:             steps,
				noModelFor:        []string{ph.text},
				forbidUnsureHedge: true,
			}
			if !(ph.goodbye && people == 1) {
				sc.mustNotReply = []string{ph.text}
			}
			out = append(out, simRun{scenario: sc})
		}
	}
	return out
}

func simRoster(people int) []string {
	switch people {
	case 1:
		return []string{"Ana"}
	default:
		return []string{"Ana", "Bo"}
	}
}
