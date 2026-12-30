package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	metricnoop "go.opentelemetry.io/otel/metric/noop"

	"github.com/hivecommons/hive/pkg/tracing"
)

// TestHandleMetricsExposesRequestMetrics: the dashboard's request count and
// latency reach /metrics with no collector configured (#28204).
func TestHandleMetricsExposesRequestMetrics(t *testing.T) {
	t.Setenv("HIVE_METRICS_TOKEN", "sk-metrics")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	shutdown, err := tracing.Init(context.Background(), tracing.Config{Prometheus: true})
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	m := newDashboardRequestMetrics(otel.GetMeterProvider().Meter(dashboardInstrumentationScope))
	prev := testDashboardRequestMetrics.Swap(&m)
	t.Cleanup(func() {
		testDashboardRequestMetrics.Store(prev)
		_ = shutdown(context.Background())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	})
	m.record(context.Background(), 30*time.Millisecond, http.MethodGet, "GET /api/red-metrics-test", http.StatusInternalServerError)

	s := covApiServer(t)
	s.deps.Config.HiveID = "test-hive"
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer sk-metrics")
	rec := httptest.NewRecorder()
	s.handleMetrics(rec, req)

	body := rec.Body.String()
	const labels = `hive_id="test-hive",method="GET",route="GET /api/red-metrics-test",status_class="5xx"`
	for _, want := range []string{
		"# TYPE hive_dashboard_request_duration_seconds histogram\n",
		"hive_dashboard_requests_total{" + labels + "} 1\n",
		"hive_dashboard_request_duration_seconds_bucket{" + labels + `,le="0.025"} 0` + "\n",
		"hive_dashboard_request_duration_seconds_bucket{" + labels + `,le="0.05"} 1` + "\n",
		"hive_estimated_cost_usd_total{",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %q:\n%s", want, body)
		}
	}
}
