package discord

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// fakeGateway says hello, checks identify, sends one dispatch, then closes
// with closeCode.
func fakeGateway(t *testing.T, closeCode int, identified chan<- map[string]any) {
	t.Helper()
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteJSON(map[string]any{"op": gatewayOpHello, "d": map[string]any{"heartbeat_interval": 60000}})
		var id struct {
			Op int            `json:"op"`
			D  map[string]any `json:"d"`
		}
		if conn.ReadJSON(&id) != nil || id.Op != gatewayOpIdentify {
			return
		}
		identified <- id.D
		_ = conn.WriteJSON(map[string]any{"op": gatewayOpDispatch, "s": 1, "t": "MESSAGE_CREATE", "d": map[string]any{"id": "m1"}})
		_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(closeCode, ""))
		// Hold the socket until the client hangs up so it reads the close frame.
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	prev := gatewayURL
	gatewayURL = "ws" + strings.TrimPrefix(srv.URL, "http")
	t.Cleanup(func() { gatewayURL = prev })
}

func TestRunGatewayIdentifiesDispatchesAndStopsOnFatalClose(t *testing.T) {
	identified := make(chan map[string]any, 4)
	fakeGateway(t, 4004, identified)
	events := make(chan GatewayEvent, 4)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := RunGateway(ctx, "tok", IntentGuilds|IntentGuildMessages, func(ev GatewayEvent) { events <- ev }, discardLogger())
	var fatal *GatewayFatalError
	if !errors.As(err, &fatal) || fatal.Code != 4004 {
		t.Fatalf("want fatal 4004, got %v", err)
	}
	d := <-identified
	if d["token"] != "tok" || d["intents"] != float64(IntentGuilds|IntentGuildMessages) {
		t.Fatalf("identify %v", d)
	}
	ev := <-events
	var m struct{ ID string }
	if ev.Type != "MESSAGE_CREATE" || json.Unmarshal(ev.Data, &m) != nil || m.ID != "m1" {
		t.Fatalf("event %+v", ev)
	}
}

func TestRunGatewayReturnsNilWhenCancelled(t *testing.T) {
	identified := make(chan map[string]any, 8)
	fakeGateway(t, websocket.CloseGoingAway, identified)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunGateway(ctx, "tok", IntentGuilds, func(GatewayEvent) {}, discardLogger()) }()
	<-identified
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cancelled gateway returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("gateway did not stop on cancel")
	}
}

func TestAskRESTCalls(t *testing.T) {
	var (
		mu     sync.Mutex
		got    []string
		bodies []map[string]any
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		got = append(got, r.Method+" "+r.URL.EscapedPath())
		bodies = append(bodies, body)
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"id":"answer"}`))
		case strings.HasSuffix(r.URL.Path, "/channels/thread1"):
			_, _ = w.Write([]byte(`{"id":"thread1","type":11,"parent_id":"forum1","guild_id":"g"}`))
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"id":"text1","type":0}`))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer ts.Close()
	b := newTestBot(ts, "")

	if id, err := b.ReplyTo("c1", "m1", "hello"); err != nil || id != "answer" {
		t.Fatalf("reply: %q %v", id, err)
	}
	mu.Lock()
	first := bodies[0]
	mu.Unlock()
	ref, _ := first["message_reference"].(map[string]any)
	am, _ := first["allowed_mentions"].(map[string]any)
	if ref["message_id"] != "m1" || am["replied_user"] != true || len(am["parse"].([]any)) != 0 {
		t.Fatalf("reply body %v", first)
	}
	if err := b.AddReaction("c1", "m1", "🙋"); err != nil {
		t.Fatal(err)
	}
	if err := b.PinMessage("c1", "m2"); err != nil {
		t.Fatal(err)
	}
	if root, err := b.ChannelRoot("thread1"); err != nil || root != "forum1" {
		t.Fatalf("thread root %q %v", root, err)
	}
	if root, err := b.ChannelRoot("text1"); err != nil || root != "text1" {
		t.Fatalf("text root %q %v", root, err)
	}
	mu.Lock()
	calls := strings.Join(got, "\n")
	mu.Unlock()
	want := []string{
		"POST /api/v10/channels/c1/messages",
		"PUT /api/v10/channels/c1/messages/m1/reactions/%F0%9F%99%8B/@me",
		"PUT /api/v10/channels/c1/pins/m2",
		"GET /api/v10/channels/thread1",
		"GET /api/v10/channels/text1",
	}
	if calls != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", calls)
	}
}

// scriptedGateway says hello with helloD, waits for identify, then runs
// script on the connection.
func scriptedGateway(t *testing.T, helloD any, script func(*websocket.Conn)) {
	t.Helper()
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteJSON(map[string]any{"op": gatewayOpHello, "d": helloD})
		var id struct {
			Op int `json:"op"`
		}
		if conn.ReadJSON(&id) != nil || id.Op != gatewayOpIdentify {
			return
		}
		script(conn)
	}))
	t.Cleanup(srv.Close)
	prev := gatewayURL
	gatewayURL = "ws" + strings.TrimPrefix(srv.URL, "http")
	t.Cleanup(func() { gatewayURL = prev })
}

