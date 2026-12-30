package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// readinessServer is a Server with the config dependency present, so the only
// blockers under test are the readiness gate itself.
func readinessServer() *Server {
	s := newTestServer()
	s.deps = &Dependencies{Config: &config.Config{}}
	return s
}

func probe(t *testing.T, s *Server, path string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s returned undecodable body %q: %v", path, rec.Body.String(), err)
	}
	return rec.Code, body
}

func readinessReasons(t *testing.T, body map[string]any) string {
	t.Helper()
	raw, ok := body["reasons"].([]any)
	if !ok {
		t.Fatalf("/api/readyz body has no reasons array: %v", body)
	}
	var out []string
	for _, r := range raw {
		out = append(out, r.(string))
	}
	return strings.Join(out, "; ")
}

// TestReadyzGateOpensInOrder walks the gate through every milestone: it must be
// 503 at each point until the hive has finished booting AND the listener is
// accepting, and 200 only then.
func TestReadyzGateOpensInOrder(t *testing.T) {
	s := readinessServer()

	code, body := probe(t, s, ReadinessPath)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("fresh server: %s = %d, want 503", ReadinessPath, code)
	}
	if got := readinessReasons(t, body); !strings.Contains(got, "dashboard not marked ready") {
		t.Errorf("fresh server reasons = %q, want the not-ready blocker", got)
	}

	// MarkReady is the /api/health signal, not readiness: it must NOT open
	// /api/readyz. This is the regression that took a hive offline.
	s.MarkReady()
	if code, _ := probe(t, s, "/api/health"); code != http.StatusOK {
		t.Fatalf("/api/health after MarkReady = %d, want 200", code)
	}
	code, _ = probe(t, s, ReadinessPath)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("%s after MarkReady but before boot completion = %d, want 503", ReadinessPath, code)
	}

	// Boot complete, listener still unbound (Start has not returned from
	// net.Listen yet): still not Ready.
	s.MarkServing()
	code, body = probe(t, s, ReadinessPath)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("%s after MarkServing but before listener bind = %d, want 503", ReadinessPath, code)
	}
	if got := readinessReasons(t, body); !strings.Contains(got, "http listener not bound") {
		t.Errorf("pre-bind reasons = %q, want the listener blocker", got)
	}

	// Bound: now, and only now, Ready.
	s.MarkListenerBound()
	code, body = probe(t, s, ReadinessPath)
	if code != http.StatusOK {
		t.Fatalf("%s after boot + bind = %d (%v), want 200", ReadinessPath, code, body)
	}
	if body["status"] != "ready" {
		t.Errorf("ready body status = %v, want ready", body["status"])
	}
}

// TestReadyzFlipsBackWhenDependencyLost covers the runtime half: a gate that
// opened must close again when a required dependency goes away.
func TestReadyzFlipsBackWhenDependencyLost(t *testing.T) {
	s := readinessServer()
	s.MarkReady()
	s.MarkServing()
	s.MarkListenerBound()
	if code, _ := probe(t, s, ReadinessPath); code != http.StatusOK {
		t.Fatalf("%s baseline = %d, want 200", ReadinessPath, code)
	}

	// The HTTP listener died: the pod is no longer serving.
	s.MarkListenerStopped("http listener stopped: test")
	code, body := probe(t, s, ReadinessPath)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("%s after listener stop = %d, want 503", ReadinessPath, code)
	}
	if got := readinessReasons(t, body); !strings.Contains(got, "http listener stopped") {
		t.Errorf("listener-stop reasons = %q, want the stop reason", got)
	}

	// Restore the listener, then lose config: readiness must fail again.
	s.MarkServing()
	s.MarkListenerBound()
	if code, _ := probe(t, s, ReadinessPath); code != http.StatusOK {
		t.Fatalf("%s after restore = %d, want 200", ReadinessPath, code)
	}
	s.deps.Config = nil
	code, body = probe(t, s, ReadinessPath)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("%s after config loss = %d, want 503", ReadinessPath, code)
	}
	if got := readinessReasons(t, body); !strings.Contains(got, "configuration unavailable") {
		t.Errorf("config-loss reasons = %q, want the config blocker", got)
	}
}

