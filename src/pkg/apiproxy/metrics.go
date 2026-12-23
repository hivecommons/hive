package apiproxy

import (
	"context"
	"net/http"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Proxy request instruments (hivecommons/hive#26023). Like crux serve's and
// the inference translator's they sit on the global providers, which are
// OTel's delegating no-ops until a host registers an SDK provider, so
// recording costs nothing by default.
//
// Attributes are bounded to the HTTP method (standard set, else _OTHER) and
// the status class. Never a path, agent name, model, token or body: the path
// carries model identifiers, and the event log already records payloads.
const (
	instrumentationName = "github.com/hivecommons/hive/pkg/apiproxy"

	requestDurationMetric = "apiproxy.request.duration"
	requestCountMetric    = "apiproxy.requests"
	authRejectionMetric   = "apiproxy.auth.rejections"

	statusClass1xx = "1xx"
	statusClass2xx = "2xx"
	statusClass3xx = "3xx"
	statusClass4xx = "4xx"
	statusClass5xx = "5xx"

	methodOther = "_OTHER"
)

// Why the client auth gate refused a request: a fixed enum, so the rejection
// counter's reason attribute stays bounded.
const (
	rejectNoTokenConfigured = "no_token_configured" // #nosec G101 -- fixed reason-enum value, not a credential
	rejectInvalidToken      = "missing_or_invalid_token"
)

var (
	attrMethod      = attribute.Key("method")
	attrStatusClass = attribute.Key("status_class")
	attrReason      = attribute.Key("reason")
)

// proxyMetrics holds the proxy request and auth rejection instruments.
type proxyMetrics struct {
	duration   metric.Float64Histogram
	requests   metric.Int64Counter
	rejections metric.Int64Counter
}

func newProxyMetrics(meter metric.Meter) proxyMetrics {
	// Instrument constructors only fail on an invalid name or unit; both are
	// constants here, and the returned instrument is a usable no-op either way.
	duration, _ := meter.Float64Histogram(requestDurationMetric,
		metric.WithUnit("s"),
		metric.WithDescription("Time apiproxy took to answer a request."))
	requests, _ := meter.Int64Counter(requestCountMetric,
		metric.WithDescription("apiproxy requests, by method and status class."))
	rejections, _ := meter.Int64Counter(authRejectionMetric,
		metric.WithDescription("apiproxy requests refused by the client auth gate, by reason."))
	return proxyMetrics{duration: duration, requests: requests, rejections: rejections}
}

var globalProxyMetrics = sync.OnceValue(func() proxyMetrics {
	return newProxyMetrics(otel.Meter(instrumentationName))
})

// statusRecorder captures the status a handler answered.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (w *statusRecorder) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// flushRecorder is a statusRecorder over a writer that can stream. The proxy's
// SSE path relies on immediate flushing, so the wrapper must offer Flush only
// when the wrapped writer does.
type flushRecorder struct {
	*statusRecorder
	http.Flusher
}

func statusClass(status int) string {
	switch {
	case status >= 500:
		return statusClass5xx
	case status >= 400:
		return statusClass4xx
	case status >= 300:
		return statusClass3xx
	case status >= 200:
		return statusClass2xx
	default:
		return statusClass1xx
	}
}

// boundedMethod maps a client-supplied method onto the standard set, and
// everything else onto _OTHER, as OTel HTTP semconv does for
// http.request.method.
func boundedMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return method
	default:
		return methodOther
	}
}

// recordRequest counts one answered request with only the bounded method and
// status class attributes.
func recordRequest(ctx context.Context, d time.Duration, method string, status int) {
	opt := metric.WithAttributes(
		attrMethod.String(boundedMethod(method)),
		attrStatusClass.String(statusClass(status)),
	)
	m := globalProxyMetrics()
	m.duration.Record(ctx, d.Seconds(), opt)
	m.requests.Add(ctx, 1, opt)
}

// recordAuthRejection counts one gate refusal with only the bounded reason.
func recordAuthRejection(ctx context.Context, reason string) {
	globalProxyMetrics().rejections.Add(ctx, 1, metric.WithAttributes(attrReason.String(reason)))
}
