package dashboard

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// State behind the Version panel's Restart hive button (#21692).

const (
	restartRequestPattern = "hive-restart-*.json"
	// The host publishes <request>.json.result in the request directory;
	// its archives are 0700 and unreadable from the container.
	restartResultSuffix = ".result"
	restartResultLimit  = 200
	composeRestartCmd   = "docker compose restart hive"
)

type selfRestartResult struct {
	Request string `json:"request"`
	Result  string `json:"result"`
	At      string `json:"at"`
}

type selfRestartStatus struct {
	Runtime   string             `json:"runtime"`
	Supported bool               `json:"supported"`
	Reason    string             `json:"reason,omitempty"`
	Command   string             `json:"command,omitempty"`
	Pending   bool               `json:"pending"`
	Result    *selfRestartResult `json:"result,omitempty"`
}

// podmanRestartUnavailable says why the host bridge cannot take a restart
// request, or "" when it can.
func podmanRestartUnavailable(deployment deploymentInfo, dir string) string {
	if dir == "" {
		return "the host upgrade bridge request directory is not configured (HIVE_DEPLOYMENT_UPGRADE_REQUEST_DIR)"
	}
	if deployment.PodmanMode == podmanModeUnknown || deployment.UpgradeAction != "podman-quadlet-request" {
		return "the host upgrade bridge is not available"
	}
	return ""
}

// handleSelfRestartStatus answers GET /api/self-restart. Owner only. It
// changes nothing; on Kubernetes it runs the dry-run RBAC precheck.
func (s *Server) handleSelfRestartStatus(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config not loaded", http.StatusInternalServerError)
		return
	}
	deployment := s.detectDeployment()
	status := selfRestartStatus{Runtime: deployment.Runtime}
	switch deployment.Runtime {
	case deploymentRuntimeKubernetes:
		status.Command = kubernetesRestartCommand()
		if p := s.upgradeProgress(nil, time.Now()); p.InFlight() {
			status.Reason = "an upgrade is in progress (state " + p.State + "); restart after it finishes"
		} else if err := kubernetesSelfUpgradeRBACPrecheck(); err != nil {
			status.Reason = err.Error()
		}
	case deploymentRuntimePodmanQuadlet:
		dir := upgradeRequestDir(s.deps.Config)
		status.Command = podmanHostRestartCommand(deployment.PodmanMode)
		status.Reason = podmanRestartUnavailable(deployment, dir)
		if dir != "" {
			pending, _ := filepath.Glob(filepath.Join(dir, restartRequestPattern))
			status.Pending = len(pending) > 0
			status.Result = latestRestartResult(dir)
		}
	case deploymentRuntimeDockerCompose:
		status.Command = composeRestartCmd
		status.Reason = "dashboard restart is not supported on Docker Compose"
	default:
		status.Command = podmanHostRestartCommand(podmanModeRootless) + " (Podman) or " + composeRestartCmd + " (Compose)"
		status.Reason = "dashboard restart is not supported on an unknown deployment runtime"
	}
	status.Supported = status.Reason == ""
	jsonResponse(w, status)
}

// latestRestartResult returns the newest published restart result. The
// directory is shared with the host, so only regular files are read.
func latestRestartResult(dir string) *selfRestartResult {
	paths, _ := filepath.Glob(filepath.Join(dir, restartRequestPattern+restartResultSuffix))
	var newest string
	var newestAt time.Time
	for _, path := range paths {
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.ModTime().Before(newestAt) {
			continue
		}
		newest, newestAt = path, st.ModTime()
	}
	if newest == "" {
		return nil
	}
	f, err := os.Open(newest)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, restartResultLimit))
	if err != nil {
		return nil
	}
	return &selfRestartResult{
		Request: strings.TrimSuffix(filepath.Base(newest), restartResultSuffix),
		Result:  strings.TrimSpace(string(data)),
		At:      newestAt.UTC().Format(time.RFC3339),
	}
}
