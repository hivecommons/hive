package hub

// Health and readiness endpoints for the hub control plane (#26022).
//
// The hub is the coordinator every spoke heartbeat, claim and SaaS
// provisioning call depends on, and until #26022 it exposed no health or
// readiness route at all: a hub whose colony.db could not be opened (json
// fallback mode, customer_store.go), whose registry save loop had wedged or
// whose /data volume had gone read-only kept accepting connections and
// failing requests with no signal a kubelet probe or a load balancer could
// act on. The spoke dashboard in the same binary has had /api/health,
// /api/livez and /api/readyz for years (pkg/dashboard); this file gives the
// hub the same contract, tuned to the hub's own dependencies.
//
// /healthz is static liveness: the HTTP server answering this request IS
// the signal, so it checks nothing. A restart is the only remedy liveness
// has, and a hub whose colony.db is locked or whose volume is read-only is
// not fixed by a restart, so those belong to readiness, never liveness.
//
// /readyz reports whether this hub can do its job. The blockers are the
// hub's hard dependencies:
//
//   - the colony customer store is open. A boot that cannot open colony.db
//     fails closed to json mode: the hub serves user records, refuses
//     consent writes and deletes, and leaves the file untouched. With the
//     Deployment's strategy: Recreate there is no second writer to blame,
//     so json mode means the file, the volume or the schema is in a state
//     an operator must look at — exactly the state that should withdraw
//     the pod from serving. An open store also proves this process holds
//     bbolt's single-writer lock on colony.db.
//   - the registry save loop is alive (it stamps a tick every
//     probeSaveLoopTickInterval) and its most recent save attempt
//     succeeded. hub-registry.json lives on the same PVC as colony.db, so
//     a succeeding registry save is the cheap standing proof that the
//     volume is writable — the write-roundtrip #26022 asks for, without
//     putting CRM write churn on every probe.
//
// Both routes are registered unauthenticated, like the spoke's public probe
// paths: a probe must not depend on OAuth, a hub secret or a tenant Host
// header, and the responses carry no data — a status word, the store mode
// and blocker texts only.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"time"
)

// Probe paths, at the mux root rather than under /api/ so they read as
// infrastructure contracts, not versioned API surface.
const (
	healthzPath = "/healthz"
	readyzPath  = "/readyz"
)

// Readiness blocker texts. Named so the handlers, the tests and the
// deployment guard (src/deploy/check-hub-manifest.py, which requires the
// probes that read these routes) stay in agreement.
const (
	probeBlockShuttingDown = "shutting down; this hub process is exiting"
	probeBlockStoreJSON    = "customer store not open (json fallback mode); colony.db unusable"
	probeBlockSaveFailing  = "hub registry save failing"
	probeBlockSaveStalled  = "registry save loop stalled"
)

const (
	// probeSaveLoopTickInterval is how often the save loop stamps
	// saveLoopTickedAt, including while idle. A save is event-driven (a
	// heartbeat marks the registry dirty, the loop debounces and flushes),
	// so save timestamps alone cannot tell "nothing to save" from "the loop
	// is wedged"; a periodic tick can.
	probeSaveLoopTickInterval = 30 * time.Second

	// probeSaveLoopStallMax is how old the newest save-loop tick may be
	// before /readyz reports the loop stalled. Ten tick intervals: a pod
	// under CPU starvation must not flap readiness for a goroutine that is
	// merely slow, while a genuinely dead loop is still caught inside the
	// spoke heartbeat staleness window the hub itself uses
	// (maxHeartbeatAge).
	probeSaveLoopStallMax = 5 * time.Minute
)

// markHubShuttingDown closes the readiness gate for the rest of the
// process's life. Shutdown calls it first, so /readyz answers 503 while
// graceful drain is still running and the pod's endpoint is withdrawn as
// early as possible — the same split the spoke dashboard made for SIGTERM
// (#24088).
func (s *HubServer) markHubShuttingDown() {
	s.probeMu.Lock()
	s.hubShuttingDown = true
	s.probeMu.Unlock()
}

