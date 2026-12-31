package hub

// RED request instrumentation for the hub control plane (#26022).
//
// The hub's request paths had no observability at all: no request metrics,
// no tracing, and slog only. This middleware wraps the hub's mux with the
// same bounded-enum RED pattern the crux serve API uses
// (crux/serve/metrics.go, hivecommons/crux#126): one server span, one
// duration histogram and one request counter per request, keyed by the
// HTTP method (standard set, else _OTHER), the mux ROUTE PATTERN ("GET
// /api/heartbeat", never the concrete path — a route like
// /api/saas/hives/{id} must not mint a label per hive) and the status
// class. Never a concrete path, token, hive id or body.
//
// Requests for a tunnelled hive's dashboard host never reach the mux; they are
// instrumented the same way under the fixed route "tunnel_dashboard". Tunnel
// requests the hub refuses or cannot deliver are also counted by reason.
//
// The instruments sit on the global OTel providers, which are OTel's
// delegating no-ops until the host process registers an SDK provider
// (pkg/tracing Init, opt-in via OTEL_EXPORTER_OTLP_ENDPOINT, or via
// HIVE_METRICS_ENABLED for GET /metrics, metrics_prometheus.go), so recording
// costs nothing by default — and the hub binary already links every piece,
// so no new platform or dependency is involved.

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const (
	hubInstrumentationScope = "github.com/hivecommons/hive/pkg/hub"

	// MetricHubRequests counts hub requests by method, route pattern and
	// status class.
	MetricHubRequests = "hub.requests"
	// MetricHubRequestDuration records hub request latency in seconds.
	MetricHubRequestDuration = "hub.request.duration"
	// MetricHubTunnelFailures counts tunnel requests the hub refused or could
	// not deliver, by reason.
	MetricHubTunnelFailures = "hub.tunnel.failures"
	// MetricHubPendingWebhookDropped counts deferred installation webhooks
	// the hub discarded without delivering, by reason (#29018).
	MetricHubPendingWebhookDropped = "hub.webhook.pending.dropped"
	// MetricHubConnections counts hijacked (WebSocket) connections by
	// method and route pattern. A hijacked connection is a session, not a
	// request (#28071): it never touches the request counter or the
	// duration histogram.
	MetricHubConnections = "hub.connections"

	hubRouteUnmatched       = "unmatched"
	hubRouteTunnelDashboard = "tunnel_dashboard"
	hubMethodOther          = "_OTHER"

	hubStatus1xx = "1xx"
	hubStatus2xx = "2xx"
	hubStatus3xx = "3xx"
	hubStatus4xx = "4xx"
	hubStatus5xx = "5xx"

	// The reasons on hub.webhook.pending.dropped.
	hubPendingDropExpired = "expired"
	hubPendingDropNoHive  = "no_hive"
)

var (
	attrHubMethod      = attribute.Key("method")
	attrHubRoute       = attribute.Key("route")
	attrHubStatusClass = attribute.Key("status_class")
	attrHubReason      = attribute.Key("reason")
)

// hubDurationBuckets are the OTel HTTP semantic-convention boundaries for a
// duration in seconds, as on the dashboard; the SDK's defaults are sized for
// milliseconds and would put almost every request in the first bucket.
var hubDurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10}

// hubRequestMetrics holds the hub's request instruments.
type hubRequestMetrics struct {
	duration       metric.Float64Histogram
	requests       metric.Int64Counter
	tunnelFailures metric.Int64Counter
	connections    metric.Int64Counter
	pendingDropped metric.Int64Counter
}

