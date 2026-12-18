package hub

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/hubtunnel"
)

func TestAskThroughSpokeTunnel(t *testing.T) {
	t.Setenv(config.EnvAskRelayHives, config.AskRelayRegistered)
	t.Setenv(config.EnvAskRelayDisabledHives, "")
	t.Setenv("HIVE_HUB_TUNNEL_DISABLED", "")
	s, _ := newAskTestHub(t, true, &askFakeUpstream{})
	s.logger = slog.New(slog.DiscardHandler)
	s.selfService = newSelfServiceStore(filepath.Join(t.TempDir(), "self-service.json"))
	s.registerTunnelRoutes()
	const id = "byo-alice--home"
	const base = "/h/" + id + "/api/ask"
	key, err := s.selfService.register(SelfServiceHive{ID: id, Owner: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	report := &spoke.HubTunnelReport{Up: true}
	s.registry.Hives = []RegistryEntry{{ID: id, HubTunnel: report}}
	ask := func(method, path, user string) *httptest.ResponseRecorder {
		return askDo(s, method, path, `{"question":"Where is pause?"}`, user, nil)
	}
	assertUnreachable := func() {
		t.Helper()
		if w := ask(http.MethodPost, base, "alice"); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "Hive unreachable") {
			t.Fatalf("disconnected Ask = %d %s", w.Code, w.Body)
		}
	}
	assertUnreachable() // Stale positive heartbeat; no live connection.

	hub := httptest.NewServer(s.mux)
	defer hub.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	defer func() { cancel(); <-done }()
	var hits atomic.Int32
	go func() {
		defer close(done)
		hubtunnel.RunSpoke(ctx, hubtunnel.SpokeOptions{
			HubURL: hub.URL, HiveID: id, Key: key,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(hubtunnel.AskActorHeader) != "" {
					t.Error("generic tunnel forwarding passed a browser-supplied Ask identity")
				}
				http.NotFound(w, r)
			}),
			AllowedPrefixes: []string{"/api/contribute", "/"},
			AskHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.URL.Path != "/api/ask" || r.Method != http.MethodPost ||
					r.Header.Get(hubtunnel.AskActorHeader) != "alice" || r.Header.Get("Cookie") != "" {
					t.Errorf("unexpected spoke request: %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("Set-Cookie", "spoke=should-not-be-forwarded")
				_, _ = io.WriteString(w, `{"outcome":"ok","answer":"From the spoke"}`)
			}),
		})
	}()
	testutil.Eventually(t, 5*time.Second, func() bool { return s.tunnels.Connected(id) }, "spoke tunnel not connected")

	for _, tc := range []struct {
		method, path, user string
		status             int
	}{
		{http.MethodPost, base, "", http.StatusUnauthorized},
		{http.MethodPost, base, "bob", http.StatusForbidden},
		{http.MethodGet, base + "/stats", "alice", http.StatusNotFound},
		{http.MethodPut, base, "alice", http.StatusNotFound},
	} {
		if w := ask(tc.method, tc.path, tc.user); w.Code != tc.status {
			t.Errorf("%s %s as %q = %d, want %d", tc.method, tc.path, tc.user, w.Code, tc.status)
		}
	}
	if w := askDo(s, http.MethodPost, base, `{"question":"q?"}`, "alice", func(r *http.Request) {
		r.Header.Set("Origin", "https://other.example.com")
	}); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin Ask = %d, want 403", w.Code)
	}
	if w := ask(http.MethodGet, "/h/"+id+"/ask", "alice"); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), `data-ask-base="`+base+`"`) ||
		!strings.Contains(w.Body.String(), `data-ask-docs="https://docs.hivecommons.dev/"`) {
		t.Fatalf("Ask page = %d %s", w.Code, w.Body)
	}
	w := askDo(s, http.MethodPost, base, `{"question":"Where is pause?"}`, "alice", func(r *http.Request) {
		r.Header.Set(hubtunnel.AskActorHeader, "bob")
		r.AddCookie(&http.Cookie{Name: "other", Value: "not-for-the-spoke"})
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "From the spoke") || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("connected Ask = %d %s", w.Code, w.Body)
	}
	if hits.Load() != 1 {
		t.Fatalf("Ask handler got %d calls, want 1", hits.Load())
	}
	w = askDo(s, http.MethodGet, base+"/stats", "", "alice", func(r *http.Request) {
		r.Header.Set(hubtunnel.AskActorHeader, "alice")
	})
	if w.Code != http.StatusNotFound {
		t.Fatalf("Ask stats = %d, want 404", w.Code)
	}

	s.mu.Lock()
	s.registry.Hives[0].HubTunnel = &spoke.HubTunnelReport{Up: false}
	s.mu.Unlock()
	assertUnreachable() // Live socket, but the latest heartbeat reports down.
	s.mu.Lock()
	s.registry.Hives[0].HubTunnel = report
	s.mu.Unlock()

	cancel()
	<-done
	testutil.Eventually(t, 5*time.Second, func() bool { return !s.tunnels.Connected(id) }, "spoke tunnel not disconnected")
	assertUnreachable()
}
