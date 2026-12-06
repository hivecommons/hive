package dashboard

import (
	"net/http"
	"time"
)

// Restart a hive on the image it already runs, without a shell (#21686).
//
// On a Podman/Quadlet hive the restart rides the same host bridge as a
// dashboard upgrade: the container drops one request file into the bind
// mounted request directory and bin/hive-upgrade-request.sh, on the host,
// runs `systemctl [--user] restart hive.service` with fixed argv. The request
// names no image; the host refuses one that does, or that carries anything
// beyond these three fields.

// restartRequest is the whole restart payload. It deliberately has no image
// field: the host refuses a restart request that names one.
type restartRequest struct {
	Action      string `json:"action"`
	Requester   string `json:"requester"`
	RequestedAt string `json:"requested_at"`
}

const (
	restartRequestAction = "restart"
	hiveRestartAudit     = "hive_restart_requested"
)

func writeRestartRequest(dir, requester string) error {
	return writeBridgeRequest(dir, restartRequestAction, restartRequest{
		Action:      restartRequestAction,
		Requester:   requester,
		RequestedAt: time.Now().UTC().Format(time.RFC3339),
	})
}

func podmanHostRestartCommand(mode string) string {
	if mode == podmanModeRootful {
		return "systemctl restart hive.service"
	}
	return "systemctl --user restart hive.service"
}

// Reinstalls the host's copy of hive-upgrade-request.sh from a checkout.
func podmanHostBridgeRefreshCommand(mode string) string {
	if mode == podmanModeRootful {
		return "bin/hive-podman-update.sh reconcile apply --rootful"
	}
	return "bin/hive-podman-update.sh reconcile apply --rootless"
}

// Registered from the end of registerRoutes so the api-reference citations
// above it stay put.
func (s *Server) registerHiveRestartRoutes() {
	s.mux.HandleFunc("POST /api/self-restart", s.handleSelfRestart)
}

// handleSelfRestart files a restart request for the host bridge, or on
// Kubernetes patches deployment/hive. Owner only. On Podman it refuses,
// writing nothing, when the request directory is not configured and
// writable; any other runtime is refused.
func (s *Server) handleSelfRestart(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config not loaded", http.StatusInternalServerError)
		return
	}
	deployment := s.detectDeployment()
	if deployment.Runtime == deploymentRuntimeKubernetes {
		s.restartKubernetesDeployment(w, r)
		return
	}
	if deployment.Runtime != deploymentRuntimePodmanQuadlet {
		jsonError(w, "dashboard restart is not supported on deployment runtime "+deployment.Runtime, http.StatusConflict)
		return
	}
	hostCmd := podmanHostRestartCommand(deployment.PodmanMode)
	dir := upgradeRequestDir(s.deps.Config)
	if dir == "" {
		jsonError(w, "the host upgrade bridge request directory is not configured (HIVE_DEPLOYMENT_UPGRADE_REQUEST_DIR); restart from the host with `"+hostCmd+"`", http.StatusConflict)
		return
	}
	if deployment.PodmanMode == podmanModeUnknown || deployment.UpgradeAction != "podman-quadlet-request" {
		jsonError(w, "the host upgrade bridge is not available; restart from the host with `"+hostCmd+"`", http.StatusConflict)
		return
	}
	if err := writeRestartRequest(dir, requestUser(r)); err != nil {
		s.logger.Error("restart request not written", "error", err)
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, hiveRestartAudit, deployment.Runtime, "")
	// The host script is a separately installed copy and the container cannot
	// see its version, so acceptance has to say what an older copy will do.
	jsonResponse(w, map[string]any{
		"status":  "accepted",
		"runtime": deployment.Runtime,
		"message": "restart request accepted for the host bridge; hive has not restarted yet. " +
			"A host helper installed before restart support rejects this request: refresh it on the host with `" +
			podmanHostBridgeRefreshCommand(deployment.PodmanMode) + "`",
	})
}
