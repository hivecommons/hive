package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// A minimal Discord gateway client for the Ask front-end (pkg/askdiscord,
// #22099): identify, heartbeat, dispatch, reconnect. It never resumes a
// session; a dropped connection identifies again, which Discord allows far
// more often than a healthy bot reconnects.

// gatewayURL is the gateway endpoint; tests point it at a local server.
var gatewayURL = "wss://gateway.discord.gg/?v=10&encoding=json"

// Gateway intents the Ask front-end uses. Neither is privileged: without the
// Message Content intent Discord delivers message text only for messages that
// mention the bot, which is exactly the Ask trigger.
const (
	IntentGuilds        = 1 << 0
	IntentGuildMessages = 1 << 9
	// IntentMessageContent is the privileged intent the inbound issue
	// intake's all_messages mode needs (intake.discord.channels[].all_
	// messages): with it Discord delivers the text of every message in the
	// watched channels, not only the ones that mention the bot. The
	// application owner toggles it in the Discord developer portal.
	IntentMessageContent = 1 << 15
)

const (
	gatewayOpDispatch       = 0
	gatewayOpHeartbeat      = 1
	gatewayOpIdentify       = 2
	gatewayOpReconnect      = 7
	gatewayOpInvalidSession = 9
	gatewayOpHello          = 10
	gatewayOpHeartbeatACK   = 11

	gatewayReadLimit = 1 << 20
	// gatewayBackoffMin and gatewayBackoffMax bound the reconnect wait.
	gatewayBackoffMin = time.Second
	gatewayBackoffMax = time.Minute
	// gatewayStableAfter resets the backoff once a session has lasted this
	// long.
	gatewayStableAfter = time.Minute
)

// GatewayEvent is one dispatch: its type (MESSAGE_CREATE, READY, ...) and
// raw data.
type GatewayEvent struct {
	Type string
	Data json.RawMessage
}

// GatewayFatalError is a close code that reconnecting cannot fix (bad token,
// disallowed intents, ...).
type GatewayFatalError struct {
	Code int
}

func (e *GatewayFatalError) Error() string {
	return fmt.Sprintf("discord gateway closed with fatal code %d", e.Code)
}

// fatalCloseCodes are the gateway close codes Discord documents as not
// reconnectable.
var fatalCloseCodes = map[int]bool{4004: true, 4010: true, 4011: true, 4012: true, 4013: true, 4014: true}

type gatewayPayload struct {
	Op int             `json:"op"`
	D  json.RawMessage `json:"d,omitempty"`
	S  *int64          `json:"s,omitempty"`
	T  string          `json:"t,omitempty"`
}

// RunGateway keeps a gateway connection open until ctx ends, calling handle
// for every dispatch from the read loop: handle must not block. It returns
// nil when ctx ends and a *GatewayFatalError when Discord refuses the
// session for good.
func RunGateway(ctx context.Context, token string, intents int, handle func(GatewayEvent), logger *slog.Logger) error {
	if token == "" {
		return errors.New("discord gateway: token not configured")
	}
	if logger == nil {
		logger = slog.Default()
	}
	backoff := gatewayBackoffMin
	for {
		started := time.Now()
		err := gatewaySession(ctx, token, intents, handle)
		if ctx.Err() != nil {
			return nil
		}
		var fatal *GatewayFatalError
		if errors.As(err, &fatal) {
			return err
		}
		if time.Since(started) > gatewayStableAfter {
			backoff = gatewayBackoffMin
		}
		logger.Info("discord gateway reconnecting", "error", err, "wait", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if backoff *= 2; backoff > gatewayBackoffMax {
			backoff = gatewayBackoffMax
		}
	}
}

// gatewaySession runs one connection until it fails, Discord asks for a
// reconnect, or ctx ends.
func gatewaySession(ctx context.Context, token string, intents int, handle func(GatewayEvent)) error {
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, gatewayURL, nil)
	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}
	defer conn.Close()
	conn.SetReadLimit(gatewayReadLimit)
	sessCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-sessCtx.Done()
		_ = conn.Close()
	}()

	var writeMu sync.Mutex
	send := func(p any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(p)
	}

	var hello gatewayPayload
	if err := conn.ReadJSON(&hello); err != nil {
		return gatewayReadError(err)
	}
	var hd struct {
		HeartbeatInterval int64 `json:"heartbeat_interval"`
	}
	if hello.Op != gatewayOpHello || json.Unmarshal(hello.D, &hd) != nil || hd.HeartbeatInterval <= 0 {
		return errors.New("gateway did not say hello")
	}
	identify := map[string]any{"op": gatewayOpIdentify, "d": map[string]any{
		"token":      token,
		"intents":    intents,
		"properties": map[string]string{"os": "linux", "browser": "hive", "device": "hive"},
	}}
	if err := send(identify); err != nil {
		return fmt.Errorf("identify: %w", err)
	}

	var (
		seqMu sync.Mutex
		seq   *int64
		acked = true
	)
	heartbeat := func() error {
		seqMu.Lock()
		s := seq
		acked = false
		seqMu.Unlock()
		return send(map[string]any{"op": gatewayOpHeartbeat, "d": s})
	}
	go func() {
		t := time.NewTicker(time.Duration(hd.HeartbeatInterval) * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-sessCtx.Done():
				return
			case <-t.C:
				seqMu.Lock()
				missed := !acked
				seqMu.Unlock()
				// A missed ACK means a zombie connection: drop it.
				if missed || heartbeat() != nil {
					cancel()
					return
				}
			}
		}
	}()

	for {
		var p gatewayPayload
		if err := conn.ReadJSON(&p); err != nil {
			return gatewayReadError(err)
		}
		if p.S != nil {
			seqMu.Lock()
			seq = p.S
			seqMu.Unlock()
		}
		switch p.Op {
		case gatewayOpDispatch:
			handle(GatewayEvent{Type: p.T, Data: p.D})
		case gatewayOpHeartbeat:
			if err := heartbeat(); err != nil {
				return err
			}
		case gatewayOpHeartbeatACK:
			seqMu.Lock()
			acked = true
			seqMu.Unlock()
		case gatewayOpReconnect:
			return errors.New("gateway asked to reconnect")
		case gatewayOpInvalidSession:
			return errors.New("gateway invalidated the session")
		}
	}
}

func gatewayReadError(err error) error {
	var ce *websocket.CloseError
	if errors.As(err, &ce) && fatalCloseCodes[ce.Code] {
		return &GatewayFatalError{Code: ce.Code}
	}
	return fmt.Errorf("read: %w", err)
}
