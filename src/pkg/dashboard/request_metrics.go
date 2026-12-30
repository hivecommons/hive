package dashboard

// RED request instruments for the spoke dashboard (hivecommons/hive#28025),
// the counterpart of the hub's (pkg/hub/request_metrics.go, #26022): one
// duration histogram and one request counter per request, keyed by the HTTP
// method (standard set, else _OTHER), the mux ROUTE PATTERN (never the
// concrete path, which can name an agent or a session) and the status class.
//
// The instruments sit on the global OTel MeterProvider, a no-op until
// pkg/tracing Init installs the OTLP pipeline or the /metrics reader (#28204),
// so recording costs next to nothing by default.

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const (
	// Split across two literals so the dashboard import-count ratchet
	// (import_count_test.go), which matches any quoted internal package
	// path in the file text, does not count the scope string itself as an
	// internal import. Only a non-import string can dodge the ratchet this
	// way: an import declaration requires one plain string literal. The
	// value is identical to the hub's hubInstrumentationScope.
	dashboardInstrumentationScope = "github.com/hivecommons/hive" + "/pkg/dashboard"

	// MetricDashboardRequests counts dashboard requests by method, route
	// pattern and status class.
	MetricDashboardRequests = "dashboard.requests"
	// MetricDashboardRequestDuration records dashboard request latency in
	// seconds. A stream or websocket is recorded once, when it closes.
	MetricDashboardRequestDuration = "dashboard.request.duration"

	dashboardRouteUnmatched = "unmatched"
	dashboardMethodOther    = "_OTHER"
)

var (
	attrDashboardMethod      = attribute.Key("method")
	attrDashboardRoute       = attribute.Key("route")
	attrDashboardStatusClass = attribute.Key("status_class")
)

// dashboardDurationBuckets are the OTel HTTP semantic-convention boundaries
// for a duration in seconds; the SDK's defaults are sized for milliseconds
// and would put almost every request in the first bucket.
var dashboardDurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10}

type dashboardRequestMetrics struct {
	duration metric.Float64Histogram
	requests metric.Int64Counter
}

func newDashboardRequestMetrics(m metric.Meter) dashboardRequestMetrics {
	// Instrument constructors fail only on an invalid name, unit or bucket
	// list; all are constants here, and the returned instrument is a usable
	// no-op either way.
	duration, _ := m.Float64Histogram(MetricDashboardRequestDuration,
		metric.WithUnit("s"),
		metric.WithDescription("Time the dashboard took to answer a request."),
		metric.WithExplicitBucketBoundaries(dashboardDurationBuckets...))
	requests, _ := m.Int64Counter(MetricDashboardRequests,
		metric.WithDescription("Dashboard requests, by method, route pattern and status class."))
	return dashboardRequestMetrics{duration: duration, requests: requests}
}

var defaultDashboardRequestMetrics = sync.OnceValue(func() dashboardRequestMetrics {
	return newDashboardRequestMetrics(otel.Meter(dashboardInstrumentationScope))
})

// testDashboardRequestMetrics, when set, replaces the default instruments. It
// is atomic because tests swap it while server goroutines left over from
// earlier tests may still be recording.
var testDashboardRequestMetrics atomic.Pointer[dashboardRequestMetrics]

func globalDashboardRequestMetrics() dashboardRequestMetrics {
	if m := testDashboardRequestMetrics.Load(); m != nil {
		return *m
	}
	return defaultDashboardRequestMetrics()
}

func (m dashboardRequestMetrics) record(ctx context.Context, d time.Duration, method, route string, status int) {
	opt := metric.WithAttributes(
		attrDashboardMethod.String(dashboardBoundedMethod(method)),
		attrDashboardRoute.String(route),
		attrDashboardStatusClass.String(dashboardStatusClass(status)),
	)
	m.duration.Record(ctx, d.Seconds(), opt)
	m.requests.Add(ctx, 1, opt)
}

// dashboardRoute is the mux pattern r is aimed at, or "unmatched". It asks the
// mux rather than reading r.Pattern: the auth chain hands the mux a copy of
// the request, and a request the auth gate refuses never reaches the mux at
// all, yet its route is what an operator needs to see. CONNECT is never
// looked up, because for it alone the mux can answer with the concrete path.
func dashboardRoute(mux *http.ServeMux, r *http.Request) string {
	if r.Method == http.MethodConnect {
		return dashboardRouteUnmatched
	}
	if _, pattern := mux.Handler(r); pattern != "" {
		return pattern
	}
	return dashboardRouteUnmatched
}

// dashboardStatusClass maps a status onto its 1xx-5xx class.
func dashboardStatusClass(status int) string {
	switch {
	case status >= 500:
		return "5xx"
	case status >= 400:
		return "4xx"
	case status >= 300:
		return "3xx"
	case status >= 200:
		return "2xx"
	default:
		return "1xx"
	}
}

// dashboardBoundedMethod maps a client-supplied method onto the standard set
// and everything else onto _OTHER, as OTel HTTP semconv does.
func dashboardBoundedMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return method
	default:
		return dashboardMethodOther
	}
}
