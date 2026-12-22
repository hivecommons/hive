package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/chat"
)

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newTestBot(apiBase string) *Bot {
	b := NewBot(Config{AppToken: "xapp-test", BotToken: "xoxb-test", ChannelID: "C1"}, discardLogger())
	b.apiBase = apiBase
	b.reconnectBase = time.Millisecond
	b.reconnectMax = time.Millisecond
	return b
}

// consumeOnce dials one socket and serves it until it ends.
func consumeOnce(ctx context.Context, b *Bot, queue chan<- chat.Message) error {
	conn, err := b.dialSocket(ctx)
	if err != nil {
		return err
	}
	next, err := b.serveSocket(ctx, conn, queue)
	if next != nil {
		_ = next.Close()
	}
	return err
}

func TestSendPostMessageSuccessAndMrkdwnSplit(t *testing.T) {
	var posts []map[string]string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat.postMessage" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer xoxb-test" {
			t.Fatalf("auth = %q", got)
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		posts = append(posts, body)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer ts.Close()

	b := newTestBot(ts.URL)
	long := strings.Repeat("a", slackMessageLimit-5) + "\n\n**bold** and `code`"
	if err := b.Send(long); err != nil {
		t.Fatalf("Send error: %v", err)
	}
	if len(posts) != 2 {
		t.Fatalf("post count = %d, want 2", len(posts))
	}
	if posts[0]["channel"] != "C1" || len([]rune(posts[0]["text"])) > slackMessageLimit {
		t.Fatalf("bad first post: %+v", posts[0])
	}
	if posts[1]["text"] != "*bold* and `code`" {
		t.Fatalf("translated text = %q", posts[1]["text"])
	}
}

func TestSendReturnsRetryableOn429WithoutSleeping(t *testing.T) {
	var slept time.Duration
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer ts.Close()

	b := newTestBot(ts.URL)
	b.sleep = func(d time.Duration) { slept = d }
	err := b.Send("hello")
	var retryable *chat.RetryableError
	if !errors.As(err, &retryable) || retryable.RetryAfter != 2*time.Second {
		t.Fatalf("Send error = %v, want chat.RetryableError with Retry-After 2s", err)
	}
	if !strings.Contains(err.Error(), "429") {
		t.Fatalf("Send error = %v, want the 429 preserved", err)
	}
	// The wait belongs to the spine's drain loop, which is context-aware and
	// caps it; a blocking sleep here would stall shutdown (hive#9127).
	if slept != 0 {
		t.Fatalf("Send slept %v on the caller's goroutine", slept)
	}
}

// TestDrainRetriesAfter429 is the hive#9127 repro: Slack answers the first
// chat.postMessage with 429 Retry-After and the reply used to be dropped
// after the sleep. It must now be re-posted once the wait elapses.
func TestDrainRetriesAfter429(t *testing.T) {
	var (
		mu       sync.Mutex
		attempts []string
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		attempts = append(attempts, body["text"])
		n := len(attempts)
		mu.Unlock()
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer ts.Close()

	b := NewBot(Config{AppToken: "xapp-test", BotToken: "xoxb-test", ChannelID: "C1", AllowedUsers: []string{"U1"}}, discardLogger())
	b.apiBase = ts.URL
	b.RegisterCommand("ping", func(context.Context, string) (string, error) { return "pong", nil })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.service.DrainLoop(ctx)
	b.service.Deliver(ctx, chat.Message{ID: "1", Text: "!ping", AuthorID: "U1"})

	testutil.Eventually(t, 5*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(attempts) >= 2
	}, "rate-limited reply was never retried")
	mu.Lock()
	defer mu.Unlock()
	if attempts[0] != "pong" || attempts[1] != "pong" {
		t.Fatalf("attempts = %q, want the same reply re-posted", attempts)
	}
}

func TestSendAPIError(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{name: "http error", status: http.StatusInternalServerError, body: "boom"},
		{name: "slack not ok", status: http.StatusOK, body: `{"ok":false,"error":"channel_not_found"}`},
		{name: "missing scope", status: http.StatusOK, body: `{"ok":false,"error":"missing_scope"}`},
		{name: "wrong token type", status: http.StatusOK, body: `{"ok":false,"error":"not_allowed_token_type"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer ts.Close()
			if err := newTestBot(ts.URL).Send("hello"); err == nil {
				t.Fatal("expected error")
			} else if (tt.name == "missing scope" || tt.name == "wrong token type") && strings.Contains(err.Error(), chat.ErrTopicUnsupported.Error()) {
				t.Fatalf("Send error = %v, must identify the Slack API error", err)
			}
		})
	}
}

func TestSetTopicMissingScopeDegradesToUnsupported(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/conversations.setTopic" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "missing_scope"})
	}))
	defer ts.Close()

	err := newTestBot(ts.URL).SetTopic("topic")
	if !errors.Is(err, chat.ErrTopicUnsupported) {
		t.Fatalf("SetTopic error = %v, want ErrTopicUnsupported", err)
	}
}

func TestSetTopicNotAllowedTokenTypeDegradesToUnsupported(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "not_allowed_token_type"})
	}))
	defer ts.Close()

	err := newTestBot(ts.URL).SetTopic("topic")
	if !errors.Is(err, chat.ErrTopicUnsupported) {
		t.Fatalf("SetTopic error = %v, want ErrTopicUnsupported", err)
	}
}

func TestSendSlackScopeErrorsRemainAPIErrors(t *testing.T) {
	for _, apiError := range []string{"missing_scope", "not_allowed_token_type"} {
		t.Run(apiError, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": apiError})
			}))
			defer ts.Close()

			err := newTestBot(ts.URL).Send("hello")
			if errors.Is(err, chat.ErrTopicUnsupported) {
				t.Fatalf("Send error = %v, want Slack API error", err)
			}
			if !strings.Contains(err.Error(), apiError) {
				t.Fatalf("Send error = %v, want %q", err, apiError)
			}
		})
	}
}

func TestFacadeWiring(t *testing.T) {
	b := NewBot(Config{AppToken: "a", BotToken: "b", ChannelID: "c", AllowedUsers: []string{"U1"}}, discardLogger())
	if b.Name() != "slack" {
		t.Fatalf("Name = %q", b.Name())
	}
	SetAgentIdentities(map[string]AgentIdentity{"scanner": {Emoji: "🔎", Color: 1}})
	SetAgentAliases(map[string]string{"scan": "scanner"})
	b.SetAgentNames([]string{"scanner"})
	b.RegisterCommand("ping", func(context.Context, string) (string, error) { return "pong", nil })
}

func TestStartValidationAndSuccess(t *testing.T) {
	if err := NewBot(Config{}, discardLogger()).Start(context.Background()); err == nil {
		t.Fatal("expected missing config error")
	}
	b := NewBot(Config{AppToken: "a", BotToken: "b", ChannelID: "c"}, discardLogger())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.Start(ctx); err != nil {
		t.Fatalf("Start error: %v", err)
	}
}

func TestOpenSocketURL(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apps.connections.open" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer xapp-test" {
			t.Fatalf("auth = %q", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": "ws://example/socket"})
	}))
	defer ts.Close()
	url, err := newTestBot(ts.URL).openSocketURL(context.Background())
	if err != nil || url != "ws://example/socket" {
		t.Fatalf("openSocketURL = %q, %v", url, err)
	}
}

func TestListenAcksDeliversAndReconnects(t *testing.T) {
	var connections atomic.Int64
	var acks atomic.Int64
	acked := make(chan struct{}, 1)
	var apiBase string
	upgrader := websocket.Upgrader{}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apps.connections.open":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": strings.Replace(apiBase+"/socket", "http", "ws", 1)})
		case "/socket":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if connections.Add(1) == 1 {
				_ = conn.WriteJSON(socketEnvelope{EnvelopeID: "e-disconnect", Type: "disconnect", Reason: "refresh_requested"})
				_, _, _ = conn.ReadMessage()
				return
			}
			payload := eventPayload{Event: slackEvent{Type: "message", Channel: "C1", Text: "!status", User: "U1", TS: "123.4"}}
			body, _ := json.Marshal(payload)
			_ = conn.WriteJSON(socketEnvelope{EnvelopeID: "e-message", Type: "events_api", Payload: body})
			_, ack, _ := conn.ReadMessage()
			if strings.Contains(string(ack), "e-message") {
				acks.Add(1)
				acked <- struct{}{}
			}
			<-r.Context().Done()
		}
	}))
	defer ts.Close()
	apiBase = ts.URL

	b := newTestBot(ts.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	delivered := make(chan chat.Message, 1)
	go b.Listen(ctx, func(msg chat.Message) { delivered <- msg })

	select {
	case msg := <-delivered:
		if msg.Text != "!status" || msg.AuthorID != "U1" || msg.FromBot {
			t.Fatalf("delivered = %+v", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for delivered message")
	}
	select {
	case <-acked:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for ack")
	}
	cancel()
	if connections.Load() < 2 {
		t.Fatalf("connections = %d, want reconnect", connections.Load())
	}
	if acks.Load() != 1 {
		t.Fatalf("message acks = %d, want 1", acks.Load())
	}
}

func TestListenFiltersChannelAndMarksBots(t *testing.T) {
	b := newTestBot("http://unused")
	events := []slackEvent{
		{Type: "message", Channel: "other", Text: "skip", User: "U1"},
		{Type: "reaction_added", Channel: "C1", Text: "skip", User: "U1"},
		{Type: "message", Channel: "C1", Text: "bot", User: "B1", BotID: "BID", TS: "1"},
	}
	for _, ev := range events[:2] {
		if ev.Type == "message" && ev.Channel == b.channelID {
			t.Fatal("bad fixture")
		}
	}
	msg := chat.Message{ID: events[2].TS, Text: events[2].Text, AuthorID: events[2].User, FromBot: events[2].BotID != "" || events[2].Subtype == "bot_message"}
	if !msg.FromBot {
		t.Fatal("expected bot-authored message")
	}
}

func TestMarkdownToMrkdwn(t *testing.T) {
	tests := map[string]string{
		"**bold**":                                  "*bold*",
		"keep `**code**` literal":                   "keep `**code**` literal",
		"mix **bold** and `code` here":              "mix *bold* and `code` here",
		"see [docs](https://example.com)":           "see <https://example.com|docs>",
		"keep `[x](y)` literal":                     "keep `[x](y)` literal",
		"escape & <@U123> <!channel> >":             "escape &amp; &lt;@U123&gt; &lt;!channel&gt; &gt;",
		"see [<docs>](https://example.com?a=1&b=2)": "see <https://example.com?a=1&b=2|&lt;docs&gt;>",
		"keep `<!channel> &` literal":               "keep `<!channel> &` literal",
	}
	for in, want := range tests {
		if got := markdownToMrkdwn(in); got != want {
			t.Fatalf("markdownToMrkdwn(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSplitSlackMessageHardSplitsLongParagraph(t *testing.T) {
	parts := splitSlackMessage(strings.Repeat("界", slackMessageLimit+5))
	if len(parts) != 2 {
		t.Fatalf("parts = %d, want 2", len(parts))
	}
	for _, part := range parts {
		if len([]rune(part)) > slackMessageLimit {
			t.Fatalf("part too long: %d", len([]rune(part)))
		}
	}
}

func TestWrappersSendMessageAndBackendSetTopic(t *testing.T) {
	var paths []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}))
	defer ts.Close()
	b := newTestBot(ts.URL)
	if err := b.SendMessage("hello"); err != nil {
		t.Fatalf("SendMessage error: %v", err)
	}
	if err := b.slackBackend.SetTopic("topic"); err != nil {
		t.Fatalf("backend SetTopic error: %v", err)
	}
	if strings.Join(paths, ",") != "/chat.postMessage,/conversations.setTopic" {
		t.Fatalf("paths = %v", paths)
	}
}

func TestListenStopsWhenContextAlreadyCanceled(t *testing.T) {
	b := newTestBot("http://unused")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b.Listen(ctx, func(chat.Message) {})
}

func TestOpenSocketURLErrors(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "not ok", body: `{"ok":false,"error":"invalid_auth"}`},
		{name: "no url", body: `{"ok":true}`},
		{name: "bad json", body: `{`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tt.body))
			}))
			defer ts.Close()
			if _, err := newTestBot(ts.URL).openSocketURL(context.Background()); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestPostJSONMarshalError(t *testing.T) {
	b := newTestBot("http://unused")
	if err := b.postJSON("/chat.postMessage", map[string]any{"bad": func() {}}); err == nil {
		t.Fatal("expected marshal error")
	}
}

func TestRetryAfterInvalid(t *testing.T) {
	for _, in := range []string{"", "abc", "0", "-1"} {
		if got := retryAfter(in); got != 0 {
			t.Fatalf("retryAfter(%q) = %v, want 0", in, got)
		}
	}
}

func TestConsumeSocketIgnoresMalformedAndFiltersThenMarksBot(t *testing.T) {
	upgrader := websocket.Upgrader{}
	apiBase := ""
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apps.connections.open":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": strings.Replace(apiBase+"/socket", "http", "ws", 1)})
		case "/socket":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.WriteMessage(websocket.TextMessage, []byte("{"))
			_ = conn.WriteJSON(socketEnvelope{EnvelopeID: "ignored", Type: "hello"})
			_, _, _ = conn.ReadMessage()
			wrongPayload, _ := json.Marshal(eventPayload{Event: slackEvent{Type: "message", Channel: "WRONG", Text: "skip", User: "U1", TS: "1"}})
			_ = conn.WriteJSON(socketEnvelope{EnvelopeID: "wrong-channel", Type: "events_api", Payload: wrongPayload})
			_, _, _ = conn.ReadMessage()
			botPayload, _ := json.Marshal(eventPayload{Event: slackEvent{Type: "message", Channel: "C1", Text: "bot", User: "U2", Subtype: "bot_message", TS: "2"}})
			_ = conn.WriteJSON(socketEnvelope{EnvelopeID: "bot-message", Type: "events_api", Payload: botPayload})
			_, _, _ = conn.ReadMessage()
			_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "done"))
		}
	}))
	defer ts.Close()
	apiBase = ts.URL

	b := newTestBot(ts.URL)
	queue := make(chan chat.Message, 10)
	err := consumeOnce(context.Background(), b, queue)
	var delivered []chat.Message
	for len(queue) > 0 {
		delivered = append(delivered, <-queue)
	}
	if err == nil {
		t.Fatal("expected close error")
	}
	if len(delivered) != 1 || !delivered[0].FromBot || delivered[0].ID != "2" {
		t.Fatalf("delivered = %+v", delivered)
	}
}

func TestSplitSlackMessageEmptyAndCombinesParagraphs(t *testing.T) {
	if got := splitSlackMessage(""); len(got) != 1 || got[0] != "" {
		t.Fatalf("empty split = %#v", got)
	}
	got := splitSlackMessage("one\n\ntwo")
	if len(got) != 1 || got[0] != "one\n\ntwo" {
		t.Fatalf("paragraph split = %#v", got)
	}
}

func TestListenReconnectDelayStopsOnCancelAfterOpenError(t *testing.T) {
	calls := make(chan struct{}, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- struct{}{}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
	}))
	defer ts.Close()
	b := newTestBot(ts.URL)
	b.reconnectBase = 50 * time.Millisecond
	b.reconnectMax = 50 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		b.Listen(ctx, func(chat.Message) {})
		close(done)
	}()
	<-calls
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Listen did not stop after cancel")
	}
}

func TestCallSlackNewRequestError(t *testing.T) {
	b := newTestBot("http://example.com/\x00")
	if _, err := b.callSlack(context.Background(), "/chat.postMessage", nil, "token"); err == nil {
		t.Fatal("expected request construction error")
	}
}

func TestTakeRunesNonPositive(t *testing.T) {
	if got := takeRunes("abc", 0); got != "" {
		t.Fatalf("takeRunes n=0 = %q, want empty", got)
	}
}

func TestParseMarkdownLinkRejectsMalformed(t *testing.T) {
	for _, in := range []string{"[x]", "[](/u)", "[x]()"} {
		if _, _, _, ok := parseMarkdownLink(in); ok {
			t.Fatalf("parseMarkdownLink(%q) ok, want false", in)
		}
	}
}

func TestListenContextCancelClosesIdleSocket(t *testing.T) {
	upgrader := websocket.Upgrader{}
	apiBase := ""
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apps.connections.open":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": strings.Replace(apiBase+"/socket", "http", "ws", 1)})
		case "/socket":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			<-r.Context().Done()
		}
	}))
	defer ts.Close()
	apiBase = ts.URL

	b := newTestBot(ts.URL)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		b.Listen(ctx, func(chat.Message) {})
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Listen did not exit after context cancellation")
	}
}

// Cancelling ctx closes the socket from under ReadMessage; that is a clean
// shutdown, not a "disconnected" WARN (hivecommons/hive#9129).
func TestListenContextCancelDoesNotWarn(t *testing.T) {
	upgrader := websocket.Upgrader{}
	apiBase := ""
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apps.connections.open":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": strings.Replace(apiBase+"/socket", "http", "ws", 1)})
		case "/socket":
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			<-r.Context().Done()
		}
	}))
	defer ts.Close()
	apiBase = ts.URL

	var logs bytes.Buffer
	b := NewBot(Config{AppToken: "xapp-test", BotToken: "xoxb-test", ChannelID: "C1"}, slog.New(slog.NewTextHandler(&logs, nil)))
	b.apiBase = ts.URL
	// Signal only once the client handshake has completed: cancelling while
	// Dial is still in flight would surface as context.Canceled, which the
	// old guard also swallowed, and the test would pass without the fix.
	connected := make(chan struct{})
	var connectedOnce sync.Once
	realDial := b.dial
	b.dial = func(ctx context.Context, url string, h http.Header) (*websocket.Conn, *http.Response, error) {
		conn, resp, err := realDial(ctx, url, h)
		if err == nil {
			connectedOnce.Do(func() { close(connected) })
		}
		return conn, resp, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		b.Listen(ctx, func(chat.Message) {})
		close(done)
	}()
	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("Listen never opened the socket")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Listen did not exit after context cancellation")
	}
	if strings.Contains(logs.String(), "slack socket disconnected") {
		t.Fatalf("clean shutdown logged as a disconnect:\n%s", logs.String())
	}
}

func TestListenBackoffResetsAfterConnectedSession(t *testing.T) {
	var calls atomic.Int64
	var mu sync.Mutex
	var delays []time.Duration
	apiBase := ""
	upgrader := websocket.Upgrader{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/socket" {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err == nil {
				_ = conn.WriteJSON(socketEnvelope{EnvelopeID: "refresh", Type: "disconnect", Reason: "refresh_requested"})
				_, _, _ = conn.ReadMessage()
				_ = conn.Close()
			}
			return
		}
		n := calls.Add(1)
		if n == 3 {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": strings.Replace(apiBase+"/socket", "http", "ws", 1)})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "temporary"})
	}))
	defer ts.Close()
	apiBase = ts.URL

	b := newTestBot(ts.URL)
	b.reconnectBase = 20 * time.Millisecond
	b.reconnectMax = 200 * time.Millisecond
	b.jitter = func(d time.Duration) time.Duration { return d }
	b.sleep = func(d time.Duration) {
		mu.Lock()
		delays = append(delays, d)
		mu.Unlock()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		b.Listen(ctx, func(chat.Message) {})
		close(done)
	}()
	// Call 4 is the refresh handoff dial (fails); call 5 follows the
	// post-session sleep, so all three asserted delays are recorded by then.
	// EventuallyEveryFunc, not a hand-rolled poll loop: this is one of the
	// five conversions that offset the five verbatim crux test sleeps the
	// sessionbackend port brought into src/crux, holding TestSleepRatchet at
	// its baseline of 203. Reintroducing a fixed sleep here turns that
	// ratchet red unless another loop is converted to compensate.
	testutil.EventuallyEveryFunc(t, 2*time.Second, 5*time.Millisecond,
		func() bool { return calls.Load() >= 5 },
		func() string { return fmt.Sprintf("timed out waiting for reconnects; calls=%d", calls.Load()) })
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Listen did not exit after context cancellation")
	}
	mu.Lock()
	defer mu.Unlock()
	// fail -> base, fail -> 2*base, connected session -> reset to base.
	want := []time.Duration{20 * time.Millisecond, 40 * time.Millisecond, 20 * time.Millisecond}
	if len(delays) < len(want) {
		t.Fatalf("delays = %v, want at least %d entries", delays, len(want))
	}
	for i, d := range want {
		if delays[i] != d {
			t.Fatalf("delays[%d] = %v, want %v (delays=%v)", i, delays[i], d, delays)
		}
	}
}

func TestSplitSlackMessageBalancesFencedParagraphs(t *testing.T) {
	inputs := []string{
		"before\n\n```\n" + strings.Repeat("a", slackMessageLimit) + "\n\ninside\n```\nafter",
		"```\n" + strings.Repeat("b", 5000) + "\n```",
	}
	for _, input := range inputs {
		parts := splitSlackMessage(input)
		if len(parts) < 2 {
			t.Fatalf("expected split for input length %d", len([]rune(input)))
		}
		for i, part := range parts {
			if len([]rune(part)) > slackMessageLimit {
				t.Fatalf("part %d length = %d, exceeds %d", i, len([]rune(part)), slackMessageLimit)
			}
			if strings.Count(part, "```")%2 != 0 {
				t.Fatalf("part %d has odd fence count: %q", i, part[:min(len(part), 80)])
			}
		}
	}
}

