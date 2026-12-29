package dashboard

import (
	"net/http"
	"time"
)

// ReadinessPath is the probe target the kubelet's readinessProbe points at.
//
// It is deliberately NOT /api/health. /api/health answers as soon as the
// dashboard's HTTP server is wired (`MarkReady`), which on a rolling update is
// many seconds to minutes before the hive has finished booting: the remaining
// boot phases (heartbeat and lanes) have not run and the governor loop has not
// started. With maxSurge=1/maxUnavailable=0 that early 200 is what retires the
// old pod, and the Deployment then serves 503s from a hive that is still
// starting up.
//
// Readiness therefore reports the truth — "this pod can answer real requests"
// — while /api/health keeps its existing semantics so the startupProbe (which
// must pass during boot to hold the liveness clock off) and external consumers
// are unaffected.
const ReadinessPath = "/api/readyz"

// readinessNotServing is the blocker text used before the composition root
// opens the gate. Named so the message and its tests agree.
const readinessNotServing = "boot not complete; hive is not serving yet"

// readinessShuttingDown is the blocker reported once the process has started
// shutting down. Named so the message and its tests agree.
const readinessShuttingDown = "shutting down; this hive process is exiting"

// readinessCruxUnavailable is the blocker reported while the crux sidecar
// runtime has been unreachable long enough to make the hive functionally
// agent-dead (every agent-dependent call fails with crux.ErrRuntimeUnavailable
// and kicks are refused). Named so the message and its tests agree.
const readinessCruxUnavailable = "crux runtime unavailable"

// cruxRuntimeUnavailableGrace is how long the sidecar runtime must report
// !Reachable before it blocks readiness (hivecommons/hive#28024). Under
// CRUX_SUPERVISE=child (the default) hive restarts `crux serve` with a backoff
// that doubles from 1s to 1 minute, plus a ready wait of up to 30s per start,
// so a single restart blip routinely lasts tens of seconds; flapping the pod
// out of readiness for those would withdraw a pod that heals itself. One
// minute of continuous unreachability instead means several restart attempts
// have failed — the sustained state whose signature is the
// crux_runtime_unavailable fleet-report condition. The kubelet's own probe
// thresholds (periodSeconds 10, default failureThreshold 3) add further
// damping on top of this window.
const cruxRuntimeUnavailableGrace = time.Minute

// MarkListenerBound records that the dashboard's TCP listener is bound and
// accepting. It is separate from MarkServing because the listener is started
// in a goroutine: MarkServing can run before net.Listen has returned.
func (s *Server) MarkListenerBound() {
	s.servingMu.Lock()
	s.listenerBound = true
	s.listenerReason = ""
	s.servingMu.Unlock()
}

// MarkListenerStopped closes the readiness gate when the HTTP listener stops
// (Serve returned). A bound-then-dead listener is exactly the state that must
// not report Ready: probes fail either way, but anything consuming /api/readyz
// should see the reason.
func (s *Server) MarkListenerStopped(reason string) {
	s.servingMu.Lock()
	s.listenerBound = false
	s.listenerReason = reason
	s.servingMu.Unlock()
	s.MarkNotServing(reason)
}

// MarkServing opens the readiness gate. The composition root calls it once
// every boot phase has completed, immediately before the governor loop starts.
func (s *Server) MarkServing() {
	s.servingMu.Lock()
	s.serving = true
	s.servingReason = ""
	s.servingAt = time.Now()
	s.servingMu.Unlock()
	if s.logger != nil {
		s.logger.Info("dashboard serving gate opened")
	}
}

// MarkNotServing closes the readiness gate, so /api/readyz goes non-200 even
// though the process and its HTTP server may still be up. It is the runtime
// "a required dependency was lost" path.
func (s *Server) MarkNotServing(reason string) {
	s.servingMu.Lock()
	s.serving = false
	s.servingReason = reason
	s.servingMu.Unlock()
	if s.logger != nil {
		s.logger.Warn("dashboard serving gate closed", "reason", reason)
	}
}

// MarkShuttingDown closes the readiness gate for the rest of the process's life
// (hivecommons/hive#24088). The SIGTERM hooks call it so the probe fails while
// they run and the pod's endpoint is withdrawn as early as possible, instead
// of the terminating pod reporting Ready until it exits. It is a separate flag
// rather than MarkNotServing so a MarkServing that runs after it (a SIGTERM
// that lands while boot is still finishing) cannot reopen the gate.
func (s *Server) MarkShuttingDown() {
	s.servingMu.Lock()
	already := s.shuttingDown
	s.shuttingDown = true
	s.servingMu.Unlock()
	if !already && s.logger != nil {
		s.logger.Info("dashboard serving gate closed for shutdown")
	}
}

// ServingBlockers returns why the hive is not ready to serve real requests.
// An empty slice means it is.
func (s *Server) ServingBlockers() []string {
	s.statusMu.RLock()
	ready := s.ready
	s.statusMu.RUnlock()

	s.servingMu.RLock()
	serving := s.serving
	servingReason := s.servingReason
	listenerBound := s.listenerBound
	listenerReason := s.listenerReason
	shuttingDown := s.shuttingDown
	s.servingMu.RUnlock()

	var blockers []string
	if shuttingDown {
		blockers = append(blockers, readinessShuttingDown)
	}
	if !ready {
		blockers = append(blockers, "dashboard not marked ready")
	}
	if !serving {
		if servingReason != "" {
			blockers = append(blockers, servingReason)
		} else {
			blockers = append(blockers, readinessNotServing)
		}
	}
	if !listenerBound {
		if listenerReason != "" {
			blockers = append(blockers, listenerReason)
		} else {
			blockers = append(blockers, "http listener not bound")
		}
	}
	// Config is the one hard dependency a running hive cannot lose without
	// becoming unable to serve: nearly every /api route reads it, and nil
	// turns them into 503s.
	if s.deps == nil || s.deps.Config == nil {
		blockers = append(blockers, "configuration unavailable")
	}
	// A sidecar agent runtime that has been unreachable for a sustained
	// window leaves the hive unable to do its core job (kicks refused, agent
	// calls fail with crux.ErrRuntimeUnavailable), so readiness must stop
	// saying this pod can serve real requests. This reads the exact health
	// source /api/health already reads (Dependencies.CruxRuntimeHealth); no
	// new probe or client. The grace window keeps a restart blip from
	// flapping the pod. A nil hook (in-process runtime, or a deployment
	// without the sidecar) leaves readiness unchanged.
	if s.deps != nil && s.deps.CruxRuntimeHealth != nil {
		if rt := s.deps.CruxRuntimeHealth(); !rt.Reachable &&
			(rt.Since.IsZero() || time.Since(rt.Since) >= cruxRuntimeUnavailableGrace) {
			blockers = append(blockers, readinessCruxUnavailable)
		}
	}
	return blockers
}

// handleReadyz is the readiness probe. Unlike /api/health (liveness-side,
// answers once the dashboard is wired) it stays 503 until the hive has
// finished booting and its listener is accepting, and it flips back to 503 if
// that state is lost.
func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if blockers := s.ServingBlockers(); len(blockers) > 0 {
		w.WriteHeader(http.StatusServiceUnavailable)
		jsonResponse(w, map[string]any{"status": "not_ready", "reasons": blockers})
		return
	}
	s.servingMu.RLock()
	since := s.servingAt
	s.servingMu.RUnlock()
	body := map[string]any{"status": "ready"}
	if !since.IsZero() {
		body["serving_since"] = since.UTC().Format(time.RFC3339)
	}
	jsonResponse(w, body)
}