// stampSaveLoopTick records that the registry save loop is alive.
func (s *HubServer) stampSaveLoopTick() {
	s.probeMu.Lock()
	s.saveLoopTickedAt = time.Now()
	s.probeMu.Unlock()
}

// recordRegistrySaveResult records the outcome of one registry save attempt.
// A failure is remembered until a later attempt succeeds: the save loop's
// error handling is warn-and-continue, retried by the next requestSave, so
// "the most recent attempt failed" is exactly the state a probe should
// escalate. Spoke heartbeats mark the registry dirty every couple of
// minutes, so an honest disk keeps producing attempts to clear it.
func (s *HubServer) recordRegistrySaveResult(err error) {
	class := ""
	if err != nil {
		class = registrySaveErrClass(err)
	}
	s.probeMu.Lock()
	s.lastSaveErrClass = class
	if err == nil {
		s.lastSaveOKAt = time.Now()
	}
	s.probeMu.Unlock()
}

// retryFailedRegistrySave re-attempts the save on the loop's own tick when
// the last attempt failed, so readiness can recover without inbound traffic.
// A hub already pulled from the Service (the manifest guard points
// readinessProbe at /readyz) gets no spoke heartbeats to mark the registry
// dirty, so without this a single failed save keeps /readyz at 503 forever
// even after the disk recovers.
func (s *HubServer) retryFailedRegistrySave() {
	s.probeMu.RLock()
	failed := s.lastSaveErrClass != ""
	s.probeMu.RUnlock()
	if failed {
		s.saveLoopFlush()
	}
}

// registrySaveErrClass names a registry save failure without its text,
// which carries the registry path, mirroring crmErrClass for the customer
// store.
func registrySaveErrClass(err error) string {
	switch {
	case errors.Is(err, fs.ErrPermission):
		return "permission"
	case errors.Is(err, fs.ErrNotExist):
		return "not_exist"
	default:
		return "io_or_other"
	}
}

// readinessBlockers returns why this hub is not ready to serve real
// requests. An empty slice means it is.
func (s *HubServer) readinessBlockers() []string {
	s.probeMu.RLock()
	shuttingDown := s.hubShuttingDown
	tickedAt := s.saveLoopTickedAt
	errClass := s.lastSaveErrClass
	s.probeMu.RUnlock()

	var blockers []string
	if shuttingDown {
		blockers = append(blockers, probeBlockShuttingDown)
	}
	// The customer store is a process-wide handle (the hub is one writer
	// process on its PVC). json mode means the boot failed closed and no
	// store is open for this users directory.
	if _, mode := hubCRM.active(); mode == hubCustomerStoreJSON {
		blockers = append(blockers, probeBlockStoreJSON)
	}
	if errClass != "" {
		blockers = append(blockers, probeBlockSaveFailing+": "+errClass)
	}
	// A zero tick means the loop never started (bare &HubServer{} test
	// literals, or a server that never served): the stall detector only
	// judges loops that have ticked at least once.
	if !tickedAt.IsZero() && time.Since(tickedAt) > probeSaveLoopStallMax {
		blockers = append(blockers, probeBlockSaveStalled)
	}
	return blockers
}

// handleHealthz is the liveness probe: static, dependency-free. It answers
// 200 whenever the hub's HTTP server answers at all.
func (s *HubServer) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}

// handleReadyz is the readiness probe: 200 with the dependency report when
// this hub can do its job, 503 with the blocker list when it cannot.
func (s *HubServer) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if blockers := s.readinessBlockers(); len(blockers) > 0 {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "not_ready", "reasons": blockers})
		return
	}
	_, mode := hubCRM.active()
	body := map[string]any{
		"status":         "ready",
		"customer_store": mode,
	}
	s.probeMu.RLock()
	okAt := s.lastSaveOKAt
	s.probeMu.RUnlock()
	if !okAt.IsZero() {
		body["registry_save_ok_at"] = okAt.UTC().Format(time.RFC3339)
	}
	_ = json.NewEncoder(w).Encode(body)
}
