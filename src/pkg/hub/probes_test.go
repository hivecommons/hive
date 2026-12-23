package hub

// probes_test.go — /healthz and /readyz (#26022): liveness stays static,
// readiness gates on the hub's hard dependencies (customer store open,
// registry save loop alive and succeeding) and withdraws on shutdown.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/colony/store"
)

// setHubCustomerStoreForTest points the process-wide customer store handle
// at a fake open (or closed) store for the test's lifetime. Readiness reads
// only the handle, never the store, so a zero-value *store.Store stands for
// "colony.db is open". Tests in this package cannot be parallel
// (hubTestIsolationEnv), and top-level parallel tests never overlap
// sequential ones, so swapping the process global is safe.
func setHubCustomerStoreForTest(t *testing.T, open bool) {
	t.Helper()
	hubCRM.rw.RLock()
	savedSt, savedMode, savedUsers := hubCRM.st, hubCRM.mode, hubCRM.usersDir
	hubCRM.rw.RUnlock()
	hubCRM.rw.Lock()
	if open {
		hubCRM.st, hubCRM.mode, hubCRM.usersDir = &store.Store{}, hubCustomerStoreColonyOnly, saasUsersDir
	} else {
		hubCRM.st, hubCRM.mode, hubCRM.usersDir = nil, hubCustomerStoreJSON, ""
	}
	hubCRM.rw.Unlock()
	t.Cleanup(func() {
		hubCRM.rw.Lock()
		hubCRM.st, hubCRM.mode, hubCRM.usersDir = savedSt, savedMode, savedUsers
		hubCRM.rw.Unlock()
	})
}

// forceSaveLoopTick overwrites the save-loop liveness stamp, as the loop's
// own ticker would.
func forceSaveLoopTick(s *HubServer, at time.Time) {
	s.probeMu.Lock()
	s.saveLoopTickedAt = at
	s.probeMu.Unlock()
}

func decodeProbeBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode probe body: %v (body=%s)", err, w.Body.String())
	}
	return body
}

