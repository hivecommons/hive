package hub

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/hivecommons/hive/pkg/tracing"
)

func getHubMetrics(h http.Handler, token string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestHubMetricsRouteGate: the route is absent by default, and refuses every
// request without the configured bearer token (#28204).
func TestHubMetricsRouteGate(t *testing.T) {
	for _, tc := range []struct {
		name, enabled, token, sent string
		want                       int
	}{
		{"disabled", "", "s3cret", "s3cret", http.StatusNotFound},
		{"enabled without token", "1", "", "", http.StatusForbidden},
		{"no bearer", "1", "s3cret", "", http.StatusUnauthorized},
		{"wrong bearer", "1", "s3cret", "nope", http.StatusUnauthorized},
		{"right bearer", "1", "s3cret", "s3cret", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HIVE_METRICS_ENABLED", tc.enabled)
			t.Setenv("HIVE_METRICS_TOKEN", tc.token)
			s := &HubServer{mux: http.NewServeMux()}
			s.registerMetricsRoute()
			if w := getHubMetrics(s.mux, tc.sent); w.Code != tc.want {
				t.Errorf("status = %d, want %d", w.Code, tc.want)
			}
		})
	}
}

// TestHubMetricsExposeRequests: a request served by the hub shows up on
// /metrics with rate, status class and a sub-second latency bucket, and a
// tunnel failure and a hijacked connection show up as their own counters,
// with no collector configured (#28530).
func TestHubMetricsExposeRequests(t *testing.T) {
	t.Setenv("HIVE_METRICS_ENABLED", "1")
	t.Setenv("HIVE_METRICS_TOKEN", "s3cret")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	shutdown, err := tracing.Init(context.Background(), tracing.Config{Prometheus: true, HiveID: "hub-1"})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	m := newHubRequestMetrics(otel.GetMeterProvider().Meter(hubInstrumentationScope))
	prev := testHubRequestMetrics.Swap(&m)
	t.Cleanup(func() {
		testHubRequestMetrics.Store(prev)
		_ = shutdown(context.Background())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	})

	s := &HubServer{mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /boom", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	s.registerMetricsRoute()
	h := instrumentRequests(s.mux)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/boom", nil))
	m.tunnelFailures.Add(context.Background(), 1,
		metric.WithAttributes(attribute.String("reason", "gate_rejected")))
	m.connections.Add(context.Background(), 1,
		metric.WithAttributes(attrHubMethod.String("GET"), attrHubRoute.String("GET /api/tunnel")))

	body := getHubMetrics(h, "s3cret").Body.String()
	const labels = `hive_id="hub-1",method="GET",route="GET /boom",status_class="5xx"`
	for _, want := range []string{
		"hive_hub_requests_total{" + labels + "} 1\n",
		"hive_hub_request_duration_seconds_count{" + labels + "} 1\n",
		"hive_hub_request_duration_seconds_bucket{" + labels + `,le="0.005"`,
		`hive_hub_tunnel_failures_total{hive_id="hub-1",reason="gate_rejected"} 1` + "\n",
		`hive_hub_connections_total{hive_id="hub-1",method="GET",route="GET /api/tunnel"} 1` + "\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %q:\n%s", want, body)
		}
	}
}
