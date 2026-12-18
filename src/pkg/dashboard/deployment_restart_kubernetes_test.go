package dashboard

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/hub/spoke"
)

type fakeKubeCall struct {
	method      string
	path        string
	rawQuery    string
	contentType string
	body        []byte
}

// fakeKubernetesAPI serves the spoke's service account and API server from
// a test TLS server. patchStatus is the answer to a dry-run PATCH (the RBAC
// precheck); a real PATCH always succeeds.
func fakeKubernetesAPI(t *testing.T, namespace string, patchStatus int) func() []fakeKubeCall {
	t.Helper()
	var mu sync.Mutex
	var calls []fakeKubeCall
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, fakeKubeCall{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Content-Type"), body})
		mu.Unlock()
		if r.Method == http.MethodPatch && r.URL.Query().Get("dryRun") != "" && patchStatus != http.StatusOK {
			http.Error(w, `deployments.apps "hive" is forbidden`, patchStatus)
			return
		}
		_, _ = w.Write([]byte(`{"kind":"Deployment"}`))
	}))
	t.Cleanup(api.Close)

	dir := t.TempDir()
	nsPath := filepath.Join(dir, "namespace")
	tokenPath := filepath.Join(dir, "token")
	caPath := filepath.Join(dir, "ca.crt")
	for path, data := range map[string][]byte{
		nsPath:    []byte(namespace),
		tokenPath: []byte("token"),
		caPath:    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw}),
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldNS, oldToken, oldCA, oldAPI := kubernetesServiceAccountNamespacePath, kubernetesServiceAccountTokenPath, kubernetesServiceAccountCACertPath, kubernetesAPIServerURL
	kubernetesServiceAccountNamespacePath = nsPath
	kubernetesServiceAccountTokenPath = tokenPath
	kubernetesServiceAccountCACertPath = caPath
	kubernetesAPIServerURL = api.URL
	t.Cleanup(func() {
		kubernetesServiceAccountNamespacePath = oldNS
		kubernetesServiceAccountTokenPath = oldToken
		kubernetesServiceAccountCACertPath = oldCA
		kubernetesAPIServerURL = oldAPI
	})
	return func() []fakeKubeCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]fakeKubeCall(nil), calls...)
	}
}

// realPatches drops the precheck's dry-run PATCH.
func realPatches(calls []fakeKubeCall) []fakeKubeCall {
	var out []fakeKubeCall
	for _, c := range calls {
		if c.method == http.MethodPatch && !strings.Contains(c.rawQuery, "dryRun") {
			out = append(out, c)
		}
	}
	return out
}

func kubernetesRestartTestServer(t *testing.T) *Server {
	t.Helper()
	return restartTestServer(t, config.DeploymentConfig{Runtime: deploymentRuntimeKubernetes})
}

func TestSelfRestartKubernetesPatchesOnlyRestartedAt(t *testing.T) {
	calls := fakeKubernetesAPI(t, "hive-ns", http.StatusOK)
	srv := kubernetesRestartTestServer(t)

	w := postSelfRestart(srv, true)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.Code, w.Body.String())
	}
	patches := realPatches(calls())
	if len(patches) != 1 {
		t.Fatalf("real PATCH calls = %d (%+v), want exactly one", len(patches), calls())
	}
	p := patches[0]
	if p.path != "/apis/apps/v1/namespaces/hive-ns/deployments/hive" {
		t.Fatalf("PATCH path = %s", p.path)
	}
	if p.contentType != "application/strategic-merge-patch+json" {
		t.Fatalf("PATCH content type = %s", p.contentType)
	}
	if strings.Contains(string(p.body), "image") || strings.Contains(string(p.body), "containers") {
		t.Fatalf("PATCH body touches the image: %s", p.body)
	}
	var raw map[string]map[string]map[string]map[string]map[string]string
	if err := json.Unmarshal(p.body, &raw); err != nil {
		t.Fatalf("PATCH body %s is not only nested annotations: %v", p.body, err)
	}
	if len(raw) != 1 || len(raw["spec"]) != 1 || len(raw["spec"]["template"]) != 1 || len(raw["spec"]["template"]["metadata"]) != 1 {
		t.Fatalf("PATCH body sets more than the restartedAt annotation: %s", p.body)
	}
	annotations := raw["spec"]["template"]["metadata"]["annotations"]
	if len(annotations) != 1 {
		t.Fatalf("annotations = %v, want only %s", annotations, kubernetesRestartedAtAnnotation)
	}
	when, err := time.Parse(time.RFC3339, annotations[kubernetesRestartedAtAnnotation])
	if err != nil || time.Since(when) > time.Minute {
		t.Fatalf("restartedAt = %q, %v", annotations[kubernetesRestartedAtAnnotation], err)
	}
	if n := restartAuditCount(srv); n != 1 {
		t.Fatalf("%s audited %d times, want once", hiveRestartAudit, n)
	}
	for _, e := range srv.audit.Recent(0) {
		if e.Action == hiveRestartAudit && e.User != "owner-test" {
			t.Fatalf("audit user = %q, want the requester owner-test", e.User)
		}
	}
}

func TestSelfRestartKubernetesFailedPrecheckSendsNoPatch(t *testing.T) {
	calls := fakeKubernetesAPI(t, "hive-ns", http.StatusForbidden)
	srv := kubernetesRestartTestServer(t)

	w := postSelfRestart(srv, true)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (body=%s)", w.Code, w.Body.String())
	}
	if patches := realPatches(calls()); len(patches) != 0 {
		t.Fatalf("failed precheck sent %d real PATCH calls", len(patches))
	}
	var response struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	reason := kubernetesSelfUpgradeRBACPrecheck()
	if reason == nil {
		t.Fatal("precheck unexpectedly passed")
	}
	if !strings.HasPrefix(response.Error, reason.Error()) ||
		!strings.Contains(response.Error, "kubectl rollout restart deployment/hive -n hive-ns") {
		t.Fatalf("refusal = %q, want the precheck reason %q verbatim and the kubectl command", response.Error, reason)
	}
	if n := restartAuditCount(srv); n != 0 {
		t.Fatalf("refused restart audited %d times", n)
	}
}

func TestSelfRestartKubernetesRefusedDuringUpgrade(t *testing.T) {
	calls := fakeKubernetesAPI(t, "hive-ns", http.StatusOK)
	srv := kubernetesRestartTestServer(t)
	srv.SetUpgradeDrainSource(func(time.Time) *spoke.UpgradeDrainReport {
		return &spoke.UpgradeDrainReport{Target: "abcdef1", RemainingS: 60}
	})

	w := postSelfRestart(srv, true)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (body=%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "upgrade is in progress") {
		t.Fatalf("refusal = %s, want the upgrade in progress", w.Body.String())
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("refused restart called the API server: %+v", got)
	}
	if n := restartAuditCount(srv); n != 0 {
		t.Fatalf("refused restart audited %d times", n)
	}
}

func TestSelfRestartKubernetesIsOwnerOnly(t *testing.T) {
	calls := fakeKubernetesAPI(t, "hive-ns", http.StatusOK)
	srv := kubernetesRestartTestServer(t)

	w := postSelfRestart(srv, false)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-owner status = %d, want 403 (body=%s)", w.Code, w.Body.String())
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("non-owner request called the API server: %+v", got)
	}
}
