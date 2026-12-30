package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// relayPeerConn registers a live connection on hub the way the handshake
// would: profile identity plus client-declared relay capabilities.
func relayPeerConn(hub *ContributeWSHub, id string, profile *ContributorProfile, caps []string) *ContributorConnection {
	conn := &ContributorConnection{
		connID:       id,
		profile:      profile,
		capabilities: &ContributorCapabilities{RelayCapabilities: caps},
		lastPong:     time.Now(),
		connectedAt:  time.Now(),
	}
	hub.mu.Lock()
	hub.connections[id] = conn
	hub.mu.Unlock()
	return conn
}

// TestContributeRelayPeers pins the tiny Settings > Extensions endpoint
// (hivecommons/hive#28841): one row per connected relay carrying only the
// contributor's public name and the declared relay capabilities — never the
// work rows, prompt previews or policy the full fleet snapshot carries.
func TestContributeRelayPeers(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	// registerContributeRoutes closes any existing hub and starts a fresh one,
	// so register first and seed connections on the hub it leaves behind.
	s.registerContributeRoutes()
	t.Cleanup(func() { s.contributeHub.Close() })
	relayPeerConn(s.contributeHub, "c1",
		&ContributorProfile{GitHubUsername: "alice", ContributorID: "c-alice"},
		[]string{"ext-exec/flue", "run-stage"})
	// A relay with no username falls back to its contributor id; one with no
	// profile at all renders as a bare "peer" row with no capabilities.
	relayPeerConn(s.contributeHub, "c2",
		&ContributorProfile{ContributorID: "c-bob"}, nil)
	relayPeerConn(s.contributeHub, "c3", nil, []string{"run-stage"})

	req := httptest.NewRequest(http.MethodGet, "/api/contribute/relay-peers", nil)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Peers []RelayPeerSummary `json:"peers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if len(resp.Peers) != 3 {
		t.Fatalf("peers = %d rows, want 3 (one per connection): %+v", len(resp.Peers), resp.Peers)
	}
	want := []RelayPeerSummary{
		{Name: "alice", Capabilities: []string{"ext-exec/flue", "run-stage"}},
		{Name: "c-bob"},
		{Capabilities: []string{"run-stage"}},
	}
	// The hub walks a map, so row order is unspecified: match by name.
	got := map[string]string{}
	for _, p := range resp.Peers {
		got[p.Name] = strings.Join(p.Capabilities, ",")
	}
	for _, w := range want {
		caps, ok := got[w.Name]
		if !ok {
			t.Errorf("no row named %q in %+v", w.Name, resp.Peers)
		} else if caps != strings.Join(w.Capabilities, ",") {
			t.Errorf("row %q capabilities = %q, want %v", w.Name, caps, w.Capabilities)
		}
	}
	// The answer is the projection, not the fleet: no other top-level key may
	// ride along (the tab used to pay for the whole snapshot here).
	var top map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &top); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if len(top) != 1 {
		t.Errorf("response has %d top-level keys, want exactly peers: %v", len(top), top)
	}
	for _, banned := range []string{"work", "policy", "prompt_preview", "pane_tail"} {
		if strings.Contains(w.Body.String(), banned) {
			t.Errorf("response leaks fleet-snapshot field %q: %s", banned, w.Body.String())
		}
	}
}

// TestContributeRelayPeersEmptyHub pins the no-hub / no-connections shape:
// peers must be a present, empty array so the tab renders "None connected."
// rather than treating a missing key as an error.
func TestContributeRelayPeersEmptyHub(t *testing.T) {
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()

	req := httptest.NewRequest(http.MethodGet, "/api/contribute/relay-peers", nil)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if body := strings.TrimSpace(w.Body.String()); body != `{"peers":[]}` {
		t.Errorf("empty fleet body = %s, want {\"peers\":[]}", body)
	}
}
