package live

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/meetings"
	"github.com/hivecommons/hive/pkg/meetings/betty"
)

// Deep dive follow-through (hivecommons/hive#18590 findings 5 and 6): once
// Betty says she will dig in, she always closes the loop in the channel she
// was asked in: the answer, a progress note when it runs long, or why she
// could not.

// reasonErr is a dispatch error carrying a sayable reason, like
// research.ErrNoAgents.
type reasonErr struct{ reason string }

func (e reasonErr) Error() string  { return "research pool: " + e.reason }
func (e reasonErr) Reason() string { return e.reason }

// digLLM never knows the answer, so an addressed question becomes a deep
// dive; it restyles a finished one as "Update: <summary>".
var digLLM = funcLLM{fn: func(_ context.Context, prompt string) (string, error) {
	if strings.Contains(prompt, "The research is done") {
		return "Update: cert-manager renews it nightly.", nil
	}
	return `{"answer":"Not sure.","confidence":0.3,"needs_research":true}`, nil
}}

// deepDiveHarness is bettyHarness with deep dives on and the follow-through
// timings set.
func deepDiveHarness(t *testing.T, m meetings.Meeting, progress, timeout time.Duration, mut ...func(*Options)) *harness {
	t.Helper()
	resolved := config.MeetingsPersonaConfig{}.Resolve()
	s := betty.SettingsFrom(resolved)
	s.AckDelay = 0
	s.AnswerWait, s.MinGap = personaWait, 0
	drops := &dropLog{m: map[string]int{}}
	h := newHarness(t, Policy{ChatPostsPerMinute: 20, VoiceOnAddress: true}, func(o *Options) {
		o.Persona = func(meetings.Meeting) *betty.Engine {
			return betty.New(s, betty.Deps{LLM: digLLM, Retrievers: []betty.Retriever{hitRetriever{}}, OnDrop: drops.add, CanResearch: true})
		}
		o.IsLeave = meetings.NewLeaveMatcher(resolved.LeavePhrases).Match
		o.ResearchProgressAfter, o.ResearchTimeout, o.ResearchCheckEvery = progress, timeout, 10*time.Millisecond
		// Fast enough for the tests to see the dots move; production is
		// DefaultProgressEditEvery (2 s).
		o.ProgressEditEvery, o.ProgressMaxDuration = 15*time.Millisecond, 10*time.Second
		for _, f := range mut {
			f(o)
		}
	})
	h.drops = drops
	h.m.Platform, h.m.VoiceEnabled = m.Platform, m.VoiceEnabled
	h.mt.m[h.m.ID] = h.m
	return h
}

func (h *harness) said(sub string) func() bool {
	return func() bool {
		_, says := h.mt.got()
		for _, x := range says {
			if strings.Contains(x, sub) {
				return true
			}
		}
		return false
	}
}

func TestDeepDiveDispatchFailureIsSaidInChat(t *testing.T) {
	h := deepDiveHarness(t, meetings.Meeting{Platform: meetings.PlatformGoogleMeet}, time.Hour, time.Hour)
	h.res.err = reasonErr{reason: "no research agent is available on this hive"}
	h.live()
	h.line(meetings.EventChat, "Bo", "Betty, how does the cert rotation work?", false)
	// The dive could not start, so there is no "Looking." line to animate:
	// the failure notice is the answer.
	h.eventually("failure said", h.posted("I couldn't look that up: no research agent is available on this hive."))
	it := h.state().Research[0]
	if it.Status != ResearchFailed || !it.Posted {
		t.Fatalf("item %+v", it)
	}
	if n := h.countPosts("I couldn't look that up"); n != 1 {
		t.Fatalf("exactly one failure notice, got %d", n)
	}
	if _, says := h.mt.got(); len(says) != 0 {
		t.Fatalf("a typed question is answered in chat only: %q", says)
	}
}

