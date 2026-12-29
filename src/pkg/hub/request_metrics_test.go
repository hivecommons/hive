package hub

// request_metrics_test.go — the RED middleware (#26022): requests are keyed
// by the mux route pattern (never the concrete path), the bounded method
// set and the status class; the wrapper preserves streaming.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// useTestHubMetrics routes the hub request instruments at a manual reader
// for the test's lifetime, the way crux's serve tests do.
func useTestHubMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m := newHubRequestMetrics(mp.Meter(hubInstrumentationScope))
	prev := testHubRequestMetrics.Swap(&m)
	t.Cleanup(func() {
		testHubRequestMetrics.Store(prev)
		_ = mp.Shutdown(context.Background())
	})
	return reader
}

// useTestHubTracer routes the hub tracer at an in-memory exporter.
// instrumentRequests resolves otel.Tracer per request, so swapping the
// global provider is enough.
func useTestHubTracer(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		_ = tp.Shutdown(context.Background())
	})
	return exp
}

func newTestHubMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/registry", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /api/saas/hives/{id}", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no such hive", http.StatusNotFound)
	})
	return mux
}

// TestHubRequestMetricsKeyedByRoutePattern: the counter's attributes are
// exactly method, route pattern and status class, with the pattern — not
// the concrete path — as the route label, and "unmatched" when no route
// matched.
func TestHubRequestMetricsKeyedByRoutePattern(t *testing.T) {
	reader := useTestHubMetrics(t)
	h := instrumentRequests(newTestHubMux())

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/registry", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/saas/hives/secret-hive-42", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/nowhere/secret-hive-42", nil))

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	counts := map[string]int64{}
	var routes strings.Builder
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				if m.Name != MetricHubRequests {
					t.Errorf("unexpected counter %q", m.Name)
				}
				for _, dp := range data.DataPoints {
					if dp.Attributes.Len() != 3 {
						t.Errorf("attributes = %v, want exactly method, route, status_class", dp.Attributes)
					}
					method, _ := dp.Attributes.Value(attrHubMethod)
					route, _ := dp.Attributes.Value(attrHubRoute)
					class, _ := dp.Attributes.Value(attrHubStatusClass)
					counts[fmt.Sprintf("%s|%s|%s", method.AsString(), route.AsString(), class.AsString())] += dp.Value
					routes.WriteString(route.AsString())
					routes.WriteString(" ")
				}
			case metricdata.Histogram[float64]:
				if m.Name != MetricHubRequestDuration {
					t.Errorf("unexpected histogram %q", m.Name)
				}
			default:
				t.Errorf("unexpected metric data type %T for %q", m.Data, m.Name)
			}
		}
	}
	want := map[string]int64{
		"GET|GET /api/registry|2xx":        1,
		"GET|GET /api/saas/hives/{id}|4xx": 1,
		"GET|unmatched|4xx":                1,
	}
	for k, v := range want {
		if counts[k] != v {
			t.Errorf("count for %q = %d, want %d (all counts: %v)", k, counts[k], v, counts)
		}
	}
	if strings.Contains(routes.String(), "secret-hive-42") {
		t.Errorf("route labels leak the concrete path: %q", routes.String())
	}
}

// TestHubRequestInstrumentServerSpan: one server span per request, named
// after the matched route pattern, error status on 5xx only.
func TestHubRequestInstrumentServerSpan(t *testing.T) {
	exp := useTestHubTracer(t)
	useTestHubMetrics(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/registry", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	h := instrumentRequests(mux)

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/registry", nil))

	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1", len(spans))
	}
	sp := spans[0]
	if sp.Name != "GET /api/registry" {
		t.Errorf("span name = %q, want the route pattern", sp.Name)
	}
	if sp.SpanKind != trace.SpanKindServer {
		t.Errorf("span kind = %q, want server", sp.SpanKind)
	}
	if sp.Status.Code != codes.Error {
		t.Errorf("span status = %v, want Error for a 5xx", sp.Status.Code)
	}
}

// TestHubInstrumentPreservesFlusher: handlers reach Flush through the
// wrapper (http.ResponseController unwraps it), so the streaming handlers
// keep working.
func TestHubInstrumentPreservesFlusher(t *testing.T) {
	useTestHubMetrics(t)
	h := instrumentRequests(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rc := http.NewResponseController(w)
		if err := rc.Flush(); err != nil {
			t.Errorf("Flush through the wrapper: %v", err)
		}
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/registry", nil))
}

// TestHubTestMetricsSwapDuringRequests: swapping the instruments, and
// restoring them in Cleanup, is safe while another goroutine is still
// serving requests, as a server left over from an earlier test can be. The
// race detector is the assertion.
func TestHubTestMetricsSwapDuringRequests(t *testing.T) {
	h := instrumentRequests(newTestHubMux())
	stop := make(chan struct{})
	started := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		serve := func() {
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/registry", nil))
		}
		serve()
		close(started)
		for {
			select {
			case <-stop:
				return
			default:
				serve()
			}
		}
	}()
	defer func() {
		close(stop)
		<-done
	}()
	<-started

	const swaps = 100
	for range swaps {
		t.Run("swap", func(t *testing.T) { useTestHubMetrics(t) })
	}
}

// A reverse proxy panics with ErrAbortHandler when a client leaves
// mid-response; that keeps the answered status. With the client still there
// the response failed, which is a 5xx, and so is any other panic even if the
// client has left.
func TestHubRequestClientAbortIsNotAServerError(t *testing.T) {
	reader := useTestHubMetrics(t)
	for _, tc := range []struct {
		clientGone bool
		panics     any
	}{
		{true, http.ErrAbortHandler},
		{false, http.ErrAbortHandler},
		{true, "handler defect"},
	} {
		h := instrumentRoute("stream", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			panic(tc.panics)
		}))
		ctx, cancel := context.WithCancel(context.Background())
		if tc.clientGone {
			cancel()
		}
		func() {
			defer func() {
				if p := recover(); p != tc.panics {
					t.Errorf("panic = %v, want %v to continue", p, tc.panics)
				}
			}()
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
		}()
		cancel()
	}
	counts := tdMetricCounts(t, reader)
	for class, want := range map[string]int64{"2xx": 1, "5xx": 2} {
		key := MetricHubRequests + "|GET|stream|" + class
		if counts[key] != want {
			t.Errorf("count for %q = %d, want %d (all: %v)", key, counts[key], want, counts)
		}
	}
}

// TestHubBoundedMethod: non-standard methods collapse to _OTHER so a
// client cannot mint label cardinality.
func TestHubBoundedMethod(t *testing.T) {
	for _, standard := range []string{
		http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace,
	} {
		if got := hubBoundedMethod(standard); got != standard {
			t.Errorf("hubBoundedMethod(%q) = %q, want it unchanged", standard, got)
		}
	}
	if got := hubBoundedMethod("FROB"); got != hubMethodOther {
		t.Errorf("hubBoundedMethod(FROB) = %q, want %q", got, hubMethodOther)
	}
}
