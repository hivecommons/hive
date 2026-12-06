package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func restartTestServer(t *testing.T, deployment config.DeploymentConfig) *Server {
	t.Helper()
	clearDeploymentEnv(t)
	srv := NewServer(0, slog.Default())
	srv.deps = &Dependencies{Config: &config.Config{Deployment: deployment}, Logger: slog.Default()}
	return srv
}

func restartAuditCount(srv *Server) int {
	n := 0
	for _, e := range srv.audit.Recent(0) {
		if e.Action == hiveRestartAudit {
			n++
		}
	}
	return n
}

func postSelfRestart(srv *Server, owner bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/self-restart", nil)
	if owner {
		markOwnerRequest(req)
	} else {
		req.Header.Set("X-Hive-Role", "read-write")
	}
	req.Header.Set("X-Hive-User", "owner-test")
	w := httptest.NewRecorder()
	srv.handleSelfRestart(w, req)
	return w
}

func TestSelfRestartWritesOneImagelessRequestAndAuditsOnce(t *testing.T) {
	for _, mode := range []string{podmanModeRootless, podmanModeRootful} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			srv := restartTestServer(t, config.DeploymentConfig{
				Runtime: deploymentRuntimePodmanQuadlet, PodmanMode: mode, UpgradeRequestDir: dir,
			})
			w := postSelfRestart(srv, true)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
			}
			var response map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response["status"] != "accepted" || !strings.Contains(response["message"].(string), "not restarted yet") {
				t.Fatalf("response claims completion: %v", response)
			}

			if want := "reconcile apply --" + mode; !strings.Contains(response["message"].(string), want) {
				t.Fatalf("response does not say how to refresh the host helper (%q): %v", want, response)
			}

			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("request dir = %v, %v; want exactly one request file", entries, err)
			}
			path := filepath.Join(dir, entries[0].Name())
			if !strings.HasSuffix(path, ".json") || strings.HasPrefix(entries[0].Name(), ".") {
				t.Fatalf("request %s is not a published .json file", path)
			}
			st, err := os.Stat(path)
			if err != nil || st.Mode().Perm() != 0o644 {
				t.Fatalf("request mode = %v, %v; want 0644", st, err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]any
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			keys := make([]string, 0, len(payload))
			for k := range payload {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			if got := strings.Join(keys, ","); got != "action,requested_at,requester" {
				t.Fatalf("request keys = %s, want exactly action,requested_at,requester (no image field)", got)
			}
			if payload["action"] != "restart" || payload["requester"] != "owner-test" {
				t.Fatalf("request = %v", payload)
			}
			when, err := time.Parse(time.RFC3339, payload["requested_at"].(string))
			if err != nil || time.Since(when) > time.Minute {
				t.Fatalf("requested_at = %v, %v", payload["requested_at"], err)
			}
			if n := restartAuditCount(srv); n != 1 {
				t.Fatalf("%s audited %d times, want once", hiveRestartAudit, n)
			}
			for _, e := range srv.audit.Recent(0) {
				if e.Action == hiveRestartAudit && e.User != "owner-test" {
					t.Fatalf("audit user = %q, want the requester owner-test", e.User)
				}
			}
		})
	}
}

func TestSelfRestartIsOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	srv := restartTestServer(t, config.DeploymentConfig{
		Runtime: deploymentRuntimePodmanQuadlet, PodmanMode: podmanModeRootless, UpgradeRequestDir: dir,
	})
	w := postSelfRestart(srv, false)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-owner status = %d, want 403 (body=%s)", w.Code, w.Body.String())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("non-owner request wrote %v", entries)
	}
	if n := restartAuditCount(srv); n != 0 {
		t.Fatalf("non-owner request audited %d times", n)
	}
}

func TestSelfRestartRefusesWithoutRequestDirectory(t *testing.T) {
	srv := restartTestServer(t, config.DeploymentConfig{
		Runtime: deploymentRuntimePodmanQuadlet, PodmanMode: podmanModeRootless,
	})
	w := postSelfRestart(srv, true)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (body=%s)", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, "not configured") || !strings.Contains(body, "systemctl --user restart hive.service") {
		t.Fatalf("refusal = %s, want the missing directory and the host command", body)
	}
	if n := restartAuditCount(srv); n != 0 {
		t.Fatalf("refused restart audited %d times", n)
	}
}

func TestSelfRestartRefusesOtherRuntimes(t *testing.T) {
	dir := t.TempDir()
	srv := restartTestServer(t, config.DeploymentConfig{
		Runtime: deploymentRuntimeDockerCompose, UpgradeHelper: fakeUpgradeHelper(t), UpgradeRequestDir: dir,
	})
	w := postSelfRestart(srv, true)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (body=%s)", w.Code, w.Body.String())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("refused restart wrote %v", entries)
	}
	if n := restartAuditCount(srv); n != 0 {
		t.Fatalf("refused restart audited %d times", n)
	}
}

func getSelfRestart(t *testing.T, srv *Server) selfRestartStatus {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/self-restart", nil)
	markOwnerRequest(req)
	w := httptest.NewRecorder()
	srv.handleSelfRestartStatus(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d (body=%s)", w.Code, w.Body.String())
	}
	var got selfRestartStatus
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSelfRestartStatusReportsBridgeAndResult(t *testing.T) {
	dir := t.TempDir()
	srv := restartTestServer(t, config.DeploymentConfig{
		Runtime: deploymentRuntimePodmanQuadlet, PodmanMode: podmanModeRootless, UpgradeRequestDir: dir,
	})
	if got := getSelfRestart(t, srv); !got.Supported || got.Pending || got.Result != nil {
		t.Fatalf("idle bridge status = %+v", got)
	}
	if w := postSelfRestart(srv, true); w.Code != http.StatusOK {
		t.Fatalf("restart status = %d", w.Code)
	}
	if got := getSelfRestart(t, srv); !got.Pending {
		t.Fatalf("filed request not reported pending: %+v", got)
	}
	name := "hive-restart-1.json.result"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("ok: restarted hive.service\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := getSelfRestart(t, srv)
	if got.Result == nil || got.Result.Request != "hive-restart-1.json" || got.Result.Result != "ok: restarted hive.service" {
		t.Fatalf("result = %+v", got.Result)
	}
}

func TestSelfRestartStatusDisabledReasonAndCommand(t *testing.T) {
	for runtime, command := range map[string]string{
		deploymentRuntimePodmanQuadlet: "systemctl --user restart hive.service",
		deploymentRuntimeDockerCompose: "docker compose restart hive",
		deploymentRuntimeUnknown:       "systemctl --user restart hive.service",
	} {
		srv := restartTestServer(t, config.DeploymentConfig{Runtime: runtime, PodmanMode: podmanModeRootless})
		got := getSelfRestart(t, srv)
		if got.Supported || got.Reason == "" || !strings.Contains(got.Command, command) {
			t.Errorf("%s: status = %+v, want disabled with command %q", runtime, got, command)
		}
	}
}

func TestSelfRestartStatusIsOwnerOnly(t *testing.T) {
	srv := restartTestServer(t, config.DeploymentConfig{Runtime: deploymentRuntimeDockerCompose})
	req := httptest.NewRequest(http.MethodGet, "/api/self-restart", nil)
	req.Header.Set("X-Hive-Role", "read-write")
	w := httptest.NewRecorder()
	srv.handleSelfRestartStatus(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
}
