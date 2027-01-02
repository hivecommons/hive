package telemetry

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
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
	"go.opentelemetry.io/otel/log"
)

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestSignalsEnabled(t *testing.T) {
	cases := []struct {
		name                  string
		env                   map[string]string
		traces, metrics, logs bool
	}{
		{"unset", nil, false, false, false},
		{"shared endpoint", map[string]string{envEndpoint: "http://collector:4318"}, true, true, true},
		{"traces only", map[string]string{envTracesEndpoint: "http://c/v1/traces"}, true, false, false},
		{"metrics only", map[string]string{envMetricsEndpoint: "http://c/v1/metrics"}, false, true, false},
		{"logs only", map[string]string{envLogsEndpoint: "http://c/v1/logs"}, false, false, true},
		{"blank endpoint", map[string]string{envEndpoint: "  "}, false, false, false},
		{"sdk disabled", map[string]string{envEndpoint: "http://c", envSDKDisabled: "TRUE"}, false, false, false},
		{"traces exporter none", map[string]string{envEndpoint: "http://c", envTracesExporter: "none"}, false, true, true},
		{"metrics exporter none", map[string]string{envEndpoint: "http://c", envMetricsExporter: "None"}, true, false, true},
		{"logs exporter none", map[string]string{envEndpoint: "http://c", envLogsExporter: "none"}, true, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			traces, metrics, logs := signalsEnabled(envOf(tc.env))
			if traces != tc.traces || metrics != tc.metrics || logs != tc.logs {
				t.Fatalf("signalsEnabled = (%v, %v, %v), want (%v, %v, %v)", traces, metrics, logs, tc.traces, tc.metrics, tc.logs)
			}
		})
	}
}

// With no endpoint configured Init must leave the global providers alone:
// that is the zero-behaviour-change contract for current users.
func TestInitWithoutEndpointKeepsNoopProviders(t *testing.T) {
	tp, mp := otel.GetTracerProvider(), otel.GetMeterProvider()
	shutdown, err := initFromEnv(context.Background(), defaultServiceName, "v1", envOf(nil))
	if err != nil {
		t.Fatalf("initFromEnv: %v", err)
	}
	shutdown()
	shutdown()
	if otel.GetTracerProvider() != tp || otel.GetMeterProvider() != mp {
		t.Fatal("initFromEnv replaced a global provider without an endpoint")
	}
}

