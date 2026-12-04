package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/meetings"
	"github.com/hivecommons/hive/pkg/meetings/betty"
)

// The Betty ↔ Spek jam relay. An approved Spek draft runs as a SHARED
// session in the dashboard (the "jam session", created server-side by the
// hive) instead of a headless agent: the room watches it live, and this file
// is the meeting's half of the relay. The session goroutine follows the
// session's pluk log; each time the session's CLI finishes a turn
// (state_change → idle) Betty speaks a one-to-three-sentence summary while
// the full output goes to the meeting chat, and lines addressed to her (or
// answering the session's last question, within jamAnswerWindow) are
// relayed back into the session through the same idle-gated queued-Send path
// a person's dashboard Send uses. The session is residual: when the meeting
// ends, or the room says the design is done, nothing is removed — the
// dashboard keeps the session and its lifecycle owns it from there.

// TriggerJam is the trigger of a jam relay line; SourceJam its source.
const (
	TriggerJam = "spek_jam"
	SourceJam  = "spek-jam"
)

// JamRelay delivers a line of meeting speech into a shared design session
// (the dashboard's SendJamInput). Implemented outside this package so live
// never imports the dashboard.
type JamRelay interface {
	SendJamInput(ctx context.Context, sessionID, by, text string) error
}

// jamRelayHolder holds the relay; it is set after the runner is built (the
// dashboard server exists by then), the way the actions hook is.
type jamRelayHolder struct {
	mu sync.Mutex
	r  JamRelay
}

// SetJamRelay installs the relay (nil leaves opts.Jam as it was).
func (r *Runner) SetJamRelay(j JamRelay) {
	r.jamRelay.mu.Lock()
	defer r.jamRelay.mu.Unlock()
	r.jamRelay.r = j
}

// jamRelay is the effective relay: the one SetJamRelay installed, else the
// one the runner was built with.
func (r *Runner) jamRelayOf() JamRelay {
	r.jamRelay.mu.Lock()
	defer r.jamRelay.mu.Unlock()
	if r.jamRelay.r != nil {
		return r.jamRelay.r
	}
	return r.opts.Jam
}

// JamInfo is a meeting's shared design session as its starter reports it.
type JamInfo struct {
	SessionID string
	Name      string
	// Topic is the design topic (the draft's title).
	Topic string
	// URL deep-links the dashboard to the session.
	URL string
	// LogPath is the session's pluk JSONL log.
	LogPath string
	// Vendor is the CLI the session runs.
	Vendor string
}

// JamState is the meeting's shared design session as the live state keeps
// it (State.SpekJam): residual, so it survives the meeting and a restart.
type JamState struct {
	SessionID string `json:"session_id"`
	Name      string `json:"name,omitempty"`
	Topic     string `json:"topic,omitempty"`
	URL       string `json:"url,omitempty"`
	LogPath   string `json:"log_path,omitempty"`
	Vendor    string `json:"vendor,omitempty"`
	// Offset is where the tail has read the session's pluk log to.
	Offset int64 `json:"offset,omitempty"`
	// Turns is how many turns have been relayed.
	Turns int `json:"turns,omitempty"`
	// Ended is set when the room said the design is done: the session
	// stays in the dashboard, the relay stops.
	Ended bool `json:"ended,omitempty"`
}

// Jam tail pacing defaults (Options.JamPoll / Options.JamLogWait).
const (
	// DefaultJamLogWait bounds how long the tail waits for the pluk log to
	// appear: the session may still be preparing, and the first session on
	// a hive clones the workspace.
	DefaultJamLogWait = 15 * time.Minute
	// DefaultJamPoll is how often the tail re-reads the log while waiting
	// for more.
	DefaultJamPoll = 500 * time.Millisecond
)

const (
	// jamTurnMinChars is the least a turn's cleaned output must have before
	// Betty relays it: shorter turns are pane noise (a redraw, an empty
	// prompt), not design work.
	jamTurnMinChars = 40
	// jamTurnMaxChars bounds what one turn carries to the meeting chat.
	jamTurnMaxChars = 4000
	// jamAnswerWindow is how long after a relayed turn plain speech counts
	// as an answer to the session's question.
	jamAnswerWindow = 2 * time.Minute
)

