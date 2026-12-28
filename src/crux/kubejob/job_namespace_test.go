package kubejob

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/config"
)

// TestNamespaceResolution (#27248): Options.Namespace is where the Jobs run;
// empty falls back to hive's own namespace, which the test field pins or the
// in-cluster file holds.
func TestNamespaceResolution(t *testing.T) {
	l := &Launcher{Namespace: "hive", Options: Options{Namespace: "hive-jobs"}}
	if ns, err := l.namespace(); err != nil || ns != "hive-jobs" {
		t.Errorf("namespace = %q,%v; want the configured hive-jobs", ns, err)
	}
	if ns, err := l.hiveNamespace(); err != nil || ns != "hive" {
		t.Errorf("hiveNamespace = %q,%v; want hive", ns, err)
	}
	l = &Launcher{Namespace: "hive"}
	if ns, err := l.namespace(); err != nil || ns != "hive" {
		t.Errorf("namespace = %q,%v; want hive without the option", ns, err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "namespace")
	if err := os.WriteFile(path, []byte("hive-hosted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l = &Launcher{NamespacePath: path, Options: Options{Namespace: "  "}}
	if ns, err := l.namespace(); err != nil || ns != "hive-hosted" {
		t.Errorf("namespace = %q,%v; want the file's hive-hosted (a blank option means hive's own)", ns, err)
	}
}

// TestRunTargetsTheJobsNamespace (#27248): with Options.Namespace set, every
// object the launcher touches - the admission probe, the Job, its pod and log
// - lands in that namespace, while hive's own pod is still read in hive's.
func TestRunTargetsTheJobsNamespace(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	var created map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs") && r.URL.Query().Get("dryRun") != "":
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"kind":"Status","message":"jobs \"hive-job-admission-probe\" is forbidden: ValidatingAdmissionPolicy 'hive-sandbox-jobs' with binding 'hive-sandbox-jobs' denied request: hive's service account may only touch Jobs named hive-kick-*"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/jobs"):
			body := json.NewDecoder(r.Body)
			var m map[string]any
			if err := body.Decode(&m); err != nil {
				t.Errorf("manifest is not JSON: %v", err)
			}
			mu.Lock()
			created = m
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"metadata":{"name":"hive-kick-x","uid":"job-uid-1"}}`))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/jobs/"):
			_, _ = w.Write([]byte(statusComplete))
		case r.Method == http.MethodDelete:
			_, _ = w.Write([]byte(`{"kind":"Status","status":"Success"}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods"):
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"hive-kick-x-abcde"}}]}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
			_, _ = w.Write([]byte(`{"items":[]}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/"+testSelfPod):
			_, _ = w.Write([]byte(vanillaSelfPod))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/log"):
			_, _ = w.Write([]byte("compiled\n"))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pods/"):
			_, _ = w.Write([]byte(`{"status":{"containerStatuses":[{"name":"kick","state":{"terminated":{"exitCode":0}}}]}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	l := &Launcher{
		Options:    Options{WorkspaceClaim: "hive-data", Namespace: "hive-jobs", PollInterval: 5 * time.Millisecond},
		APIServer:  srv.URL,
		Namespace:  "hive",
		HTTPClient: srv.Client(),
		TokenPath:  filepath.Join("/nonexistent", "token"),
		PodName:    testSelfPod,
		Breaker:    NewNodeBreaker(),
	}
	spec := specFor("/data/agents/sandbox/x")
	spec.Relays = true // reads hive's own pod for the relay image
	res, err := l.Run(context.Background(), spec)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exit code = %d, want 0", res.ExitCode)
	}
	if ns := created["metadata"].(map[string]any)["namespace"]; ns != "hive-jobs" {
		t.Errorf("created Job namespace = %v, want hive-jobs", ns)
	}
	in := func(prefix string) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, p := range paths {
			if strings.HasPrefix(p, prefix) {
				return true
			}
		}
		return false
	}
	if !in("POST /apis/batch/v1/namespaces/hive-jobs/jobs") {
		t.Error("no Job create in hive-jobs")
	}
	if !in("GET /api/v1/namespaces/hive-jobs/pods") {
		t.Error("the Job's pod was not listed in hive-jobs")
	}
	if !in("DELETE /apis/batch/v1/namespaces/hive-jobs/jobs") {
		t.Error("the finished Job was not deleted in hive-jobs")
	}
	if !in("GET /api/v1/namespaces/hive/pods/" + testSelfPod) {
		t.Error("hive's own pod must be read in hive's namespace, not the Jobs'")
	}
	if in("POST /apis/batch/v1/namespaces/hive/jobs") {
		t.Error("a Job was created in hive's own namespace")
	}
}

// TestCopyBridgeIngressNamesHiveNamespace (#27248): the bridge rule admits
// hive's pod by label, and names its namespace too when the Job runs in
// another one, because a podSelector selects pods in the policy's namespace
// only.
func TestCopyBridgeIngressNamesHiveNamespace(t *testing.T) {
	cross := &copyPlan{hiveLabels: map[string]string{"app": "hive"}, hiveNS: "hive", jobNS: "hive-jobs"}
	policy := cross.ingressOnlyPolicy("hive-jobs", celTestJob)
	ingress := specOf(policy)["ingress"].([]map[string]any)[0]
	from := ingress["from"].([]map[string]any)[0]
	want := map[string]any{
		"podSelector":       map[string]any{"matchLabels": map[string]string{"app": "hive"}},
		"namespaceSelector": map[string]any{"matchLabels": map[string]string{"kubernetes.io/metadata.name": "hive"}},
	}
	if !reflect.DeepEqual(map[string]any(from), want) {
		t.Errorf("cross-namespace from = %v, want %v", from, want)
	}
	same := &copyPlan{hiveLabels: map[string]string{"app": "hive"}, hiveNS: "hive", jobNS: "hive"}
	policy = same.ingressOnlyPolicy("hive", celTestJob)
	ingress = specOf(policy)["ingress"].([]map[string]any)[0]
	from = ingress["from"].([]map[string]any)[0]
	if _, ok := from["namespaceSelector"]; ok {
		t.Errorf("same-namespace from = %v; no namespaceSelector is needed", from)
	}
}

// TestOptionsValidateRejectsBadNamespace: the Jobs' namespace must be a
// namespace name, or every kick would fail at the API server.
func TestOptionsValidateRejectsBadNamespace(t *testing.T) {
	if err := (&Options{WorkspaceClaim: "c", Namespace: "Hive_Jobs"}).Validate(); err == nil || !strings.Contains(err.Error(), "job.namespace") {
		t.Errorf("Validate error = %v, want one naming job.namespace", err)
	}
	if err := (&Options{WorkspaceClaim: "c", Namespace: "hive-jobs"}).Validate(); err != nil {
		t.Errorf("a valid namespace must pass: %v", err)
	}
	if err := config.ValidateSandboxJobNamespace("hive-jobs"); err != nil {
		t.Errorf("config validation of a valid namespace: %v", err)
	}
	if err := config.ValidateSandboxJobNamespace("hive/jobs"); err == nil {
		t.Error("a slash is not a namespace name")
	}
}
