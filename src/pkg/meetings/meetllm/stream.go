package meetllm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Assistant text that streams before a turn's result event (hivecommons/hive
// #21111 follow-up): partial-message deltas from a warm CLI, or a whole
// assistant message per turn on a CLI or backend that sends no deltas.
// CompleteStream reports that text as it arrives; Turn and Complete keep
// waiting for the result and ignore it.

// Stream event types and the delta type that adds assistant text.
const (
	// cliEventStream and cliEventAssistant carry the assistant's text while
	// a turn is still running.
	cliEventStream    = "stream_event"
	cliEventAssistant = "assistant"
	// cliDeltaText is the stream delta type that adds assistant text.
	cliDeltaText = "text_delta"
)

type cliEvent struct {
	Type    string   `json:"type"`
	Subtype string   `json:"subtype"`
	IsError bool     `json:"is_error"`
	Result  string   `json:"result"`
	Usage   cliUsage `json:"usage"`
	// Message is an assistant event's message: its text content blocks are
	// the turn's text so far when the CLI sends no deltas.
	Message struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
	// Event is a stream_event's inner event: content_block_delta with a
	// text_delta adds text as the model generates it.
	Event struct {
		Type  string `json:"type"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	} `json:"event"`
}

// textDelta returns the assistant text a stream event adds, if any.
func (ev cliEvent) textDelta() (string, bool) {
	if ev.Type != cliEventStream || ev.Event.Type != "content_block_delta" ||
		ev.Event.Delta.Type != cliDeltaText || ev.Event.Delta.Text == "" {
		return "", false
	}
	return ev.Event.Delta.Text, true
}

// assistantText returns a whole assistant message's text, if any.
func (ev cliEvent) assistantText() (string, bool) {
	if ev.Type != cliEventAssistant {
		return "", false
	}
	var b strings.Builder
	for _, c := range ev.Message.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	if b.Len() == 0 {
		return "", false
	}
	return b.String(), true
}

// forwardable reports whether a stream event carries text worth delivering
// mid-turn (a result event always is). A caller that only wants the result
// ignores the rest.
func (ev cliEvent) forwardable() bool {
	if ev.Type == cliEventResult {
		return true
	}
	if _, ok := ev.textDelta(); ok {
		return true
	}
	_, ok := ev.assistantText()
	return ok
}

// turnStreamLocked is turnLocked while reporting the assistant's text as it
// arrives. onText is called on this goroutine; it must not block for long,
// or the CLI's pipe (and the turn) stalls behind it. The result event still
// returns the whole reply, which is what the caller stores and parses.
func (s *CLISession) turnStreamLocked(ctx context.Context, system, prompt string, onText func(string)) (string, int, error) {
	return s.turnMaybeStream(ctx, system, prompt, onText)
}

func (s *CLISession) turnMaybeStream(ctx context.Context, system, prompt string, onText func(string)) (string, int, error) {
	s.mu.Lock()
	p, err := s.ensureLocked()
	s.mu.Unlock()
	if err != nil {
		return "", 0, err
	}
	// The turn goes out as written: no HTML escaping of its tags.
	var line bytes.Buffer
	enc := json.NewEncoder(&line)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]any{
		"type":    "user",
		"message": map[string]string{"role": "user", "content": cliTurnText(system, prompt)},
	})
	wrote := make(chan error, 1)
	go func() {
		_, werr := p.stdin.Write(line.Bytes())
		wrote <- werr
	}()
	// sawDelta: the CLI streams partial messages, so the whole assistant
	// message that follows the deltas would repeat them.
	sawDelta := false
	for {
		select {
		case werr := <-wrote:
			if werr != nil {
				s.replace(p)
				return "", 0, fmt.Errorf("meeting-llm: writing to CLI: %w", werr)
			}
			wrote = nil
		case ev, ok := <-p.results:
			if !ok {
				s.replace(p)
				return "", 0, cliFailure(s.cfg.Backend, errors.New("meeting-llm: CLI exited"), p.stderr.String())
			}
			if ev.Type != cliEventResult {
				if onText != nil {
					if d, ok := ev.textDelta(); ok {
						sawDelta = true
						onText(d)
					} else if t, ok := ev.assistantText(); ok && !sawDelta {
						// No partial messages: the turn arrives as complete
						// assistant messages, of which the last so far is the
						// text generated up to now.
						onText(t)
					}
				}
				continue
			}
			reply, rerr := ev.reply()
			if rerr != nil {
				rerr = cliFailure(s.cfg.Backend, rerr, p.stderr.String())
			}
			s.mu.Lock()
			s.turns++
			spent := s.turns >= s.recycle
			s.mu.Unlock()
			if rerr != nil || spent {
				s.replace(p)
			}
			return reply, ev.Usage.total(), rerr
		case <-ctx.Done():
			// The reply would arrive late and answer the next request:
			// start over.
			s.replace(p)
			return "", 0, fmt.Errorf("meeting-llm: CLI turn: %w", ctx.Err())
		}
	}
}

// completeSessionStream is completeSession reporting the reply's text as the
// CLI streams it.
func completeSessionStream(ctx context.Context, c Config, prompt string, onText func(string)) (string, error) {
	if err := c.Session.lock(ctx); err != nil {
		return "", err
	}
	defer c.Session.unlock()
	release, err := acquire(ctx, c.SlotsDir, c.MaxInFlight)
	if err != nil {
		return "", err
	}
	defer release()
	reply, tokens, err := c.Session.turnStreamLocked(ctx, c.System, prompt, onText)
	if uerr := c.charge(tokens, time.Now()); uerr != nil && err == nil {
		err = fmt.Errorf("meeting-llm: recording usage: %w", uerr)
	}
	return reply, err
}

// completePoolStream is completePool reporting the reply's text as the CLI
// streams it.
func completePoolStream(ctx context.Context, c Config, prompt string, onText func(string)) (string, error) {
	s, err := c.Pool.take(ctx)
	if err != nil {
		return "", err
	}
	defer c.Pool.give(s)
	release, err := acquire(ctx, c.SlotsDir, c.MaxInFlight)
	if err != nil {
		return "", err
	}
	defer release()
	reply, tokens, err := s.turnStreamLocked(ctx, c.System, prompt, onText)
	if uerr := c.charge(tokens, time.Now()); uerr != nil && err == nil {
		err = fmt.Errorf("meeting-llm: recording usage: %w", uerr)
	}
	return reply, err
}

// CompleteStream runs one call like Complete and reports the reply's text as
// it is generated: partial-message deltas from a warm agent-backend CLI, the
// whole reply once from any other provider (which does not stream here). It
// returns the whole reply and the turn's error exactly as Complete does, so
// a caller that only wants the result can pass a nil onText.
func CompleteStream(ctx context.Context, c Config, hc *http.Client, prompt string, onText func(string)) (string, error) {
	if onText == nil {
		return Complete(ctx, c, hc, prompt)
	}
	switch {
	case c.Provider == ProviderAgentBackend && c.Pool != nil:
		return completePoolStream(ctx, c, prompt, onText)
	case c.Provider == ProviderAgentBackend && c.Session != nil:
		return completeSessionStream(ctx, c, prompt, onText)
	}
	reply, err := Complete(ctx, c, hc, prompt)
	if err == nil && reply != "" {
		onText(reply)
	}
	return reply, err
}
