package dashboard

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// useTestDashboardMetrics routes the request instruments at a manual reader
// for the test's lifetime.
func useTestDashboardMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m := newDashboardRequestMetrics(mp.Meter(dashboardInstrumentationScope))
	prev := testDashboardRequestMetrics.Swap(&m)
	t.Cleanup(func() {
		testDashboardRequestMetrics.Store(prev)
		_ = mp.Shutdown(context.Background())
	})
	return reader
}

// dashboardRequestCounts reads both instruments back as
// "method|route|status_class" -> count.
func dashboardRequestCounts(t *testing.T, reader *sdkmetric.ManualReader) (requests, durations map[string]int64) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	requests, durations = map[string]int64{}, map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				if m.Name != MetricDashboardRequests {
					t.Errorf("unexpected counter %q", m.Name)
				}
				for _, dp := range data.DataPoints {
					if dp.Attributes.Len() != 3 {
						t.Errorf("attributes = %v, want exactly method, route, status_class", dp.Attributes)
					}
					method, _ := dp.Attributes.Value(attrDashboardMethod)
					route, _ := dp.Attributes.Value(attrDashboardRoute)
					class, _ := dp.Attributes.Value(attrDashboardStatusClass)
					requests[fmt.Sprintf("%s|%s|%s", method.AsString(), route.AsString(), class.AsString())] += dp.Value
				}
			case metricdata.Histogram[float64]:
				if m.Name != MetricDashboardRequestDuration || m.Unit != "s" {
					t.Errorf("unexpected histogram %q (%s)", m.Name, m.Unit)
				}
				for _, dp := range data.DataPoints {
					if !slices.Equal(dp.Bounds, dashboardDurationBuckets) {
						t.Errorf("bucket bounds = %v, want %v", dp.Bounds, dashboardDurationBuckets)
					}
					method, _ := dp.Attributes.Value(attrDashboardMethod)
					route, _ := dp.Attributes.Value(attrDashboardRoute)
					class, _ := dp.Attributes.Value(attrDashboardStatusClass)
					durations[fmt.Sprintf("%s|%s|%s", method.AsString(), route.AsString(), class.AsString())] += int64(dp.Count)
				}
			default:
				t.Errorf("unexpected metric data type %T for %q", m.Data, m.Name)
			}
		}
	}
	return requests, durations
}

// hivecommons/hive#28025: a dashboard whose request log cannot be opened still
// counts, times and traces every request, keyed by route pattern, including
// the ones the auth gate refuses before they reach the mux.
func TestRequestsObservedWhenRequestLogCannotOpen(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	saved := outputLogDir
	t.Cleanup(func() { outputLogDir = saved })
	outputLogDir = func() string { return filepath.Join(blocker, "logs") }

	reader := useTestDashboardMetrics(t)
	resetGlobalTracerProvider(t)
	exp := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))

	s := NewServerWithAuth(0, requestLogTestToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.openRequestLog()
	if s.requestLog != nil {
		t.Fatal("the request log opened under a regular file")
	}
	s.mux.HandleFunc("GET /api/rmtest/{name}", func(w http.ResponseWriter, r *http.Request) {
		if !trace.SpanContextFromContext(r.Context()).IsValid() {
			t.Error("the handler runs outside the request span")
		}
		w.WriteHeader(http.StatusOK)
	})
	h := s.Handler()
	for _, token := range []string{requestLogTestToken, "not-the-dashboard-token"} {
		req := httptest.NewRequest(http.MethodGet, "/api/rmtest/secret-agent", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}

	requests, durations := dashboardRequestCounts(t, reader)
	for _, key := range []string{"GET|GET /api/rmtest/{name}|2xx", "GET|GET /api/rmtest/{name}|4xx"} {
		if requests[key] != 1 || durations[key] != 1 {
			t.Errorf("%s: counted %d, timed %d, want 1 and 1 (all: %v)", key, requests[key], durations[key], requests)
		}
	}
	if len(requests) != 2 {
		t.Errorf("series = %v, want exactly two", requests)
	}
	served := 0
	for _, sp := range exp.GetSpans() {
		if sp.Name != "dashboard.request" {
			continue
		}
		served++
		if sp.SpanKind != trace.SpanKindServer {
			t.Errorf("span kind = %v, want server", sp.SpanKind)
		}
	}
	if served != 2 {
		t.Errorf("dashboard.request spans = %d, want 2", served)
	}
}

// A handler panic counts as a 5xx and keeps unwinding.
func TestObserveRequestsCountsPanicAs5xx(t *testing.T) {
	reader := useTestDashboardMetrics(t)
	resetGlobalTracerProvider(t)
	exp := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))

	s := &Server{mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /boom", func(http.ResponseWriter, *http.Request) { panic("boom") })
	func() {
		defer func() {
			if got := recover(); got != "boom" {
				t.Errorf("recovered %v, want the handler's own panic", got)
			}
		}()
		s.observeRequests(s.mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/boom", nil))
	}()

	requests, _ := dashboardRequestCounts(t, reader)
	if requests["GET|GET /boom|5xx"] != 1 {
		t.Errorf("counts = %v, want one 5xx for GET /boom", requests)
	}
	if spans := exp.GetSpans(); len(spans) != 1 || spans[0].Status.Code != codes.Error {
		t.Errorf("spans = %+v, want one with error status", spans)
	}
}

func TestDashboardRequestLabelsAreBounded(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /a/{id}", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("/tree/{id}/", func(http.ResponseWriter, *http.Request) {})
	for _, tc := range []struct{ method, path, want string }{
		{http.MethodGet, "/a/secret", "GET /a/{id}"},
		{http.MethodPost, "/a/secret", dashboardRouteUnmatched},
		{http.MethodGet, "/nowhere/secret", dashboardRouteUnmatched},
		{http.MethodGet, "/tree/secret", "/tree/{id}/"},
		// The mux answers this one with the concrete redirect path.
		{http.MethodConnect, "/tree/secret", dashboardRouteUnmatched},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.Method = tc.method
		if got := dashboardRoute(mux, r); got != tc.want {
			t.Errorf("dashboardRoute(%s %s) = %q, want %q", tc.method, tc.path, got, tc.want)
		}
	}
	if got := dashboardBoundedMethod("FROB"); got != dashboardMethodOther {
		t.Errorf("dashboardBoundedMethod(FROB) = %q", got)
	}
	if got := dashboardBoundedMethod(http.MethodPatch); got != http.MethodPatch {
		t.Errorf("dashboardBoundedMethod(PATCH) = %q", got)
	}
	for status, want := range map[int]string{101: "1xx", 200: "2xx", 302: "3xx", 401: "4xx", 503: "5xx"} {
		if got := dashboardStatusClass(status); got != want {
			t.Errorf("dashboardStatusClass(%d) = %q, want %q", status, got, want)
		}
	}
}
