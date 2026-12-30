package advisor

// RED request instrumentation for the advisor review loopback endpoint (#28320).
//
// Mirrors pkg/hub/request_metrics.go: one server span, one request counter
// and one duration histogram per request, keyed only by bounded labels —
// the HTTP method (standard set, else _OTHER), the fixed route and the
// status class. Never an agent name, path, body or free text. The
// instruments sit on OTel's global delegating no-op providers until an
// opt-in OTLP or Prometheus pipeline is installed, so nothing is exported
// by default.

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const (
	instrumentationScope = "github.com/hivecommons/hive/pkg/advisor"

	// MetricAdvisorRequests counts advisor review requests by method, route and status class.
	MetricAdvisorRequests = "advisor.requests"
	// MetricAdvisorRequestDuration records advisor review request latency in seconds.
	MetricAdvisorRequestDuration = "advisor.request.duration"

	// MetricAdvisorSkips counts skipped reviews by the bounded Skip* reason.
	MetricAdvisorSkips = "advisor.skips"

	// HealthPath answers 200 once the endpoint is bound.
	HealthPath = "/v1/health"

	routeUnmatched = "unmatched"
	methodOther    = "_OTHER"
)

var (
	attrMethod      = attribute.Key("method")
	attrRoute       = attribute.Key("route")
	attrStatusClass = attribute.Key("status_class")
	attrReason      = attribute.Key("reason")
)

// durationBuckets are the OTel HTTP semantic-convention boundaries in seconds.
var durationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10}

type requestMetrics struct {
	duration metric.Float64Histogram
	requests metric.Int64Counter
	skips    metric.Int64Counter
}

var globalRequestMetrics = sync.OnceValue(func() requestMetrics {
	m := otel.Meter(instrumentationScope)
	// Constructors only fail on invalid constant names; the returned
	// instrument is a usable no-op either way.
	duration, _ := m.Float64Histogram(MetricAdvisorRequestDuration,
		metric.WithUnit("s"),
		metric.WithDescription("Time the advisor review endpoint took to answer a request."),
		metric.WithExplicitBucketBoundaries(durationBuckets...))
	requests, _ := m.Int64Counter(MetricAdvisorRequests,
		metric.WithDescription("advisor review endpoint requests, by method, route and status class."))
	skips, _ := m.Int64Counter(MetricAdvisorSkips,
		metric.WithDescription("Advisor reviews skipped, by bounded skip reason."))
	return requestMetrics{duration: duration, requests: requests, skips: skips}
})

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

func statusClass(status int) string {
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

func boundedMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return method
	default:
		return methodOther
	}
}

// routeOf strips the method from a mux pattern ("POST /v1/x" -> "/v1/x").
func routeOf(pattern string) string {
	if pattern == "" {
		return routeUnmatched
	}
	if _, route, ok := strings.Cut(pattern, " "); ok {
		return route
	}
	return pattern
}

// instrumentRequests records one request's span, duration and count around
// next, which must be the mux (its matched pattern is read after dispatch).
func instrumentRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx, span := otel.Tracer(instrumentationScope).Start(r.Context(), "advisor", trace.WithSpanKind(trace.SpanKindServer))
		rec := &statusRecorder{ResponseWriter: w}
		req := r.WithContext(ctx)
		returned := false
		defer func() {
			p := recover()
			status := rec.status
			if status == 0 {
				status = http.StatusOK
			}
			if !returned {
				status = http.StatusInternalServerError
				span.SetStatus(codes.Error, "handler panic")
			} else if status >= http.StatusInternalServerError {
				span.SetStatus(codes.Error, "")
			}
			route := routeOf(req.Pattern)
			attrs := []attribute.KeyValue{
				attrMethod.String(boundedMethod(r.Method)),
				attrRoute.String(route),
				attrStatusClass.String(statusClass(status)),
			}
			span.SetName(route)
			span.SetAttributes(attrs...)
			span.End()
			m := globalRequestMetrics()
			opt := metric.WithAttributes(attrs...)
			m.duration.Record(ctx, time.Since(start).Seconds(), opt)
			m.requests.Add(ctx, 1, opt)
			if p != nil {
				panic(p)
			}
		}()
		next.ServeHTTP(rec, req)
		returned = true
	})
}

func handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
}

// countSkip counts one skipped review. Only the fixed Skip* constants are
// valid reasons; anything else collapses to "other" to keep cardinality bounded.
func countSkip(ctx context.Context, reason string) {
	switch reason {
	case SkipTimeout, SkipUnreachable, SkipBudgetExhausted, SkipUnusableAnswer, SkipInputBlocked:
	default:
		reason = "other"
	}
	globalRequestMetrics().skips.Add(ctx, 1, metric.WithAttributes(attrReason.String(reason)))
}
