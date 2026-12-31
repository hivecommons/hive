package hub

import (
	"net/http"
	"os"
	"strings"

	"github.com/hivecommons/hive/pkg/tracing"
)

// registerMetricsRoute mounts the hub's Prometheus endpoint (#28204). It has
// the spoke dashboard's gate: absent unless HIVE_METRICS_ENABLED is set, and
// then refusing every request that lacks the HIVE_METRICS_TOKEN bearer token,
// or every request at all while no token is configured.
func (s *HubServer) registerMetricsRoute() {
	if !tracing.MetricsEnabled(os.Getenv) {
		return
	}
	s.mux.HandleFunc("GET /metrics", s.handleMetrics)
	if tracing.MetricsToken(os.Getenv) == "" && s.logger != nil {
		s.logger.Warn("HIVE_METRICS_ENABLED is set but HIVE_METRICS_TOKEN is not; /metrics will refuse every request (403) until a token is configured")
	}
}

// handleMetrics serves the hub's request rate, error and latency series,
// and the tunnel-failure, connection and dropped-webhook counters:
//
//	hive_hub_requests_total{hive_id,method,route,status_class}
//	hive_hub_request_duration_seconds{hive_id,method,route,status_class}
//	hive_hub_tunnel_failures_total{hive_id,reason}
//	hive_hub_connections_total{hive_id,method,route}
//	hive_hub_webhook_pending_dropped_total{hive_id,reason}
func (s *HubServer) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if !tracing.AuthorizeMetrics(w, r, tracing.MetricsToken(os.Getenv)) {
		return
	}
	var b strings.Builder
	if err := tracing.WritePrometheus(r.Context(), &b, ""); err != nil {
		if s.logger != nil {
			s.logger.Warn("metrics: request metrics unavailable", "error", err)
		}
		http.Error(w, "request metrics unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", tracing.PrometheusContentType)
	_, _ = w.Write([]byte(b.String()))
}