func newHubRequestMetrics(m metric.Meter) hubRequestMetrics {
	// Instrument constructors only fail on an invalid name, unit or bucket
	// list; all are constants here, and the returned instrument is a usable
	// no-op either way.
	duration, _ := m.Float64Histogram(MetricHubRequestDuration,
		metric.WithUnit("s"),
		metric.WithDescription("Time the hub control plane took to answer a request."),
		metric.WithExplicitBucketBoundaries(hubDurationBuckets...))
	requests, _ := m.Int64Counter(MetricHubRequests,
		metric.WithDescription("Hub control plane requests, by method, route pattern and status class."))
	tunnelFailures, _ := m.Int64Counter(MetricHubTunnelFailures,
		metric.WithDescription("Tunnel requests the hub refused or could not deliver, by reason."))
	connections, _ := m.Int64Counter(MetricHubConnections,
		metric.WithDescription("Hub hijacked (WebSocket) connections, by method and route pattern."))
	pendingDropped, _ := m.Int64Counter(MetricHubPendingWebhookDropped,
		metric.WithDescription("Deferred installation webhooks the hub discarded undelivered, by reason."))
	return hubRequestMetrics{duration: duration, requests: requests, tunnelFailures: tunnelFailures, connections: connections, pendingDropped: pendingDropped}
}

var defaultHubRequestMetrics = sync.OnceValue(func() hubRequestMetrics {
	return newHubRequestMetrics(otel.Meter(hubInstrumentationScope))
})

// testHubRequestMetrics, when set, replaces the default instruments. It is
// atomic because tests swap it while httptest server goroutines left over
// from earlier tests may still be recording.
var testHubRequestMetrics atomic.Pointer[hubRequestMetrics]

func globalHubRequestMetrics() hubRequestMetrics {
	if m := testHubRequestMetrics.Load(); m != nil {
		return *m
	}
	return defaultHubRequestMetrics()
}

// hubStatusRecorder captures the status a handler answered.
type hubStatusRecorder struct {
	http.ResponseWriter
	status int
	// hijacked marks a connection the handler took over with a hijack (a
	// WebSocket upgrade): no HTTP status will ever be written to it, and
	// the RED recording must not treat it as a request (#28071).
	hijacked bool
	// onHijack runs once, after a successful hijack, while the handler
	// still owns the connection.
	onHijack func()
}

func (w *hubStatusRecorder) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *hubStatusRecorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController find interfaces (Flusher, ...) on the
// writers this wraps — the mail relay's streaming relies on it, and the
// robots guard outside us does the same. Hijacking goes through Hijack below.
func (w *hubStatusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Hijack forwards a WebSocket upgrade's hijack through the wrapper and marks
// the connection hijacked. http.ResponseController — what gorilla and
// httputil's protocol-switching proxy dial through — finds this method
// before it ever needs Unwrap, and the controller on the wrapped writer
// walks the outer guards exactly as Unwrap did, so the upgrade path is
// unchanged, only observed (#28071).
func (w *hubStatusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.hijacked = true
		if w.onHijack != nil {
			w.onHijack()
		}
	}
	return conn, rw, err
}

// hubFlushRecorder is a hubStatusRecorder over a writer that can stream.
// Handlers type-assert http.Flusher, so the wrapper must offer Flush only
// when the wrapped writer does.
type hubFlushRecorder struct {
	*hubStatusRecorder
	http.Flusher
}

// hubStatusClass maps a status onto its 1xx-5xx class.
func hubStatusClass(status int) string {
	switch {
	case status >= 500:
		return hubStatus5xx
	case status >= 400:
		return hubStatus4xx
	case status >= 300:
		return hubStatus3xx
	case status >= 200:
		return hubStatus2xx
	default:
		return hubStatus1xx
	}
}

// hubBoundedMethod maps a client-supplied method onto the standard set and
// everything else onto _OTHER, as OTel HTTP semconv does for
// http.request.method.
func hubBoundedMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return method
	default:
		return hubMethodOther
	}
}

// instrumentRequests records one request's span, duration and count around
// next. It wraps the mux itself (inside the robots, tunnel-host and
// activity guards) so the matched route pattern — which Go's ServeMux
// records on the request it dispatches — is known once next returns. A
// handler that hijacks the connection (a WebSocket upgrade) instead gets
// its span ended at upgrade time and counted on hub.connections: the
// session's lifetime never enters hub.requests or hub.request.duration
// (#28071).
func instrumentRequests(next http.Handler) http.Handler {
	return instrumentRoute("", next)
}