func TestGatewaySessionOps(t *testing.T) {
	t.Run("bad hello", func(t *testing.T) {
		scriptedGateway(t, map[string]any{"heartbeat_interval": 0}, func(*websocket.Conn) {})
		err := gatewaySession(context.Background(), "tok", IntentGuilds, func(GatewayEvent) {})
		if err == nil || !strings.Contains(err.Error(), "hello") {
			t.Fatalf("want hello error, got %v", err)
		}
	})
	t.Run("heartbeat request then reconnect", func(t *testing.T) {
		beat := make(chan map[string]any, 1)
		scriptedGateway(t, map[string]any{"heartbeat_interval": 60000}, func(c *websocket.Conn) {
			_ = c.WriteJSON(map[string]any{"op": gatewayOpDispatch, "s": 7, "t": "READY", "d": map[string]any{}})
			_ = c.WriteJSON(map[string]any{"op": gatewayOpHeartbeat})
			var hb map[string]any
			if c.ReadJSON(&hb) == nil {
				beat <- hb
			}
			_ = c.WriteJSON(map[string]any{"op": gatewayOpHeartbeatACK})
			_ = c.WriteJSON(map[string]any{"op": gatewayOpReconnect})
			_, _, _ = c.ReadMessage()
		})
		err := gatewaySession(context.Background(), "tok", IntentGuilds, func(GatewayEvent) {})
		if err == nil || !strings.Contains(err.Error(), "reconnect") {
			t.Fatalf("want reconnect error, got %v", err)
		}
		hb := <-beat
		if hb["op"] != float64(gatewayOpHeartbeat) || hb["d"] != float64(7) {
			t.Fatalf("heartbeat %v", hb)
		}
	})
	t.Run("invalid session", func(t *testing.T) {
		scriptedGateway(t, map[string]any{"heartbeat_interval": 60000}, func(c *websocket.Conn) {
			_ = c.WriteJSON(map[string]any{"op": gatewayOpInvalidSession, "d": false})
			_, _, _ = c.ReadMessage()
		})
		err := gatewaySession(context.Background(), "tok", IntentGuilds, func(GatewayEvent) {})
		if err == nil || !strings.Contains(err.Error(), "invalidated") {
			t.Fatalf("want invalid session error, got %v", err)
		}
	})
	t.Run("missed ack drops the connection", func(t *testing.T) {
		scriptedGateway(t, map[string]any{"heartbeat_interval": 20}, func(c *websocket.Conn) {
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			for {
				if _, _, err := c.ReadMessage(); err != nil {
					return
				}
			}
		})
		done := make(chan error, 1)
		go func() { done <- gatewaySession(context.Background(), "tok", IntentGuilds, func(GatewayEvent) {}) }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("want an error after a missed ACK")
			}
		case <-time.After(4 * time.Second):
			t.Fatal("zombie connection not dropped")
		}
	})
	t.Run("dial failure", func(t *testing.T) {
		prev := gatewayURL
		gatewayURL = "ws://127.0.0.1:1/"
		defer func() { gatewayURL = prev }()
		if err := gatewaySession(context.Background(), "tok", IntentGuilds, func(GatewayEvent) {}); err == nil || !strings.Contains(err.Error(), "dial") {
			t.Fatalf("want dial error, got %v", err)
		}
	})
}

func TestRunGatewayRejectsEmptyTokenAndReconnects(t *testing.T) {
	if err := RunGateway(context.Background(), "", IntentGuilds, func(GatewayEvent) {}, nil); err == nil {
		t.Fatal("empty token accepted")
	}
	if got := (&GatewayFatalError{Code: 4004}).Error(); !strings.Contains(got, "4004") {
		t.Fatalf("error text %q", got)
	}
	// A non-fatal close reconnects after the backoff; cancel during the wait.
	identified := make(chan map[string]any, 8)
	fakeGateway(t, websocket.CloseGoingAway, identified)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunGateway(ctx, "tok", IntentGuilds, func(GatewayEvent) {}, nil) }()
	<-identified
	<-identified
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("cancelled gateway returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("gateway did not stop on cancel")
	}
}

func TestAskRESTValidationAndErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v10/users/@me" {
			_, _ = w.Write([]byte(`{"id":"bot1"}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer ts.Close()
	b := newTestBot(ts, "")
	if _, err := b.ReplyTo("", "m", "x"); err == nil {
		t.Fatal("reply without channel accepted")
	}
	if err := b.AddReaction("c", "m", ""); err == nil {
		t.Fatal("reaction without emoji accepted")
	}
	if err := b.PinMessage("c", " "); err == nil {
		t.Fatal("pin without message accepted")
	}
	if _, err := b.ChannelRoot(""); err == nil {
		t.Fatal("root without channel accepted")
	}
	if _, err := b.ReplyTo("c", "m", "x"); err == nil {
		t.Fatal("reply 403 not reported")
	}
	if _, err := b.ChannelRoot("c"); err == nil {
		t.Fatal("root 403 not reported")
	}
	if id, err := b.SelfID(); err != nil || id != "bot1" {
		t.Fatalf("self id %q %v", id, err)
	}
}
