package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/pkg/adminmcp"
	"github.com/hivecommons/hive/pkg/config"
)

func adminMCPRestartHandler(s *Server, role string, ownerVerified bool) *adminmcp.Handler {
	s.registerHiveRestartRoutes()
	s.mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, _ *http.Request) {
		jsonResponse(w, map[string]any{"deployment": s.detectDeployment()})
	})
	p := dashboardAdminMCPProvider{server: s, user: "restart-owner", role: role, ownerVerified: ownerVerified}
	return adminmcp.NewHandler(p, adminmcp.WithWritesEnabled(true), adminmcp.WithActor(p.user))
}

func adminMCPRestartPreview(t *testing.T, h *adminmcp.Handler) string {
	t.Helper()
	out, err := h.PreviewWrite(context.Background(), map[string]any{
		"operation": adminmcp.WriteOpHiveRestart, "args": map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.(map[string]any)["confirmation_id"].(string)
}

func TestAdminMCPHiveRestartPodmanKeepsOwnerGate(t *testing.T) {
	for _, tc := range []struct {
		name     string
		role     string
		verified bool
	}{
		{"owner", config.RoleOwner, true},
		{"read-write", config.RoleReadWrite, false},
		{"unverified owner", config.RoleOwner, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s := restartTestServer(t, config.DeploymentConfig{
				Runtime: deploymentRuntimePodmanQuadlet, PodmanMode: podmanModeRootless, UpgradeRequestDir: dir,
			})
			h := adminMCPRestartHandler(s, tc.role, tc.verified)
			id := adminMCPRestartPreview(t, h)
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 || restartAuditCount(s) != 0 {
				t.Fatalf("preview acted on the hive: %v, %v", entries, err)
			}
			out, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
			entries, readErr := os.ReadDir(dir)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !tc.verified {
				var refusal *adminmcp.HiveRefusalError
				if !errors.As(err, &refusal) || refusal.StatusCode != http.StatusForbidden ||
					len(entries) != 0 || restartAuditCount(s) != 0 {
					t.Fatalf("non-owner restart: err=%v files=%v audit=%d", err, entries, restartAuditCount(s))
				}
				return
			}
			if err != nil || len(entries) != 1 || restartAuditCount(s) != 1 {
				t.Fatalf("owner restart: err=%v files=%v audit=%d", err, entries, restartAuditCount(s))
			}
			if result := out.(map[string]any)["result"].(map[string]any); result["status"] != "accepted" {
				t.Fatalf("restart result = %v", result)
			}
			data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]any
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			if len(payload) != 3 || payload["action"] != "restart" || payload["requester"] != "restart-owner" || payload["requested_at"] == nil {
				t.Fatalf("restart request = %v", payload)
			}
		})
	}
}

func TestAdminMCPHiveRestartKubernetesOnlyActsAfterConfirmation(t *testing.T) {
	calls := fakeKubernetesAPI(t, "hive-ns", http.StatusOK)
	s := kubernetesRestartTestServer(t)
	h := adminMCPRestartHandler(s, config.RoleOwner, true)
	id := adminMCPRestartPreview(t, h)
	if got := calls(); len(got) != 0 {
		t.Fatalf("preview called Kubernetes: %+v", got)
	}
	out, err := h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": id})
	if err != nil {
		t.Fatal(err)
	}
	if patches := realPatches(calls()); len(patches) != 1 || restartAuditCount(s) != 1 {
		t.Fatalf("restart patches=%+v audit=%d", patches, restartAuditCount(s))
	}
	if result := out.(map[string]any)["result"].(map[string]any); result["status"] != "restarting" {
		t.Fatalf("restart result = %v", result)
	}
}
