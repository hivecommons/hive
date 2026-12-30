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

func TestAdminMCPHiveUpgradePodmanKeepsOwnerGate(t *testing.T) {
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
			oldStatePath := dashboardUpgradeStatePath
			dashboardUpgradeStatePath = filepath.Join(t.TempDir(), "dashboard-upgrade-state.json")
			t.Cleanup(func() { dashboardUpgradeStatePath = oldStatePath })
			s := restartTestServer(t, config.DeploymentConfig{
				Runtime: deploymentRuntimePodmanQuadlet, PodmanMode: podmanModeRootless, UpgradeRequestDir: dir,
			})
			t.Setenv("HIVE_SELF_IMAGE", "ghcr.io/hivecommons/hive:candidate")
			s.mux.HandleFunc("POST /api/self-upgrade", s.handleSelfUpgrade)
			s.mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, _ *http.Request) {
				jsonResponse(w, map[string]any{"deployment": s.detectDeployment(), "behind": true})
			})
			p := dashboardAdminMCPProvider{server: s, user: "upgrade-owner", role: tc.role, ownerVerified: tc.verified}
			h := adminmcp.NewHandler(p, adminmcp.WithWritesEnabled(true), adminmcp.WithActor(p.user))
			out, err := h.PreviewWrite(context.Background(), map[string]any{"operation": "hive.upgrade", "args": map[string]any{}})
			if err != nil {
				t.Fatalf("hive.upgrade preview: %v", err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("preview filed a request: %v, %v", entries, err)
			}
			_, err = h.ConfirmWrite(context.Background(), map[string]any{"confirmation_id": out.(map[string]any)["confirmation_id"]})
			entries, readErr := os.ReadDir(dir)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if !tc.verified {
				var refusal *adminmcp.HiveRefusalError
				if !errors.As(err, &refusal) || refusal.StatusCode != http.StatusForbidden || len(entries) != 0 {
					t.Fatalf("non-owner upgrade: err=%v files=%v", err, entries)
				}
				return
			}
			if err != nil || len(entries) != 1 {
				t.Fatalf("owner upgrade: err=%v files=%v", err, entries)
			}
			data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
			if err != nil {
				t.Fatal(err)
			}
			var payload upgradeRequest
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.TargetRef != "ghcr.io/hivecommons/hive:candidate" || payload.Requester != "upgrade-owner" || payload.RequestedAt == "" {
				t.Fatalf("upgrade request = %+v", payload)
			}
		})
	}
}
