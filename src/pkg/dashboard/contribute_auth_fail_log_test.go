package dashboard

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/hivecommons/hive/internal/testutil"
)

// TestContributeWS24132_InvalidTokenFailuresAreLoggedOnce: a relay that keeps
// connecting with an unknown registration token must leave one rate-limited
// INFO summary with the count and the reason, never the token itself.
func TestContributeWS24132_InvalidTokenFailuresAreLoggedOnce(t *testing.T) {
	old := authFailSummaryWindow
	authFailSummaryWindow = 300 * time.Millisecond
	t.Cleanup(func() { authFailSummaryWindow = old })

	s, ts := setupWSTest(t)
	defer ts.Close()
	logs := &lockedBuffer{}
	s.contributeHub.logger = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	const secret = "hive_unknown_token_value_24132"
	const attempts = 5
	for i := 0; i < attempts; i++ {
		conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts), nil)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		readMsg(t, conn) // auth_challenge
		conn.WriteJSON(WSMessage{Type: "auth_response", RegistrationToken: secret, CLIBackend: "claude"})
		if m := readMsg(t, conn); m.Type != "auth_failed" {
			t.Fatalf("expected auth_failed, got %s", m.Type)
		}
		conn.Close()
	}

	testutil.Eventually(t, 5*time.Second, func() bool {
		return strings.Contains(logs.String(), "relay auth failures")
	}, "#24132: no relay auth failures summary was logged:\n%s", logs.String())
	out := logs.String()
	if n := strings.Count(out, "relay auth failures"); n != 1 {
		t.Fatalf("#24132: want exactly 1 summary line, got %d:\n%s", n, out)
	}
	if !strings.Contains(out, "count=5") || !strings.Contains(out, "cli_backend=claude") || !strings.Contains(out, "token_fingerprint=") {
		t.Fatalf("#24132: summary lacks count, backend or fingerprint:\n%s", out)
	}
	if strings.Contains(out, secret) {
		t.Fatalf("#24132: the registration token leaked into the log:\n%s", out)
	}
}