// jamDoneText is what Betty says when the room ends the design relay.
const jamDoneText = "The spec is ready. The session stays in the dashboard, so you can keep shaping the design there."

// jamStopPhrases end the design relay when said exactly, addressed to Betty
// or as an answer in the window. Exact matches only: "stop" is an
// instruction, "stopping by the dashboard later" is talk.
var jamStopPhrases = map[string]bool{
	"stop": true, "stop it": true, "done": true, "enough": true,
	"that's enough": true, "thats enough": true, "that's all": true, "thats all": true,
	"we're done": true, "were done": true, "i'm done": true, "im done": true,
	"wrap it up": true, "that's good": true, "thats good": true, "looks good": true,
	"thank you": true, "thanks": true, "perfect": true, "great": true,
}

// jamEvent is one event from the jam session's tail back to the session
// goroutine: a finished turn, its condensed summary, or the tail giving up.
type jamEvent struct {
	kind    string
	output  string
	summary string
	offset  int64
}

// Jam event kinds.
const (
	jamEventTurn    = "turn"
	jamEventSummary = "summary"
	jamEventError   = "error"
)

// pluk event types and states (schema v1, src/docs/agent-logging.md).
const (
	plukTypeRaw   = "raw_output"
	plukTypeState = "state_change"
	plukWorking   = "working"
	plukIdle      = "idle"
)

// plukEvent is one JSONL line of pluk's log: {"type", "session", "data"}.
type plukEvent struct {
	Type string            `json:"type"`
	Data map[string]string `json:"data"`
}

// StartJam registers a meeting's shared design session with its live
// session, or with its stored state when the meeting is no longer live. It
// reports whether a live session took it; the session itself is residual
// either way and keeps running in the dashboard.
func (r *Runner) StartJam(meetingID string, info JamInfo) bool {
	s, ok := r.session(meetingID)
	if !ok {
		var st State
		if err := r.opts.Store.LoadDoc(meetingID, StateDoc, &st); err != nil && !errors.Is(err, meetings.ErrNotFound) {
			r.log.Warn("[meetings] loading live state for the jam session", "meeting", meetingID, "error", err)
		}
		st.SpekJam = jamStateOf(info)
		if err := r.opts.Store.SaveDoc(meetingID, StateDoc, st); err != nil {
			r.log.Warn("[meetings] saving the jam session to the live state", "meeting", meetingID, "error", err)
		}
		return false
	}
	select {
	case s.jams <- info:
		return true
	case <-s.done:
		return false
	}
}

func jamStateOf(info JamInfo) *JamState {
	return &JamState{SessionID: info.SessionID, Name: info.Name, Topic: info.Topic, URL: info.URL, LogPath: info.LogPath, Vendor: info.Vendor}
}

// onJamStart applies a newly started jam session: it replaces any earlier
// one (whose tail stops; the session itself stays in the dashboard) and
// starts following it.
func (s *session) onJamStart(ctx context.Context, info JamInfo) {
	if s.jamStop != nil {
		close(s.jamStop)
	}
	s.jamStop = make(chan struct{})
	s.state.SpekJam = jamStateOf(info)
	s.jamAnswerUntil = time.Time{}
	s.save()
	s.log().Info("[meetings] jam session started", "session", info.SessionID, "name", info.Name)
	s.startJamTail(ctx)
}

// startJamTail follows the current jam session's pluk log on its own
// goroutine, feeding finished turns back on jamEvents.
func (s *session) startJamTail(ctx context.Context) {
	jam := s.state.SpekJam
	if jam == nil || jam.LogPath == "" {
		return
	}
	stop := s.jamStop
	go func() {
		if err := s.tailJamLog(ctx, stop, jam); err != nil {
			s.log().Warn("[meetings] jam session tail stopped", "session", jam.SessionID, "error", err)
			select {
			case s.jamEvents <- jamEvent{kind: jamEventError, summary: err.Error()}:
			case <-ctx.Done():
			}
		}
	}()
}

