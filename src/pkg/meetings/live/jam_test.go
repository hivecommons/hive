package live

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/meetings"
	"github.com/hivecommons/hive/pkg/meetings/betty"
)

// jam_test.go covers the meeting's half of the jam relay: the tail that
// follows the session's pluk log, the turn it relays (summary spoken, full
// output in chat), the lines it routes back into the session, and the stop
// phrase that ends the relay while the session stays.

// fakeJamRelay records the lines routed into the shared session.
type fakeJamRelay struct {
	mu     sync.Mutex
	sent   []string
	by     []string
	failOn string
}

func (f *fakeJamRelay) SendJamInput(_ context.Context, sessionID, by, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failOn != "" && strings.Contains(text, f.failOn) {
		return context.DeadlineExceeded
	}
	_ = sessionID
	f.sent = append(f.sent, text)
	f.by = append(f.by, by)
	return nil
}

func (f *fakeJamRelay) lines() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

// jamHarness is a live meeting with the jam relay on and fast tail pacing.
func jamHarness(t *testing.T, mutate func(*Options)) *harness {
	t.Helper()
	h := newHarness(t, Policy{ChatPostsPerMinute: 60}, func(o *Options) {
		o.Jam = &fakeJamRelay{}
		o.JamPoll, o.JamLogWait = 5*time.Millisecond, 5*time.Second
		if mutate != nil {
			mutate(o)
		}
	})
	h.live()
	return h
}

func (h *harness) jamRelay() *fakeJamRelay {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	if j, ok := h.r.opts.Jam.(*fakeJamRelay); ok {
		return j
	}
	return &fakeJamRelay{}
}

// writeJamLog appends pluk events to a fresh log file and returns its path.
func writeJamLog(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hive-sess-jam1.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func jamLogPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "hive-sess-jam1.jsonl")
}

func plukRaw(line string) string {
	return `{"type":"raw_output","session":"hive-sess-jam1","data":{"line":` + jsonString(line) + `}}`
}

// plukWorkingEvent / plukIdleEvent are the JSONL lines of pluk's turn
// boundaries; the state values they carry are the package's own constants.
const plukWorkingEvent = `{"type":"state_change","data":{"state":"` + plukWorking + `"}}`
const plukIdleEvent = `{"type":"state_change","data":{"state":"` + plukIdle + `"}}`

// jsonString is a minimal JSON string encoder for the fake events.
func jsonString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func startJam(h *harness, logPath string) {
	h.r.StartJam(h.m.ID, JamInfo{SessionID: "jam1", Name: "onboarding-flow", Topic: "Onboarding flow",
		LogPath: logPath, Vendor: "claude", URL: "https://hive.example.org/#session"})
}

const jamTurnText = "The onboarding spec has three sections, covering the lobby timeout, the first-run tour and the session handover. Which sections should stay in the first draft?"