func TestDeepDiveFailureIsSpokenWhenAskedByVoice(t *testing.T) {
	h := deepDiveHarness(t, meetings.Meeting{Platform: meetings.PlatformGoogleMeet, VoiceEnabled: true}, time.Hour, time.Hour)
	h.res.err = errors.New("queue full")
	h.live()
	h.line(meetings.EventSegment, "Bo", "Betty, how does the cert rotation work?", true)
	// No long "I'll dig into that" sentence is said: the failure notice is
	// the answer, and it is spoken.
	h.eventually("failure spoken", h.said("I couldn't look that up: the research could not be started."))
	if _, says := h.mt.got(); func() bool {
		for _, x := range says {
			if strings.Contains(x, "dig into") || strings.Contains(x, "report back") {
				return true
			}
		}
		return false
	}() {
		t.Fatal("no long dig-in sentence may be spoken")
	}
	if !h.state().Research[0].Voice {
		t.Fatal("a spoken deep dive is marked voice")
	}
	if h.countPosts("I couldn't look that up") != 0 {
		t.Fatal("a spoken failure is not also posted")
	}
}

func TestDeepDiveAgentErrorIsSaid(t *testing.T) {
	h := deepDiveHarness(t, meetings.Meeting{Platform: meetings.PlatformGoogleMeet}, time.Hour, time.Hour)
	h.live()
	h.line(meetings.EventChat, "Bo", "Betty, how does the cert rotation work?", false)
	h.eventually("dispatched", func() bool { r := h.state().Research; return len(r) == 1 && r[0].KickID != "" })
	h.r.DeliverResearch(ResearchSignal{KickID: h.state().Research[0].KickID, Kind: SignalError, Text: "the docs site is down"})
	h.eventually("error said", h.posted("I couldn't look that up: the docs site is down."))
}

func TestDeepDiveProgressNoteThenTimeout(t *testing.T) {
	const progress, timeout = 100 * time.Millisecond, 400 * time.Millisecond
	h := deepDiveHarness(t, meetings.Meeting{Platform: meetings.PlatformGoogleMeet}, progress, timeout)
	h.live()
	h.line(meetings.EventChat, "Bo", "Betty, how does the cert rotation work?", false)
	h.eventually("dispatched", func() bool { r := h.state().Research; return len(r) == 1 && r[0].KickID != "" })
	h.eventually("progress indicator", h.posted("Looking."))
	h.eventually("timeout said", h.posted("I couldn't look that up: it took too long."))
	it := h.state().Research[0]
	if it.Status != ResearchFailed || !it.ProgressSent {
		t.Fatalf("item %+v", it)
	}
	// A chat question gets the live indicator, not a second "Still
	// looking." line; the indicator stops and is left as "Done.".
	if n := h.countPosts("Still looking"); n != 0 {
		t.Fatalf("chat progress is the live line, got %d still-looking posts", n)
	}
	h.eventually("indicator left done", h.edited("Done."))
	n := len(h.mt.edited())
	// Not time.Sleep (the repo's sleep ratchet): the animation must not
	// keep editing after the timeout.
	select {
	case <-time.After(80 * time.Millisecond):
	}
	if after := len(h.mt.edited()); after != n {
		t.Fatalf("animation still editing after the timeout: %d -> %d", n, after)
	}
	// A late answer after the give-up is not routed: the loop is closed.
	if h.r.DeliverResearch(ResearchSignal{KickID: it.KickID, Kind: SignalComplete, Text: "late"}) {
		t.Fatal("a timed-out deep dive is unregistered")
	}
}

func TestSpokenDeepDiveFollowsUpByVoice(t *testing.T) {
	h := deepDiveHarness(t, meetings.Meeting{Platform: meetings.PlatformGoogleMeet, VoiceEnabled: true}, time.Hour, time.Hour)
	h.live()
	h.line(meetings.EventSegment, "Bo", "Betty, how does the cert rotation work?", true)
	h.eventually("dispatched", func() bool { r := h.state().Research; return len(r) == 1 && r[0].KickID != "" })
	h.r.DeliverResearch(ResearchSignal{KickID: h.state().Research[0].KickID, Kind: SignalComplete, Text: "cert-manager renews it every night."})
	h.eventually("follow up spoken", h.said("Update: cert-manager renews it nightly."))
	if h.countPosts("Update:") != 0 {
		t.Fatal("a spoken question's follow-up is spoken, not posted")
	}
	// Its live chat line stops and is left as "Done." (the answer was
	// spoken, so nothing replaces it in chat).
	h.eventually("indicator left done", h.edited("Done."))
}