// tailJamLog reads the session's pluk log from jam.Offset and reports each
// finished turn as one event on the session's jamEvents. A turn is the
// raw_output between one state_change → working and the next → idle; idle
// before any working (the CLI at its prompt) is not a turn. It returns nil
// on ctx or stop, an error when the log never appears or stops being
// readable.
func (s *session) tailJamLog(ctx context.Context, stop <-chan struct{}, jam *JamState) error {
	var f *os.File
	deadline := time.Now().Add(s.r.opts.JamLogWait)
	for {
		if fi, err := os.Stat(jam.LogPath); err == nil && fi.Mode().IsRegular() {
			if f, err = os.Open(jam.LogPath); err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the session log %s never appeared", jam.LogPath)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-stop:
			return nil
		case <-time.After(s.r.opts.JamPoll):
		}
	}
	defer f.Close()
	if _, err := f.Seek(jam.Offset, io.SeekStart); err != nil {
		return fmt.Errorf("seeking %s: %w", jam.LogPath, err)
	}
	buf := make([]byte, 8192)
	var line []byte
	var turn []string
	offset, sawWorking := jam.Offset, false
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			line = append(line, buf[:n]...)
			for {
				i := bytes.IndexByte(line, '\n')
				if i < 0 {
					break
				}
				raw := line[:i]
				line = line[i+1:]
				offset += int64(i + 1)
				var ev plukEvent
				if jsonErr := json.Unmarshal(raw, &ev); jsonErr != nil {
					continue
				}
				switch ev.Type {
				case plukTypeRaw:
					// Only what the CLI wrote while working is the turn; the
					// pane text from before (a prompt redraw, a welcome
					// screen) is not.
					if sawWorking {
						turn = append(turn, ev.Data["line"])
					}
				case plukTypeState:
					if ev.Data["state"] == plukWorking {
						sawWorking = true
						continue
					}
					if ev.Data["state"] != plukIdle || !sawWorking {
						continue
					}
					sawWorking = false
					out := cleanJamTurn(turn)
					turn = nil
					select {
					case s.jamEvents <- jamEvent{kind: jamEventTurn, output: out, offset: offset}:
					case <-ctx.Done():
						return nil
					case <-stop:
						return nil
					}
				}
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				return fmt.Errorf("reading %s: %w", jam.LogPath, rerr)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-stop:
				return nil
			case <-time.After(s.r.opts.JamPoll):
			}
		}
	}
}

// ansiRe matches the escape sequences a terminal pane carries: CSI
// sequences, OSC strings and lone ESC-letter controls.
var ansiRe = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b[@-Z\\-_]")

// jamSpinnerGlyphs are the braille and symbol frames a redrawing CLI emits;
// a line carrying one is a partial animation frame, not text.
const jamSpinnerGlyphs = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⠂⠐✻✽✶✷✸✹✺"

// cleanJamTurn is one turn's raw pane output as meeting text: escapes
// stripped, blank lines and animation frames dropped.
func cleanJamTurn(lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		l = strings.TrimSpace(stripANSI(l))
		if l == "" || strings.ContainsAny(l, jamSpinnerGlyphs) {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(l)
	}
	return b.String()
}

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

// onJamEvent applies one event from the jam session's tail.
func (s *session) onJamEvent(ctx context.Context, ev jamEvent) {
	switch ev.kind {
	case jamEventTurn:
		s.onJamTurn(ctx, ev)
	case jamEventSummary:
		s.onJamSummary(ctx, ev)
	default:
		// The tail gave up (the log never appeared, or stopped being
		// readable). The relay stops relaying turns; the session itself is
		// untouched, and input lines keep being attempted.
		s.log().Info("[meetings] jam session turns are not being relayed", "reason", ev.summary)
	}
}

