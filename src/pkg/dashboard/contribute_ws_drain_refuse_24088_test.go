package dashboard

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/pkg/agentaudit"
)

// hivecommons/hive#24088: after the shutdown drain closed every relay socket,
// the terminating pod kept upgrading and authenticating relay reconnects until
// the process exited. A relay that reconnected fast could land on the dying pod
// again and be dropped a second time, with no close frame and no
// relay_disconnected row. These tests drive real sockets through HandleWS.

// relayConnectedRecorded reports whether the audit log holds a relay_connected
// row for user.
func relayConnectedRecorded(t *testing.T, s *Server, user string) bool {
	t.Helper()
	for _, e := range relayAuditEntries(t, s.contributeHub, agentaudit.AuditRelayConnected) {
		if e.User == user {
			return true
		}
	}
	return false
}

// TestDrainForShutdownRefusesNewRelayUpgrades is the reconnect the issue
// observed: one relay is connected, the hub drains, and a relay with valid
// credentials dials again. The draining hub must refuse the upgrade with 503
// and a Retry-After, and must never authenticate it.
func TestDrainForShutdownRefusesNewRelayUpgrades(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	_, conns := registerAndDialContributor(t, s, ts, "drain-connected", 1)
	defer conns[0].Close()
	lateToken, lateID := registerWSUser(t, s, "drain-reconnect")

	if n := s.contributeHub.DrainForShutdown(); n != 1 {
		t.Fatalf("DrainForShutdown() = %d, want 1", n)
	}

	conn, resp, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err == nil {
		defer conn.Close()
		readMsg(t, conn) // auth_challenge
		if werr := conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: lateToken, CLIBackend: "claude"}); werr != nil {
			t.Fatalf("draining hub upgraded a new relay socket (auth write: %v); want 503", werr)
		}
		t.Fatalf("draining hub upgraded a new relay socket and answered its auth with %q; want the upgrade refused with 503",
			readMsg(t, conn).Type)
	}
	if !errors.Is(err, websocket.ErrBadHandshake) || resp == nil {
		t.Fatalf("dial after drain: err=%v, want a refused handshake with a response", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("refused upgrade status = %d, want 503", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != wsDrainRetryAfterSeconds {
		t.Errorf("refused upgrade Retry-After = %q, want %q", got, wsDrainRetryAfterSeconds)
	}
	if relayConnectedRecorded(t, s, "drain-reconnect") {
		t.Error("a relay_connected row was recorded for a relay refused by the draining hub")
	}
	if tiers := liveTrustTiers(s, lateID); len(tiers) != 0 {
		t.Errorf("relay refused by the draining hub is registered: %v", tiers)
	}
}

// TestDrainForShutdownRefusesHandshakeInFlight covers a socket that upgraded
// BEFORE the drain but sends its auth_response after it. The drain's snapshot
// cannot see it, because h.connections gains an entry only on authentication,
// so without a check at registration it is admitted into the exiting hub and
// later dropped without a close frame. It must get the drain's own 1012 close
// instead of auth_ok.
func TestDrainForShutdownRefusesHandshakeInFlight(t *testing.T) {
	s, ts := setupWSTest(t)
	defer ts.Close()
	token, id := registerWSUser(t, s, "drain-inflight")

	conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
	if err != nil {
		t.Fatalf("dial before drain: %v", err)
	}
	defer conn.Close()
	if m := readMsg(t, conn); m.Type != "auth_challenge" {
		t.Fatalf("first frame = %q, want auth_challenge", m.Type)
	}

	s.contributeHub.DrainForShutdown()

	if err := conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: token, CLIBackend: "claude"}); err != nil {
		t.Fatalf("auth write: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err == nil {
		t.Fatalf("draining hub answered an in-flight auth_response with %s; want the socket closed with 1012", raw)
	}
	var ce *websocket.CloseError
	if !errors.As(err, &ce) || ce.Code != websocket.CloseServiceRestart || ce.Text != wsDrainReason {
		t.Fatalf("in-flight handshake ended with %v; want close 1012 %q", err, wsDrainReason)
	}
	if relayConnectedRecorded(t, s, "drain-inflight") {
		t.Error("a relay_connected row was recorded for a handshake refused by the draining hub")
	}
	if tiers := liveTrustTiers(s, id); len(tiers) != 0 {
		t.Errorf("handshake refused by the draining hub is registered: %v", tiers)
	}
}
