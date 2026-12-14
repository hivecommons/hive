package callback

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// useTestMetrics points the handler at a manual reader for one test.
func useTestMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m := newRequestMetrics(mp.Meter(instrumentationName))
	prev := globalRequestMetrics
	globalRequestMetrics = func() requestMetrics { return m }
	t.Cleanup(func() {
		globalRequestMetrics = prev
		_ = mp.Shutdown(context.Background())
	})
	return reader
}

func serve(h http.Handler, method, path, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader("{}"))
	if auth != "" {
		req.Header.Set("Authorization", bearerPrefix+auth)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// counterPoints returns the request counter's data points by attribute set.
func counterPoints(t *testing.T, reader *sdkmetric.ManualReader) map[attribute.Distinct]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	points := map[attribute.Distinct]int64{}
	var durations int
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				if m.Name != requestCountMetric {
					t.Errorf("unexpected counter %q", m.Name)
				}
				for _, dp := range data.DataPoints {
					if dp.Attributes.Len() != 3 {
						t.Errorf("counter attributes = %v, want exactly capability, status_class, code", dp.Attributes)
					}
					points[dp.Attributes.Equivalent()] += dp.Value
				}
			case metricdata.Histogram[float64]:
				if m.Name != requestDurationMetric || m.Unit != "s" {
					t.Errorf("unexpected histogram %q unit %q", m.Name, m.Unit)
				}
				durations += len(data.DataPoints)
			}
		}
	}
	if durations != len(points) {
		t.Errorf("duration points = %d, counter points = %d, want equal", durations, len(points))
	}
	return points
}

func attrSet(capability, class, code string) attribute.Distinct {
	set := attribute.NewSet(attrCapability.String(capability), attrStatusClass.String(class), attrCode.String(code))
	return set.Equivalent()
}

func TestRequestMetricsBoundedAttributes(t *testing.T) {
	reader := useTestMetrics(t)
	h := NewServer(&fakeCaps{}, testBearer).Handler()

	serve(h, http.MethodGet, PathLinearCredential, testBearer)
	serve(h, http.MethodPut, PathInferenceRoutes+"/secret-agent-xyz", testBearer)

	points := counterPoints(t, reader)
	if len(points) != 2 {
		t.Fatalf("points = %d, want 2: %v", len(points), points)
	}
	if points[attrSet(CapabilityLinear, statusClass2xx, codeNone)] != 1 {
		t.Errorf("missing linear 2xx point: %v", points)
	}
	for _, c := range []string{CapabilityInferenceRoutes} {
		found := false
		for _, class := range []string{statusClass2xx, statusClass4xx, statusClass5xx} {
			for _, code := range []string{codeNone, CodeBadRequest, CodeUpstream, CodeNotConfigured} {
				found = found || points[attrSet(c, class, code)] == 1
			}
		}
		if !found {
			t.Errorf("no point for capability %s: %v", c, points)
		}
	}
}

func TestRequestMetricsNoPerIDLabel(t *testing.T) {
	reader := useTestMetrics(t)
	h := NewServer(&fakeCaps{}, testBearer).Handler()

	serve(h, http.MethodPut, PathInferenceRoutes+"/secret-agent-xyz", testBearer)
	serve(h, http.MethodPost, PathEffects+"/effect-id-123/end", testBearer)

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			var sets []attribute.Set
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range data.DataPoints {
					sets = append(sets, dp.Attributes)
				}
			case metricdata.Histogram[float64]:
				for _, dp := range data.DataPoints {
					sets = append(sets, dp.Attributes)
				}
			}
			for _, set := range sets {
				for _, kv := range set.ToSlice() {
					v := kv.Value.Emit()
					if strings.Contains(v, "secret-agent-xyz") || strings.Contains(v, "effect-id-123") || strings.Contains(v, "/") {
						t.Errorf("attribute %s=%q leaks request path data", kv.Key, v)
					}
				}
			}
		}
	}
}

func TestRequestMetricsCountUnauthorizedAsUnknown(t *testing.T) {
	reader := useTestMetrics(t)
	h := NewServer(&fakeCaps{}, testBearer).Handler()

	if rr := serve(h, http.MethodGet, PathLinearCredential, "wrong-token"); rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rr.Code)
	}

	points := counterPoints(t, reader)
	if len(points) != 1 || points[attrSet(capabilityUnknown, statusClass4xx, CodeUnauthorized)] != 1 {
		t.Errorf("points = %v, want one unknown/4xx/unauthorized", points)
	}
}