// onJamTurn records a finished turn and, when it says anything, condenses it
// off the session goroutine: the model call must not hold the loop.
func (s *session) onJamTurn(ctx context.Context, ev jamEvent) {
	jam := s.state.SpekJam
	if jam == nil || jam.Ended {
		return
	}
	jam.Offset = ev.offset
	if len([]rune(ev.output)) < jamTurnMinChars {
		s.save()
		return
	}
	jam.Turns++
	// Plain speech in the next window answers the session's question.
	s.jamAnswerUntil = s.now().Add(jamAnswerWindow)
	s.save()
	if !s.spendable() {
		return
	}
	s.account(ctx, intent{Type: intentPersona})
	if s.persona == nil {
		// No persona, no voice: the turn still reaches the chat.
		s.postJamTurn(ctx, ev.output, "")
		return
	}
	persona, output := s.persona, ev.output
	go func() {
		summary := persona.CondenseJam(ctx, output)
		select {
		case s.jamEvents <- jamEvent{kind: jamEventSummary, output: output, summary: summary}:
		case <-ctx.Done():
		}
	}()
}

// onJamSummary delivers one condensed turn: Betty speaks the summary while
// the full output goes to the meeting chat.
func (s *session) onJamSummary(ctx context.Context, ev jamEvent) {
	if s.state.SpekJam == nil || s.state.SpekJam.Ended {
		return
	}
	s.postJamTurn(ctx, ev.output, ev.summary)
}

// postJamTurn delivers one turn of the session: the summary (when there is
// one) is spoken, the full output posted in chat after it.
func (s *session) postJamTurn(ctx context.Context, output, summary string) {
	full := truncate(output, jamTurnMaxChars)
	if strings.TrimSpace(full) == "" {
		return
	}
	summary = strings.TrimSpace(summary)
	l := &line{rep: own(TriggerJam, betty.KindVoice, full, SourceJam), text: full}
	if summary == "" {
		// No summary (no persona, or nothing condensable): plain chat.
		l.rep.Kind, l.voice = betty.KindChat, false
		s.send(ctx, l)
		s.save()
		return
	}
	l.voice, l.spoken, l.alsoChat = true, summary, true
	s.send(ctx, l)
	s.save()
}

// endJam stops the design relay. The session itself stays (residual): the
// dashboard keeps it and its lifecycle owns it.
func (s *session) endJam(ctx context.Context, say bool) {
	jam := s.state.SpekJam
	if jam == nil || jam.Ended {
		return
	}
	jam.Ended = true
	if s.jamStop != nil {
		close(s.jamStop)
		s.jamStop = nil
	}
	s.save()
	s.log().Info("[meetings] jam session relay ended", "session", jam.SessionID)
	if say {
		s.sayLine(ctx, TriggerJam, true, jamDoneText)
	}
}

// relayJamLine takes a final meeting line for the jam session when it is
// hers to take: addressed to the persona (unless it asks for something
// else, which the persona drafts as usual), or plain speech answering the
// session's last question within the answer window. It reports whether the
// line was taken, so the caller leaves it out of the persona's queue.
func (s *session) relayJamLine(ctx context.Context, ev *meetings.Event) bool {
	jam := s.state.SpekJam
	if jam == nil || jam.Ended || s.r.jamRelayOf() == nil {
		return false
	}
	text := strings.TrimSpace(ev.Text)
	if text == "" || s.isLeave(text) {
		return false
	}
	now := s.now()
	rest, addressed := "", false
	if s.persona != nil {
		rest, addressed = s.persona.Addressed(text)
	}
	if !addressed && !s.jamAnswerUntil.After(now) {
		return false
	}
	// The stop phrase is read from the words after her name when she was
	// addressed, else from the whole line (an answer in the window).
	stop := strings.ToLower(strings.TrimSpace(rest))
	if !addressed {
		stop = strings.ToLower(text)
	}
	if jamStopPhrases[stop] {
		s.endJam(ctx, true)
		return true
	}
	if addressed {
		// A request for something else is the persona's, not the session's.
		if _, _, isAction := betty.DetectAction(rest); isAction {
			return false
		}
	}
	s.log().Info("[meetings] relaying a line into the jam session", "session", jam.SessionID, "by", ev.Who())
	go func() {
		cctx, cancel := context.WithTimeout(ctx, s.r.opts.CallTimeout)
		defer cancel()
		if err := s.r.jamRelayOf().SendJamInput(cctx, jam.SessionID, ev.Who(), text); err != nil {
			s.log().Warn("[meetings] relaying a line into the jam session failed", "session", jam.SessionID, "error", err)
		}
	}()
	return true
}
