package tracing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

func scrape(t *testing.T, hiveID string) string {
	t.Helper()
	var b strings.Builder
	if err := WritePrometheus(context.Background(), &b, hiveID); err != nil {
		t.Fatalf("WritePrometheus: %v", err)
	}
	return b.String()
}

// recordRequests records two requests on a hub-shaped pair of instruments,
// one tunnel failure, one hijacked connection and one dropped pending
// webhook on the counters /metrics must also expose (#28530, #29018), plus
// one count on an instrument it must not.
func recordRequests(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	m := otel.GetMeterProvider().Meter("test")
	requests, err := m.Int64Counter("hub.requests", metric.WithDescription("Requests."))
	if err != nil {
		t.Fatal(err)
	}
	duration, err := m.Float64Histogram("hub.request.duration", metric.WithUnit("s"),
		metric.WithDescription("Latency."), metric.WithExplicitBucketBoundaries(0.1, 1))
	if err != nil {
		t.Fatal(err)
	}
	tunnelFailures, err := m.Int64Counter("hub.tunnel.failures", metric.WithDescription("Failures."))
	if err != nil {
		t.Fatal(err)
	}
	connections, err := m.Int64Counter("hub.connections", metric.WithDescription("Connections."))
	if err != nil {
		t.Fatal(err)
	}
	pendingDropped, err := m.Int64Counter("hub.webhook.pending.dropped", metric.WithDescription("Drops."))
	if err != nil {
		t.Fatal(err)
	}
	other, err := m.Int64Counter("github.requests")
	if err != nil {
		t.Fatal(err)
	}
	attrs := metric.WithAttributes(attribute.String("method", "GET"),
		attribute.String("route", `GET /a"b\c`), attribute.String("status_class", "5xx"))
	for _, d := range []float64{0.0625, 0.5} {
		requests.Add(ctx, 1, attrs)
		duration.Record(ctx, d, attrs)
	}
	tunnelFailures.Add(ctx, 2, metric.WithAttributes(attribute.String("reason", "tunnel_offline")))
	connections.Add(ctx, 1, metric.WithAttributes(attribute.String("method", "GET"),
		attribute.String("route", "GET /api/tunnel")))
	pendingDropped.Add(ctx, 1, metric.WithAttributes(attribute.String("reason", "expired")))
	other.Add(ctx, 1, metric.WithAttributes(attribute.String("caller", "unbounded")))
}

const wantExposition = `# HELP hive_hub_connections_total Connections.
# TYPE hive_hub_connections_total counter
hive_hub_connections_total{hive_id="h1",method="GET",route="GET /api/tunnel"} 1
# HELP hive_hub_request_duration_seconds Latency.
# TYPE hive_hub_request_duration_seconds histogram
hive_hub_request_duration_seconds_bucket{hive_id="h1",method="GET",route="GET /a\"b\\c",status_class="5xx",le="0.1"} 1
hive_hub_request_duration_seconds_bucket{hive_id="h1",method="GET",route="GET /a\"b\\c",status_class="5xx",le="1"} 2
hive_hub_request_duration_seconds_bucket{hive_id="h1",method="GET",route="GET /a\"b\\c",status_class="5xx",le="+Inf"} 2
hive_hub_request_duration_seconds_sum{hive_id="h1",method="GET",route="GET /a\"b\\c",status_class="5xx"} 0.5625
hive_hub_request_duration_seconds_count{hive_id="h1",method="GET",route="GET /a\"b\\c",status_class="5xx"} 2
# HELP hive_hub_requests_total Requests.
# TYPE hive_hub_requests_total counter
hive_hub_requests_total{hive_id="h1",method="GET",route="GET /a\"b\\c",status_class="5xx"} 2
# HELP hive_hub_tunnel_failures_total Failures.
# TYPE hive_hub_tunnel_failures_total counter
hive_hub_tunnel_failures_total{hive_id="h1",reason="tunnel_offline"} 2
# HELP hive_hub_webhook_pending_dropped_total Drops.
# TYPE hive_hub_webhook_pending_dropped_total counter
hive_hub_webhook_pending_dropped_total{hive_id="h1",reason="expired"} 1
`

// TestPrometheus_NoCollector is the default deployment of #28204: metrics on,
// no OTLP endpoint. The request instruments must still reach /metrics.
func TestPrometheus_NoCollector(t *testing.T) {
	restoreGlobalProvider(t)
	restoreGlobalMeterProvider(t)
	t.Setenv(otelEndpointEnv, "")

	for _, enabled := range []bool{false, true} {
		shutdown, err := Init(context.Background(), Config{Enabled: enabled, Prometheus: true, HiveID: "h1"})
		if err != nil {
			t.Fatalf("Init(enabled=%v): %v", enabled, err)
		}
		recordRequests(t)
		// An empty hive ID falls back to the one Init was given.
		if got := scrape(t, ""); got != wantExposition {
			t.Errorf("enabled=%v: exposition =\n%s\nwant\n%s", enabled, got, wantExposition)
		}
		if got := scrape(t, "other"); !strings.Contains(got, `{hive_id="other",`) {
			t.Errorf("enabled=%v: explicit hive ID not used:\n%s", enabled, got)
		}
		if err := shutdown(context.Background()); err != nil {
			t.Errorf("shutdown: %v", err)
		}
		if got := scrape(t, "h1"); got != "" {
			t.Errorf("exposition after shutdown = %q, want none", got)
		}
	}
}

// TestPrometheus_BesideOTLP: with a collector configured both readers are
// attached, and /metrics still exposes only the allowlisted instruments.
func TestPrometheus_BesideOTLP(t *testing.T) {
	restoreGlobalProvider(t)
	restoreGlobalMeterProvider(t)
	srv := newDropServer(t)

	shutdown, err := Init(context.Background(), Config{Enabled: true, Endpoint: srv.URL, Insecure: true, Prometheus: true, HiveID: "h1"})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	recordRequests(t)
	if got := scrape(t, "h1"); got != wantExposition {
		t.Errorf("exposition =\n%s\nwant\n%s", got, wantExposition)
	}
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		t.Errorf("shutdown: %v", err)
	}
}

func TestAuthorizeMetrics(t *testing.T) {
	for _, tc := range []struct {
		name, token, header string
		want                int
	}{
		{"no token configured", "", "Bearer x", http.StatusForbidden},
		{"no token configured, none sent", "", "", http.StatusForbidden},
		{"missing", "s3cret", "", http.StatusUnauthorized},
		{"wrong", "s3cret", "Bearer nope", http.StatusUnauthorized},
		{"correct", "s3cret", "Bearer s3cret", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
			if tc.header != "" {
				r.Header.Set("Authorization", tc.header)
			}
			w := httptest.NewRecorder()
			if ok := AuthorizeMetrics(w, r, tc.token); ok != (tc.want == http.StatusOK) || w.Code != tc.want {
				t.Errorf("AuthorizeMetrics = %v with status %d, want status %d", ok, w.Code, tc.want)
			}
		})
	}
}