// appendJamLog appends one line to the log, as pluk's pipe-pane does.
func appendJamLog(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestJamTailRelaysATurnToChat(t *testing.T) {
	h := jamHarness(t, nil)
	path := jamLogPath(t)
	startJam(h, path)

	appendJamLog(t, path, plukWorkingEvent)
	appendJamLog(t, path, plukRaw("✻ Working…"))
	appendJamLog(t, path, plukRaw(jamTurnText))
	appendJamLog(t, path, plukIdleEvent)

	h.eventually("the jam turn in chat", func() bool {
		posts, _ := h.mt.got()
		for _, p := range posts {
			if strings.Contains(p, "lobby timeout") {
				return true
			}
		}
		return false
	})
	// The animation frame never reaches the meeting.
	posts, _ := h.mt.got()
	for _, p := range posts {
		if strings.Contains(p, "Working…") {
			t.Fatalf("an animation frame was relayed: %q", p)
		}
	}
	st := h.state()
	if st.SpekJam == nil || st.SpekJam.Turns != 1 || st.SpekJam.Offset == 0 {
		t.Fatalf("jam state after the turn is %+v", st.SpekJam)
	}
}

// TestJamTailIgnoresIdleBeforeWorking: a session sitting at its prompt is
// not a turn; the pane text from before the CLI works is not part of the
// first turn either.
func TestJamTailIgnoresIdleBeforeWorking(t *testing.T) {
	h := jamHarness(t, nil)
	path := writeJamLog(t, plukIdleEvent, plukRaw("›"), plukIdleEvent)
	startJam(h, path)

	appendJamLog(t, path, plukWorkingEvent)
	appendJamLog(t, path, plukRaw(jamTurnText))
	appendJamLog(t, path, plukIdleEvent)
	h.eventually("the jam turn in chat", func() bool {
		posts, _ := h.mt.got()
		for _, p := range posts {
			if strings.Contains(p, "lobby timeout") {
				return true
			}
		}
		return false
	})
	posts, _ := h.mt.got()
	for _, p := range posts {
		if strings.Contains(p, "›") {
			t.Fatalf("pane text from before the CLI worked was relayed: %q", p)
		}
	}
	if st := h.state(); st.SpekJam == nil || st.SpekJam.Turns != 1 {
		t.Fatalf("the idle prompt counted as a turn: %+v", st.SpekJam)
	}
}

// TestJamRelaysAnswersBackIntoTheSession: after a relayed turn, plain
// speech within the answer window goes into the session, and so does a line
// addressed to the persona; a request for something else stays the
// persona's.
func TestJamRelaysAnswersBackIntoTheSession(t *testing.T) {
	h := jamHarness(t, func(o *Options) {
		resolved := config.MeetingsPersonaConfig{}.Resolve()
		s := betty.SettingsFrom(resolved)
		s.AnswerWait, s.MinGap, s.AckDelay = 0, 0, 0
		o.Persona = func(meetings.Meeting) *betty.Engine {
			return betty.New(s, betty.Deps{})
		}
		o.IsLeave = meetings.NewLeaveMatcher(resolved.LeavePhrases).Match
	})
	path := jamLogPath(t)
	startJam(h, path)
	appendJamLog(t, path, plukWorkingEvent)
	appendJamLog(t, path, plukRaw(jamTurnText))
	appendJamLog(t, path, plukIdleEvent)
	h.eventually("the jam turn in chat", func() bool {
		posts, _ := h.mt.got()
		return len(posts) > 0
	})

	// Plain speech in the window answers the session's question.
	h.line(meetings.EventSegment, "Ana", "keep the lobby timeout and the tour", true)
	h.eventually("the answer in the session", func() bool {
		return len(h.jamRelay().lines()) == 1
	})

	// A line addressed to her goes in as well.
	h.line(meetings.EventSegment, "Bo", "betty tell spek to drop the handover section", true)
	h.eventually("the addressed line in the session", func() bool {
		return len(h.jamRelay().lines()) == 2
	})
}

// TestJamStopPhraseEndsTheRelayAndKeepsTheSession: "stop" from the room
// ends the relay with a line about the dashboard; the session state stays.
func TestJamStopPhraseEndsTheRelayAndKeepsTheSession(t *testing.T) {
	h := jamHarness(t, nil)
	path := jamLogPath(t)
	startJam(h, path)
	appendJamLog(t, path, plukWorkingEvent)
	appendJamLog(t, path, plukRaw(jamTurnText))
	appendJamLog(t, path, plukIdleEvent)
	h.eventually("the jam turn in chat", func() bool {
		posts, _ := h.mt.got()
		return len(posts) > 0
	})

	h.line(meetings.EventSegment, "Ana", "stop", true)
	h.eventually("the relay to end", func() bool {
		st := h.state()
		return st.SpekJam != nil && st.SpekJam.Ended
	})
	// The relay is marked ended before Betty speaks, so the post lags it.
	h.eventually("the room to be told the session stays in the dashboard", func() bool {
		posts, _ := h.mt.got()
		for _, p := range posts {
			if strings.Contains(p, "stays in the dashboard") {
				return true
			}
		}
		return false
	})
	// A later line is not routed anywhere: the relay is over. The line
	// reaching the loop is observable (the spek child's stdin), and the
	// relay decides before it, so the count is settled once it is there.
	h.line(meetings.EventSegment, "Ana", "one more thing about the lobby", true)
	h.eventually("the line to reach the loop", func() bool {
		return h.spek.has("one more thing")
	})
	if n := len(h.jamRelay().lines()); n != 0 {
		t.Fatalf("a line was routed after the relay ended: %d", n)
	}
}

// TestStartJamWithoutALiveMeetingPersistsTheState: the jam session is
// residual; an approval after the meeting still records it.
func TestStartJamWithoutALiveMeetingPersistsTheState(t *testing.T) {
	h := newHarness(t, Policy{}, func(o *Options) { o.Jam = &fakeJamRelay{} })
	// No h.live(): the meeting has no running session.
	if h.r.StartJam(h.m.ID, JamInfo{SessionID: "jam9", Name: "late", Topic: "Late idea", LogPath: "/tmp/x.jsonl"}) {
		t.Fatalf("StartJam reported a live session for a meeting without one")
	}
	st, err := h.r.State(h.m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if st.SpekJam == nil || st.SpekJam.SessionID != "jam9" || st.SpekJam.Topic != "Late idea" {
		t.Fatalf("the jam session was not persisted: %+v", st.SpekJam)
	}
}

// TestJamTailGivesUpWithoutALog: a missing log (pluk never attached, or the
// session died with the container) ends the tail with the reason, without
// touching the session state.
func TestJamTailGivesUpWithoutALog(t *testing.T) {
	h := jamHarness(t, func(o *Options) { o.JamLogWait = 50 * time.Millisecond })
	s, ok := h.r.session(h.m.ID)
	if !ok {
		t.Fatal("no live session")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	jam := &JamState{SessionID: "jam1", LogPath: filepath.Join(t.TempDir(), "never.jsonl")}
	if err := s.tailJamLog(ctx, make(chan struct{}), jam); err == nil || !strings.Contains(err.Error(), "never appeared") {
		t.Fatalf("tailJamLog without a log = %v, want the never-appeared error", err)
	}
}

func TestCleanJamTurnStripsEscapes(t *testing.T) {
	got := cleanJamTurn([]string{"\x1b[1m\x1b[32m✻ Working…\x1b[0m", "", "\x1b[2K\rDrafted the spec.", "✻"})
	if got != "Drafted the spec." {
		t.Fatalf("cleanJamTurn = %q", got)
	}
}