// instrumentRoute is instrumentRequests for a handler outside the mux:
// fixedRoute, when set, is the route label in place of the matched pattern.
func instrumentRoute(fixedRoute string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx, span := otel.Tracer(hubInstrumentationScope).Start(r.Context(), "hub", trace.WithSpanKind(trace.SpanKindServer))
		rec := &hubStatusRecorder{ResponseWriter: w}
		var out http.ResponseWriter = rec
		if f, ok := w.(http.Flusher); ok {
			out = hubFlushRecorder{rec, f}
		}
		// The mux records the matched pattern on the request it dispatches.
		req := r.WithContext(ctx)
		// A hijack (WebSocket upgrade: GET /api/tunnel,
		// GET /api/contribute/ws) turns the request into a session whose
		// handler blocks for the connection's lifetime — hours for a
		// tunnel. End the span at upgrade time and count the connection
		// on its own instrument, so neither the span nor the metrics
		// report a multi-hour "request" (#28071).
		rec.onHijack = func() {
			route := fixedRoute
			if route == "" {
				route = req.Pattern
			}
			if route == "" {
				route = hubRouteUnmatched
			}
			attrs := []attribute.KeyValue{
				attrHubMethod.String(hubBoundedMethod(r.Method)),
				attrHubRoute.String(route),
			}
			span.SetName(route)
			span.SetAttributes(attrs...)
			span.End()
			globalHubRequestMetrics().recordConnection(ctx, attrs)
		}
		// A handler panic unwinds through here (net/http recovers it
		// further up), so record in a defer and count it as a 5xx; the
		// panic then continues with the same value. A reverse proxy panics
		// with ErrAbortHandler when the client leaves mid-response (every
		// closed dashboard stream); that is not a hub failure, so the
		// answered status stands. Any other panic is one, client or not.
		returned := false
		defer func() {
			if rec.hijacked {
				// onHijack already ended the span at upgrade time and
				// counted the connection; a hijacked session is not a
				// request. This returns before recover, so a panic
				// continues untouched.
				return
			}
			p := recover()
			status := rec.status
			if status == 0 {
				status = http.StatusOK
			}
			clientLeft := p == http.ErrAbortHandler && r.Context().Err() != nil
			if !returned && !clientLeft {
				status = http.StatusInternalServerError
				span.SetStatus(codes.Error, "handler panic")
			} else if status >= http.StatusInternalServerError {
				// OTel HTTP semconv: a server span is an error on 5xx
				// only; 4xx is the client's fault and stays unset.
				span.SetStatus(codes.Error, "")
			}
			route := fixedRoute
			if route == "" {
				route = req.Pattern
			}
			if route == "" {
				route = hubRouteUnmatched
			}
			attrs := []attribute.KeyValue{
				attrHubMethod.String(hubBoundedMethod(r.Method)),
				attrHubRoute.String(route),
				attrHubStatusClass.String(hubStatusClass(status)),
			}
			span.SetName(route)
			span.SetAttributes(attrs...)
			span.End()
			globalHubRequestMetrics().record(ctx, time.Since(start), attrs)
			if p != nil {
				panic(p)
			}
		}()
		next.ServeHTTP(out, req)
		returned = true
	})
}

func (m hubRequestMetrics) record(ctx context.Context, d time.Duration, attrs []attribute.KeyValue) {
	opt := metric.WithAttributes(attrs...)
	m.duration.Record(ctx, d.Seconds(), opt)
	m.requests.Add(ctx, 1, opt)
}

// recordConnection counts one hijacked connection. Connections carry no
// status class — no HTTP status is ever written to them.
func (m hubRequestMetrics) recordConnection(ctx context.Context, attrs []attribute.KeyValue) {
	m.connections.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// recordPendingWebhookDrop counts one discarded deferred webhook. reason is
// one of the hubPendingDrop constants; no org or hive label.
func (m hubRequestMetrics) recordPendingWebhookDrop(ctx context.Context, reason string) {
	m.pendingDropped.Add(ctx, 1, metric.WithAttributes(attrHubReason.String(reason)))
}
