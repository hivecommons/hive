package rossoctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux"
)

// A deliberately stateful wire fixture: using one session twice would expose
// the first run's conversation to the second, just like resuming in moca.
// Keep the release header literal so a pin change must review this fixture.
func harness(t *testing.T, turn func(http.ResponseWriter, *http.Request, string, string)) *httptest.Server {
	t.Helper()
	var sessions atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "" {
			t.Error("health probe sent credentials")
		}
		w.Header().Set("X-Moca-Version", "v0.12.1")
		fmt.Fprint(w, "ok")
	})
	mux.HandleFunc("POST /v1/sessions", func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil || string(body) != "{}" || req.Header.Get("Authorization") != "Bearer control-token" {
			t.Error("session creation did not request a fresh session using the control-plane token")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id := fmt.Sprintf("session-%d", sessions.Add(1))
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"sessionId": id, "token": id + "-token"})
	})
	mux.HandleFunc("POST /turn", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Prompt     string `json:"prompt"`
			ID         string `json:"sessionId"`
			Detachable bool   `json:"detachable"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.ID == "" || body.Detachable ||
			req.Header.Get("Authorization") != "Bearer "+body.ID+"-token" || req.Header.Get("Accept") != "text/event-stream" {
			t.Error("turn did not use a session-scoped bearer and non-detachable stream")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		turn(w, req, body.ID, body.Prompt)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func pilot(t *testing.T, s *httptest.Server) *Runtime {
	t.Helper()
	rt, err := New(s.URL, s.URL, "control-token", "quality")
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func answer(w io.Writer, id, text string) {
	fmt.Fprintf(w, "event: text\ndata: {\"type\":\"text\",\"delta\":%s}\n\n", jsonString(text))
	fmt.Fprintf(w, "event: done\ndata: {\"type\":\"done\",\"sessionId\":%q,\"stopReason\":\"stop\"}\n\n", id)
}

func jsonString(s string) []byte {
	b, _ := json.Marshal(s)
	return b
}

func TestMocaContractR1FreshContext(t *testing.T) {
	var mu sync.Mutex
	history := map[string]string{}
	s := harness(t, func(w http.ResponseWriter, _ *http.Request, id, prompt string) {
		mu.Lock()
		defer mu.Unlock()
		previous := history[id]
		history[id] = prompt
		if previous == "" {
			answer(w, id, "clean: "+prompt)
		} else {
			answer(w, id, "resumed: "+previous)
		}
	})
	rt := pilot(t, s)
	var life crux.Lifecycle = rt
	var kicker crux.Kicker = rt
	var obs crux.Observer = rt
	if err := kicker.SendKick("quality", "before start"); err == nil {
		t.Fatal("stopped agent accepted a kick")
	}
	if err := life.Start(t.Context(), "quality"); err != nil {
		t.Fatal(err)
	}
	for _, prompt := range []string{"first run", "second run"} {
		if err := kicker.SendKick("quality", prompt); err != nil {
			t.Fatal(err)
		}
		if got, err := obs.CaptureFullLog("quality"); err != nil || got != "clean: "+prompt {
			t.Fatalf("%s: transcript %q, err %v", prompt, got, err)
		}
	}
	logs, err := kicker.ListKickLogs("quality")
	if err != nil || len(logs) != 2 {
		t.Fatalf("kick logs: %v, err %v", logs, err)
	}
	if got, err := kicker.ReadKickLog("quality", logs[1].ID); err != nil || got != "clean: first run" {
		t.Fatalf("first run archive: %q, err %v", got, err)
	}
	// A new adapter can run from its explicit input, without any prior
	// adapter state. This is a restart probe, not proof of all of R4.
	fresh := pilot(t, s)
	if err := fresh.RestartWithBootstrap(t.Context(), "quality", "project instructions"); err != nil {
		t.Fatal(err)
	}
	if got, err := fresh.CaptureFullLog("quality"); err != nil || got != "clean: project instructions" {
		t.Fatalf("cold restart transcript: %q, err %v", got, err)
	}
	t.Log("R1 pass at the pinned HTTP boundary: consecutive kicks never resumed the fixture's prior conversation")
	t.Log("R2 gap: no CLI persistent memory drain or wipe; R3 gap: no run resume; R4 gap: no project-context recovery demonstrated")
}

func TestMocaRejectsOverlappingKickAndCancelsOnQuiesce(t *testing.T) {
	for _, action := range []string{"pause", "stop", "restart"} {
		t.Run(action, func(t *testing.T) {
			started, disconnected := make(chan struct{}), make(chan struct{})
			type result struct{ event, detail string }
			events := make(chan result, 4)
			var requests atomic.Int32
			s := harness(t, func(w http.ResponseWriter, req *http.Request, id, prompt string) {
				if requests.Add(1) != 1 {
					answer(w, id, prompt)
					return
				}
				fmt.Fprint(w, ": keepalive\n\n")
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Error(err)
				}
				close(started)
				select {
				case <-req.Context().Done():
					close(disconnected)
				case <-time.After(3 * time.Second):
					t.Error("turn's request was not canceled")
				}
			})
			rt := pilot(t, s)
			t.Cleanup(func() { _ = rt.Stop("quality") })
			rt.SetKickObserver(func(_, event, detail string) { events <- result{event, detail} })
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := rt.Start(ctx, "quality"); err != nil {
				t.Fatal(err)
			}
			if ok, err := rt.SendKickAsync("quality", "hold open"); !ok || err != nil {
				t.Fatalf("async kick = %t, %v", ok, err)
			}
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("no turn started")
			}
			if d, _ := rt.KickDispatchState("quality"); !d.Pending() {
				t.Fatalf("active dispatch = %+v", d)
			}
			if err := rt.SendKick("quality", "overlap"); !errors.Is(err, crux.ErrAgentBusy) {
				t.Fatalf("overlapping kick error = %v", err)
			}
			var want crux.ProcessState
			var err error
			switch action {
			case "pause":
				err, want = rt.PauseBy("quality", "operator", "maintenance", "owner"), crux.StatePaused
			case "stop":
				err, want = rt.Stop("quality"), crux.StateStopped
			case "restart":
				err, want = rt.Restart(ctx, "quality"), crux.StateIdle
			}
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-disconnected:
			case <-ctx.Done():
				t.Fatal("server did not see the disconnect")
			}
			select {
			case ev := <-events:
				if ev.event != crux.KickEventArchived || !strings.HasPrefix(ev.detail, "failed") {
					t.Fatalf("cancellation event = %+v", ev)
				}
			case <-ctx.Done():
				t.Fatal("canceled kick did not settle")
			}
			if p, err := rt.GetStatusFast("quality"); err != nil || p.State != want || p.LastKickError == "" {
				t.Fatalf("state after %s: %+v, err %v", action, p, err)
			}
			if action != "restart" && rt.ValidateKick("quality") == nil {
				t.Fatalf("%s left the agent kickable", action)
			}
			if err := rt.Resume(ctx, "quality", "operator", "ready"); err != nil {
				t.Fatal(err)
			}
			if err := rt.SendKickWithSource("quality", "new turn", "test-source"); err != nil {
				t.Fatal(err)
			}
			select {
			case ev := <-events:
				if ev.event != crux.KickEventDelivered || ev.detail != "test-source" {
					t.Fatalf("delivery event = %+v", ev)
				}
			case <-ctx.Done():
				t.Fatal("successful kick did not emit a delivery event")
			}
		})
	}
}

func TestMocaFailsClosedOnVersionAndRedirect(t *testing.T) {
	for _, redirect := range []bool{false, true} {
		t.Run(fmt.Sprintf("redirect=%t", redirect), func(t *testing.T) {
			var unexpected atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path != "/health" {
					unexpected.Add(1)
					http.Error(w, "unexpected request", http.StatusBadRequest)
					return
				}
				if redirect {
					http.Redirect(w, req, "/other-host", http.StatusTemporaryRedirect)
					return
				}
				w.Header().Set("X-Moca-Version", "v0.12.0")
			}))
			defer s.Close()
			rt := pilot(t, s)
			if err := rt.Start(t.Context(), "quality"); err != nil {
				t.Fatal(err)
			}
			if err := rt.SendKick("quality", "contains project data"); err == nil || unexpected.Load() != 0 {
				t.Fatalf("preflight refusal: kick err=%v, unexpected requests=%d", err, unexpected.Load())
			}
		})
	}
	if _, err := New("http://control.example.com", "https://harness.example.com", "control-token", "quality"); err == nil {
		t.Fatal("accepted a cleartext non-loopback endpoint")
	}
}

func TestMocaRequiresTerminalEventFromTheNewSession(t *testing.T) {
	for name, terminal := range map[string]string{
		"truncated":      "",
		"wrong session":  `{"type":"done","sessionId":"previous-session","stopReason":"stop"}`,
		"model failure":  `{"type":"error","sessionId":"session-1","stopReason":"error","errorMessage":"secret in error"}`,
		"length limit":   `{"type":"done","sessionId":"session-1","stopReason":"length"}`,
		"token limit":    `{"type":"done","sessionId":"session-1","stopReason":"max_tokens"}`,
		"unknown reason": `{"type":"done","sessionId":"session-1","stopReason":"unknown"}`,
		"invalid JSON":   `{"type":`,
	} {
		t.Run(name, func(t *testing.T) {
			s := harness(t, func(w http.ResponseWriter, _ *http.Request, _, _ string) {
				fmt.Fprint(w, "data: {\"type\":\"text\",\"delta\":\"partial output\"}\n\n")
				if terminal != "" {
					fmt.Fprintf(w, "data: %s\n\n", terminal)
				}
			})
			rt := pilot(t, s)
			if err := rt.Start(t.Context(), "quality"); err != nil {
				t.Fatal(err)
			}
			if err := rt.SendKick("quality", "do work"); err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("bad terminal frame: %v", err)
			}
			if d, _ := rt.KickDispatchState("quality"); d.Phase != crux.KickPhaseFailed {
				t.Fatalf("failed kick dispatch = %+v", d)
			}
		})
	}
}

func TestMocaArchiveBoundsAndRedaction(t *testing.T) {
	s := harness(t, func(w http.ResponseWriter, _ *http.Request, id, prompt string) {
		fmt.Fprint(w, "data: {\"type\":\"text\",\"delta\":\"control-\"}\n\n")
		answer(w, id, "token "+id+"-token\n"+prompt)
	})
	rt := pilot(t, s)
	if err := rt.Start(t.Context(), "quality"); err != nil {
		t.Fatal(err)
	}
	if output, err := rt.GetBufferOutput("quality", 1); err != nil || len(output) != 0 {
		t.Fatalf("output before first kick = %q, %v", output, err)
	}
	for i := 0; i <= archiveLimit; i++ {
		if err := rt.SendKick("quality", fmt.Sprintf("kick %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	logs, err := rt.ListKickLogs("quality")
	if err != nil || len(logs) != archiveLimit || logs[0].ID != "9" || logs[len(logs)-1].ID != "2" {
		t.Fatalf("archive order/retention = %+v, %v", logs, err)
	}
	if _, err := rt.ReadKickLog("quality", "1"); err == nil {
		t.Fatal("evicted archive entry remained readable")
	}
	if got, err := rt.ReadKickLog("quality", logs[0].ID); err != nil || got != "[REDACTED] [REDACTED]\nkick 8" {
		t.Fatalf("archive = %q, %v", got, err)
	}
	if output, err := rt.GetBufferOutput("quality", 1); err != nil || len(output) != 1 || output[0] != "kick 8" {
		t.Fatalf("last line = %q, %v", output, err)
	}
	if p := rt.AllStatuses()["quality"]; p == nil || p.LastKick == nil || !p.HasLaunched || p.State != crux.StateIdle {
		t.Fatalf("completed agent status = %+v", p)
	}
}

func TestMocaPauseCannotBeClearedByStartOrRestart(t *testing.T) {
	s := harness(t, func(w http.ResponseWriter, _ *http.Request, id, prompt string) {
		answer(w, id, prompt)
	})
	rt := pilot(t, s)
	if err := rt.Start(t.Context(), "quality"); err != nil {
		t.Fatal(err)
	}
	if err := rt.Pause("quality", "operator", "maintenance"); err != nil {
		t.Fatal(err)
	}
	if !rt.IsPaused("quality") {
		t.Fatal("operator pause was not visible")
	}
	for name, start := range map[string]func(context.Context, string) error{
		"start":   rt.Start,
		"restart": rt.Restart,
		"model change": func(ctx context.Context, name string) error {
			return rt.RestartAfterModelChange(ctx, name, "new-model")
		},
	} {
		if err := start(t.Context(), "quality"); err == nil || !rt.IsPaused("quality") {
			t.Fatalf("%s lifted the operator pause: %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := rt.Resume(ctx, "quality", "operator", "ready"); !errors.Is(err, context.Canceled) || !rt.IsPaused("quality") {
		t.Fatalf("canceled resume changed the pause: %v", err)
	}
	if err := rt.Resume(t.Context(), "quality", "operator", "ready"); err != nil || rt.IsPaused("quality") {
		t.Fatalf("explicit resume did not lift the pause: %v", err)
	}
}

func TestMocaRejectsInvalidEndpoints(t *testing.T) {
	for name, endpoints := range map[string][3]string{
		"relative control": {"/control", "https://harness.example", "token"},
		"harness query":    {"https://control.example", "https://harness.example?q=1", "token"},
		"credentials":      {"https://user:pass@control.example", "https://harness.example", "token"},
		"blank token":      {"https://control.example", "https://harness.example", " "},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := New(endpoints[0], endpoints[1], endpoints[2], "quality"); err == nil {
				t.Fatal("accepted invalid endpoint configuration")
			}
		})
	}
}

func TestMocaRejectsInvalidSessionAndTurnResponses(t *testing.T) {
	for _, name := range []string{"session HTTP failure", "missing session token", "turn HTTP failure", "wrong content type"} {
		t.Run(name, func(t *testing.T) {
			var turns atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Moca-Version", MocaVersion)
			})
			mux.HandleFunc("POST /v1/sessions", func(w http.ResponseWriter, _ *http.Request) {
				switch name {
				case "session HTTP failure":
					w.WriteHeader(http.StatusServiceUnavailable)
				case "missing session token":
					fmt.Fprint(w, `{"sessionId":"session-1"}`)
				default:
					fmt.Fprint(w, `{"sessionId":"session-1","token":"session-token"}`)
				}
			})
			mux.HandleFunc("POST /turn", func(w http.ResponseWriter, _ *http.Request) {
				turns.Add(1)
				if name == "turn HTTP failure" {
					w.WriteHeader(http.StatusServiceUnavailable)
				} else {
					w.Header().Set("Content-Type", "application/json")
					answer(w, "session-1", "not an SSE response")
				}
			})
			s := httptest.NewServer(mux)
			t.Cleanup(s.Close)
			rt := pilot(t, s)
			if err := rt.Start(t.Context(), "quality"); err != nil {
				t.Fatal(err)
			}
			if err := rt.SendKick("quality", "do work"); err == nil {
				t.Fatal("invalid response marked the kick delivered")
			}
			if strings.Contains(name, "session") && turns.Load() != 0 {
				t.Fatal("sent a turn without a valid session")
			}
		})
	}
}