func serveProbe(s *HubServer, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

// TestHubHealthzIsStaticLiveness: /healthz answers 200 whatever the
// dependencies look like. Liveness's only remedy is a restart, and none of
// these conditions is fixed by one.
func TestHubHealthzIsStaticLiveness(t *testing.T) {
	s := newHubServerForTest(t)
	setHubCustomerStoreForTest(t, false)
	s.recordRegistrySaveResult(fs.ErrPermission)
	s.markHubShuttingDown()
	forceSaveLoopTick(s, time.Now().Add(-2*probeSaveLoopStallMax))

	w := serveProbe(s, healthzPath)
	if w.Code != http.StatusOK {
		t.Fatalf("healthz = %d, want 200 even with every dependency down (body=%s)", w.Code, w.Body.String())
	}
	if body := decodeProbeBody(t, w); body["status"] != "ok" {
		t.Fatalf("healthz status = %v, want ok", body["status"])
	}
}

// TestHubReadyzReadyWhenDependenciesHealthy: an open store, a fresh tick
// and a succeeding last save report ready, with the dependency report in
// the body.
func TestHubReadyzReadyWhenDependenciesHealthy(t *testing.T) {
	s := newHubServerForTest(t)
	setHubCustomerStoreForTest(t, true)
	s.recordRegistrySaveResult(nil)
	forceSaveLoopTick(s, time.Now())

	w := serveProbe(s, readyzPath)
	if w.Code != http.StatusOK {
		t.Fatalf("readyz = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	body := decodeProbeBody(t, w)
	if body["status"] != "ready" {
		t.Fatalf("status = %v, want ready", body["status"])
	}
	if body["customer_store"] != hubCustomerStoreColonyOnly {
		t.Fatalf("customer_store = %v, want %s", body["customer_store"], hubCustomerStoreColonyOnly)
	}
	if _, ok := body["registry_save_ok_at"]; !ok {
		t.Fatalf("body = %v, want registry_save_ok_at after a successful save", body)
	}
}

// TestHubReadyzServedThroughFullHandler: the guards Handler() adds around
// the mux (robots, tunnel-host, activity) must not divert or gate a probe.
func TestHubReadyzServedThroughFullHandler(t *testing.T) {
	s := newHubServerForTest(t)
	setHubCustomerStoreForTest(t, true)
	s.recordRegistrySaveResult(nil)
	forceSaveLoopTick(s, time.Now())

	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, readyzPath, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("readyz through Handler() = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
}

func TestHubReadyzBlockers(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(t *testing.T, s *HubServer)
		wantIn string
	}{
		{
			name:   "customer store in json fallback mode",
			setup:  func(t *testing.T, s *HubServer) { setHubCustomerStoreForTest(t, false) },
			wantIn: probeBlockStoreJSON,
		},
		{
			name:   "registry save failing",
			setup:  func(t *testing.T, s *HubServer) { s.recordRegistrySaveResult(fs.ErrPermission) },
			wantIn: probeBlockSaveFailing + ": permission",
		},
		{
			name: "registry save loop stalled",
			setup: func(t *testing.T, s *HubServer) {
				// newHubServerForTest starts a live save loop whose goroutine
				// stamps saveLoopTickedAt once on entry (and on every tick);
				// a stamp scheduled after the forced stale value would read
				// as "loop alive" and flip readyz back to 200. StopSaveLoop
				// joins the goroutine, so nothing can re-stamp afterwards —
				// the stalled state under test.
				s.StopSaveLoop()
				forceSaveLoopTick(s, time.Now().Add(-2*probeSaveLoopStallMax))
			},
			wantIn: probeBlockSaveStalled,
		},
		{
			name:   "shutting down",
			setup:  func(t *testing.T, s *HubServer) { s.markHubShuttingDown() },
			wantIn: probeBlockShuttingDown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newHubServerForTest(t)
			setHubCustomerStoreForTest(t, true)
			s.recordRegistrySaveResult(nil)
			forceSaveLoopTick(s, time.Now())
			tc.setup(t, s)

			w := serveProbe(s, readyzPath)
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("readyz = %d, want 503 (body=%s)", w.Code, w.Body.String())
			}
			body := decodeProbeBody(t, w)
			if body["status"] != "not_ready" {
				t.Fatalf("status = %v, want not_ready", body["status"])
			}
			reasons, _ := body["reasons"].([]any)
			var joined strings.Builder
			for _, r := range reasons {
				if rs, ok := r.(string); ok {
					joined.WriteString(rs)
					joined.WriteString("; ")
				}
			}
			if !strings.Contains(joined.String(), tc.wantIn) {
				t.Fatalf("reasons = %q, want one containing %q", joined.String(), tc.wantIn)
			}
		})
	}
}

// TestHubReadyzSaveFailureClearsOnSuccess: the save blocker is the MOST
// RECENT attempt's outcome, so a later successful save withdraws it.
func TestHubReadyzSaveFailureClearsOnSuccess(t *testing.T) {
	s := newHubServerForTest(t)
	setHubCustomerStoreForTest(t, true)
	forceSaveLoopTick(s, time.Now())

	s.recordRegistrySaveResult(errors.New("disk on fire"))
	if w := serveProbe(s, readyzPath); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz after failed save = %d, want 503 (body=%s)", w.Code, w.Body.String())
	}
	s.recordRegistrySaveResult(nil)
	if w := serveProbe(s, readyzPath); w.Code != http.StatusOK {
		t.Fatalf("readyz after successful save = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
}

// TestHubReadyzRetriesFailedSaveOnTick: the save loop's own tick re-attempts
// a failed registry save, so readiness recovers without inbound traffic. A
// hub already pulled from the Service (the manifest guard points
// readinessProbe at /readyz) gets no spoke heartbeats to mark the registry
// dirty, so without a tick-driven retry one transient write failure keeps
// /readyz at 503 forever even after the disk recovers (review of #26035).
func TestHubReadyzRetriesFailedSaveOnTick(t *testing.T) {
	dir := t.TempDir()
	setHubCustomerStoreForTest(t, true)

	// The registry path sits inside a directory that does not exist yet, so
	// the first flush fails (not_exist) and /readyz reports save_failing.
	regDir := filepath.Join(dir, "registry")
	s := newHubServerForTest(t, withRegistryPath(filepath.Join(regDir, "reg.json")))
	s.saveLoopFlush()
	w := serveProbe(s, readyzPath)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz after failed flush = %d, want 503 (body=%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), probeBlockSaveFailing) {
		t.Fatalf("reasons = %s, want one containing %q", w.Body.String(), probeBlockSaveFailing)
	}

	// The disk recovers and the loop's tick retries on its own — no
	// request-driven save, no heartbeat, no requestSave.
	if err := os.MkdirAll(regDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	s.retryFailedRegistrySave()
	if w := serveProbe(s, readyzPath); w.Code != http.StatusOK {
		t.Fatalf("readyz after tick-driven retry = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
}

// TestHubReadyzZeroTickIsNotAStall: a server whose save loop never started
// (bare literals, embedders that only want the handlers) must not report a
// stall from the zero stamp.
func TestHubReadyzZeroTickIsNotAStall(t *testing.T) {
	s := &HubServer{}
	setHubCustomerStoreForTest(t, true)
	w := httptest.NewRecorder()
	s.handleReadyz(w, httptest.NewRequest(http.MethodGet, readyzPath, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("readyz = %d, want 200 with a never-started save loop (body=%s)", w.Code, w.Body.String())
	}
}

// TestSaveLoopFlushRecordsRegistrySaveOutcome: the outcome saveLoopFlush
// records is what /readyz reports — success stamps lastSaveOKAt and clears
// the error class; a failure to a missing directory records not_exist.
func TestSaveLoopFlushRecordsRegistrySaveOutcome(t *testing.T) {
	dir := t.TempDir()
	setHubCustomerStoreForTest(t, true)

	s := newHubServerForTest(t, withRegistryPath(filepath.Join(dir, "reg.json")))
	s.saveLoopFlush()
	s.probeMu.RLock()
	errClass, okAt := s.lastSaveErrClass, s.lastSaveOKAt
	s.probeMu.RUnlock()
	if errClass != "" {
		t.Fatalf("error class after successful flush = %q, want none", errClass)
	}
	if okAt.IsZero() {
		t.Fatalf("lastSaveOKAt not stamped by a successful flush")
	}
	if w := serveProbe(s, readyzPath); w.Code != http.StatusOK {
		t.Fatalf("readyz after successful flush = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}

	bad := newHubServerForTest(t, withRegistryPath(filepath.Join(dir, "no", "such", "dir", "reg.json")))
	bad.saveLoopFlush()
	bad.probeMu.RLock()
	errClass = bad.lastSaveErrClass
	bad.probeMu.RUnlock()
	if errClass != "not_exist" {
		t.Fatalf("error class after failed flush = %q, want not_exist", errClass)
	}
	if w := serveProbe(bad, readyzPath); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz after failed flush = %d, want 503 (body=%s)", w.Code, w.Body.String())
	}
}