// The live chat indicator (operator request): one "Looking." line whose
// dots advance on the interval, then the answer replaces it; no second
// chat line.
func TestDeepDiveProgressDotsThenAnswerReplacesLine(t *testing.T) {
	h := deepDiveHarness(t, meetings.Meeting{Platform: meetings.PlatformGoogleMeet}, time.Hour, time.Hour)
	h.live()
	h.line(meetings.EventChat, "Bo", "Betty, how does the cert rotation work?", false)
	h.eventually("indicator posted", h.posted("Looking."))
	h.eventually("dots advance", h.edited("Looking.."))
	if n := h.countPosts("Looking."); n != 1 {
		t.Fatalf("one progress line, got %d posts", n)
	}
	it := h.state().Research[0]
	h.r.DeliverResearch(ResearchSignal{KickID: it.KickID, Kind: SignalComplete, Text: "cert-manager renews it every night."})
	h.eventually("answer replaces the line", h.edited("Update: cert-manager renews it nightly."))
	if n := h.countPosts("Update:"); n != 0 {
		t.Fatalf("the answer edits the line, it is not posted again: %d", n)
	}
	if _, says := h.mt.got(); len(says) != 0 {
		t.Fatalf("a chat question stays in chat: %q", says)
	}
}

// A platform without message ids (Vexa) keeps the static line: no edits,
// and the answer still reaches the meeting.
func TestDeepDiveProgressStaticWithoutMessageIDs(t *testing.T) {
	h := deepDiveHarness(t, meetings.Meeting{Platform: meetings.PlatformGoogleMeet}, time.Hour, time.Hour)
	h.mt.noID = true
	h.live()
	h.line(meetings.EventChat, "Bo", "Betty, how does the cert rotation work?", false)
	h.eventually("indicator posted", h.posted("Looking."))
	if n := len(h.mt.edited()); n != 0 {
		t.Fatalf("no edits without a message id, got %d", n)
	}
	it := h.state().Research[0]
	h.r.DeliverResearch(ResearchSignal{KickID: it.KickID, Kind: SignalComplete, Text: "cert-manager renews it every night."})
	h.eventually("answer posted", h.posted("Update: cert-manager renews it nightly."))
}

// An edit failure leaves the static line and stops the animation, and the
// answer still posts.
func TestDeepDiveProgressEditFailureFallsBack(t *testing.T) {
	h := deepDiveHarness(t, meetings.Meeting{Platform: meetings.PlatformGoogleMeet}, time.Hour, time.Hour)
	h.mt.editErr = errors.New("no edit permission")
	h.live()
	h.line(meetings.EventChat, "Bo", "Betty, how does the cert rotation work?", false)
	h.eventually("indicator posted", h.posted("Looking."))
	it := h.state().Research[0]
	h.r.DeliverResearch(ResearchSignal{KickID: it.KickID, Kind: SignalComplete, Text: "cert-manager renews it every night."})
	// The replace edit fails, so the answer is posted as its own line.
	h.eventually("answer posted", h.posted("Update: cert-manager renews it nightly."))
}

func TestSpekResearchFailureStaysOnThePanel(t *testing.T) {
	h := deepDiveHarness(t, meetings.Meeting{Platform: meetings.PlatformGoogleMeet}, time.Hour, time.Hour)
	h.res.err = errors.New("boom")
	h.live()
	h.spek.intent(`{"type":"research","rid":"r1","query":"what is vexa"}`)
	h.eventually("failed", func() bool { r := h.state().Research; return len(r) == 1 && r[0].Status == ResearchFailed })
	if h.countPosts("I couldn't look that up") != 0 {
		t.Fatal("Spek's research failures are not announced by the persona")
	}
}

func TestResearchFailReason(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{reasonErr{reason: "no agent"}, "no agent"},
		{context.DeadlineExceeded, "the research agents did not answer in time"},
		{errors.New("x"), "the research could not be started"},
	} {
		if got := researchFailReason(c.err); got != c.want {
			t.Errorf("researchFailReason(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}
