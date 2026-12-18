package discord

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// intakeFixture serves a Discord API where the first poll of each channel
// returns the baseline cursor message and the second returns msg, then
// records the thread and message posts the bot makes.
type intakeFixture struct {
	mu       sync.Mutex
	polls    map[string]int
	threads  []string // "channel/message"
	posts    []string // "target: content"
	threadID string
	failTh   bool
}

func (f *intakeFixture) handler(msg discordMessage) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// redirectTransport keeps the real API path, so strip the
		// "/api/v10" prefix before matching on channels/<id>/....
		path := strings.TrimPrefix(r.URL.Path, strings.TrimPrefix(discordAPIBase, "https://discord.com"))
		parts := strings.Split(strings.Trim(path, "/"), "/")
		switch {
		case r.Method == http.MethodGet && len(parts) == 3 && parts[2] == "messages":
			channel := parts[1]
			f.polls[channel]++
			switch f.polls[channel] {
			case 1:
				_ = json.NewEncoder(w).Encode([]discordMessage{{ID: "0", Content: "baseline"}})
			case 2:
				_ = json.NewEncoder(w).Encode([]discordMessage{msg})
			default:
				_ = json.NewEncoder(w).Encode([]discordMessage{})
			}
		case r.Method == http.MethodPost && len(parts) == 5 && parts[4] == "threads":
			f.threads = append(f.threads, parts[1]+"/"+parts[3])
			if f.failTh {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"message":"no"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": f.threadID})
		case r.Method == http.MethodPost && len(parts) == 3 && parts[2] == "messages":
			body, _ := io.ReadAll(r.Body)
			var payload struct {
				Content string `json:"content"`
			}
			_ = json.Unmarshal(body, &payload)
			f.posts = append(f.posts, parts[1]+": "+payload.Content)
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "m"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func humanMessage(id, author, content string) discordMessage {
	var m discordMessage
	m.ID = id
	m.Content = content
	m.Author.ID = author
	m.Author.Username = "alice"
	m.Timestamp = "2026-01-02T03:04:05.000000+00:00"
	return m
}

func runIntake(t *testing.T, f *intakeFixture, msg discordMessage, channels []string, expectPost bool, handle IntakeHandler) []InboundMessage {
	t.Helper()
	ts := httptest.NewServer(f.handler(msg))
	defer ts.Close()
	b := newTestBot(ts, "unused")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var seen []InboundMessage
	got := make(chan struct{}, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.ListenIssueIntake(ctx, channels, func(ctx context.Context, in InboundMessage) string {
			mu.Lock()
			seen = append(seen, in)
			mu.Unlock()
			reply := handle(ctx, in)
			got <- struct{}{}
			return reply
		})
	}()
	select {
	case <-got:
	case <-time.After(2 * time.Second):
		t.Fatal("handler never saw the message")
	}
	// Let the reply round-trip finish before tearing the server down.
	if expectPost {
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
	wait:
		for {
			f.mu.Lock()
			n := len(f.posts)
			f.mu.Unlock()
			if n > 0 {
				break
			}
			select {
			case <-deadline.C:
				break wait
			case <-tick.C:
			}
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ListenIssueIntake did not stop after cancellation")
	}
	mu.Lock()
	defer mu.Unlock()
	return seen
}

func TestListenIssueIntake_RepliesInThreadUnderTheMessage(t *testing.T) {
	f := &intakeFixture{polls: map[string]int{}, threadID: "thread-9"}
	msg := humanMessage("42", "owner-1", "feat: add dark mode\n\nBecause night.")

	seen := runIntake(t, f, msg, []string{"chan-A"}, true, func(context.Context, InboundMessage) string {
		return "Filed https://github.com/acme/widgets/issues/7"
	})

	if len(seen) != 1 {
		t.Fatalf("handler calls = %d, want 1", len(seen))
	}
	in := seen[0]
	if in.ChannelID != "chan-A" || in.MessageID != "42" || in.AuthorID != "owner-1" || in.AuthorName != "alice" {
		t.Errorf("inbound = %+v", in)
	}
	if !strings.HasPrefix(in.Text, "feat: add dark mode") {
		t.Errorf("text = %q", in.Text)
	}
	if in.SentAt.IsZero() {
		t.Error("SentAt not parsed from the Discord timestamp")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.threads) != 1 || f.threads[0] != "chan-A/42" {
		t.Errorf("threads = %v, want one started from chan-A/42", f.threads)
	}
	if len(f.posts) != 1 || f.posts[0] != "thread-9: Filed https://github.com/acme/widgets/issues/7" {
		t.Errorf("posts = %v, want the reply in the new thread", f.posts)
	}
}

func TestListenIssueIntake_EmptyReplyPostsNothing(t *testing.T) {
	f := &intakeFixture{polls: map[string]int{}, threadID: "thread-9"}
	msg := humanMessage("43", "stranger", "please file this")

	seen := runIntake(t, f, msg, []string{"chan-A"}, false, func(context.Context, InboundMessage) string { return "" })

	if len(seen) != 1 {
		t.Fatalf("handler calls = %d, want 1", len(seen))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.threads) != 0 || len(f.posts) != 0 {
		t.Errorf("silent refusal must not touch Discord: threads=%v posts=%v", f.threads, f.posts)
	}
}

func TestListenIssueIntake_SkipsBotMessages(t *testing.T) {
	f := &intakeFixture{polls: map[string]int{}, threadID: "t"}
	msg := humanMessage("44", "bot-1", "feat: self-talk")
	msg.Author.Bot = true

	ts := httptest.NewServer(f.handler(msg))
	defer ts.Close()
	b := newTestBot(ts, "unused")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	called := false
	b.ListenIssueIntake(ctx, []string{"chan-A"}, func(context.Context, InboundMessage) string {
		called = true
		return "nope"
	})
	f.mu.Lock()
	polls := f.polls["chan-A"]
	f.mu.Unlock()
	if polls < 2 {
		t.Fatalf("expected at least two polls, got %d", polls)
	}
	if called {
		t.Fatal("bot-authored message reached the intake handler")
	}
}

func TestListenIssueIntake_ThreadFailureFallsBackToChannel(t *testing.T) {
	f := &intakeFixture{polls: map[string]int{}, failTh: true}
	msg := humanMessage("45", "owner-1", "fix: thing")

	runIntake(t, f, msg, []string{"chan-B"}, true, func(context.Context, InboundMessage) string { return "Filed #1" })

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.posts) != 1 || f.posts[0] != "chan-B: Filed #1" {
		t.Errorf("posts = %v, want the reply in the channel", f.posts)
	}
}

func TestIntakeThreadName(t *testing.T) {
	if got := intakeThreadName("\n\n  feat: hello  \nbody"); got != "feat: hello" {
		t.Errorf("got %q", got)
	}
	if got := intakeThreadName("   "); got != "issue intake" {
		t.Errorf("blank: got %q", got)
	}
	long := strings.Repeat("x", intakeThreadNameLimit+10)
	if got := intakeThreadName(long); len([]rune(got)) > intakeThreadNameLimit {
		t.Errorf("not truncated: %d runes", len([]rune(got)))
	}
}