// TestReadyzStaysClosedOnceShuttingDown covers #24088: once the SIGTERM hooks
// start, the probe must fail so the terminating pod's endpoint is withdrawn
// while they run, and a MarkServing that lands afterwards (SIGTERM during
// boot) must not reopen it.
func TestReadyzStaysClosedOnceShuttingDown(t *testing.T) {
	s := readinessServer()
	s.MarkReady()
	s.MarkServing()
	s.MarkListenerBound()
	if code, _ := probe(t, s, ReadinessPath); code != http.StatusOK {
		t.Fatalf("%s baseline = %d, want 200", ReadinessPath, code)
	}

	s.MarkShuttingDown()
	code, body := probe(t, s, ReadinessPath)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("%s after MarkShuttingDown = %d, want 503", ReadinessPath, code)
	}
	if got := readinessReasons(t, body); !strings.Contains(got, readinessShuttingDown) {
		t.Errorf("shutdown reasons = %q, want %q", got, readinessShuttingDown)
	}

	s.MarkServing()
	s.MarkListenerBound()
	if code, _ := probe(t, s, ReadinessPath); code != http.StatusServiceUnavailable {
		t.Fatalf("%s after MarkServing following shutdown = %d, want 503", ReadinessPath, code)
	}
}

// TestReadyzIsPublic pins that the kubelet can reach the probe without a
// dashboard token: a 401 would leave the pod permanently 0/1.
func TestReadyzIsPublic(t *testing.T) {
	s := NewServerWithAuth(0, "secret-token", nil)
	if !s.isPublicPath(ReadinessPath) {
		t.Fatalf("%s is not public; an unauthenticated kubelet probe would 401 and the pod would never become Ready", ReadinessPath)
	}
}

// TestReadyzBlocksOnSustainedCruxRuntimeOutage covers #28024: a sidecar
// runtime that has been unreachable past the grace window makes the hive
// functionally agent-dead, so the readiness gate must stop reporting Ready —
// while a brief outage (a CRUX_SUPERVISE=child restart blip) must NOT flap
// the pod out of readiness, and a recovery must clear the blocker.
func TestReadyzBlocksOnSustainedCruxRuntimeOutage(t *testing.T) {
	var health CruxRuntimeHealth
	s := readinessServer()
	s.MarkReady()
	s.MarkServing()
	s.MarkListenerBound()
	s.deps.CruxRuntimeHealth = func() CruxRuntimeHealth { return health }

	// Reachable runtime: no blocker, readiness unchanged.
	health = CruxRuntimeHealth{Mode: "sidecar", Reachable: true}
	if code, _ := probe(t, s, ReadinessPath); code != http.StatusOK {
		t.Fatalf("%s with reachable crux runtime = %d, want 200", ReadinessPath, code)
	}

	// Fresh outage (Since just stamped): inside the grace window, so a
	// restart blip does not flap the pod out of readiness.
	health = CruxRuntimeHealth{Mode: "sidecar", Reachable: false, Since: time.Now()}
	if code, _ := probe(t, s, ReadinessPath); code != http.StatusOK {
		t.Fatalf("%s during a brief crux runtime outage = %d, want 200 (grace window)", ReadinessPath, code)
	}

	// Sustained outage (Since older than the grace window): not Ready.
	health.Since = time.Now().Add(-cruxRuntimeUnavailableGrace - time.Second)
	code, body := probe(t, s, ReadinessPath)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("%s after sustained crux runtime outage = %d, want 503", ReadinessPath, code)
	}
	if got := readinessReasons(t, body); !strings.Contains(got, readinessCruxUnavailable) {
		t.Errorf("sustained-outage reasons = %q, want %q", got, readinessCruxUnavailable)
	}

	// Recovery: the blocker clears and readiness returns.
	health = CruxRuntimeHealth{Mode: "sidecar", Reachable: true}
	if code, _ := probe(t, s, ReadinessPath); code != http.StatusOK {
		t.Fatalf("%s after crux runtime recovery = %d, want 200", ReadinessPath, code)
	}
}

// TestReadyzCruxRuntimeUnknownOutageAgeBlocks pins the conservative branch:
// an unreachable runtime whose outage start is unknown (zero Since) blocks
// readiness at once. The client stamps Since on every transition to
// unreachable, so this cannot happen via the real hook — but if it ever does,
// readiness must report the truth rather than wait forever.
func TestReadyzCruxRuntimeUnknownOutageAgeBlocks(t *testing.T) {
	s := readinessServer()
	s.MarkReady()
	s.MarkServing()
	s.MarkListenerBound()
	s.deps.CruxRuntimeHealth = func() CruxRuntimeHealth {
		return CruxRuntimeHealth{Mode: "sidecar", Reachable: false}
	}
	code, body := probe(t, s, ReadinessPath)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("%s with unreachable crux runtime and unknown outage age = %d, want 503", ReadinessPath, code)
	}
	if got := readinessReasons(t, body); !strings.Contains(got, readinessCruxUnavailable) {
		t.Errorf("unknown-age reasons = %q, want %q", got, readinessCruxUnavailable)
	}
}