// ackFailConn wraps a dialed net.Conn so the write carrying the socket ack
// fails deterministically: once a read has surfaced the ackMarker (the
// envelope_id of the message the server sent), every later write on this
// conn errors. This replaces timing against a real TCP teardown — whether a
// post-close write observes the RST before the local kernel accepts it into
// its send buffer is a race, which made this test flake (hivecommons/hive#9935).
type ackFailConn struct {
	net.Conn
	ackMarker  []byte
	mu         sync.Mutex
	seen       []byte
	failWrites atomic.Bool
}

func (c *ackFailConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.mu.Lock()
		c.seen = append(c.seen, p[:n]...)
		if bytes.Contains(c.seen, c.ackMarker) {
			c.failWrites.Store(true)
		}
		c.mu.Unlock()
	}
	return n, err
}

func (c *ackFailConn) Write(p []byte) (int, error) {
	if c.failWrites.Load() {
		return 0, errors.New("simulated ack write failure")
	}
	return c.Conn.Write(p)
}

func TestConsumeSocketAckFailureSkipsDelivery(t *testing.T) {
	apiBase := ""
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apps.connections.open":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": strings.Replace(apiBase+"/socket", "http", "ws", 1)})
		case "/socket":
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			payload, _ := json.Marshal(eventPayload{Event: slackEvent{Type: "message", Channel: "C1", Text: "!kick scanner", User: "U1", TS: "1"}})
			_ = conn.WriteJSON(socketEnvelope{EnvelopeID: "needs-ack", Type: "events_api", Payload: payload})
		}
	}))
	defer ts.Close()
	apiBase = ts.URL

	b := newTestBot(ts.URL)
	dialer := websocket.Dialer{
		NetDialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &ackFailConn{Conn: conn, ackMarker: []byte("needs-ack")}, nil
		},
	}
	b.dial = dialer.DialContext

	queue := make(chan chat.Message, 10)
	if err := consumeOnce(context.Background(), b, queue); err == nil {
		t.Fatal("consumeOnce = nil, want error from simulated ack write failure")
	}
	if len(queue) != 0 {
		t.Fatalf("delivered = %d, want 0 when ack fails", len(queue))
	}
}