// A boundary failure is a 502 CodeUpstream; the counter must file it under
// 5xx with that code, not under the 4xx class a refusal gets.
func TestRequestMetricsClassifyUpstreamFailureAs5xx(t *testing.T) {
	reader := useTestMetrics(t)
	h := NewServer(&fakeCaps{fail: errors.New("github said no")}, testBearer).Handler()

	if rr := serve(h, http.MethodPost, PathTokens, testBearer); rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rr.Code)
	}

	points := counterPoints(t, reader)
	if len(points) != 1 || points[attrSet(CapabilityTokens, statusClass5xx, CodeUpstream)] != 1 {
		t.Errorf("points = %v, want one tokens/5xx/upstream", points)
	}
}

func TestStatusClassBoundaries(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusOK:                  statusClass2xx,
		http.StatusNoContent:           statusClass2xx,
		399:                            statusClass2xx,
		http.StatusBadRequest:          statusClass4xx,
		499:                            statusClass4xx,
		http.StatusInternalServerError: statusClass5xx,
		http.StatusBadGateway:          statusClass5xx,
	} {
		if got := statusClass(status); got != want {
			t.Errorf("statusClass(%d) = %q, want %q", status, got, want)
		}
	}
}

// The recorder keeps the first status a handler commits, defaults an
// implicit Write to 200, and is absent when a handler runs uninstrumented.
func TestStatusRecorderFirstStatusWins(t *testing.T) {
	rr := httptest.NewRecorder()
	rec := &statusRecorder{ResponseWriter: rr}
	rec.WriteHeader(http.StatusBadGateway)
	rec.WriteHeader(http.StatusOK)
	if rec.status != http.StatusBadGateway || rr.Code != http.StatusBadGateway {
		t.Errorf("status = %d (recorder %d), want first WriteHeader 502 kept", rec.status, rr.Code)
	}

	rr = httptest.NewRecorder()
	rec = &statusRecorder{ResponseWriter: rr}
	if _, err := rec.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	if rec.status != http.StatusOK || rr.Body.String() != "ok" {
		t.Errorf("implicit Write: status = %d body %q, want 200 \"ok\"", rec.status, rr.Body.String())
	}
	if rec.Unwrap() != rr {
		t.Error("Unwrap should return the wrapped ResponseWriter")
	}
	if recorderOf(rr) != nil {
		t.Error("recorderOf(plain writer) should be nil")
	}
	if recorderOf(rec) != rec {
		t.Error("recorderOf(recorder) should return it")
	}
}

// A handler invoked without instrument must still answer; writeError and
// capability tolerate the missing recorder.
func TestWriteErrorWithoutRecorder(t *testing.T) {
	s := NewServer(&fakeCaps{}, testBearer)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, PathTokens, strings.NewReader("{}"))
	s.capability(CapabilityTokens, func(w http.ResponseWriter, r *http.Request) {
		s.writeError(w, r, http.StatusBadRequest, CodeBadRequest, "nope")
	})(rr, req)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), CodeBadRequest) {
		t.Errorf("uninstrumented writeError: status %d body %q", rr.Code, rr.Body.String())
	}
}

// A 502 upstream failure marks the callback's server span as an error; a 401
// refusal is the caller's fault and leaves the status unset (OTel HTTP
// semconv).
func TestServerErrorStatusMarksSpanError(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		_ = tp.Shutdown(context.Background())
	})
	h := NewServer(&fakeCaps{fail: errors.New("github said no")}, testBearer).Handler()

	if rr := serve(h, http.MethodPost, PathTokens, testBearer); rr.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rr.Code)
	}
	if rr := serve(h, http.MethodPost, PathTokens, "wrong"); rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rr.Code)
	}

	spans := exp.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("spans = %d, want 2", len(spans))
	}
	if spans[0].Status.Code != codes.Error || spans[0].Status.Description != CodeUpstream {
		t.Errorf("502 span status = %+v, want error %q", spans[0].Status, CodeUpstream)
	}
	if spans[1].Status.Code != codes.Unset {
		t.Errorf("401 span status = %v, want unset", spans[1].Status.Code)
	}
}

// A panicking handler must still be counted as a 5xx with code panic and end
// its span as an error, and the panic must still reach net/http so it keeps
// aborting the connection.
func TestPanickingHandlerIsCountedAndSpanEnded(t *testing.T) {
	reader := useTestMetrics(t)
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		_ = tp.Shutdown(context.Background())
	})
	s := NewServer(&fakeCaps{}, testBearer)
	h := s.instrument(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))

	func() {
		defer func() {
			if v := recover(); v != "boom" {
				t.Errorf("recovered %v, want the handler's panic re-raised", v)
			}
		}()
		serve(h, http.MethodGet, PathLinearCredential, testBearer)
	}()

	points := counterPoints(t, reader)
	if len(points) != 1 || points[attrSet(capabilityUnknown, statusClass5xx, codePanic)] != 1 {
		t.Errorf("points = %v, want one unknown/5xx/panic", points)
	}
	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	if spans[0].Status.Code != codes.Error || spans[0].Status.Description != codePanic {
		t.Errorf("span status = %+v, want error %q", spans[0].Status, codePanic)
	}
}
