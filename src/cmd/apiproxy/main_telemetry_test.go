package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// The proxy's OTel request instruments are only observable when the binary
// itself registers an SDK provider (hivecommons/hive#28159): with
// OTEL_EXPORTER_OTLP_ENDPOINT naming a collector, a served request must be
// flushed to that collector when SIGTERM takes the shutdown lane, and the
// process must exit cleanly through that lane rather than die from the signal.
// Without the SDK registration in main() the instruments record to OTel's
// global no-op providers and the collector sees nothing.
func TestMainExportsOTelMetricsOnShutdown(t *testing.T) {
	var mu sync.Mutex
	var metricsBodies []byte
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/metrics" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("reading metrics export: %v", err)
			}
			mu.Lock()
			metricsBodies = append(metricsBodies, body...)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	defer collector.Close()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("an unauthenticated request must not reach the upstream")
	}))
	defer upstream.Close()

	port := freeLoopbackPort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	cmd := exec.Command(os.Args[0], "-test.run", "TestHelperRunMain")
	cmd.Env = append(os.Environ(),
		"APIPROXY_TEST_RUN_MAIN=1",
		"APIPROXY_TEST_ARGS="+strings.Join([]string{
			"-port", fmt.Sprint(port),
			"-upstream", upstream.URL,
		}, mainArgsSep),
		"PROXY_AUTH_TOKEN=gate-token",
		"ANTHROPIC_API_KEY=",
		"OTEL_EXPORTER_OTLP_ENDPOINT="+collector.URL,
		"OTEL_SERVICE_NAME=",
		"OTEL_RESOURCE_ATTRIBUTES=",
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting apiproxy child: %v", err)
	}
	waitForListener(t, addr)

	// One gate rejection is enough to move apiproxy.auth.rejections (and the
	// 401 itself moves apiproxy.requests): the client auth gate refuses the
	// request before any upstream call.
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/messages", nil)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("unauthenticated request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", resp.StatusCode)
	}

	// SIGTERM must take the graceful lane: drain, flush, exit 0.
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signalling apiproxy child: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("apiproxy child did not exit cleanly on SIGTERM: %v", err)
	}

	// The flush happens before process exit, so the export is complete once
	// Wait returns. The OTLP payload is protobuf, but instrument names are
	// plain strings in it, which is enough to tie the export to the proxy's
	// own instruments.
	mu.Lock()
	defer mu.Unlock()
	if len(metricsBodies) == 0 {
		t.Fatal("no OTLP metrics export reached the collector on shutdown; the SDK provider was never registered")
	}
	if !bytes.Contains(metricsBodies, []byte("apiproxy.auth.rejections")) {
		t.Fatal("metrics export does not include apiproxy.auth.rejections; the proxy's instruments are not the ones exporting")
	}
}