func TestInitRejectsGRPCProtocol(t *testing.T) {
	tp := otel.GetTracerProvider()
	_, err := initFromEnv(context.Background(), defaultServiceName, "v1", envOf(map[string]string{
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

func TestNewResourceDefaultsAndEnvOverride(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	res, err := newResource(context.Background(), defaultServiceName, "1.2.3")
	if err != nil {
		t.Fatalf("newResource: %v", err)
	}
	if got, _ := res.Set().Value(attribute.Key("service.name")); got.AsString() != defaultServiceName {
		t.Fatalf("service.name = %q, want %q", got.AsString(), defaultServiceName)
	}
	if got, _ := res.Set().Value(attribute.Key("service.version")); got.AsString() != "1.2.3" {
		t.Fatalf("service.version = %q, want 1.2.3", got.AsString())
	}

	t.Setenv("OTEL_SERVICE_NAME", "crux-edge")
	res, err = newResource(context.Background(), defaultServiceName, "")
	if err != nil {
		t.Fatalf("newResource: %v", err)
	}
	if got, _ := res.Set().Value(attribute.Key("service.name")); got.AsString() != "crux-edge" {
		t.Fatalf("service.name = %q, want OTEL_SERVICE_NAME to override", got.AsString())
	}
	if _, ok := res.Set().Value(attribute.Key("service.version")); ok {
		t.Fatal("an empty version must not stamp service.version")
	}
}

// InitFor exists so a non-crux binary sharing this package (apiproxy,
// hivecommons/hive#28159) identifies as itself, not as crux, on the collector:
// the caller's service name is what the resource stamps when the environment
// does not name one, and the no-endpoint contract of Init carries over.
func TestInitForDefaultsServiceNameToCaller(t *testing.T) {
	t.Setenv("OTEL_SERVICE_NAME", "")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv(envEndpoint, "")
	res, err := newResource(context.Background(), "apiproxy", "v1")
	if err != nil {
		t.Fatalf("newResource: %v", err)
	}
	if got, _ := res.Set().Value(attribute.Key("service.name")); got.AsString() != "apiproxy" {
		t.Fatalf("service.name = %q, want apiproxy", got.AsString())
	}

	tp, mp := otel.GetTracerProvider(), otel.GetMeterProvider()
	shutdown, err := InitFor(context.Background(), "apiproxy", "")
	if err != nil {
		t.Fatalf("InitFor: %v", err)
	}
	shutdown()
	if otel.GetTracerProvider() != tp || otel.GetMeterProvider() != mp {
		t.Fatal("InitFor replaced a global provider without an endpoint")
	}
}

// With an endpoint set, Init must actually export: one span and one counter
// recorded through the OTel API, and one record through the slog bridge,
// reach the collector as /v1/traces, /v1/metrics and /v1/logs POSTs when
// Shutdown flushes — the logs side is hivecommons/crux#254.
func TestInitExportsToCollectorOnShutdown(t *testing.T) {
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

	flush, err := Init(context.Background(), "test")
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	_, span := otel.Tracer("crux/telemetry/test").Start(context.Background(), "test.span")
	span.End()
	counter, err := otel.Meter("crux/telemetry/test").Int64Counter("test.counter")
	if err != nil {
		t.Fatalf("Int64Counter: %v", err)
	}
	counter.Add(context.Background(), 1)

	// The bridge wraps the stderr text handler: the record must reach the
	// collector (below, as /v1/logs) while stderr keeps writing it, and the
	// wrapped handler's level still decides what is emitted at all — the
	// Debug record below is filtered off both sinks.
	var stderr bytes.Buffer
	logger := slog.New(SlogHandler("crux/telemetry/test",
		slog.NewTextHandler(&stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	logger.Warn("bridge check", "component", "telemetry")
	logger.Debug("filtered check")
	if !strings.Contains(stderr.String(), "bridge check") {
		t.Fatalf("the bridge must not change the wrapped handler's output: %q", stderr.String())
	}
	if strings.Contains(stderr.String(), "filtered check") {
		t.Fatalf("the bridge must not widen the wrapped handler's level: %q", stderr.String())
	}
	// WithAttrs and WithGroup ride along: the group prefix reaches the
	// wrapped handler exactly as it would without the bridge.
	grouped := logger.WithGroup("g").With(slog.String("pre", "set"))
	grouped.Warn("grouped check", "x", 1)
	if !strings.Contains(stderr.String(), "g.pre=set") || !strings.Contains(stderr.String(), "g.x=1") {
		t.Fatalf("WithGroup/WithAttrs must pass through unchanged: %q", stderr.String())
	}
	flush()

	mu.Lock()
	defer mu.Unlock()
	if posts["/v1/traces"] == 0 || posts["/v1/metrics"] == 0 || posts["/v1/logs"] == 0 {
		t.Fatalf("collector POSTs = %v, want /v1/traces, /v1/metrics and /v1/logs", posts)
	}
}

// caCertPEM writes a self-signed certificate the exporters' CERTIFICATE env
// variables can load, so a TLS root can be configured against an http://
// endpoint — the one exporter construction error reachable through env.
func caCertPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "crux-telemetry-test"},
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

func TestInitResourceErrorInstallsNothing(t *testing.T) {
	tp, mp := otel.GetTracerProvider(), otel.GetMeterProvider()
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment") // no '=': ErrPartialResource
	shutdown, err := initFromEnv(context.Background(), defaultServiceName, "v1", envOf(map[string]string{envEndpoint: "http://collector:4318"}))
	if err == nil {
		t.Fatal("initFromEnv must surface an invalid OTEL_RESOURCE_ATTRIBUTES")
	}
	shutdown()
	if otel.GetTracerProvider() != tp || otel.GetMeterProvider() != mp {
		t.Fatal("a resource error must not install a provider")
	}
}

func TestInitTraceExporterErrorInstallsNothing(t *testing.T) {
	tp, mp := otel.GetTracerProvider(), otel.GetMeterProvider()
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv(envEndpoint, "http://collector:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE", caCertPEM(t))
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_INSECURE", "true")
	shutdown, err := initFromEnv(context.Background(), defaultServiceName, "v1", envOf(map[string]string{envEndpoint: "http://collector:4318"}))
	if err == nil || !strings.Contains(err.Error(), "trace exporter") {
		t.Fatalf("err = %v, want a trace exporter error", err)
	}
	shutdown()
	if otel.GetTracerProvider() != tp || otel.GetMeterProvider() != mp {
		t.Fatal("a trace exporter error must not install a provider")
	}
}

// When the metric pipeline fails after the trace pipeline was built, the
// trace provider is shut down and neither global is replaced.
func TestInitMetricExporterErrorTearsDownTraces(t *testing.T) {
	tp, mp := otel.GetTracerProvider(), otel.GetMeterProvider()
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv(envEndpoint, "http://collector:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_CERTIFICATE", caCertPEM(t))
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_INSECURE", "true")
	shutdown, err := initFromEnv(context.Background(), defaultServiceName, "v1", envOf(map[string]string{envEndpoint: "http://collector:4318"}))
	if err == nil || !strings.Contains(err.Error(), "metric exporter") {
		t.Fatalf("err = %v, want a metric exporter error", err)
	}
	shutdown()
	if otel.GetTracerProvider() != tp || otel.GetMeterProvider() != mp {
		t.Fatal("a metric exporter error must not leave the trace provider installed")
	}
}

// When the log pipeline fails after the trace and metric pipelines were
// built, they are shut down, no global is replaced and no slog bridge is
// left behind (hivecommons/crux#254).
func TestInitLogExporterErrorInstallsNothing(t *testing.T) {
	tp, mp := otel.GetTracerProvider(), otel.GetMeterProvider()
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv(envEndpoint, "http://collector:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_CERTIFICATE", caCertPEM(t))
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_INSECURE", "true")
	shutdown, err := initFromEnv(context.Background(), defaultServiceName, "v1", envOf(map[string]string{envEndpoint: "http://collector:4318"}))
	if err == nil || !strings.Contains(err.Error(), "log exporter") {
		t.Fatalf("err = %v, want a log exporter error", err)
	}
	shutdown()
	if otel.GetTracerProvider() != tp || otel.GetMeterProvider() != mp {
		t.Fatal("a log exporter error must not leave a provider installed")
	}
	base := slog.NewTextHandler(io.Discard, nil)
	if got := SlogHandler("crux", base); got != base {
		t.Fatal("a log exporter error must not leave a slog bridge behind")
	}
}

// Without a logs pipeline SlogHandler hands back the wrapped handler as is:
// the default (no OTLP environment) is byte-for-byte the pre-bridge slog
// path, not a bridge over a no-op.
func TestSlogHandlerWithoutLogsPipelineReturnsBase(t *testing.T) {
	shutdown, err := initFromEnv(context.Background(), defaultServiceName, "v1", envOf(nil))
	if err != nil {
		t.Fatalf("initFromEnv: %v", err)
	}
	shutdown()
	base := slog.NewTextHandler(io.Discard, nil)
	if got := SlogHandler("crux", base); got != base {
		t.Fatal("SlogHandler must return the wrapped handler unchanged when no logs pipeline is registered")
	}
}

func TestOtelSeverity(t *testing.T) {
	cases := []struct {
		level slog.Level
		want  log.Severity
	}{
		{slog.LevelDebug, log.SeverityDebug1},
		{slog.LevelInfo, log.SeverityInfo1},
		{slog.LevelWarn, log.SeverityWarn1},
		{slog.LevelError, log.SeverityError1},
		{slog.LevelWarn + 2, log.SeverityWarn1},
		{slog.LevelError - 1, log.SeverityWarn1},
		{slog.LevelInfo - 1, log.SeverityDebug1},
	}
	for _, tc := range cases {
		if got := otelSeverity(tc.level); got != tc.want {
			t.Errorf("otelSeverity(%v) = %v, want %v", tc.level, got, tc.want)
		}
	}
}

// upperString is a fmt.Stringer payload for the KindAny conversion.
type upperString string

func (u upperString) String() string { return strings.ToUpper(string(u)) }

func TestSlogAttr(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cases := []struct {
		name   string
		attr   slog.Attr
		prefix string
		want   []attribute.KeyValue
	}{
		{"string", slog.String("k", "v"), "", []attribute.KeyValue{attribute.String("k", "v")}},
		{"int64", slog.Int64("n", 3), "", []attribute.KeyValue{attribute.Int64("n", 3)}},
		{"uint64 stringified", slog.Uint64("n", 7), "", []attribute.KeyValue{attribute.String("n", "7")}},
		{"float64", slog.Float64("f", 1.5), "", []attribute.KeyValue{attribute.Float64("f", 1.5)}},
		{"bool", slog.Bool("b", true), "", []attribute.KeyValue{attribute.Bool("b", true)}},
		{"duration", slog.Duration("d", 1500*time.Millisecond), "", []attribute.KeyValue{attribute.String("d", "1.5s")}},
		{"time", slog.Time("ts", ts), "", []attribute.KeyValue{attribute.String("ts", ts.Format(time.RFC3339Nano))}},
		{"error", slog.Any("err", errors.New("boom")), "", []attribute.KeyValue{attribute.String("err", "boom")}},
		{"stringer", slog.Any("s", upperString("x")), "", []attribute.KeyValue{attribute.String("s", "X")}},
		{"bytes", slog.Any("b", []byte("hi")), "", []attribute.KeyValue{attribute.String("b", "hi")}},
		{"nil any", slog.Any("n", nil), "", []attribute.KeyValue{attribute.String("n", "<nil>")}},
		{"other any", slog.Any("m", map[string]int{"a": 1}), "", []attribute.KeyValue{attribute.String("m", "map[a:1]")}},
		{"zero attr ignored", slog.Attr{}, "", nil},
		{"group flattened", slog.Attr{Key: "g", Value: slog.GroupValue(slog.String("a", "1"), slog.Int64("b", 2))}, "",
			[]attribute.KeyValue{attribute.String("g.a", "1"), attribute.Int64("g.b", 2)}},
		{"prefix", slog.String("k", "v"), "pre", []attribute.KeyValue{attribute.String("pre.k", "v")}},
		{"group under prefix", slog.Attr{Key: "g", Value: slog.GroupValue(slog.String("a", "1"))}, "pre",
			[]attribute.KeyValue{attribute.String("pre.g.a", "1")}},
		{"empty-key group keeps prefix", slog.Attr{Key: "", Value: slog.GroupValue(slog.String("a", "1"))}, "pre",
			[]attribute.KeyValue{attribute.String("pre.a", "1")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := slogAttr(tc.attr, tc.prefix)
			if len(got) != len(tc.want) {
				t.Fatalf("slogAttr = %v, want %v", got, tc.want)
			}
			for i, kv := range got {
				if kv.Key != tc.want[i].Key || kv.Value.Emit() != tc.want[i].Value.Emit() {
					t.Fatalf("slogAttr[%d] = %v=%v, want %v=%v", i, kv.Key, kv.Value.Emit(), tc.want[i].Key, tc.want[i].Value.Emit())
				}
			}
		})
	}
}
