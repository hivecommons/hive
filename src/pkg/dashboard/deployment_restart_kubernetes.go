package dashboard

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"time"
)

// On Kubernetes the spoke restarts itself the way `kubectl rollout restart`
// does (#21686): one strategic-merge PATCH to its own deployment/hive that
// sets only spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"],
// with the service account, TLS client and content type the self-upgrade
// RBAC precheck uses. The pod template's image is never touched.

const kubernetesRestartedAtAnnotation = "kubectl.kubernetes.io/restartedAt"

// kubernetesRestartCommand is the operator fallback when the dashboard
// cannot patch the deployment itself.
func kubernetesRestartCommand() string {
	namespace := "<namespace>"
	if data, err := os.ReadFile(kubernetesServiceAccountNamespacePath); err == nil && strings.TrimSpace(string(data)) != "" {
		namespace = strings.TrimSpace(string(data))
	}
	return "kubectl rollout restart deployment/" + selfUpgradeDeploymentName + " -n " + namespace
}

// kubernetesRestartPatch is the whole restart body: the restartedAt
// annotation on the pod template and nothing else.
func kubernetesRestartPatch(now time.Time) ([]byte, error) {
	return json.Marshal(map[string]any{
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{
					"annotations": map[string]string{
						kubernetesRestartedAtAnnotation: now.UTC().Format(time.RFC3339),
					},
				},
			},
		},
	})
}

// restartKubernetesDeployment rolls deployment/hive onto the image it
// already runs. It refuses, sending no PATCH, while an upgrade is in flight
// or when the RBAC precheck fails.
func (s *Server) restartKubernetesDeployment(w http.ResponseWriter, r *http.Request) {
	if p := s.upgradeProgress(nil, time.Now()); p.InFlight() {
		jsonError(w, "an upgrade is in progress (state "+p.State+"); restart after it finishes", http.StatusConflict)
		return
	}
	if err := kubernetesSelfUpgradeRBACPrecheck(); err != nil {
		jsonError(w, err.Error()+"; restart from a shell with `"+kubernetesRestartCommand()+"`", http.StatusConflict)
		return
	}
	client, token, path, err := kubernetesSelfDeploymentAPI()
	if err == nil {
		var patch []byte
		if patch, err = kubernetesRestartPatch(time.Now()); err == nil {
			err = kubernetesSelfUpgradeRequest(client, http.MethodPatch, path, patch, token)
		}
	}
	if err != nil {
		s.logger.Error("restart patch failed", "error", err)
		jsonError(w, "restart failed: "+err.Error()+"; restart from a shell with `"+kubernetesRestartCommand()+"`", http.StatusBadGateway)
		return
	}
	s.auditFromRequest(r, hiveRestartAudit, deploymentRuntimeKubernetes, "")
	jsonResponse(w, map[string]any{
		"status":  "restarting",
		"runtime": deploymentRuntimeKubernetes,
		"message": "deployment/" + selfUpgradeDeploymentName + " restart started on the current image",
	})
}
