package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestSignalsEnabled(t *testing.T) {
	cases := []struct {
		name            string
		env             map[string]string
		traces, metrics bool
	}{
		{"unset", nil, false, false},
		{"shared endpoint", map[string]string{envEndpoint: "http://collector:4318"}, true, true},
		{"traces only", map[string]string{envTracesEndpoint: "http://c/v1/traces"}, true, false},
		{"metrics only", map[string]string{envMetricsEndpoint: "http://c/v1/metrics"}, false, true},
		{"blank endpoint", map[string]string{envEndpoint: "  "}, false, false},
		{"sdk disabled", map[string]string{envEndpoint: "http://c", envSDKDisabled: "TRUE"}, false, false},
		{"traces exporter none", map[string]string{envEndpoint: "http://c", envTracesExporter: "none"}, false, true},
		{"metrics exporter none", map[string]string{envEndpoint: "http://c", envMetricsExporter: "None"}, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			traces, metrics := signalsEnabled(envOf(tc.env))
			if traces != tc.traces || metrics != tc.metrics {
				t.Fatalf("signalsEnabled = (%v, %v), want (%v, %v)", traces, metrics, tc.traces, tc.metrics)
			}
		})
	}
}

// With no endpoint configured initTelemetry must leave the global providers
// alone so deployments without a collector pay nothing.
func TestInitTelemetryWithoutEndpointKeepsNoopProviders(t *testing.T) {
	tp, mp := otel.GetTracerProvider(), otel.GetMeterProvider()
	shutdown, err := initTelemetryFromEnv(context.Background(), envOf(nil))
	if err != nil {
		t.Fatalf("initTelemetryFromEnv: %v", err)
	}
	shutdown()
	shutdown()
	if otel.GetTracerProvider() != tp || otel.GetMeterProvider() != mp {
		t.Fatal("initTelemetryFromEnv replaced a global provider without an endpoint")
	}
}

func TestInitTelemetryRejectsGRPCProtocol(t *testing.T) {
	tp := otel.GetTracerProvider()
	_, err := initTelemetryFromEnv(context.Background(), envOf(map[string]string{
		envEndpoint: "http://collector:4317",
		envProtocol: "grpc",
	}))
	if err == nil || !strings.Contains(err.Error(), envProtocol) {
		t.Fatalf("err = %v, want an unsupported-protocol error naming %s", err, envProtocol)
	}
	if otel.GetTracerProvider() != tp {
		t.Fatal("a rejected configuration must not install a provider")
	}
}

func TestNewTelemetryResourceDefaultsAndEnvOverride(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	res, err := newTelemetryResource(context.Background())
	if err != nil {
		t.Fatalf("newTelemetryResource: %v", err)
	}
	if got, _ := res.Set().Value(attribute.Key("service.name")); got.AsString() != defaultServiceName {
		t.Fatalf("service.name = %q, want %q", got.AsString(), defaultServiceName)
	}

	t.Setenv("OTEL_SERVICE_NAME", "apiproxy-edge")
	res, err = newTelemetryResource(context.Background())
	if err != nil {
		t.Fatalf("newTelemetryResource: %v", err)
	}
	if got, _ := res.Set().Value(attribute.Key("service.name")); got.AsString() != "apiproxy-edge" {
		t.Fatalf("service.name = %q, want OTEL_SERVICE_NAME to override", got.AsString())
	}
}

// With an endpoint set, initTelemetry must actually export: one span and one
// counter recorded through the OTel API reach the collector as /v1/traces and
// /v1/metrics POSTs when shutdown flushes.
func TestInitTelemetryExportsToCollectorOnShutdown(t *testing.T) {
	prevTP, prevMP, prevProp := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetMeterProvider(prevMP)
		otel.SetTextMapPropagator(prevProp)
	})

	var (
		mu    sync.Mutex
		posts = map[string]int{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			mu.Lock()
			posts[r.URL.Path]++
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(envEndpoint, srv.URL)

	flush, err := initTelemetry(context.Background())
	if err != nil {
		t.Fatalf("initTelemetry: %v", err)
	}
	_, span := otel.Tracer("apiproxy/telemetry/test").Start(context.Background(), "test.span")
	span.End()
	counter, err := otel.Meter("apiproxy/telemetry/test").Int64Counter("test.counter")
	if err != nil {
		t.Fatalf("Int64Counter: %v", err)
	}
	counter.Add(context.Background(), 1)
	flush()

	mu.Lock()
	defer mu.Unlock()
	if posts["/v1/traces"] == 0 || posts["/v1/metrics"] == 0 {
		t.Fatalf("collector POSTs = %v, want /v1/traces and /v1/metrics", posts)
	}
}

func caCertPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "apiproxy-telemetry-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}

func TestInitTelemetryResourceErrorInstallsNothing(t *testing.T) {
	tp, mp := otel.GetTracerProvider(), otel.GetMeterProvider()
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment")
	shutdown, err := initTelemetryFromEnv(context.Background(), envOf(map[string]string{envEndpoint: "http://collector:4318"}))
	if err == nil {
		t.Fatal("initTelemetryFromEnv must surface an invalid OTEL_RESOURCE_ATTRIBUTES")
	}
	shutdown()
	if otel.GetTracerProvider() != tp || otel.GetMeterProvider() != mp {
		t.Fatal("a resource error must not install a provider")
	}
}

func TestInitTelemetryTraceExporterErrorInstallsNothing(t *testing.T) {
	tp, mp := otel.GetTracerProvider(), otel.GetMeterProvider()
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv(envEndpoint, "http://collector:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE", caCertPEM(t))
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_INSECURE", "true")
	shutdown, err := initTelemetryFromEnv(context.Background(), envOf(map[string]string{envEndpoint: "http://collector:4318"}))
	if err == nil || !strings.Contains(err.Error(), "trace exporter") {
		t.Fatalf("err = %v, want a trace exporter error", err)
	}
	shutdown()
	if otel.GetTracerProvider() != tp || otel.GetMeterProvider() != mp {
		t.Fatal("a trace exporter error must not install a provider")
	}
}

func TestInitTelemetryMetricExporterErrorTearsDownTraces(t *testing.T) {
	tp, mp := otel.GetTracerProvider(), otel.GetMeterProvider()
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv(envEndpoint, "http://collector:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_CERTIFICATE", caCertPEM(t))
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_INSECURE", "true")
	shutdown, err := initTelemetryFromEnv(context.Background(), envOf(map[string]string{envEndpoint: "http://collector:4318"}))
	if err == nil || !strings.Contains(err.Error(), "metric exporter") {
		t.Fatalf("err = %v, want a metric exporter error", err)
	}
	shutdown()
	if otel.GetTracerProvider() != tp || otel.GetMeterProvider() != mp {
		t.Fatal("a metric exporter error must not leave the trace provider installed")
	}
}
